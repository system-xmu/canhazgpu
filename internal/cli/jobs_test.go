package cli

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/russellb/canhazgpu/internal/jobs"
	"github.com/stretchr/testify/require"
)

func TestSystemStopping(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	for _, state := range []string{"running", "degraded", "starting", "stopping"} {
		t.Run(state, func(t *testing.T) {
			script := "#!/bin/sh\nprintf '%s\\n' " + state + "\nexit 1\n"
			require.NoError(t, os.WriteFile(filepath.Join(dir, "systemctl"), []byte(script), 0755))
			require.Equal(t, state == "stopping", systemStopping())
		})
	}
}

func TestExecuteRecordStartupFailureAndCancellation(t *testing.T) {
	for _, test := range []struct {
		name     string
		recovery bool
		initial  string
		want     string
	}{
		{"new submission failure", false, jobs.Queued, jobs.Failed},
		{"recovery startup failure", true, jobs.Queued, jobs.Retry},
		{"cancelled attempt", true, jobs.Cancelled, jobs.Cancelled},
	} {
		t.Run(test.name, func(t *testing.T) {
			store, err := jobs.Open(t.TempDir())
			require.NoError(t, err)
			r := &jobs.Record{ID: uuid.NewString(), Submitted: time.Now(), BootID: "test-boot", Status: test.initial,
				Executable: "/missing/canhazgpu-test-command", Command: []string{"canhazgpu-test-command"},
			}
			require.NoError(t, store.Create(r))
			err = executeRecord(context.Background(), &jobAttempt{store: store, record: r, recovering: test.recovery})
			require.Error(t, err)
			loaded, err := store.Read(r.ID)
			require.NoError(t, err)
			require.Equal(t, test.want, loaded.Status)
			if test.initial != jobs.Cancelled {
				require.NotEmpty(t, loaded.LastError)
			}
		})
	}
}
