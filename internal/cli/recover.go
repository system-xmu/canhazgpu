package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"os/user"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/russellb/canhazgpu/internal/jobs"
	"github.com/spf13/cobra"
)

func accountCommand(account *user.User, args ...string) (*exec.Cmd, error) {
	executable, err := os.Executable()
	if err != nil {
		return nil, err
	}
	uid, err := strconv.ParseUint(account.Uid, 10, 32)
	if err != nil {
		return nil, err
	}
	gid, err := strconv.ParseUint(account.Gid, 10, 32)
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(executable, args...)
	cmd.Dir = "/"
	cmd.Env = []string{"HOME=" + account.HomeDir, "USER=" + account.Username, "LOGNAME=" + account.Username, "PATH=/usr/local/bin:/usr/bin:/bin"}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if os.Geteuid() == 0 {
		groupIDs, err := account.GroupIds()
		if err != nil {
			return nil, err
		}
		groups := make([]uint32, 0, len(groupIDs))
		for _, id := range groupIDs {
			group, err := strconv.ParseUint(id, 10, 32)
			if err != nil {
				return nil, err
			}
			groups = append(groups, uint32(group))
		}
		cmd.SysProcAttr.Credential = &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid), Groups: groups}
	} else if int(uid) != os.Getuid() {
		return nil, fmt.Errorf("cannot restore another account without root")
	}
	return cmd, nil
}

func scanAccounts(ctx context.Context) error {
	if os.Geteuid() != 0 {
		return scanJobs(ctx)
	}
	output, err := exec.CommandContext(ctx, "getent", "passwd").Output()
	if err != nil {
		return err
	}
	var failures []error
	scanner := bufio.NewScanner(strings.NewReader(string(output)))
	for scanner.Scan() {
		fields := strings.Split(scanner.Text(), ":")
		if len(fields) != 7 || !strings.HasPrefix(fields[5], "/") {
			continue
		}
		// Existence checks contain no payload. All state reads and command
		// construction happen after the scanner child drops privileges.
		if _, err := os.Stat(fields[5] + "/.local/state/canhazgpu/jobs"); err != nil {
			continue
		}
		account, err := user.LookupId(fields[2])
		if err != nil {
			failures = append(failures, err)
			continue
		}
		cmd, err := accountCommand(account, "recovery-scan")
		if err != nil {
			failures = append(failures, err)
			continue
		}
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		if err := cmd.Start(); err != nil {
			failures = append(failures, err)
			continue
		}
		// A broken home or account must not block scans for other accounts.
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		select {
		case err := <-done:
			if err != nil {
				failures = append(failures, fmt.Errorf("scan %s: %w", account.Username, err))
			}
		case <-ctx.Done():
			_ = cmd.Process.Kill()
			return ctx.Err()
		case <-time.After(20 * time.Second):
			_ = cmd.Process.Kill()
			failures = append(failures, fmt.Errorf("scan %s timed out", account.Username))
		}
	}
	return errors.Join(append(failures, scanner.Err())...)
}

func scanJobs(ctx context.Context) error {
	store, err := currentJobStore()
	if err != nil {
		return err
	}
	boot, err := jobs.BootID()
	if err != nil {
		return err
	}
	records, listErr := store.List()
	var failures []error
	if listErr != nil {
		failures = append(failures, listErr)
	}
	for _, r := range records {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !r.Recoverable(boot) {
			continue
		}
		lock, err := store.Lock(r.ID, true, true)
		if err != nil {
			failures = append(failures, err)
			continue
		}
		if lock == nil {
			continue
		}
		// The lock holder may have completed or cancelled while this scanner
		// was reading. Recheck before starting a worker.
		current, err := store.Read(r.ID)
		if err == nil && current.Recoverable(boot) {
			err = launchRecoveredJob(store, r.ID, lock)
		}
		_ = lock.Close()
		if err != nil {
			_ = store.Change(r.ID, false, func(current *jobs.Record) {
				current.Status = jobs.Retry
				current.LastError = err.Error()
			})
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

func launchRecoveredJob(store *jobs.Store, id string, lock *os.File) error {
	account, err := user.LookupId(strconv.Itoa(os.Getuid()))
	if err != nil {
		return err
	}
	log, err := os.OpenFile(store.Path(id, ".log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return err
	}
	defer func() { _ = log.Close() }()
	cmd, err := accountCommand(account, "recovery-run", id)
	if err != nil {
		return err
	}
	cmd.ExtraFiles = []*os.File{lock}
	cmd.Stdout, cmd.Stderr = log, log
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

func inheritedJobLock(store *jobs.Store, id string) (*os.File, error) {
	lock := os.NewFile(3, "job-execution-lock")
	info, err := lock.Stat()
	if err != nil {
		return nil, err
	}
	expected, err := os.Lstat(store.Path(id, ".run.lock"))
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || !os.SameFile(info, expected) {
		return nil, fmt.Errorf("invalid inherited execution lock")
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return nil, err
	}
	syscall.CloseOnExec(int(lock.Fd()))
	return lock, nil
}

func runRecoveredJob(ctx context.Context, id string) error {
	store, err := currentJobStore()
	if err != nil {
		return err
	}
	lock, err := inheritedJobLock(store, id)
	if err != nil {
		return err
	}
	defer func() { _ = lock.Close() }()
	boot, err := jobs.BootID()
	if err != nil {
		return err
	}
	r, err := store.Read(id)
	if err != nil {
		return err
	}
	if !r.Recoverable(boot) {
		return nil
	}
	if err := store.Change(id, false, func(current *jobs.Record) {
		current.BootID = boot
		current.Status = jobs.Queued
		current.Attempts++
		current.PID = os.Getpid()
		current.ProcessStart = jobs.ProcessStart(os.Getpid())
		current.LastError = ""
	}); err != nil {
		return err
	}
	r, err = store.Read(id)
	if err != nil {
		return err
	}
	// Keep startup errors visible and eligible for retry, including unavailable
	// mounts and executables. A user can cancel through jobs cancel at any time.
	failed := func(err error) error {
		_ = store.Change(id, false, func(current *jobs.Record) {
			current.Status = jobs.Retry
			current.LastError = err.Error()
		})
		return err
	}
	if err := os.Chdir(r.Directory); err != nil {
		return failed(err)
	}
	os.Clearenv()
	for _, value := range r.Environment {
		key, val, ok := strings.Cut(value, "=")
		if ok {
			if err := os.Setenv(key, val); err != nil {
				return failed(err)
			}
		}
	}
	config = &r.Config
	fmt.Fprintf(os.Stderr, "\nCHG: recovery attempt %d at %s\n", r.Attempts, time.Now().Format(time.RFC3339))
	return executeRecord(ctx, &jobAttempt{store: store, record: r, lock: lock, recovering: true})
}

func init() {
	cmd := &cobra.Command{
		Use: "recover", Short: "Resubmit unfinished jobs from earlier boots", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			once, _ := cmd.Flags().GetBool("once")
			ctx, stop := signal.NotifyContext(cmd.Context(), syscall.SIGINT, syscall.SIGTERM)
			defer stop()
			for {
				err := scanAccounts(ctx)
				if once {
					return err
				}
				if err != nil && ctx.Err() == nil {
					fmt.Fprintf(os.Stderr, "recovery: %v\n", err)
				}
				select {
				case <-ctx.Done():
					return nil
				case <-time.After(30 * time.Second):
				}
			}
		},
	}
	cmd.Flags().Bool("once", false, "Perform one recovery scan")
	rootCmd.AddCommand(cmd)
	rootCmd.AddCommand(&cobra.Command{Use: "recovery-stop", Hidden: true, Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if os.Geteuid() != 0 {
				return fmt.Errorf("recovery shutdown marker requires root")
			}
			if !systemStopping() {
				return nil
			}
			boot, err := jobs.BootID()
			if err != nil {
				return err
			}
			return os.WriteFile(shutdownMarker, []byte(boot), 0644)
		},
	})
	rootCmd.AddCommand(&cobra.Command{Use: "recovery-scan", Hidden: true, Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error { return scanJobs(cmd.Context()) },
	})
	rootCmd.AddCommand(&cobra.Command{Use: "recovery-run <job-id>", Hidden: true, Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error { return runRecoveredJob(cmd.Context(), args[0]) },
	})
}
