package cli

import (
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/NYTimes/gziphandler"
	"github.com/russellb/canhazgpu/internal/gpu"
	"github.com/russellb/canhazgpu/internal/redis_client"
	"github.com/russellb/canhazgpu/internal/types"
	"github.com/russellb/canhazgpu/internal/utils"
	"github.com/spf13/cobra"
)

var (
	webPort     int
	webHost     string
	webDemo     bool
	webLoginURL string
)

//go:embed static/*
var staticFiles embed.FS

var webCmd = &cobra.Command{
	Use:   "web",
	Short: "Start a web server for GPU status monitoring",
	Long:  `Start a web server that provides a dashboard for monitoring GPU status and usage reports.`,
	RunE:  runWeb,
}

func init() {
	webCmd.Flags().IntVarP(&webPort, "port", "p", 8080, "Port to run the web server on")
	webCmd.Flags().StringVar(&webHost, "host", "0.0.0.0", "Host to bind the web server to")
	webCmd.Flags().BoolVar(&webDemo, "demo", false, "Run in demo mode with simulated data")
	webCmd.Flags().StringVar(&webLoginURL, "login-url", "", "Sign-in URL for reports that require authentication (relative or HTTP(S))")
	rootCmd.AddCommand(webCmd)
}

func runWeb(cmd *cobra.Command, args []string) error {
	loginURL, err := url.Parse(webLoginURL)
	if err != nil {
		return fmt.Errorf("invalid --login-url: %w", err)
	}
	switch strings.ToLower(loginURL.Scheme) {
	case "", "http", "https":
	default:
		return fmt.Errorf("--login-url must be a relative or HTTP(S) URL")
	}

	ctx := cmd.Context()

	var server *webServer

	// Get config (needed for both demo and normal mode for remote hosts)
	config := getConfig()

	if webDemo {
		// Demo mode - no Redis connection needed
		fmt.Println("Starting web server in DEMO mode")
		server = &webServer{
			client:         nil,
			engine:         nil,
			config:         config,
			demo:           true,
			loginURL:       webLoginURL,
			localhostAvail: true, // Demo mode simulates localhost
		}
	} else {
		// Initialize Redis client
		client := redis_client.NewClient(config)
		localhostAvail := true

		// Test connection
		if err := client.Ping(ctx); err != nil {
			// Redis not available - check if we have remote hosts
			if len(config.RemoteHosts) > 0 {
				// We have remote hosts, continue without localhost
				fmt.Printf("Warning: Redis not available locally (%v), continuing with remote hosts only\n", err)
				localhostAvail = false
				if closeErr := client.Close(); closeErr != nil {
					fmt.Printf("Warning: failed to close Redis client: %v\n", closeErr)
				}
				client = nil
			} else {
				// No remote hosts configured, fail
				if closeErr := client.Close(); closeErr != nil {
					fmt.Printf("Warning: failed to close Redis client: %v\n", closeErr)
				}
				return fmt.Errorf("failed to connect to Redis: %v", err)
			}
		}

		// Set up deferred close only if client is not nil
		if client != nil {
			defer func() {
				if err := client.Close(); err != nil {
					fmt.Printf("Warning: failed to close Redis client: %v\n", err)
				}
			}()
		}

		// Create server
		var engine *gpu.AllocationEngine
		if client != nil {
			engine = gpu.NewAllocationEngine(client, config)
		}
		server = &webServer{
			client:         client,
			engine:         engine,
			config:         config,
			demo:           false,
			loginURL:       webLoginURL,
			localhostAvail: localhostAvail,
		}
	}

	// Set up routes
	http.HandleFunc("/", server.handleIndex)
	http.HandleFunc("/api/status", server.handleAPIStatus)
	http.HandleFunc("/api/hosts", server.handleAPIHosts)
	http.HandleFunc("/api/hosts/status", server.handleAPIHostsStatus)
	http.HandleFunc("/api/report", server.handleAPIReport)
	http.HandleFunc("/api/queue", server.handleAPIQueue)
	http.Handle("/static/", http.FileServer(http.FS(staticFiles)))

	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		server.collectDashboard(ctx)
	}()
	defer func() {
		cancel()
		<-done
	}()

	// Start server
	addr := fmt.Sprintf("%s:%d", webHost, webPort)
	fmt.Printf("Starting web server on http://%s\n", addr)
	gzip := gziphandler.GzipHandler(http.DefaultServeMux)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Preserve byte-range and HEAD semantics in the static file handler.
		if r.Method == http.MethodHead || r.Header.Get("Range") != "" {
			w.Header().Add("Vary", "Accept-Encoding")
			http.DefaultServeMux.ServeHTTP(w, r)
			return
		}
		gzip.ServeHTTP(w, r)
	})
	return http.ListenAndServe(addr, handler)
}

type webServer struct {
	client         *redis_client.Client
	engine         *gpu.AllocationEngine
	config         *types.Config
	demo           bool
	loginURL       string
	localhostAvail bool // Whether localhost Redis is available
	dashboard      atomic.Pointer[dashboardSnapshot]
}

var dashboardTemplate = template.Must(template.ParseFS(staticFiles, "static/dashboard.html"))

func (ws *webServer) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}

	hostname, err := os.Hostname()
	if err != nil {
		hostname = "unknown"
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := dashboardTemplate.Execute(w, struct {
		Hostname string
		Demo     bool
		LoginURL string
	}{
		Hostname: hostname,
		Demo:     ws.demo,
		LoginURL: ws.loginURL,
	}); err != nil {
		fmt.Printf("Failed to render dashboard: %v\n", err)
	}
}

func (ws *webServer) handleAPIStatus(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	// Check if localhost is available
	if !ws.localhostAvail && !ws.demo {
		http.Error(w, "localhost not available (Redis connection failed)", http.StatusServiceUnavailable)
		return
	}

	var statuses []gpu.GPUStatusInfo
	var err error

	if ws.demo {
		// Use demo data
		statuses = ws.generateDemoStatus()
	} else {
		// Clean up expired reservations first
		if err := ws.engine.CleanupExpiredReservations(ctx); err != nil {
			// Log but don't fail
			fmt.Printf("Warning: Failed to cleanup expired reservations: %v\n", err)
		}

		statuses, err = ws.engine.GetGPUStatus(ctx)
		if err != nil {
			http.Error(w, fmt.Sprintf("Failed to get GPU status: %v", err), http.StatusInternalServerError)
			return
		}
	}

	// Convert to JSON-friendly format using shared function
	jsonStatuses := convertToJSONStatuses(statuses)

	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(jsonStatuses); err != nil {
		http.Error(w, "Failed to encode JSON", http.StatusInternalServerError)
		return
	}
}

// handleAPIHosts returns the list of configured hosts
func (ws *webServer) handleAPIHosts(w http.ResponseWriter, r *http.Request) {
	type hostInfo struct {
		Name    string `json:"name"`
		IsLocal bool   `json:"is_local"`
	}

	var hosts []hostInfo

	// Include localhost only if available
	if ws.localhostAvail {
		hosts = append(hosts, hostInfo{Name: "localhost", IsLocal: true})
	}

	// Add remote hosts if configured
	if ws.config != nil && len(ws.config.RemoteHosts) > 0 {
		for _, h := range ws.config.RemoteHosts {
			hosts = append(hosts, hostInfo{Name: h, IsLocal: false})
		}
	}

	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(hosts); err != nil {
		http.Error(w, "Failed to encode JSON", http.StatusInternalServerError)
		return
	}
}

// handleAPIHostsStatus returns status for all hosts (multi-host view)
func (ws *webServer) handleAPIHostsStatus(w http.ResponseWriter, r *http.Request) {
	host := r.URL.Query().Get("host")
	if host != "" && host != "localhost" && !slices.Contains(ws.config.RemoteHosts, host) {
		http.Error(w, "unknown host", http.StatusNotFound)
		return
	}

	w.Header().Set("Cache-Control", "no-store")
	var result any
	snapshot := ws.dashboard.Load()
	switch {
	case host == "localhost" && !ws.localhostAvail:
		result = hostStatusResponse{Host: host, Error: "localhost not available (Redis connection failed)"}
	case snapshot == nil || !snapshot.window.Start.Equal(todayWindow(time.Now()).Start):
		w.Header().Set("Retry-After", "2")
		http.Error(w, "Collecting GPU status for the current day", http.StatusServiceUnavailable)
		return
	case host == "":
		result = snapshot.hosts
	default:
		for _, item := range snapshot.hosts {
			if item.Host == host {
				item.Summary = nil
				result = item
				break
			}
		}
	}
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(result); err != nil {
		fmt.Printf("Failed to write dashboard status: %v\n", err)
	}
}

func webHostError(err error) string {
	message, _, _ := strings.Cut(err.Error(), "\nUsage:")
	return strings.TrimSpace(message)
}

// jsonGPUStatus is a JSON-friendly GPU status (reused from handleAPIStatus)
type jsonGPUStatus struct {
	GPUID           int                    `json:"gpu_id"`
	Status          string                 `json:"status"`
	User            string                 `json:"user,omitempty"`
	ReservationType string                 `json:"reservation_type,omitempty"`
	Duration        int64                  `json:"duration,omitempty"`
	LastHeartbeat   *time.Time             `json:"last_heartbeat,omitempty"`
	ExpiryTime      *time.Time             `json:"expiry_time,omitempty"`
	LastReleased    *time.Time             `json:"last_released,omitempty"`
	ValidationInfo  string                 `json:"validation_info,omitempty"`
	UnreservedUsers []string               `json:"unreserved_users,omitempty"`
	ProcessInfo     string                 `json:"process_info,omitempty"`
	Error           string                 `json:"error,omitempty"`
	ModelInfo       *gpu.ModelInfo         `json:"model_info,omitempty"`
	Provider        string                 `json:"provider,omitempty"`
	GPUModel        string                 `json:"gpu_model,omitempty"`
	Note            string                 `json:"note,omitempty"`
	Utilization     *int                   `json:"utilization_percent,omitempty"`
	IdleTimeout     int64                  `json:"idle_timeout_seconds,omitempty"`
	IdleFor         int64                  `json:"idle_seconds,omitempty"`
	BookingID       string                 `json:"booking_id,omitempty"`
	ForeignUsers    []string               `json:"foreign_users,omitempty"`
	Processes       []types.GPUProcessInfo `json:"processes,omitempty"`
}

// convertToJSONStatuses converts GPU statuses to JSON-friendly format
func convertToJSONStatuses(statuses []gpu.GPUStatusInfo) []jsonGPUStatus {
	jsonStatuses := make([]jsonGPUStatus, len(statuses))
	for i, status := range statuses {
		js := jsonGPUStatus{
			GPUID:           status.GPUID,
			Status:          status.Status,
			User:            status.User,
			ReservationType: status.ReservationType,
			Duration:        int64(status.Duration),
			ValidationInfo:  status.ValidationInfo,
			UnreservedUsers: status.UnreservedUsers,
			ProcessInfo:     status.ProcessInfo,
			Error:           status.Error,
			ModelInfo:       status.ModelInfo,
			Provider:        status.Provider,
			GPUModel:        status.GPUModel,
			Note:            status.Note,
			IdleTimeout:     int64(status.IdleTimeout / time.Second),
			IdleFor:         int64(status.IdleFor / time.Second),
			BookingID:       status.BookingID,
			ForeignUsers:    status.ForeignUsers,
			Processes:       status.Processes,
		}

		if status.UtilizationPercent > 0 || status.UtilizationKnown {
			js.Utilization = &status.UtilizationPercent
		}

		if !status.LastHeartbeat.IsZero() {
			js.LastHeartbeat = &status.LastHeartbeat
		}
		if !status.ExpiryTime.IsZero() {
			js.ExpiryTime = &status.ExpiryTime
		}
		if !status.LastReleased.IsZero() {
			js.LastReleased = &status.LastReleased
		}

		jsonStatuses[i] = js
	}
	return jsonStatuses
}

// generateDemoRemoteStatus generates demo data for a remote host
func (ws *webServer) generateDemoRemoteStatus(host string) []gpu.GPUStatusInfo {
	now := time.Now()

	// Generate different demo data based on host name hash
	hashVal := 0
	for _, c := range host {
		hashVal += int(c)
	}

	numGPUs := 4 + (hashVal % 5) // 4-8 GPUs
	statuses := make([]gpu.GPUStatusInfo, numGPUs)

	users := []string{"alice", "bob", "charlie", "david", "eve"}
	models := []string{"meta-llama/Llama-3.1-70B", "qwen/Qwen2.5-72B", "mistralai/Mistral-Large-2"}
	gpuModels := []string{"H100", "A100", "RTX 4090"}

	for i := 0; i < numGPUs; i++ {
		gpuModel := gpuModels[hashVal%len(gpuModels)]

		if (i+hashVal)%3 == 0 {
			// Available
			statuses[i] = gpu.GPUStatusInfo{
				GPUID:          i,
				Status:         "AVAILABLE",
				LastReleased:   now.Add(-time.Duration(i+1) * time.Hour),
				ValidationInfo: "[validated: 0MB used]",
				Provider:       "NVIDIA",
				GPUModel:       gpuModel,
			}
		} else {
			// In use
			user := users[(i+hashVal)%len(users)]
			model := models[(i+hashVal)%len(models)]
			provider := strings.Split(model, "/")[0]

			statuses[i] = gpu.GPUStatusInfo{
				GPUID:           i,
				Status:          "IN_USE",
				User:            user,
				ReservationType: types.ReservationTypeRun,
				LastHeartbeat:   now.Add(-time.Duration(i*15) * time.Second),
				Duration:        time.Duration(30+i*15) * time.Minute,
				ValidationInfo:  fmt.Sprintf("[validated: %dMB, 1 processes]", 8000+i*1000),
				Provider:        "NVIDIA",
				GPUModel:        gpuModel,
				ModelInfo: &gpu.ModelInfo{
					Model:    model,
					Provider: provider,
				},
			}
		}
	}

	return statuses
}

func (ws *webServer) handleAPIReport(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	// Parse parameters
	daysStr := r.URL.Query().Get("days")
	days := 30
	if daysStr != "" {
		if d, err := strconv.Atoi(daysStr); err == nil && d > 0 {
			days = d
		}
	}

	host := r.URL.Query().Get("host")
	isRemoteHost := host != "" && host != "localhost"
	if isRemoteHost && !slices.Contains(ws.config.RemoteHosts, host) {
		http.Error(w, "unknown host", http.StatusNotFound)
		return
	}

	// For remote hosts, fetch via SSH
	if isRemoteHost {
		report, err := getRemoteReport(ctx, host, days)
		if err != nil {
			http.Error(w, fmt.Sprintf("Failed to get report from %s: %v", host, err), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(report); err != nil {
			http.Error(w, "Failed to encode JSON", http.StatusInternalServerError)
		}
		return
	}

	// Check if localhost is available for local report
	if !ws.localhostAvail && !ws.demo {
		http.Error(w, "localhost not available (Redis connection failed)", http.StatusServiceUnavailable)
		return
	}

	var report reportData

	if ws.demo {
		// Use demo data
		report = ws.generateDemoReport(days)
	} else {
		// Calculate time range
		endTime := time.Now()
		startTime := endTime.AddDate(0, 0, -days)

		// Get historical usage data
		historicalRecords, err := ws.client.GetUsageHistory(ctx, startTime, endTime)
		if err != nil {
			http.Error(w, fmt.Sprintf("Failed to get usage history: %v", err), http.StatusInternalServerError)
			return
		}

		// Get current GPU states for in-progress usage
		currentStatuses, err := ws.engine.GetGPUStatus(ctx)
		if err != nil {
			http.Error(w, fmt.Sprintf("Failed to get current GPU status: %v", err), http.StatusInternalServerError)
			return
		}

		// Add current usage to records
		currentRecords := getCurrentUsageRecordsWeb(currentStatuses, endTime)
		allRecords := append(historicalRecords, currentRecords...)

		// Generate report data
		report = generateReportData(allRecords, startTime, endTime, days)
	}

	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(report); err != nil {
		http.Error(w, "Failed to encode JSON", http.StatusInternalServerError)
		return
	}
}

// getRemoteReport fetches report data from a remote host via SSH
func getRemoteReport(ctx context.Context, host string, days int) (*reportData, error) {
	// Execute remote report command with JSON output
	stdout, stderr, err := utils.ExecuteRemoteCanHazGPU(ctx, host, []string{"report", "--json", "--days", strconv.Itoa(days)})
	if err != nil {
		// Check if the remote host has an older canhazgpu without --json support
		if strings.Contains(stderr, "unknown flag: --json") {
			return nil, fmt.Errorf("remote host canhazgpu too old to provide GPU utilization report")
		}
		if stderr != "" {
			return nil, fmt.Errorf("%v: %s", err, stderr)
		}
		return nil, err
	}

	// Parse JSON output
	var report reportData
	if err := json.Unmarshal([]byte(stdout), &report); err != nil {
		return nil, fmt.Errorf("failed to parse JSON output: %v", err)
	}

	return &report, nil
}

type reportData struct {
	Users             []userReport `json:"users"`
	TotalGPUHours     float64      `json:"total_gpu_hours"`
	TotalReservations int          `json:"total_reservations"`
	UniqueUsers       int          `json:"unique_users"`
	StartDate         string       `json:"start_date"`
	EndDate           string       `json:"end_date"`
	Days              int          `json:"days"`
}

type userReport struct {
	Name        string  `json:"name"`
	GPUHours    float64 `json:"gpu_hours"`
	Percentage  float64 `json:"percentage"`
	RunCount    int     `json:"run_count"`
	ManualCount int     `json:"manual_count"`
}

func generateReportData(records []*types.UsageRecord, startTime, endTime time.Time, days int) reportData {
	// Aggregate usage by user
	userUsage := make(map[string]float64)
	userRunCount := make(map[string]int)
	userManualCount := make(map[string]int)

	var totalDuration float64

	for _, record := range records {
		userUsage[record.User] += record.Duration
		totalDuration += record.Duration

		if record.ReservationType == types.ReservationTypeRun {
			userRunCount[record.User]++
		} else {
			userManualCount[record.User]++
		}
	}

	// Create sorted user list
	var users []userReport
	for user, duration := range userUsage {
		users = append(users, userReport{
			Name:        user,
			GPUHours:    duration / 3600.0,
			Percentage:  (duration / totalDuration) * 100,
			RunCount:    userRunCount[user],
			ManualCount: userManualCount[user],
		})
	}

	// Sort by GPU hours descending
	for i := 0; i < len(users); i++ {
		for j := i + 1; j < len(users); j++ {
			if users[j].GPUHours > users[i].GPUHours {
				users[i], users[j] = users[j], users[i]
			}
		}
	}

	return reportData{
		Users:             users,
		TotalGPUHours:     totalDuration / 3600.0,
		TotalReservations: len(records),
		UniqueUsers:       len(userUsage),
		StartDate:         startTime.Format("2006-01-02"),
		EndDate:           endTime.Format("2006-01-02"),
		Days:              days,
	}
}

func getCurrentUsageRecordsWeb(statuses []gpu.GPUStatusInfo, endTime time.Time) []*types.UsageRecord {
	var records []*types.UsageRecord

	for _, status := range statuses {
		if status.User != "" {
			duration := status.Duration.Seconds()
			startTime := endTime.Add(-status.Duration)
			records = append(records, &types.UsageRecord{
				User:            status.User,
				GPUID:           status.GPUID,
				StartTime:       types.FlexibleTime{Time: startTime},
				EndTime:         types.FlexibleTime{Time: endTime},
				Duration:        duration,
				ReservationType: status.ReservationType,
			})
		}
	}

	return records
}

// Demo mode data generation
func (ws *webServer) generateDemoStatus() []gpu.GPUStatusInfo {
	now := time.Now()
	statuses := make([]gpu.GPUStatusInfo, 8)

	// GPU 0: Available, free for 2 hours
	statuses[0] = gpu.GPUStatusInfo{
		GPUID:          0,
		Status:         "AVAILABLE",
		LastReleased:   now.Add(-2 * time.Hour),
		ValidationInfo: "[validated: 45MB used]",
		Provider:       "NVIDIA",
		GPUModel:       "H100",
	}

	// GPU 1: alice running meta-llama/Llama-3.1-8B-Instruct for 1h 15m
	statuses[1] = gpu.GPUStatusInfo{
		GPUID:           1,
		Status:          "IN_USE",
		User:            "alice",
		ReservationType: types.ReservationTypeRun,
		LastHeartbeat:   now.Add(-30 * time.Second),
		Duration:        75 * time.Minute,
		ValidationInfo:  "[validated: 8452MB, 2 processes]",
		Provider:        "NVIDIA",
		GPUModel:        "H100",
		ModelInfo: &gpu.ModelInfo{
			Model:    "meta-llama/Llama-3.1-8B-Instruct",
			Provider: "meta-llama",
		},
	}

	// GPU 2: bob running deepseek-ai/deepseek-v2 (part 1 of 2)
	statuses[2] = gpu.GPUStatusInfo{
		GPUID:           2,
		Status:          "IN_USE",
		User:            "bob",
		ReservationType: types.ReservationTypeRun,
		LastHeartbeat:   now.Add(-15 * time.Second),
		Duration:        45 * time.Minute,
		ValidationInfo:  "[validated: 15234MB, 1 processes]",
		Provider:        "NVIDIA",
		GPUModel:        "A100",
		ModelInfo: &gpu.ModelInfo{
			Model:    "deepseek-ai/deepseek-v2",
			Provider: "deepseek-ai",
		},
	}

	// GPU 3: bob running deepseek-ai/deepseek-v2 (part 2 of 2)
	statuses[3] = gpu.GPUStatusInfo{
		GPUID:           3,
		Status:          "IN_USE",
		User:            "bob",
		ReservationType: types.ReservationTypeRun,
		LastHeartbeat:   now.Add(-15 * time.Second),
		Duration:        45 * time.Minute,
		ValidationInfo:  "[validated: 15234MB, 1 processes]",
		Provider:        "NVIDIA",
		GPUModel:        "A100",
		ModelInfo: &gpu.ModelInfo{
			Model:    "deepseek-ai/deepseek-v2",
			Provider: "deepseek-ai",
		},
	}

	// GPU 4: charlie running qwen/Qwen2.5-72B-Instruct manually
	statuses[4] = gpu.GPUStatusInfo{
		GPUID:           4,
		Status:          "IN_USE",
		User:            "charlie",
		ReservationType: types.ReservationTypeManual,
		ExpiryTime:      now.Add(6 * time.Hour),
		Duration:        2 * time.Hour,
		ValidationInfo:  "[validated: 23045MB, 1 processes]",
		Provider:        "NVIDIA",
		GPUModel:        "RTX 4090",
		ModelInfo: &gpu.ModelInfo{
			Model:    "qwen/Qwen2.5-72B-Instruct",
			Provider: "qwen",
		},
	}

	// GPU 5: david running mistralai/Mistral-Large-2
	statuses[5] = gpu.GPUStatusInfo{
		GPUID:           5,
		Status:          "IN_USE",
		User:            "david",
		ReservationType: types.ReservationTypeRun,
		LastHeartbeat:   now,
		Duration:        30 * time.Minute,
		ValidationInfo:  "[validated: 19532MB, 1 processes]",
		Provider:        "NVIDIA",
		GPUModel:        "RTX 4090",
		ModelInfo: &gpu.ModelInfo{
			Model:    "mistralai/Mistral-Large-2",
			Provider: "mistralai",
		},
	}

	// GPU 6: eve running redhatai/granite-20b-multilingual
	statuses[6] = gpu.GPUStatusInfo{
		GPUID:           6,
		Status:          "IN_USE",
		User:            "eve",
		ReservationType: types.ReservationTypeRun,
		LastHeartbeat:   now.Add(-45 * time.Second),
		Duration:        90 * time.Minute,
		ValidationInfo:  "[validated: 12856MB, 2 processes]",
		Provider:        "AMD",
		GPUModel:        "",
		ModelInfo: &gpu.ModelInfo{
			Model:    "redhatai/granite-20b-multilingual",
			Provider: "redhatai",
		},
	}

	// GPU 7: Available, never used
	statuses[7] = gpu.GPUStatusInfo{
		GPUID:          7,
		Status:         "AVAILABLE",
		ValidationInfo: "[validated: 0MB used]",
		Provider:       "AMD",
		GPUModel:       "",
	}

	return statuses
}

func (ws *webServer) generateDemoReport(days int) reportData {
	endTime := time.Now()
	startTime := endTime.AddDate(0, 0, -days)

	// Generate some realistic usage data
	users := []userReport{
		{
			Name:        "alice",
			GPUHours:    324.50,
			Percentage:  28.5,
			RunCount:    156,
			ManualCount: 12,
		},
		{
			Name:        "bob",
			GPUHours:    245.25,
			Percentage:  21.5,
			RunCount:    98,
			ManualCount: 45,
		},
		{
			Name:        "charlie",
			GPUHours:    186.75,
			Percentage:  16.4,
			RunCount:    67,
			ManualCount: 89,
		},
		{
			Name:        "david",
			GPUHours:    172.00,
			Percentage:  15.1,
			RunCount:    145,
			ManualCount: 5,
		},
		{
			Name:        "eve",
			GPUHours:    134.50,
			Percentage:  11.8,
			RunCount:    89,
			ManualCount: 23,
		},
		{
			Name:        "frank",
			GPUHours:    76.00,
			Percentage:  6.7,
			RunCount:    45,
			ManualCount: 12,
		},
	}

	totalHours := 0.0
	totalRun := 0
	totalManual := 0
	for _, u := range users {
		totalHours += u.GPUHours
		totalRun += u.RunCount
		totalManual += u.ManualCount
	}

	return reportData{
		Users:             users,
		TotalGPUHours:     totalHours,
		TotalReservations: totalRun + totalManual,
		UniqueUsers:       len(users),
		StartDate:         startTime.Format("2006-01-02"),
		EndDate:           endTime.Format("2006-01-02"),
		Days:              days,
	}
}

// queueEntryJSON represents a queue entry for JSON output
type queueEntryJSON struct {
	ID              string  `json:"id"`
	User            string  `json:"user"`
	RequestedCount  int     `json:"requested_count"`
	RequestedIDs    []int   `json:"requested_ids,omitempty"`
	AllocatedGPUs   []int   `json:"allocated_gpus"`
	AllocatedCount  int     `json:"allocated_count"`
	ReservationType string  `json:"reservation_type"`
	Note            string  `json:"note,omitempty"`
	WaitTime        string  `json:"wait_time"`
	WaitTimeSeconds float64 `json:"wait_time_seconds"`
}

// queueStatusJSON represents the queue status for JSON output
type queueStatusJSON struct {
	Entries            []queueEntryJSON `json:"entries"`
	TotalWaiting       int              `json:"total_waiting"`
	TotalGPUsRequested int              `json:"total_gpus_requested"`
	TotalGPUsAllocated int              `json:"total_gpus_allocated"`
}

// handleAPIQueue returns the current queue status
func (ws *webServer) handleAPIQueue(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	// Check if localhost is available
	if !ws.localhostAvail && !ws.demo {
		http.Error(w, "localhost not available (Redis connection failed)", http.StatusServiceUnavailable)
		return
	}

	var response queueStatusJSON

	if ws.demo {
		// Generate demo queue data
		response = ws.generateDemoQueue()
	} else {
		// Clean up stale queue entries first
		if _, err := ws.client.CleanupStaleQueueEntries(ctx); err != nil {
			fmt.Printf("Warning: Failed to cleanup stale queue entries: %v\n", err)
		}

		status, err := ws.engine.GetQueueStatus(ctx)
		if err != nil {
			http.Error(w, fmt.Sprintf("Failed to get queue status: %v", err), http.StatusInternalServerError)
			return
		}

		now := time.Now()
		response.TotalWaiting = status.TotalWaiting
		response.TotalGPUsRequested = status.TotalGPUsRequested
		response.TotalGPUsAllocated = status.TotalGPUsAllocated
		response.Entries = make([]queueEntryJSON, len(status.Entries))

		for i, entry := range status.Entries {
			waitTime := now.Sub(entry.EnqueueTime.ToTime())
			response.Entries[i] = queueEntryJSON{
				ID:              entry.ID,
				User:            entry.User,
				RequestedCount:  entry.GetRequestedGPUCount(),
				RequestedIDs:    entry.RequestedIDs,
				AllocatedGPUs:   entry.AllocatedGPUs,
				AllocatedCount:  len(entry.AllocatedGPUs),
				ReservationType: entry.ReservationType,
				Note:            entry.Note,
				WaitTime:        utils.FormatDuration(waitTime),
				WaitTimeSeconds: waitTime.Seconds(),
			}
		}
	}

	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(response); err != nil {
		http.Error(w, "Failed to encode JSON", http.StatusInternalServerError)
		return
	}
}

// generateDemoQueue generates demo queue data
func (ws *webServer) generateDemoQueue() queueStatusJSON {
	return queueStatusJSON{
		Entries: []queueEntryJSON{
			{
				ID:              "demo-queue-1",
				User:            "alice",
				RequestedCount:  4,
				AllocatedGPUs:   []int{0, 1},
				AllocatedCount:  2,
				ReservationType: "run",
				Note:            "Training large model",
				WaitTime:        "5m 30s",
				WaitTimeSeconds: 330,
			},
			{
				ID:              "demo-queue-2",
				User:            "bob",
				RequestedCount:  2,
				AllocatedGPUs:   []int{},
				AllocatedCount:  0,
				ReservationType: "manual",
				Note:            "Inference testing",
				WaitTime:        "2m 15s",
				WaitTimeSeconds: 135,
			},
		},
		TotalWaiting:       2,
		TotalGPUsRequested: 6,
		TotalGPUsAllocated: 2,
	}
}
