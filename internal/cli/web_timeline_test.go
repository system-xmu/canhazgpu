package cli

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/russellb/canhazgpu/internal/gpu"
	"github.com/russellb/canhazgpu/internal/types"
)

func TestDashboardRepliesKeepCompletedQueriesOnDisconnect(t *testing.T) {
	out := "login message\n\x1estatus\n[]\n\x1e0\n" +
		"\x1eschedule\n\x1e1\n\x1ehistory\n\x1e0\n\x1equeue\n{"
	disconnect := errors.New("connection lost")
	replies := parseDashboardReplies(out, "", disconnect)
	if status, err := replies("status"); status != "[]\n" || err != nil {
		t.Fatalf("completed GPU status was lost: %q, %v", status, err)
	}
	if _, err := replies("schedule"); err == nil || !strings.Contains(err.Error(), "status 1") {
		t.Fatalf("expected schedule command failure, got %v", err)
	}
	if history, err := replies("history"); history != "" || err != nil {
		t.Fatalf("empty history is a valid result: %q, %v", history, err)
	}
	if _, err := replies("queue"); !errors.Is(err, disconnect) {
		t.Fatalf("expected disconnect for incomplete queue reply, got %v", err)
	}
}

func TestTodayWindowAtFour(t *testing.T) {
	boundary := time.Date(2026, 12, 11, 4, 0, 0, 0, dashboardZone)
	before := todayWindow(boundary.Add(-time.Minute).UTC())
	after := todayWindow(boundary.UTC())
	if !before.Start.Equal(boundary.AddDate(0, 0, -1)) || !before.End.Equal(after.Start) ||
		!after.Start.Equal(boundary) || !after.End.Equal(boundary.AddDate(0, 0, 1)) {
		t.Fatalf("unexpected cutover: %+v -> %+v", before, after)
	}
}

func TestDashboardBands(t *testing.T) {
	window := todayWindow(time.Date(2026, 12, 11, 3, 0, 0, 0, dashboardZone))
	now := window.End.Add(-time.Hour)
	releasedStart := window.Start.Add(-time.Hour)
	releasedEnd := window.Start.Add(time.Hour)
	future := JSONBooking{
		ID: "future", User: "next", Status: types.BookingStatusPending, GPUIDs: []int{0, 1},
		Start: now.Add(time.Minute), End: window.End.Add(time.Hour),
	}
	active := JSONBooking{
		ID: "active", User: "running", Status: types.BookingStatusPending, GPUIDs: []int{0},
		Start: now.Add(-time.Hour), End: now.Add(time.Minute),
	}
	completed := future
	completed.ID, completed.Status = "completed", types.BookingStatusCompleted
	cancelled := future
	cancelled.ID, cancelled.Status = "cancelled", types.BookingStatusCancelled
	host := dashboardHost{
		status: dashboardSource[[]gpu.GPUStatusInfo]{at: now, data: []gpu.GPUStatusInfo{
			{GPUID: 0, Status: "IN_USE", User: "running", Duration: 4 * time.Hour, BookingID: "active", ExpiryTime: active.End},
		}},
		bookings: dashboardSource[[]JSONBooking]{at: now, data: []JSONBooking{future, active, completed, cancelled}},
		history: dashboardSource[[]types.UsageRecord]{at: now, data: []types.UsageRecord{
			{GPUID: 0, User: "early", StartTime: types.FlexibleTime{Time: releasedStart}, EndTime: types.FlexibleTime{Time: releasedEnd}},
			{
				GPUID: 1, User: "alice", ActualUser: "alice1", Note: "training run", TaskID: "a1b2c3d4",
				BookingID: "booking-1", PID: 42, ReleaseReason: "idle",
				ReservationType: types.ReservationTypeRun,
				StartTime:       types.FlexibleTime{Time: releasedStart}, EndTime: types.FlexibleTime{Time: releasedEnd},
			},
			{GPUID: 0, User: "old", StartTime: types.FlexibleTime{Time: releasedStart}, EndTime: types.FlexibleTime{Time: window.Start}},
		}},
	}
	bands := host.bands(window)
	want := []string{"released", "current", "remaining", "booking"}
	if len(bands[0]) != len(want) || len(bands[1]) != 2 || bands[1][1].Kind != "booking" {
		t.Fatalf("unexpected bands: %+v", bands)
	}
	for i, kind := range want {
		if bands[0][i].Kind != kind {
			t.Fatalf("band %d = %s, want %s", i, bands[0][i].Kind, kind)
		}
	}
	if !bands[0][0].Start.Equal(releasedStart) || !bands[0][0].End.Equal(releasedEnd) ||
		!bands[0][3].End.Equal(future.End) {
		t.Fatalf("details must retain original times: %+v", bands[0])
	}
	if got := bands[1][0]; got.ActualUser != "alice1" || got.Note != "training run" || got.TaskID != "a1b2c3d4" ||
		got.BookingID != "booking-1" || got.PID != 42 || got.ReleaseReason != "idle" || got.ReservationType != types.ReservationTypeRun {
		t.Fatalf("historical reservation details were lost: %+v", got)
	}
}

func TestDashboardKeepsSuccessfulSourcesOnFailure(t *testing.T) {
	now := time.Now()
	host := dashboardHost{
		name:   "example",
		status: dashboardSource[[]gpu.GPUStatusInfo]{at: now, data: []gpu.GPUStatusInfo{{GPUID: 0, Status: "AVAILABLE"}}},
	}
	host.status.collect(func() ([]gpu.GPUStatusInfo, error) { return nil, errors.New("SSH timeout") })
	host.history.collect(func() ([]types.UsageRecord, error) { return nil, errors.New("Redis unavailable") })
	result := host.response(todayWindow(now), now.Add(time.Minute))
	if len(result.Statuses) != 1 || result.Error != "" || result.Summary.Available != 1 || len(result.Timeline.Issues) != 2 {
		t.Fatalf("unexpected response: %+v", result)
	}
	if issue := result.Timeline.Issues[0]; issue.Source != "status" || issue.LastGood == nil || !issue.LastGood.Equal(now) {
		t.Fatalf("missing stale status: %+v", issue)
	}
	if issue := result.Timeline.Issues[1]; issue.Source != "history" || issue.LastGood != nil {
		t.Fatalf("unexpected history freshness: %+v", issue)
	}
}

func TestDashboardHandlerReadsSnapshot(t *testing.T) {
	ws := &webServer{config: &types.Config{RemoteHosts: []string{"example"}}}
	request := func(query string) *httptest.ResponseRecorder {
		response := httptest.NewRecorder()
		ws.handleAPIHostsStatus(response, httptest.NewRequest(http.MethodGet, "/api/hosts/status"+query, nil))
		return response
	}
	if response := request(""); response.Code != http.StatusServiceUnavailable || response.Header().Get("Retry-After") != "2" {
		t.Fatalf("missing startup retry: %d, %s", response.Code, response.Body)
	}
	now := time.Now()
	window := todayWindow(now)
	ws.dashboard.Store(&dashboardSnapshot{window: todayWindow(window.Start.Add(-time.Second))})
	if response := request(""); response.Code != http.StatusServiceUnavailable {
		t.Fatalf("previous day returned HTTP %d", response.Code)
	}
	ws.dashboard.Store(&dashboardSnapshot{
		window: window,
		hosts:  []hostStatusResponse{{Host: "example", Summary: &hostSummary{Total: 1}}},
	})
	if response := request(""); response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"summary"`) {
		t.Fatalf("unexpected list response: %d %s", response.Code, response.Body)
	}
	if response := request("?host=example"); response.Code != http.StatusOK || strings.Contains(response.Body.String(), `"summary"`) {
		t.Fatalf("unexpected individual response: %d %s", response.Code, response.Body)
	}
	if response := request("?host=unknown"); response.Code != http.StatusNotFound {
		t.Fatalf("unknown host returned HTTP %d", response.Code)
	}
}
