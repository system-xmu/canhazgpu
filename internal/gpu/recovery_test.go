package gpu

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/russellb/canhazgpu/internal/types"
	"github.com/stretchr/testify/require"
)

func TestRecoveredQueueEntryPreservesIdentityAndAge(t *testing.T) {
	id := uuid.NewString()
	submitted := time.Now().Add(-time.Hour).Truncate(time.Millisecond)
	request := &QueuedAllocationRequest{QueueID: id, AllocationRequest: &types.AllocationRequest{
		GPUCount: 1, EnqueuedMS: submitted.UnixMilli(), ReservationType: types.ReservationTypeRun,
	}}
	entry := (&AllocationEngine{}).createQueueEntry(request)
	require.Equal(t, id, entry.ID)
	require.Equal(t, id[:8], entry.ShortID())
	require.Equal(t, submitted, entry.EnqueueTime.Time)
	require.WithinDuration(t, time.Now(), entry.LastHeartbeat.Time, time.Second)

	request.QueueID, request.EnqueuedMS = "", 0
	ordinary := (&AllocationEngine{}).createQueueEntry(request)
	_, err := uuid.Parse(ordinary.ID)
	require.NoError(t, err)
	require.WithinDuration(t, time.Now(), ordinary.EnqueueTime.Time, time.Second)
}

func TestCancelStopsWhenDurableCancellationFails(t *testing.T) {
	want := fmt.Errorf("cannot persist cancellation")
	engine := &AllocationEngine{BeforeCancel: func(account, id string) error {
		require.Equal(t, "alice", account)
		require.Equal(t, "12345678", id)
		return want
	}}
	_, err := engine.cancelQueuedTask(context.Background(), &types.QueueEntry{ID: "12345678", ActualUser: "alice"}, "alice", false)
	require.ErrorIs(t, err, want)
	_, err = engine.cancelRunningTask(context.Background(), &RunningTask{TaskID: "12345678", ActualUser: "alice"}, "alice", false)
	require.ErrorIs(t, err, want)
}
