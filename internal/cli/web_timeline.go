package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/russellb/canhazgpu/internal/gpu"
	"github.com/russellb/canhazgpu/internal/types"
	"github.com/russellb/canhazgpu/internal/utils"
)

const (
	dashboardRefresh = 30 * time.Second
	dashboardTimeout = 15 * time.Second
)

var dashboardZone = time.FixedZone("Asia/Shanghai", 8*60*60)

type dashboardWindow struct {
	Start time.Time `json:"start"`
	End   time.Time `json:"end"`
}

func todayWindow(now time.Time) dashboardWindow {
	day := now.In(dashboardZone).Add(-4 * time.Hour)
	start := time.Date(day.Year(), day.Month(), day.Day(), 4, 0, 0, 0, dashboardZone)
	return dashboardWindow{Start: start, End: start.AddDate(0, 0, 1)}
}

type dashboardSource[T any] struct {
	data T
	at   time.Time
	err  error
}

func (s *dashboardSource[T]) collect(fetch func() (T, error)) {
	value, err := fetch()
	s.err = err
	if err == nil {
		s.data, s.at = value, time.Now()
	}
}

type dashboardHost struct {
	name     string
	status   dashboardSource[[]gpu.GPUStatusInfo]
	bookings dashboardSource[[]JSONBooking]
	history  dashboardSource[[]types.UsageRecord]
	queue    dashboardSource[dashboardQueue]
}

type dashboardQueue struct {
	Entries []queueEntryJSON  `json:"entries"`
	Running []gpu.RunningTask `json:"running"`
}

type dashboardIssue struct {
	Source   string     `json:"source"`
	Message  string     `json:"message"`
	LastGood *time.Time `json:"last_success_at,omitempty"`
}

func (s dashboardSource[T]) issue(source string) *dashboardIssue {
	if s.err == nil {
		return nil
	}
	issue := &dashboardIssue{Source: source, Message: webHostError(s.err)}
	if !s.at.IsZero() {
		issue.LastGood = &s.at
	}
	return issue
}

type dashboardBand struct {
	Kind            string     `json:"kind"`
	User            string     `json:"user"`
	Start           time.Time  `json:"start"`
	End             time.Time  `json:"end"`
	Note            string     `json:"note,omitempty"`
	ActualUser      string     `json:"actual_user,omitempty"`
	ReservationType string     `json:"reservation_type,omitempty"`
	TaskID          string     `json:"task_id,omitempty"`
	BookingID       string     `json:"booking_id,omitempty"`
	PID             int        `json:"pid,omitempty"`
	ExpiryTime      *time.Time `json:"expiry_time,omitempty"`
	LastHeartbeat   *time.Time `json:"last_heartbeat,omitempty"`
	LastActivity    *time.Time `json:"last_activity,omitempty"`
	IdleTimeout     int64      `json:"idle_timeout_seconds,omitempty"`
	ReleaseReason   string     `json:"release_reason,omitempty"`
}

type dashboardTimeline struct {
	dashboardWindow
	CollectedAt time.Time               `json:"collected_at"`
	StatusAt    *time.Time              `json:"status_at,omitempty"`
	Bands       map[int][]dashboardBand `json:"bands"`
	Issues      []dashboardIssue        `json:"issues,omitempty"`
}

type hostSummary struct {
	Total     int    `json:"total"`
	Available int    `json:"available"`
	InUse     int    `json:"in_use"`
	GPUModels string `json:"gpu_models"`
}

type hostStatusResponse struct {
	Host     string             `json:"host"`
	Statuses []jsonGPUStatus    `json:"statuses,omitempty"`
	Summary  *hostSummary       `json:"summary,omitempty"`
	Error    string             `json:"error,omitempty"`
	Queue    *dashboardQueue    `json:"queue,omitempty"`
	Timeline *dashboardTimeline `json:"timeline,omitempty"`
}

type dashboardSnapshot struct {
	window dashboardWindow
	hosts  []hostStatusResponse
}

func (ws *webServer) collectDashboard(ctx context.Context) {
	var previousWindow dashboardWindow
	var previous []dashboardHost
	for ctx.Err() == nil {
		started := time.Now()
		window := todayWindow(started)
		if !window.Start.Equal(previousWindow.Start) {
			previous = nil
		}
		round, cancel := context.WithTimeout(ctx, dashboardTimeout)
		hosts := ws.collectDashboardHosts(round, window, started, previous)
		cancel()
		collected := time.Now()
		if !collected.Before(window.End) {
			continue
		}
		responses := make([]hostStatusResponse, 0, len(hosts))
		for _, host := range hosts {
			responses = append(responses, host.response(window, collected))
		}
		ws.dashboard.Store(&dashboardSnapshot{window: window, hosts: responses})
		previousWindow, previous = window, hosts

		wake := started.Add(dashboardRefresh)
		if window.End.Before(wake) {
			wake = window.End
		}
		timer := time.NewTimer(time.Until(wake))
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func (ws *webServer) collectDashboardHosts(ctx context.Context, window dashboardWindow, now time.Time, previous []dashboardHost) []dashboardHost {
	names := ws.config.RemoteHosts
	if ws.localhostAvail {
		names = append([]string{"localhost"}, names...)
	}
	if previous == nil {
		previous = make([]dashboardHost, len(names))
	}
	var group sync.WaitGroup
	for i, name := range names {
		host := &previous[i]
		host.name = name
		if ws.demo {
			host.status = dashboardSource[[]gpu.GPUStatusInfo]{data: ws.generateDemoRemoteStatus(name), at: now}
			if name == "localhost" {
				host.status.data = ws.generateDemoStatus()
			}
			host.queue = dashboardSource[dashboardQueue]{data: ws.generateDemoQueueDashboard(), at: now}
			continue
		}
		group.Go(func() {
			host.status.collect(func() ([]gpu.GPUStatusInfo, error) {
				if name == "localhost" {
					return getLocalStatus(ctx, ws.config)
				}
				return getRemoteStatus(ctx, name)
			})
		})
		group.Go(func() {
			host.bookings.collect(func() ([]JSONBooking, error) {
				if name == "localhost" {
					bookings, err := ws.engine.ListBookings(ctx, window.Start, window.End)
					var result []JSONBooking
					for _, booking := range bookings {
						result = append(result, JSONBooking{
							ID: booking.ID, User: booking.User, GPUIDs: booking.GPUIDs,
							Start: booking.StartTime.ToTime(), End: booking.EndTime.ToTime(),
							Status: booking.Status, Note: booking.Note,
						})
					}
					return result, err
				}
				return remoteDashboardBookings(ctx, name, window)
			})
		})
		group.Go(func() {
			host.history.collect(func() ([]types.UsageRecord, error) {
				if name != "localhost" {
					return remoteDashboardHistory(ctx, name, window.Start, window.End)
				}
				records, err := ws.client.GetUsageHistory(ctx, window.Start, now)
				result := make([]types.UsageRecord, 0, len(records))
				for _, record := range records {
					result = append(result, *record)
				}
				return result, err
			})
		})
		group.Go(func() {
			host.queue.collect(func() (dashboardQueue, error) {
				if name == "localhost" {
					if _, err := ws.client.CleanupStaleQueueEntries(ctx); err != nil {
						fmt.Printf("Warning: Failed to cleanup stale queue entries: %v\n", err)
					}
					status, err := ws.engine.GetQueueStatus(ctx)
					if err != nil {
						return dashboardQueue{}, err
					}
					running, err := ws.engine.GetRunningTasks(ctx)
					if err != nil {
						return dashboardQueue{}, err
					}
					return dashboardQueueFromStatus(status, running), nil
				}
				return remoteDashboardQueue(ctx, name)
			})
		})
	}
	group.Wait()
	return previous
}

func dashboardQueueFromStatus(status *types.QueueStatus, running []*gpu.RunningTask) dashboardQueue {
	now := time.Now()
	queue := dashboardQueue{Entries: make([]queueEntryJSON, 0, len(status.Entries)), Running: make([]gpu.RunningTask, 0, len(running))}
	for _, entry := range status.Entries {
		waitTime := now.Sub(entry.EnqueueTime.ToTime())
		queue.Entries = append(queue.Entries, queueEntryJSON{
			ID: entry.ID, User: entry.User, RequestedCount: entry.GetRequestedGPUCount(),
			RequestedIDs: entry.RequestedIDs, AllocatedGPUs: entry.AllocatedGPUs,
			AllocatedCount: len(entry.AllocatedGPUs), ReservationType: entry.ReservationType,
			Note: entry.Note, WaitTime: utils.FormatDuration(waitTime), WaitTimeSeconds: waitTime.Seconds(),
		})
	}
	for _, task := range running {
		if task != nil {
			queue.Running = append(queue.Running, *task)
		}
	}
	return queue
}

func remoteDashboardQueue(ctx context.Context, host string) (dashboardQueue, error) {
	stdout, stderr, err := utils.ExecuteRemoteCanHazGPU(ctx, host, []string{"queue", "--json"})
	if err != nil {
		return dashboardQueue{}, fmt.Errorf("queue query: %w: %s", err, strings.TrimSpace(stderr))
	}
	var response struct {
		*types.QueueStatus
		Running []*gpu.RunningTask `json:"running"`
	}
	response.QueueStatus = &types.QueueStatus{}
	if err := json.Unmarshal([]byte(stdout), &response); err != nil {
		return dashboardQueue{}, fmt.Errorf("decode queue: %w", err)
	}
	return dashboardQueueFromStatus(response.QueueStatus, response.Running), nil
}

func (ws *webServer) generateDemoQueueDashboard() dashboardQueue {
	demo := ws.generateDemoQueue()
	return dashboardQueue{Entries: demo.Entries, Running: []gpu.RunningTask{{
		TaskID: "demo-running", User: "carol", Type: "run", GPUs: []int{0, 1},
		StartTime: types.FlexibleTime{Time: time.Now().Add(-45 * time.Minute)}, Note: "Model training",
	}}}
}

func remoteDashboardBookings(ctx context.Context, host string, window dashboardWindow) ([]JSONBooking, error) {
	// Node wall clocks can use UTC. Set TZ for this command and request both
	// Shanghai calendar dates that intersect the 04:00-to-04:00 window.
	command := "TZ=Asia/Shanghai canhazgpu schedule --json --date " + window.Start.Format(time.DateOnly) + " --days 2"
	out, stderr, err := utils.ExecuteRemoteCommand(ctx, host, command)
	if err != nil {
		return nil, fmt.Errorf("schedule query: %w: %s", err, strings.TrimSpace(stderr))
	}
	var response struct {
		From time.Time         `json:"from"`
		To   time.Time         `json:"to"`
		Days []JSONScheduleDay `json:"days"`
	}
	if err := json.Unmarshal([]byte(out), &response); err != nil {
		return nil, fmt.Errorf("decode schedule: %w", err)
	}
	if len(response.Days) != 2 || response.From.IsZero() || response.From.After(window.Start) || response.To.Before(window.End) {
		return nil, fmt.Errorf("schedule does not cover the dashboard date")
	}
	seen := make(map[string]bool)
	var bookings []JSONBooking
	for _, day := range response.Days {
		for _, booking := range day.Bookings {
			if seen[booking.ID] {
				continue
			}
			seen[booking.ID] = true
			bookings = append(bookings, booking)
		}
	}
	return bookings, nil
}

func remoteDashboardHistory(ctx context.Context, host string, start, end time.Time) ([]types.UsageRecord, error) {
	// The lab system installer uses this dedicated loopback Redis instance.
	// History is indexed by release time, including reservations begun before start.
	command := fmt.Sprintf("redis-cli --raw -h 127.0.0.1 -p 6380 -n 0 ZRANGEBYSCORE %susage_history_sorted %d %d",
		types.RedisKeyPrefix, start.Unix(), end.Unix())
	out, stderr, err := utils.ExecuteRemoteCommand(ctx, host, command)
	if err != nil {
		return nil, fmt.Errorf("history query: %w: %s", err, strings.TrimSpace(stderr))
	}
	// Each sorted-set member is a compact JSON record on one line.
	var records []types.UsageRecord
	for _, member := range strings.Split(strings.TrimSpace(out), "\n") {
		if member == "" {
			continue
		}
		var record types.UsageRecord
		if err := json.Unmarshal([]byte(member), &record); err != nil {
			return nil, fmt.Errorf("decode reservation record: %w", err)
		}
		records = append(records, record)
	}
	return records, nil
}

func (h dashboardHost) response(window dashboardWindow, collected time.Time) hostStatusResponse {
	timeline := &dashboardTimeline{
		dashboardWindow: window, CollectedAt: collected, Bands: h.bands(window),
	}
	for _, issue := range []*dashboardIssue{h.status.issue("status"), h.bookings.issue("schedule"), h.history.issue("history"), h.queue.issue("queue")} {
		if issue != nil {
			timeline.Issues = append(timeline.Issues, *issue)
		}
	}
	result := hostStatusResponse{Host: h.name, Timeline: timeline}
	if !h.queue.at.IsZero() {
		queue := h.queue.data
		result.Queue = &queue
	}
	if h.status.at.IsZero() {
		if h.status.err != nil {
			result.Error = webHostError(h.status.err)
		}
		return result
	}
	timeline.StatusAt = &h.status.at
	result.Statuses = convertToJSONStatuses(h.status.data)
	result.Summary = summarizeDashboardHost(h.status.data)
	return result
}

func summarizeDashboardHost(statuses []gpu.GPUStatusInfo) *hostSummary {
	summary := &hostSummary{Total: len(statuses), GPUModels: "-"}
	models := make(map[string]int)
	for _, status := range statuses {
		switch status.Status {
		case "AVAILABLE":
			summary.Available++
		case "IN_USE", "UNRESERVED":
			summary.InUse++
		}
		if status.GPUModel != "" {
			models[status.GPUModel]++
		}
	}
	var labels []string
	for model, count := range models {
		if len(models) > 1 {
			model = fmt.Sprintf("%d× %s", count, model)
		}
		labels = append(labels, model)
	}
	if len(labels) > 0 {
		sort.Strings(labels)
		summary.GPUModels = strings.Join(labels, ", ")
	}
	return summary
}

func (h dashboardHost) bands(window dashboardWindow) map[int][]dashboardBand {
	bands := make(map[int][]dashboardBand)
	add := func(id int, band dashboardBand) {
		start, end := band.Start, band.End
		if start.IsZero() || !start.Before(end) || !start.Before(window.End) || !end.After(window.Start) {
			return
		}
		bands[id] = append(bands[id], band)
	}
	for _, record := range h.history.data {
		add(record.GPUID, dashboardBand{
			Kind: "released", User: record.User, Start: record.StartTime.ToTime(), End: record.EndTime.ToTime(),
			Note: record.Note, ActualUser: record.ActualUser, ReservationType: record.ReservationType,
			TaskID: record.TaskID, BookingID: record.BookingID, PID: record.PID,
			ExpiryTime:    optionalDashboardTime(record.ExpiryTime.ToTime()),
			LastHeartbeat: optionalDashboardTime(record.LastHeartbeat.ToTime()),
			LastActivity:  optionalDashboardTime(record.LastActivity.ToTime()), IdleTimeout: record.IdleTimeout,
			ReleaseReason: record.ReleaseReason,
		})
	}
	for _, status := range h.status.data {
		if status.Status != "IN_USE" || status.Duration <= 0 {
			continue
		}
		start := h.status.at.Add(-status.Duration)
		released := false
		for _, band := range bands[status.GPUID] {
			// Remote status rounds duration to seconds. A release recorded
			// after that sample supersedes a matching in-progress reservation.
			if band.User == status.User && !band.End.Before(h.status.at) &&
				band.Start.Sub(start).Abs() < 2*time.Second {
				released = true
				break
			}
		}
		if released {
			continue
		}
		add(status.GPUID, dashboardBand{Kind: "current", User: status.User, Start: start, End: h.status.at, Note: status.Note})
		add(status.GPUID, dashboardBand{Kind: "remaining", User: status.User, Start: h.status.at, End: status.ExpiryTime, Note: status.Note})
	}
	for _, booking := range h.bookings.data {
		if booking.Status != types.BookingStatusPending || !booking.End.After(h.bookings.at) {
			continue
		}
		for _, id := range booking.GPUIDs {
			if h.statusHasBooking(id, booking.ID) {
				continue
			}
			add(id, dashboardBand{Kind: "booking", User: booking.User, Start: booking.Start, End: booking.End, Note: booking.Note})
		}
	}
	for _, row := range bands {
		sort.SliceStable(row, func(i, j int) bool { return row[i].Start.Before(row[j].Start) })
	}
	return bands
}

func optionalDashboardTime(value time.Time) *time.Time {
	if value.IsZero() {
		return nil
	}
	return &value
}

func (h dashboardHost) statusHasBooking(id int, bookingID string) bool {
	for _, status := range h.status.data {
		if status.GPUID == id && status.Status == "IN_USE" && status.BookingID == bookingID && bookingID != "" {
			return true
		}
	}
	return false
}
