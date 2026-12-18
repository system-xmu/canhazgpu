package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/russellb/canhazgpu/internal/gpu"
	"github.com/russellb/canhazgpu/internal/jobs"
	"github.com/russellb/canhazgpu/internal/redis_client"
	"github.com/russellb/canhazgpu/internal/types"
	"github.com/russellb/canhazgpu/internal/utils"
	"github.com/spf13/cobra"
	"github.com/spf13/viper"
)

// ExitCodeError is an error that carries an exit code
type ExitCodeError struct {
	Code    int
	Message string
}

func (e *ExitCodeError) Error() string {
	return e.Message
}

var runCmd = &cobra.Command{
	Use:   "run",
	Short: "Reserve GPUs and run a command with CUDA_VISIBLE_DEVICES set",
	Long: `Reserve GPUs and run a command with CUDA_VISIBLE_DEVICES automatically set.

The command will:
1. Reserve the requested number of GPUs (or specific GPU IDs)
2. Set CUDA_VISIBLE_DEVICES to the allocated GPU IDs
3. Run your command with full interactive terminal support
4. Automatically release GPUs when the command finishes
5. Maintain a heartbeat while running to keep the reservation active

Interactive programs (like Python REPL, codex, vim, etc.) are fully supported.
Signals like Ctrl-C go directly to your command.

Commands are saved for automatic resubmission after a host reboot. Recovered
commands run in the background and append output to private logs shown by
'chg jobs'. Use --restart-on-reboot=false to opt out.

By default, if GPUs are not available, the command will wait in a queue until
resources become available (FCFS - First Come First Served). Use --nonblock to
fail immediately instead.

You can reserve GPUs in two ways:
- By count: --gpus N (allocates N GPUs using MRU-per-user strategy)
- By specific IDs: --gpu-ids 1,3,5 (reserves exactly those GPU IDs)

When using --gpu-ids, the --gpus flag is optional if:
- It matches the number of GPU IDs specified, or
- It is 1 (the default value)

If specific GPU IDs are requested and any are not available, the entire
reservation will wait in the queue until those specific IDs become available.

Optionally, you can set a timeout to automatically terminate the command and release
GPUs after a specified duration. When the timeout is reached, SIGINT will be sent to
the entire process group (including all child processes) for graceful shutdown,
followed by a 30-second grace period. If any processes haven't exited after the
grace period, the entire process group will be force-killed with SIGKILL.
This is useful for preventing runaway processes from holding GPUs indefinitely.

Reservations are also released automatically when the reserved GPUs show no
holder usage for the idle timeout (30 minutes by default). This prevents a
wrapper script that outlived its GPU process from holding GPUs forever.
Use --idle-timeout 0 to disable idle release (e.g. for interactive sessions).

Example usage:
  canhazgpu run --gpus 1 -- python train.py
  canhazgpu run --gpus 2 -- python -m torch.distributed.launch train.py
  canhazgpu run --gpu-ids 1,3 -- python train.py
  canhazgpu run --gpus 1 --timeout 2h -- python long_training.py
  canhazgpu run --nonblock --gpus 4 -- python train.py  # Fail if unavailable
  canhazgpu run --wait 30m --gpus 4 -- python train.py  # Wait up to 30 minutes

Timeout formats supported:
- 30s (30 seconds)
- 30m (30 minutes)
- 2h (2 hours)
- 1d (1 day)
- 0.5h (30 minutes with decimal)

The '--' separator is required - it tells canhazgpu where its options end
and your command begins.`,
	RunE: func(cmd *cobra.Command, args []string) error {
		gpuCount := viper.GetInt("run.gpus")
		gpuIDs := viper.GetIntSlice("run.gpu-ids")
		timeoutStr := viper.GetString("run.timeout")
		idleTimeoutStr := viper.GetString("run.idle-timeout")
		note := viper.GetString("run.note")
		customUser := viper.GetString("run.user")
		nonblock := viper.GetBool("run.nonblock")
		waitStr := viper.GetString("run.wait")

		// Check if "--" separator was used
		dashIndex := cmd.ArgsLenAtDash()

		// Validate command arguments (requires "--" separator)
		if err := validateRunCommand(args, dashIndex); err != nil {
			return err
		}

		var err error
		if viper.GetBool("run.restart-on-reboot") {
			err = submittedRun(cmd.Context(), jobs.Options{
				GPUCount:    gpuCount,
				GPUIDs:      gpuIDs,
				Timeout:     timeoutStr,
				IdleTimeout: idleTimeoutStr,
				Note:        note,
				DisplayUser: customUser,
				Nonblock:    nonblock,
				Wait:        waitStr,
			}, args)
		} else {
			err = runRun(cmd.Context(), gpuCount, gpuIDs, timeoutStr, idleTimeoutStr, note, customUser, nonblock, waitStr, args)
		}

		// Handle exit code errors
		if exitErr, ok := err.(*ExitCodeError); ok {
			os.Exit(exitErr.Code)
		}

		return err
	},
	DisableFlagsInUseLine: true,
}

func init() {
	runCmd.Flags().IntP("gpus", "g", 1, "Number of GPUs to reserve")
	runCmd.Flags().IntSliceP("gpu-ids", "G", nil, "Specific GPU IDs to reserve (comma-separated, e.g., 1,3,5)")
	runCmd.Flags().StringP("timeout", "t", "", "Timeout duration for graceful command termination (e.g., 30m, 2h, 1d). Disabled by default.")
	runCmd.Flags().String("idle-timeout", utils.FormatDurationShort(types.DefaultRunIdleTimeout),
		"Release the reservation if no GPU usage is detected for this long (0 to disable)")
	runCmd.Flags().StringP("note", "n", "", "Optional note describing the reservation purpose")
	runCmd.Flags().StringP("user", "u", "", "Custom user identifier (e.g., your name when using a shared account)")
	runCmd.Flags().Bool("restart-on-reboot", true, "Save the command for automatic resubmission after a host reboot")
	runCmd.Flags().Bool("nonblock", false, "Fail immediately if GPUs are unavailable instead of waiting in queue")
	runCmd.Flags().StringP("wait", "w", "", "Maximum time to wait for GPUs (e.g., 30m, 2h). Default: wait forever.")

	// Require explicit -- separator: only parse flags before --, everything after is treated as opaque args
	runCmd.Flags().SetInterspersed(false)

	rootCmd.AddCommand(runCmd)
}

// validateRunCommand validates that a command was provided with required "--" separator
func validateRunCommand(args []string, dashIndex int) error {
	// Case 1: No arguments at all
	if len(args) == 0 {
		return fmt.Errorf("no command specified. You must provide a command to run.\n\nUsage: canhazgpu run [flags] -- <command>\n\nExamples:\n  canhazgpu run --gpus 1 -- python train.py\n  canhazgpu run --gpu-ids 0,2 -- python -m torch.distributed.launch train.py\n\nNote: The '--' separator is required to separate canhazgpu flags from your command")
	}

	// Case 2: Check if "--" separator was used
	// dashIndex == -1 means no "--" was found
	if dashIndex == -1 {
		return fmt.Errorf("missing '--' separator. You must use '--' to separate canhazgpu flags from your command.\n\nYou provided: canhazgpu run [flags] %s\nCorrect usage: canhazgpu run [flags] -- %s\n\nExamples:\n  canhazgpu run --gpus 1 -- python train.py\n  canhazgpu run --gpu-ids 0,1 -- %s",
			strings.Join(args, " "), strings.Join(args, " "), args[0])
	}

	return nil
}

func runRun(ctx context.Context, gpuCount int, gpuIDs []int, timeoutStr string, idleTimeoutStr string, note string, customUser string, nonblock bool, waitStr string, command []string) error {
	// Cobra has already processed the "--" separator and given us just the command args

	// "0" disables the timeout, equivalent to leaving it unset
	if timeoutStr == "0" {
		timeoutStr = ""
	}

	// If neither is specified, default to 1 GPU
	if gpuCount == 0 && len(gpuIDs) == 0 {
		gpuCount = 1
	}

	config := getConfig()

	if len(command) == 0 {
		return fmt.Errorf("no command specified")
	}
	attempt, _ := ctx.Value(attemptKey{}).(*jobAttempt)
	binary, err := exec.LookPath(command[0])
	if attempt != nil {
		binary = attempt.record.Executable
		_, err = os.Stat(binary)
	}
	if err != nil {
		return fmt.Errorf("command not found: %s", command[0])
	}
	// Validate timeout format early (before allocating GPUs)
	if timeoutStr != "" {
		if _, err := utils.ParseDuration(timeoutStr); err != nil {
			return fmt.Errorf("invalid timeout format: %v", err)
		}
	}

	// Parse wait timeout if provided
	var waitTimeout *time.Duration
	if waitStr != "" {
		wt, err := utils.ParseDuration(waitStr)
		if err != nil {
			return fmt.Errorf("invalid wait timeout format: %v", err)
		}
		waitTimeout = &wt
	}

	// Parse idle timeout (defaults to types.DefaultRunIdleTimeout; 0 disables)
	idleTimeout, err := parseIdleTimeout(idleTimeoutStr)
	if err != nil {
		return fmt.Errorf("invalid idle timeout: %v", err)
	}

	client := redis_client.NewClient(config)
	// Successful exec closes Go's close-on-exec sockets. Returns close here.
	defer func() { _ = client.Close() }()

	// Test Redis connection
	if err := client.Ping(ctx); err != nil {
		_ = client.Close()
		return fmt.Errorf("failed to connect to Redis: %v", err)
	}

	// Create allocation engine
	engine := gpu.NewAllocationEngine(client, config)

	// Get actual OS user and determine display user
	account, err := user.LookupId(strconv.Itoa(os.Getuid()))
	if err != nil {
		return err
	}
	actualUser := account.Username
	if attempt != nil && attempt.recovering {
		// The previous attempt has no execution lock holder. Remove its old
		// queue entry and reservations before re-entering normal allocation.
		if err := client.RemoveFromQueue(ctx, attempt.record.ID); err != nil {
			return err
		}
		count, err := client.GetGPUCount(ctx)
		if err != nil {
			return err
		}
		for id := 0; id < count; id++ {
			state, err := client.GetGPUState(ctx, id)
			if err != nil {
				return err
			}
			if state.TaskID == attempt.record.ID[:types.TaskShortIDLength] && state.ActualUser == actualUser {
				if err := client.ReleaseState(ctx, id, state, &types.GPUState{LastReleased: types.FlexibleTime{Time: time.Now()}}); err != nil {
					return err
				}
			}
		}
	}
	displayUser := actualUser
	if customUser != "" {
		displayUser = customUser
	}

	var limit int64
	if timeoutStr != "" {
		d, _ := utils.ParseDuration(timeoutStr)
		if d < 0 {
			return fmt.Errorf("negative runtime limit")
		}
		if d == 0 {
			timeoutStr = ""
		} else {
			limit = int64((d-1)/time.Second) + 1
		}
	}
	switch {
	case limit == 0:
		fmt.Fprintln(os.Stderr, "CHG: no runtime limit. Set --timeout and split independent reruns into separate chg run calls.")
	case limit <= 600:
		fmt.Fprintln(os.Stderr, "CHG: short job eligible where enabled. Runtime timeout stops the command. Queue wait is separate.")
	case limit > 3600:
		fmt.Fprintln(os.Stderr, "CHG: long run. Split independent seeds/benchmarks outside chg run and resume from checkpoints.")
	}
	// Create allocation request
	request := &gpu.QueuedAllocationRequest{
		AllocationRequest: &types.AllocationRequest{
			RuntimeSeconds: limit, GPUCount: gpuCount,
			GPUIDs:          gpuIDs,
			User:            displayUser,
			ActualUser:      actualUser,
			ReservationType: types.ReservationTypeRun,
			ExpiryTime:      nil, // No expiry for run-type reservations
			Note:            note,
			IdleTimeout:     idleTimeout,
		},
		Blocking:    !nonblock,
		WaitTimeout: waitTimeout,
	}

	if attempt != nil {
		request.QueueID = attempt.record.ID
		request.EnqueuedMS = attempt.record.Submitted.UnixMilli()
		current, err := attempt.store.Read(attempt.record.ID)
		if err != nil {
			return err
		}
		if current.Terminal() {
			return jobs.ErrTerminal
		}
	}

	// Allocate GPUs (with queue support)
	result, err := engine.AllocateGPUsWithQueue(ctx, request)
	if err != nil {
		_ = client.Close()
		return fmt.Errorf("%v", err)
	}
	allocatedGPUs := result.AllocatedGPUs

	// Verify we got the requested number of GPUs
	expectedCount := gpuCount
	if len(gpuIDs) > 0 {
		expectedCount = len(gpuIDs)
	}
	if len(allocatedGPUs) != expectedCount {
		_ = client.Close()
		return fmt.Errorf("failed to allocate requested GPUs: requested %d, got %d", expectedCount, len(allocatedGPUs))
	}

	// Sort GPU IDs for consistent ordering in output and environment variable
	sort.Ints(allocatedGPUs)

	// Build GPU list string for supervisor
	gpuListParts := make([]string, len(allocatedGPUs))
	for i, gpuID := range allocatedGPUs {
		gpuListParts[i] = strconv.Itoa(gpuID)
	}
	gpuListStr := strings.Join(gpuListParts, ",")

	// Print reservation info
	if timeoutStr != "" {
		timeout, _ := utils.ParseDuration(timeoutStr)
		fmt.Printf("Reserved %d GPU(s): %v for command execution (timeout: %s)\n",
			len(allocatedGPUs), allocatedGPUs, utils.FormatDuration(timeout))
	} else {
		fmt.Printf("Reserved %d GPU(s): %v for command execution\n",
			len(allocatedGPUs), allocatedGPUs)
	}

	if idleTimeout > 0 {
		fmt.Printf("Released automatically if no GPU usage is detected for %s\n",
			utils.FormatDurationShort(idleTimeout))
	}

	// A successful exec replaces this process and drops Go's close-on-exec sockets.
	// On startup failure, release only this task's reservations.
	defer func() {
		client.Trace(ctx, redis_client.TaskEvent{ID: request.TaskID, Kind: "exec_failed", Limit: limit, User: actualUser})
		for _, id := range allocatedGPUs {
			state, err := client.GetGPUState(ctx, id)
			if err == nil && state.TaskID == request.TaskID {
				_ = client.ReleaseState(ctx, id, state, &types.GPUState{LastReleased: types.FlexibleTime{Time: time.Now()}})
			}
		}
		_ = client.Close()
	}()

	// Get our own executable path for spawning supervisor
	executable, err := os.Executable()
	if err != nil {
		return fmt.Errorf("failed to get executable path: %v", err)
	}

	// Build supervisor command arguments
	supervisorArgs := buildSupervisorArgs(executable, config, gpuListStr, displayUser, os.Getpid(), timeoutStr, idleTimeout)

	var readyRead, readyWrite *os.File
	if attempt != nil {
		if err := attempt.store.Change(attempt.record.ID, false, func(r *jobs.Record) { r.Status = jobs.Running }); err != nil {
			return err
		}
		readyRead, readyWrite, err = os.Pipe()
		if err != nil {
			return err
		}
		defer func() { _ = readyRead.Close() }()
		defer func() { _ = readyWrite.Close() }()
		supervisorArgs = append(supervisorArgs, "--recovery-job", attempt.record.ID)
	}

	// Start supervisor process (detached, will monitor us)
	supervisorCmd := exec.Command(supervisorArgs[0], supervisorArgs[1:]...)
	supervisorCmd.Stdout = nil       // Detach stdout
	supervisorCmd.Stderr = os.Stderr // Keep stderr for error messages
	if attempt != nil {
		supervisorCmd.ExtraFiles = []*os.File{attempt.lock, readyWrite}
	}
	supervisorCmd.Stdin = nil // No stdin needed

	// Detach the supervisor from our process group so it survives our exec()
	supervisorCmd.SysProcAttr = &syscall.SysProcAttr{
		Setpgid: true,
	}

	if err := supervisorCmd.Start(); err != nil {
		return fmt.Errorf("failed to start supervisor: %v", err)
	}

	if attempt != nil {
		_ = readyWrite.Close()
		_ = readyRead.SetReadDeadline(time.Now().Add(15 * time.Second))
		var ready [1]byte
		if _, err := io.ReadFull(readyRead, ready[:]); err != nil || ready[0] != 1 {
			_ = supervisorCmd.Process.Kill()
			_ = supervisorCmd.Wait()
			return fmt.Errorf("supervisor failed to confirm startup: %v", err)
		}
		current, err := attempt.store.Read(attempt.record.ID)
		if err != nil || current.Terminal() {
			_ = supervisorCmd.Process.Kill()
			_ = supervisorCmd.Wait()
			return fmt.Errorf("job cancelled before execution")
		}
	} else {
		time.Sleep(50 * time.Millisecond)
	}

	// Set up environment with CUDA_VISIBLE_DEVICES, replacing any existing value
	var env []string
	for _, e := range os.Environ() {
		if !strings.HasPrefix(e, "CUDA_VISIBLE_DEVICES=") {
			env = append(env, e)
		}
	}
	env = append(env, fmt.Sprintf("CUDA_VISIBLE_DEVICES=%s", gpuListStr))

	// Exec the user's command - this replaces the current process
	// The supervisor will continue running and monitor our PID
	// When we exit, the supervisor will detect it and release GPUs
	client.Trace(ctx, redis_client.TaskEvent{ID: request.TaskID, Kind: "exec_attempt", Limit: limit, User: actualUser, PID: os.Getpid(), GPUs: allocatedGPUs})
	binary, err = filepath.Abs(binary)
	if err == nil {
		err = syscall.Exec(binary, command, env)
	}

	// If we get here, exec failed
	// Kill supervisor since we couldn't exec
	if supervisorCmd.Process != nil {
		_ = supervisorCmd.Process.Kill()
		_ = supervisorCmd.Wait()
	}
	return fmt.Errorf("failed to exec command: %v", err)
}

// buildSupervisorArgs builds the command line for the supervisor we spawn. The
// Redis settings are passed explicitly: the supervisor is a fresh process, so
// without them it would fall back to the default Redis instead of the one this
// reservation lives in.
func buildSupervisorArgs(executable string, config *types.Config, gpuList string, user string, pid int, timeout string, idleTimeout time.Duration) []string {
	args := []string{
		executable,
		"supervisor",
		"--gpus", gpuList,
		"--user", user,
		"--pid", strconv.Itoa(pid),
		"--redis-host", config.RedisHost,
		"--redis-port", strconv.Itoa(config.RedisPort),
		"--redis-db", strconv.Itoa(config.RedisDB),
		"--memory-threshold", strconv.Itoa(config.MemoryThreshold),
		"--booking-protection-window", utils.FormatDurationShort(config.BookingProtectionWindow),
	}
	if timeout != "" && timeout != "0" {
		args = append(args, "--timeout", timeout)
	}
	if idleTimeout > 0 {
		args = append(args, "--idle-timeout", utils.FormatDurationShort(idleTimeout))
	}
	return args
}
