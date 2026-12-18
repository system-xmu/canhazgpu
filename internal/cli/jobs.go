package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/russellb/canhazgpu/internal/gpu"
	"github.com/russellb/canhazgpu/internal/jobs"
	"github.com/russellb/canhazgpu/internal/redis_client"
	"github.com/spf13/cobra"
)

type attemptKey struct{}
type jobAttempt struct {
	store      *jobs.Store
	record     *jobs.Record
	lock       *os.File
	recovering bool
}

func currentJobStore() (*jobs.Store, error) {
	account, err := user.LookupId(strconv.Itoa(os.Getuid()))
	if err != nil {
		return nil, err
	}
	return jobs.Open(account.HomeDir)
}

func submittedRun(ctx context.Context, options jobs.Options, command []string) error {
	if len(command) == 0 {
		return fmt.Errorf("no command specified")
	}
	store, err := currentJobStore()
	if err != nil {
		return err
	}
	boot, err := jobs.BootID()
	if err != nil {
		return err
	}
	binary, err := exec.LookPath(command[0])
	if err != nil {
		return err
	}
	binary, err = filepath.Abs(binary)
	if err != nil {
		return err
	}
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	r := &jobs.Record{
		ID: uuid.NewString(), Submitted: time.Now(), BootID: boot, Status: jobs.Queued,
		Executable: binary, Command: command, Directory: cwd, Environment: os.Environ(),
		Config: *getConfig(), Options: options, Attempts: 1,
		PID: os.Getpid(), ProcessStart: jobs.ProcessStart(os.Getpid()),
	}
	lock, err := store.Lock(r.ID, true, true)
	if err != nil {
		return err
	}
	defer func() { _ = lock.Close() }()
	if err := store.Create(r); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "CHG: job %s saved for reboot recovery\n", r.ID[:8])
	return executeRecord(ctx, &jobAttempt{store: store, record: r, lock: lock})
}

func executeRecord(ctx context.Context, attempt *jobAttempt) error {
	r := attempt.record
	o := r.Options
	ctx = context.WithValue(ctx, attemptKey{}, attempt)
	err := runRun(ctx, o.GPUCount, o.GPUIDs, o.Timeout, o.IdleTimeout, o.Note, o.DisplayUser, o.Nonblock, o.Wait, r.Command)
	if !systemStopping() {
		status := jobs.Failed
		// A recovery attempt that cannot enter execution is retried by the
		// scanner. Explicit wait limits and user interruption remain terminal.
		if attempt.recovering && err != nil && !strings.Contains(err.Error(), "wait timeout") && !strings.Contains(err.Error(), "interrupted") {
			status = jobs.Retry
		}
		updateErr := attempt.store.Change(r.ID, false, func(current *jobs.Record) {
			current.Status = status
			if err != nil {
				current.LastError = err.Error()
			}
		})
		if updateErr != nil && !errors.Is(updateErr, jobs.ErrTerminal) {
			return errors.Join(err, updateErr)
		}
	}
	return err
}

// systemd enters stopping before it signals services and login sessions.
// A power loss leaves the active record intact without requiring this check.
const shutdownMarker = "/run/canhazgpu-recovery/stopping"

func systemStopping() bool {
	if info, err := os.Lstat(shutdownMarker); err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0022 == 0 {
		if stat, ok := info.Sys().(*syscall.Stat_t); ok && stat.Uid == 0 {
			data, err := os.ReadFile(shutdownMarker)
			boot, bootErr := jobs.BootID()
			if err == nil && bootErr == nil && string(data) == boot {
				return true
			}
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	output, _ := exec.CommandContext(ctx, "systemctl", "is-system-running").Output()
	return strings.TrimSpace(string(output)) == "stopping"
}

func markJobCancelled(store *jobs.Store, ref string) error {
	r, err := store.Find(ref)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	err = store.Change(r.ID, false, func(current *jobs.Record) { current.Status = jobs.Cancelled })
	if errors.Is(err, jobs.ErrTerminal) {
		return nil
	}
	return err
}

// Cancellation uses a fresh process when root acts for another account. That
// process drops credentials before opening any user-controlled job data.
func cancelDurableForUser(accountName, ref string) error {
	account, err := user.Lookup(accountName)
	if _, unknown := err.(user.UnknownUserError); unknown {
		return nil
	}
	if err != nil {
		return err
	}
	if account.Uid == strconv.Itoa(os.Getuid()) {
		store, err := currentJobStore()
		if err != nil {
			return err
		}
		return markJobCancelled(store, ref)
	}
	if os.Geteuid() != 0 {
		return fmt.Errorf("cancelling another account's recoverable task requires root")
	}
	cmd, err := accountCommand(account, "recovery-cancel", ref)
	if err != nil {
		return err
	}
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

func init() {
	cmd := &cobra.Command{
		Use: "jobs", Short: "Show your persistent jobs and recovery logs", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			store, err := currentJobStore()
			if err != nil {
				return err
			}
			records, err := store.List()
			_, _ = fmt.Fprintln(cmd.OutOrStdout(), "ID        STATE       ATTEMPTS  SUBMITTED                 LAST ERROR")
			for _, r := range records {
				_, _ = fmt.Fprintf(cmd.OutOrStdout(), "%s  %-10s  %-8d  %s  %s\n", r.ID[:8], r.Status, r.Attempts, r.Submitted.Format(time.RFC3339), r.LastError)
				_, _ = fmt.Fprintf(cmd.OutOrStdout(), "  log %s\n", store.Path(r.ID, ".log"))
			}
			return err
		},
	}
	cmd.AddCommand(&cobra.Command{
		Use: "retry <job-id>", Short: "Resubmit a saved job in the background", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			store, err := currentJobStore()
			if err != nil {
				return err
			}
			r, err := store.Find(args[0])
			if err != nil {
				return err
			}
			boot, err := jobs.BootID()
			if err != nil {
				return err
			}
			if r.BootID == boot && r.ProcessStart != "" && jobs.ProcessStart(r.PID) == r.ProcessStart {
				return fmt.Errorf("job %s still has a live process", r.ID[:8])
			}
			lock, err := store.Lock(r.ID, true, true)
			if err != nil {
				return err
			}
			if lock == nil {
				return fmt.Errorf("job %s still has a live attempt", r.ID[:8])
			}
			defer func() { _ = lock.Close() }()
			if err := store.Change(r.ID, true, func(current *jobs.Record) { current.Status = jobs.Retry }); err != nil {
				return err
			}
			return launchRecoveredJob(store, r.ID, lock)
		},
	})
	cmd.AddCommand(&cobra.Command{
		Use: "cancel <job-id>", Short: "Cancel a saved job including pending recovery", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			store, err := currentJobStore()
			if err != nil {
				return err
			}
			r, err := store.Find(args[0])
			if err != nil {
				return err
			}
			if err := markJobCancelled(store, r.ID); err != nil {
				return err
			}
			boot, err := jobs.BootID()
			if err != nil {
				return err
			}
			if r.BootID == boot && r.ProcessStart != "" && jobs.ProcessStart(r.PID) == r.ProcessStart {
				client := redis_client.NewClient(&r.Config)
				defer func() { _ = client.Close() }()
				engine := gpu.NewAllocationEngine(client, &r.Config)
				engine.BeforeCancel = cancelDurableForUser
				account, err := user.LookupId(strconv.Itoa(os.Getuid()))
				if err != nil {
					return err
				}
				queued, queueErr := engine.FindQueuedTask(cmd.Context(), r.ID[:8])
				running, runningErr := engine.FindTask(cmd.Context(), r.ID[:8])
				if queueErr == nil && runningErr == nil && (queued != nil || running != nil) {
					_, err := engine.CancelTask(cmd.Context(), r.ID[:8], account.Username, false)
					return err
				}
				// The worker may be between startup and queue admission, or Redis
				// may be unavailable. Its durable cancellation is already saved.
				if err := syscall.Kill(r.PID, syscall.SIGTERM); err != nil && !errors.Is(err, syscall.ESRCH) {
					return err
				}
			}
			return nil
		},
	})
	rootCmd.AddCommand(cmd)
	rootCmd.AddCommand(&cobra.Command{
		Use: "recovery-cancel <job-id>", Hidden: true, Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			store, err := currentJobStore()
			if err != nil {
				return err
			}
			return markJobCancelled(store, args[0])
		},
	})
}
