package gpu

import (
	"context"
	"io"
	"os"
	"os/exec"
	"os/user"
	"strings"
	"testing"
	"time"

	"github.com/russellb/canhazgpu/internal/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeNotifier records warnings instead of delivering them
type fakeNotifier struct {
	messages      []string
	notifiedUsers []string
	onNotify      func()
}

func (f *fakeNotifier) Notify(violation *types.Violation, message string) []string {
	f.messages = append(f.messages, message)
	if f.onNotify != nil {
		f.onNotify()
	}
	return []string{"fake"}
}

func (f *fakeNotifier) NotifyUser(username string, message string) []string {
	f.notifiedUsers = append(f.notifiedUsers, username)
	return []string{"fake"}
}

func TestClassifyProcess(t *testing.T) {
	tests := []struct {
		name       string
		state      *types.GPUState
		process    types.GPUProcessInfo
		wantKind   string
		wantHolder string
	}{
		{
			name:     "No reservation at all",
			state:    &types.GPUState{},
			process:  types.GPUProcessInfo{PID: 10, User: "bob"},
			wantKind: types.ViolationKindUnreserved,
		},
		{
			name: "Reservation holder using their own GPU",
			state: &types.GPUState{
				User: "alice", ActualUser: "alice", Type: types.ReservationTypeRun,
			},
			process:  types.GPUProcessInfo{PID: 10, User: "alice"},
			wantKind: "",
		},
		{
			name: "Somebody else on a reserved GPU",
			state: &types.GPUState{
				User: "alice", ActualUser: "alice", Type: types.ReservationTypeManual,
			},
			process:    types.GPUProcessInfo{PID: 10, User: "bob"},
			wantKind:   types.ViolationKindForeign,
			wantHolder: "alice",
		},
		{
			name: "Custom display name compares against the OS account",
			state: &types.GPUState{
				User: "Alice Smith", ActualUser: "alice", Type: types.ReservationTypeManual,
			},
			process:  types.GPUProcessInfo{PID: 10, User: "alice"},
			wantKind: "",
		},
		{
			name: "Reservation without an OS account falls back to the display name",
			state: &types.GPUState{
				User: "alice", Type: types.ReservationTypeManual,
			},
			process:  types.GPUProcessInfo{PID: 10, User: "alice"},
			wantKind: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			kind, holder := classifyProcess(tt.state, tt.process)
			assert.Equal(t, tt.wantKind, kind)
			assert.Equal(t, tt.wantHolder, holder)
		})
	}
}

func TestGuardIsExcluded(t *testing.T) {
	guard := &Guard{settings: GuardConfig{
		ExcludeUsers:    []string{"root"},
		ExcludeCommands: []string{"Xorg", "dcgm-exporter"},
		MinMemoryMB:     512,
	}}

	assert.True(t, guard.isExcluded(types.GPUProcessInfo{User: "root", MemoryMB: 4096}),
		"excluded users are never reported")
	assert.True(t, guard.isExcluded(types.GPUProcessInfo{User: "bob", ProcessName: "/usr/bin/Xorg", MemoryMB: 4096}),
		"excluded commands are never reported")
	assert.True(t, guard.isExcluded(types.GPUProcessInfo{User: "bob", ProcessName: "python", MemoryMB: 100}),
		"processes below the memory floor are ignored")
	assert.False(t, guard.isExcluded(types.GPUProcessInfo{User: "bob", ProcessName: "python", MemoryMB: 4096}))
}

func TestMergeViolation(t *testing.T) {
	now := time.Date(2026, 8, 3, 12, 0, 0, 0, time.Local)

	fresh := &types.Violation{
		GPUID: 1, PID: 42, User: "bob", Kind: types.ViolationKindUnreserved,
		MemoryMB: 1024, FirstSeen: types.FlexibleTime{Time: now}, LastSeen: types.FlexibleTime{Time: now},
	}

	first := mergeViolation(nil, fresh, now)
	assert.Equal(t, 1, first.Sightings)
	assert.Equal(t, "1:42", first.ViolationID())

	later := now.Add(15 * time.Second)
	updated := mergeViolation(first, &types.Violation{
		GPUID: 1, PID: 42, User: "bob", Kind: types.ViolationKindUnreserved, MemoryMB: 2048,
	}, later)

	assert.Equal(t, 2, updated.Sightings, "consecutive sightings accumulate")
	assert.Equal(t, 2048, updated.MemoryMB, "memory is refreshed")
	assert.True(t, updated.FirstSeen.ToTime().Equal(now), "first sighting is preserved")
	assert.True(t, updated.LastSeen.ToTime().Equal(later))
}

// setupGuard builds a guard over the test Redis with simulated GPU usage
func setupGuard(t *testing.T, gpuCount int, settings GuardConfig) (*Guard, *fakeNotifier, func(map[int]*types.GPUUsage), context.Context) {
	engine, client, ctx := setupBookingTestEngine(t, gpuCount)

	notifier := &fakeNotifier{}
	guard := NewGuard(engine, client, engine.config, settings, notifier)
	guard.SetOutput(io.Discard)

	usage := make(map[int]*types.GPUUsage)
	guard.detectUsage = func(context.Context) (map[int]*types.GPUUsage, error) {
		return usage, nil
	}
	// Maintenance would query the real provider; the tests drive detection themselves
	guard.settings.Maintenance = false

	setUsage := func(next map[int]*types.GPUUsage) {
		for gpuID := range usage {
			delete(usage, gpuID)
		}
		for gpuID, gpuUsage := range next {
			usage[gpuID] = gpuUsage
		}
	}

	return guard, notifier, setUsage, ctx
}

func busyGPU(gpuID int, pid int, owner string, memoryMB int) *types.GPUUsage {
	return &types.GPUUsage{
		GPUID:    gpuID,
		MemoryMB: memoryMB,
		Processes: []types.GPUProcessInfo{
			{PID: pid, User: owner, ProcessName: "python", MemoryMB: memoryMB},
		},
		Users: map[string]bool{owner: true},
	}
}

func TestGuardWarnsAfterGraceAndConfirmations(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}

	settings := DefaultGuardConfig()
	settings.Confirmations = 2
	settings.GracePeriod = time.Hour // Nothing should be warned about yet
	settings.ExcludeUsers = nil

	guard, notifier, setUsage, ctx := setupGuard(t, 2, settings)
	setUsage(map[int]*types.GPUUsage{0: busyGPU(0, 4242, "bob", 8452)})

	// First scan only records the violation
	pass, err := guard.RunOnce(ctx)
	require.NoError(t, err)
	require.Len(t, pass.Violations, 1)
	assert.Equal(t, types.ViolationKindUnreserved, pass.Violations[0].Kind)
	assert.Equal(t, 1, pass.Violations[0].Sightings)
	assert.Equal(t, 0, pass.Warned, "one sighting is not enough to act")

	// Second scan confirms it, but the grace period has not passed
	pass, err = guard.RunOnce(ctx)
	require.NoError(t, err)
	assert.Equal(t, 2, pass.Violations[0].Sightings)
	assert.Equal(t, 0, pass.Warned, "grace period must be respected")
	assert.Empty(t, notifier.messages)

	// Once the grace period is over, the offender is warned
	guard.settings.GracePeriod = 0
	pass, err = guard.RunOnce(ctx)
	require.NoError(t, err)
	assert.Equal(t, 1, pass.Warned)
	require.Len(t, notifier.messages, 1)
	assert.Contains(t, notifier.messages[0], "GPU 0 is being used without a reservation")
	assert.Contains(t, notifier.messages[0], "canhazgpu run")
}

func TestGuardRepeatsWarningsOnInterval(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}

	settings := DefaultGuardConfig()
	settings.Confirmations = 1
	settings.GracePeriod = 0
	settings.WarnInterval = time.Hour
	settings.ExcludeUsers = nil

	guard, notifier, setUsage, ctx := setupGuard(t, 1, settings)
	setUsage(map[int]*types.GPUUsage{0: busyGPU(0, 4242, "bob", 8452)})

	_, err := guard.RunOnce(ctx)
	require.NoError(t, err)
	assert.Len(t, notifier.messages, 1)

	// Too soon for a second warning
	_, err = guard.RunOnce(ctx)
	require.NoError(t, err)
	assert.Len(t, notifier.messages, 1, "warnings are throttled by --warn-interval")

	guard.settings.WarnInterval = 0
	_, err = guard.RunOnce(ctx)
	require.NoError(t, err)
	assert.Len(t, notifier.messages, 2)
}

func TestGuardDetectsForeignUsageAndNotifiesHolder(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}

	settings := DefaultGuardConfig()
	settings.Confirmations = 1
	settings.GracePeriod = 0
	settings.ExcludeUsers = nil

	guard, notifier, setUsage, ctx := setupGuard(t, 1, settings)

	// GPU 0 belongs to alice, who reserved it under a display name, but bob's
	// process is on it
	require.NoError(t, guard.client.SetGPUState(ctx, 0, &types.GPUState{
		User:       "Alice Smith",
		ActualUser: "alice",
		StartTime:  types.FlexibleTime{Time: time.Now().Add(-time.Hour)},
		Type:       types.ReservationTypeManual,
		ExpiryTime: types.FlexibleTime{Time: time.Now().Add(time.Hour)},
	}))
	setUsage(map[int]*types.GPUUsage{0: busyGPU(0, 4242, "bob", 8452)})

	pass, err := guard.RunOnce(ctx)
	require.NoError(t, err)
	require.Len(t, pass.Violations, 1)
	assert.Equal(t, types.ViolationKindForeign, pass.Violations[0].Kind)
	assert.Equal(t, "Alice Smith", pass.Violations[0].Holder, "messages name the holder as displayed")
	assert.Equal(t, "alice", pass.Violations[0].HolderAccount, "notifications need the OS account")
	assert.Equal(t, "bob", pass.Violations[0].User)

	require.Len(t, notifier.messages, 1)
	assert.Contains(t, notifier.messages[0], "GPU 0 is reserved by Alice Smith")
	assert.Equal(t, []string{"alice"}, notifier.notifiedUsers,
		"the holder is reached by OS account, not by their display name")
}

func TestGuardIgnoresCompliantAndQuietGPUs(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}

	settings := DefaultGuardConfig()
	settings.Confirmations = 1
	settings.GracePeriod = 0
	settings.ExcludeUsers = []string{"root"}

	guard, notifier, setUsage, ctx := setupGuard(t, 3, settings)

	// GPU 0: reserved by alice and used by alice
	require.NoError(t, guard.client.SetGPUState(ctx, 0, &types.GPUState{
		User: "alice", ActualUser: "alice", Type: types.ReservationTypeRun,
		StartTime:     types.FlexibleTime{Time: time.Now()},
		LastHeartbeat: types.FlexibleTime{Time: time.Now()},
	}))

	setUsage(map[int]*types.GPUUsage{
		0: busyGPU(0, 1, "alice", 8452),
		// GPU 1: below the memory threshold, so not considered in use
		1: busyGPU(1, 2, "bob", types.MemoryThresholdMB-1),
		// GPU 2: an excluded system user
		2: busyGPU(2, 3, "root", 4096),
	})

	pass, err := guard.RunOnce(ctx)
	require.NoError(t, err)
	assert.Empty(t, pass.Violations)
	assert.Empty(t, notifier.messages)
}

func TestGuardResolvesViolationsIntoHistory(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}

	settings := DefaultGuardConfig()
	settings.Confirmations = 1
	settings.GracePeriod = 0
	settings.ExcludeUsers = nil

	guard, _, setUsage, ctx := setupGuard(t, 1, settings)
	setUsage(map[int]*types.GPUUsage{0: busyGPU(0, 4242, "bob", 8452)})

	_, err := guard.RunOnce(ctx)
	require.NoError(t, err)

	open, err := guard.client.GetAllViolations(ctx)
	require.NoError(t, err)
	require.Len(t, open, 1)

	// The process goes away
	setUsage(map[int]*types.GPUUsage{})

	pass, err := guard.RunOnce(ctx)
	require.NoError(t, err)
	assert.Equal(t, 1, pass.Resolved)

	open, err = guard.client.GetAllViolations(ctx)
	require.NoError(t, err)
	assert.Empty(t, open, "resolved violations are no longer open")

	history, err := guard.client.GetViolationHistory(ctx, time.Now().Add(-time.Hour), time.Now().Add(time.Hour))
	require.NoError(t, err)
	require.Len(t, history, 1)
	assert.Equal(t, 4242, history[0].PID)
	assert.NotEmpty(t, history[0].Resolution)
}

func TestGuardEnforcementDryRunSendsNoSignals(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}

	settings := DefaultGuardConfig()
	settings.Confirmations = 1
	settings.GracePeriod = 0
	settings.WarnInterval = 0
	settings.KillGrace = 0
	settings.MaxWarnings = 1
	settings.Enforce = true
	settings.DryRun = true
	settings.ExcludeUsers = nil

	guard, _, setUsage, ctx := setupGuard(t, 1, settings)

	// A PID that cannot exist, so a real signal would be an error
	setUsage(map[int]*types.GPUUsage{0: busyGPU(0, 1<<30, "bob", 8452)})

	_, err := guard.RunOnce(ctx)
	require.NoError(t, err)

	pass, err := guard.RunOnce(ctx)
	require.NoError(t, err)
	require.Len(t, pass.Violations, 1)
	require.Len(t, pass.Violations[0].Signals, 1)
	assert.Contains(t, pass.Violations[0].Signals[0], "dry run")
	assert.Equal(t, 0, pass.Signalled, "a dry run never counts as a signal sent")
}

func TestGuardEnforcementTerminatesProcess(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}

	account, err := user.Current()
	require.NoError(t, err)

	// A real process of our own, so termination needs no privileges
	victim := exec.Command("sleep", "300")
	require.NoError(t, victim.Start())

	// Reap the child as soon as it dies: a zombie still answers kill(pid, 0),
	// so waiting on the process is the only reliable liveness check
	exited := make(chan error, 1)
	go func() { exited <- victim.Wait() }()
	t.Cleanup(func() {
		if victim.Process != nil {
			_ = victim.Process.Kill()
		}
	})

	settings := DefaultGuardConfig()
	settings.Confirmations = 1
	settings.GracePeriod = 0
	settings.WarnInterval = 0
	settings.KillGrace = 0
	settings.MaxWarnings = 1
	settings.Enforce = true
	settings.ExcludeUsers = nil

	guard, _, setUsage, ctx := setupGuard(t, 1, settings)
	setUsage(map[int]*types.GPUUsage{0: busyGPU(0, victim.Process.Pid, account.Username, 8452)})

	// First scan warns
	_, err = guard.RunOnce(ctx)
	require.NoError(t, err)

	// Second scan escalates
	pass, err := guard.RunOnce(ctx)
	require.NoError(t, err)
	assert.Equal(t, 1, pass.Signalled)
	require.Len(t, pass.Violations[0].Signals, 1)
	assert.Equal(t, "SIGINT", pass.Violations[0].Signals[0])

	// sleep(1) dies on SIGINT
	select {
	case <-exited:
	case <-time.After(5 * time.Second):
		t.Fatal("the offending process was not terminated")
	}

	kills, err := guard.client.CountGuardKillsSince(ctx, time.Now().Add(-time.Hour))
	require.NoError(t, err)
	assert.Equal(t, 1, kills, "terminations are counted for the hourly limit")
}

func TestGuardTerminationRateLimit(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}

	settings := DefaultGuardConfig()
	settings.Confirmations = 1
	settings.GracePeriod = 0
	settings.WarnInterval = 0
	settings.KillGrace = 0
	settings.MaxWarnings = 1
	settings.Enforce = true
	settings.MaxKillsPerHour = 1
	settings.ExcludeUsers = nil

	guard, _, setUsage, ctx := setupGuard(t, 1, settings)

	// The budget is already used up
	require.NoError(t, guard.client.RecordGuardKill(ctx, time.Now(), "earlier termination"))

	setUsage(map[int]*types.GPUUsage{0: busyGPU(0, 1<<30, "bob", 8452)})

	_, err := guard.RunOnce(ctx)
	require.NoError(t, err)

	pass, err := guard.RunOnce(ctx)
	require.NoError(t, err)
	assert.Equal(t, 0, pass.Signalled)
	assert.Empty(t, pass.Violations[0].Signals, "the circuit breaker stops further terminations")
}

func TestGuardNeverTerminatesUnknownOwners(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}

	settings := DefaultGuardConfig()
	settings.Confirmations = 1
	settings.GracePeriod = 0
	settings.WarnInterval = 0
	settings.KillGrace = 0
	settings.MaxWarnings = 1
	settings.Enforce = true
	settings.ExcludeUsers = nil

	guard, _, setUsage, ctx := setupGuard(t, 1, settings)

	// Owner detection failed, so the process might be a system process
	setUsage(map[int]*types.GPUUsage{0: busyGPU(0, 1<<30, "", 8452)})

	_, err := guard.RunOnce(ctx)
	require.NoError(t, err)

	pass, err := guard.RunOnce(ctx)
	require.NoError(t, err)
	require.Len(t, pass.Violations, 1)
	assert.Equal(t, "unknown", pass.Violations[0].User)
	assert.Empty(t, pass.Violations[0].Signals)
}

func TestGuardPolicyReminderMatchesAgentInstructions(t *testing.T) {
	policy, err := os.ReadFile("../../share/canhazgpu/AGENTS.md")
	require.NoError(t, err)
	paragraphs := strings.Split(string(policy), "\n\n")
	require.GreaterOrEqual(t, len(paragraphs), 2)
	assert.Contains(t, guardPolicyReminder, strings.Join(strings.Fields(paragraphs[1]), " "))
	assert.Contains(t, guardPolicyReminder, "/usr/local/share/canhazgpu/AGENTS.md")
}

func TestGuardNextSignalIndex(t *testing.T) {
	tests := []struct {
		name    string
		first   string
		signals []string
		dryRun  bool
		want    int
	}{
		{name: "legacy defaults", want: 0},
		{name: "start at SIGTERM", first: "SIGTERM", want: 1},
		{name: "start at SIGKILL", first: "SIGKILL", want: 2},
		{name: "continue legacy escalation", signals: []string{"SIGINT"}, want: 1},
		{name: "continue from SIGTERM", signals: []string{"SIGTERM"}, want: 2},
		{name: "SIGKILL completes escalation", signals: []string{"SIGKILL"}, want: 3},
		{name: "live run ignores simulated signals", signals: []string{"SIGINT (dry run)", "SIGTERM (dry run)", "SIGKILL (dry run)"}, want: 0},
		{name: "dry run advances simulated signals", signals: []string{"SIGINT (dry run)"}, dryRun: true, want: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			guard := &Guard{settings: GuardConfig{KillSignal: tt.first, DryRun: tt.dryRun}}
			assert.Equal(t, tt.want, guard.nextSignalIndex(&types.Violation{Signals: tt.signals}))
		})
	}
}

func TestGuardScopedEnforcement(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	account, err := user.Current()
	require.NoError(t, err)

	tests := []struct {
		name          string
		owner         string
		reservation   *types.GPUState
		exclude       bool
		dryRun        bool
		rateLimited   bool
		reserveOnWarn bool
		warnOnly      bool
		useGrace      bool
		priorWarnings int
		wantKilled    bool
		wantWarned    int
		wantDryRun    bool
	}{
		{name: "unreserved targeted account", wantKilled: true, wantWarned: 1},
		{name: "existing warning history", priorWarnings: 3, wantKilled: true},
		{name: "foreign targeted account", reservation: &types.GPUState{User: "alice", ActualUser: "alice"}, wantKilled: true, wantWarned: 1},
		{name: "own run reservation", reservation: &types.GPUState{User: "Custom Display Name", ActualUser: account.Username, Type: types.ReservationTypeRun}},
		{name: "own manual reservation", reservation: &types.GPUState{User: account.Username, Type: types.ReservationTypeManual}},
		{name: "other account receives reminders", owner: "other-account", wantWarned: 1},
		{name: "excluded account", exclude: true},
		{name: "unknown account", owner: "unknown", wantWarned: 1},
		{name: "enforcement disabled", warnOnly: true, wantWarned: 1},
		{name: "configured grace and confirmations", useGrace: true},
		{name: "dry run", dryRun: true, wantWarned: 1, wantDryRun: true},
		{name: "hourly termination limit", rateLimited: true, wantWarned: 1},
		{name: "reservation created during warning", reserveOnWarn: true, wantWarned: 1},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			victim := exec.Command("sleep", "300")
			require.NoError(t, victim.Start())
			exited := make(chan error, 1)
			go func() { exited <- victim.Wait() }()
			t.Cleanup(func() {
				_ = victim.Process.Kill()
			})

			settings := DefaultGuardConfig()
			settings.Enforce = !tt.warnOnly
			settings.EnforceUsers = []string{account.Username}
			settings.GracePeriod = 0
			settings.Confirmations = 1
			settings.MaxWarnings = 0
			settings.KillSignal = "SIGKILL"
			if tt.useGrace {
				settings.GracePeriod = time.Minute
				settings.Confirmations = 2
			}
			settings.ExcludeUsers = nil
			settings.DryRun = tt.dryRun
			if tt.exclude {
				settings.ExcludeUsers = []string{account.Username}
			}
			guard, notifier, setUsage, ctx := setupGuard(t, 1, settings)
			if tt.reservation != nil {
				require.NoError(t, guard.client.SetGPUState(ctx, 0, tt.reservation))
			}
			if tt.rateLimited {
				guard.settings.MaxKillsPerHour = 1
				require.NoError(t, guard.client.RecordGuardKill(ctx, time.Now(), "previous termination"))
			}
			if tt.reserveOnWarn {
				notifier.onNotify = func() {
					require.NoError(t, guard.client.SetGPUState(ctx, 0, &types.GPUState{
						User: account.Username, ActualUser: account.Username, Type: types.ReservationTypeManual,
					}))
				}
			}
			owner := tt.owner
			if owner == "" {
				owner = account.Username
			}
			setUsage(map[int]*types.GPUUsage{0: busyGPU(0, victim.Process.Pid, owner, 8452)})
			if tt.priorWarnings > 0 {
				require.NoError(t, guard.client.SaveViolation(ctx, &types.Violation{
					GPUID: 0, PID: victim.Process.Pid, User: owner,
					Kind: types.ViolationKindUnreserved, WarnCount: tt.priorWarnings,
					FirstSeen: types.FlexibleTime{Time: time.Now().Add(-time.Hour)},
					LastSeen:  types.FlexibleTime{Time: time.Now()},
				}))
			}

			// Enforcement uses the configured grace, confirmations and warnings.
			pass, err := guard.RunOnce(ctx)
			require.NoError(t, err)
			assert.Equal(t, tt.wantWarned, pass.Warned)
			if tt.wantKilled {
				require.Equal(t, 1, pass.Signalled)
				require.Len(t, pass.Violations, 1)
				assert.Equal(t, []string{"SIGKILL"}, pass.Violations[0].Signals)
				select {
				case exitErr := <-exited:
					require.Error(t, exitErr)
					assert.Contains(t, exitErr.Error(), "killed")
				case <-time.After(5 * time.Second):
					t.Fatal("targeted violation survived immediate enforcement")
				}
				kills, err := guard.client.CountGuardKillsSince(ctx, time.Now().Add(-time.Hour))
				require.NoError(t, err)
				assert.Equal(t, 1, kills)
				assert.Contains(t, notifier.messages[0], "Enforcement starts with SIGKILL in this scan")
				assert.Contains(t, notifier.messages[0], guardPolicyReminder)
				assert.Contains(t, notifier.messages[len(notifier.messages)-1], "SIGKILL was sent")
				if tt.reservation != nil {
					assert.Equal(t, []string{"alice"}, notifier.notifiedUsers)
				}
				return
			}

			assert.Zero(t, pass.Signalled)
			assert.True(t, isProcessAlive(victim.Process.Pid))
			if tt.wantDryRun {
				require.Len(t, pass.Violations, 1)
				assert.Equal(t, []string{"SIGKILL (dry run)"}, pass.Violations[0].Signals)
				assert.Contains(t, notifier.messages[0], "Termination is being simulated")
				_, err := guard.RunOnce(ctx)
				require.NoError(t, err)
				assert.Len(t, notifier.messages, 1, "dry run should report a violation once")

				// Persisted dry-run history must allow the later live policy to act.
				guard.settings.DryRun = false
				pass, err = guard.RunOnce(ctx)
				require.NoError(t, err)
				assert.Equal(t, 1, pass.Signalled)
				kills, err := guard.client.CountGuardKillsSince(ctx, time.Now().Add(-time.Hour))
				require.NoError(t, err)
				assert.Equal(t, 1, kills)
			}
		})
	}
}

func TestGuardEnforcementRechecksProcessOwner(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	victim := exec.Command("sleep", "300")
	require.NoError(t, victim.Start())
	t.Cleanup(func() {
		_ = victim.Process.Kill()
		_ = victim.Wait()
	})
	settings := DefaultGuardConfig()
	settings.Enforce = true
	settings.EnforceUsers = []string{"different-account"}
	settings.GracePeriod = 0
	settings.Confirmations = 1
	settings.MaxWarnings = 0
	settings.KillSignal = "SIGKILL"
	guard, _, setUsage, ctx := setupGuard(t, 1, settings)
	setUsage(map[int]*types.GPUUsage{0: busyGPU(0, victim.Process.Pid, "different-account", 8452)})
	pass, err := guard.RunOnce(ctx)
	require.NoError(t, err)
	assert.Zero(t, pass.Signalled)
	assert.True(t, isProcessAlive(victim.Process.Pid))
}

func TestGuardEnforcementCountsMultiGPUProcessOnce(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	account, err := user.Current()
	require.NoError(t, err)
	victim := exec.Command("sleep", "300")
	require.NoError(t, victim.Start())
	t.Cleanup(func() {
		_ = victim.Process.Kill()
		_ = victim.Wait()
	})
	settings := DefaultGuardConfig()
	settings.Enforce = true
	settings.EnforceUsers = []string{account.Username}
	settings.GracePeriod = 0
	settings.Confirmations = 1
	settings.MaxWarnings = 0
	settings.KillSignal = "SIGKILL"
	settings.ExcludeUsers = nil
	guard, _, setUsage, ctx := setupGuard(t, 2, settings)
	setUsage(map[int]*types.GPUUsage{
		0: busyGPU(0, victim.Process.Pid, account.Username, 8452),
		1: busyGPU(1, victim.Process.Pid, account.Username, 8452),
	})
	pass, err := guard.RunOnce(ctx)
	require.NoError(t, err)
	assert.Equal(t, 1, pass.Signalled)
	assert.Equal(t, 1, pass.Warned)
	kills, err := guard.client.CountGuardKillsSince(ctx, time.Now().Add(-time.Hour))
	require.NoError(t, err)
	assert.Equal(t, 1, kills)
}
