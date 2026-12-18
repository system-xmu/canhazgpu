package jobs

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func testRecord() *Record {
	return &Record{ID: uuid.NewString(), Submitted: time.Now(), BootID: "old-boot", Status: Queued,
		Executable: "/bin/sh", Command: []string{"sh", "-c", "echo hello"}, Directory: "/tmp",
		Environment: []string{"PRIVATE_TOKEN=example"}, Attempts: 1}
}

func TestStorePersistenceAndPermissions(t *testing.T) {
	home := t.TempDir()
	store, err := Open(home)
	require.NoError(t, err)
	r := testRecord()
	require.NoError(t, store.Create(r))
	reopened, err := Open(home)
	require.NoError(t, err)
	loaded, err := reopened.Read(r.ID)
	require.NoError(t, err)
	expected, err := json.Marshal(r)
	require.NoError(t, err)
	actual, err := json.Marshal(loaded)
	require.NoError(t, err)
	require.JSONEq(t, string(expected), string(actual))
	for _, path := range []string{store.Directory, filepath.Dir(store.Directory), filepath.Dir(filepath.Dir(store.Directory))} {
		info, err := os.Stat(path)
		require.NoError(t, err)
		require.Equal(t, os.FileMode(0700), info.Mode().Perm())
	}
	info, err := os.Stat(store.Path(r.ID, ".json"))
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0600), info.Mode().Perm())
	require.Error(t, store.Create(r))
	_, err = store.Read("../../etc/passwd")
	require.Error(t, err)
}

func TestTerminalTransitionWinsOverConcurrentUpdates(t *testing.T) {
	store, err := Open(t.TempDir())
	require.NoError(t, err)
	r := testRecord()
	require.NoError(t, store.Create(r))
	var workers sync.WaitGroup
	for range 20 {
		workers.Add(1)
		go func() {
			defer workers.Done()
			err := store.Change(r.ID, false, func(current *Record) {
				current.Status = Running
				current.Attempts++
			})
			if err != nil && !errors.Is(err, ErrTerminal) {
				t.Errorf("update: %v", err)
			}
		}()
	}
	require.NoError(t, store.Change(r.ID, false, func(current *Record) { current.Status = Cancelled }))
	workers.Wait()
	loaded, err := store.Read(r.ID)
	require.NoError(t, err)
	require.Equal(t, Cancelled, loaded.Status)
	require.ErrorIs(t, store.Change(r.ID, false, func(current *Record) { current.Status = Finished }), ErrTerminal)
	require.NoError(t, store.Change(r.ID, true, func(current *Record) { current.Status = Retry }))
}

func TestExecutionLockAndStateLockAreIndependent(t *testing.T) {
	store, err := Open(t.TempDir())
	require.NoError(t, err)
	r := testRecord()
	require.NoError(t, store.Create(r))
	lock, err := store.Lock(r.ID, true, true)
	require.NoError(t, err)
	require.NotNil(t, lock)
	defer func() { _ = lock.Close() }()
	duplicate, err := store.Lock(r.ID, true, true)
	require.NoError(t, err)
	require.Nil(t, duplicate)
	require.NoError(t, store.Change(r.ID, false, func(current *Record) { current.Status = Cancelled }))
	require.NoError(t, lock.Close())
	next, err := store.Lock(r.ID, true, true)
	require.NoError(t, err)
	require.NotNil(t, next)
	require.NoError(t, next.Close())
}

func TestRecoveryEligibility(t *testing.T) {
	for _, status := range []string{Queued, Running, Retry, Finished, Failed, Cancelled} {
		t.Run(status, func(t *testing.T) {
			r := testRecord()
			r.Status = status
			require.Equal(t, status == Retry, r.Recoverable("old-boot"))
			require.Equal(t, !r.Terminal(), r.Recoverable("new-boot"))
		})
	}
}

func TestListRetainsValidRecordsWhenAnotherIsCorrupt(t *testing.T) {
	store, err := Open(t.TempDir())
	require.NoError(t, err)
	r := testRecord()
	require.NoError(t, store.Create(r))
	require.NoError(t, os.WriteFile(store.Path(uuid.NewString(), ".json"), []byte("broken"), 0600))
	records, err := store.List()
	require.Error(t, err)
	require.Len(t, records, 1)
	require.Equal(t, r.ID, records[0].ID)
	found, err := store.Find(r.ID[:8])
	require.NoError(t, err)
	require.Equal(t, r.ID, found.ID)
}

func TestRecordAndLockRejectSymlinks(t *testing.T) {
	store, err := Open(t.TempDir())
	require.NoError(t, err)
	id := uuid.NewString()
	require.NoError(t, os.Symlink("/etc/passwd", store.Path(id, ".json")))
	_, err = store.Read(id)
	require.Error(t, err)
	require.NoError(t, os.Symlink("/etc/passwd", store.Path(id, ".run.lock")))
	_, err = store.Lock(id, true, true)
	require.Error(t, err)
}

func TestProcessStart(t *testing.T) {
	require.NotEmpty(t, ProcessStart(os.Getpid()))
	require.Empty(t, ProcessStart(-1))
}
