package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/russellb/canhazgpu/internal/gpu"
	"github.com/russellb/canhazgpu/internal/redis_client"
	"github.com/russellb/canhazgpu/internal/types"
	"github.com/russellb/canhazgpu/internal/utils"
	"github.com/spf13/cobra"
	"github.com/spf13/viper"
)

var queueCmd = &cobra.Command{
	Use:   "queue",
	Short: "Show the GPU reservation queue",
	Long: `Display the current GPU reservation queue.

When GPUs are not immediately available, 'run' and 'reserve' commands
will add entries to a queue and wait for resources to become available.
This command shows all entries currently waiting in the queue.

Only requests that fit in full can start. Short runs (timeout up to 10m)
and aged requests share priority when enabled. Order may change.

Example usage:
  canhazgpu queue
  canhazgpu queue --json`,
	RunE: func(cmd *cobra.Command, args []string) error {
		jsonOutput := viper.GetBool("queue.json")
		return runQueue(cmd.Context(), jsonOutput)
	},
}

func init() {
	queueCmd.Flags().Bool("json", false, "Output in JSON format")
	rootCmd.AddCommand(queueCmd)
	rootCmd.AddCommand(&cobra.Command{Use: "events", Short: "Export recorded task events as JSON Lines", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, args []string) error {
		c := redis_client.NewClient(getConfig())
		defer c.Close()
		rows, err := c.Events(cmd.Context())
		if err != nil {
			return err
		}
		for _, row := range rows {
			if _, err := fmt.Fprintln(cmd.OutOrStdout(), row); err != nil {
				return err
			}
		}
		return nil
	}})
}

func runQueue(ctx context.Context, jsonOutput bool) error {
	config := getConfig()
	client := redis_client.NewClient(config)
	defer func() {
		if err := client.Close(); err != nil {
			fmt.Printf("Warning: failed to close Redis client: %v\n", err)
		}
	}()

	// Test Redis connection
	if err := client.Ping(ctx); err != nil {
		return fmt.Errorf("failed to connect to Redis: %v", err)
	}

	// Create allocation engine
	engine := gpu.NewAllocationEngine(client, config)

	// Get queue status
	status, err := engine.GetQueueStatus(ctx)
	if err != nil {
		return fmt.Errorf("failed to get queue status: %v", err)
	}

	running, err := engine.GetRunningTasks(ctx)
	if err != nil {
		return fmt.Errorf("failed to get running tasks: %v", err)
	}

	if jsonOutput {
		return printQueueJSON(status, running)
	}

	if err := printQueueTable(status); err != nil {
		return err
	}

	fmt.Println()
	return printRunningTasks(running)
}

func printQueueJSON(status *types.QueueStatus, running []*gpu.RunningTask) error {
	output := struct {
		*types.QueueStatus
		Running []*gpu.RunningTask `json:"running"`
	}{status, running}

	data, err := json.MarshalIndent(output, "", "  ")
	if err != nil {
		return fmt.Errorf("failed to marshal queue status: %v", err)
	}
	fmt.Println(string(data))
	return nil
}

func printRunningTasks(tasks []*gpu.RunningTask) error {
	fmt.Println("Running Tasks")
	fmt.Println("=============")
	if len(tasks) == 0 {
		fmt.Println("No GPUs are currently reserved.")
		return nil
	}
	fmt.Println()

	fmt.Printf("%-10s %-15s %-12s %-6s %-8s %s\n", "ID", "User", "GPUs", "Type", "Running", "Limit / Note")
	fmt.Printf("%-10s %-15s %-12s %-6s %-8s %s\n", "--", "----", "----", "----", "-------", "----")

	for _, task := range tasks {
		id := task.TaskID
		if id == "" {
			id = "-"
		}
		fmt.Printf("%-10s %-15s %-12s %-6s %-8s %s\n",
			id,
			truncateString(task.User, 15),
			truncateString(formatGPUList(task.GPUs), 12),
			task.Type,
			utils.FormatDuration(task.Duration()),
			formatLimit(task.RuntimeSeconds)+" / "+truncateString(task.Note, 30))
	}

	return nil
}

func printQueueTable(status *types.QueueStatus) error {
	fmt.Println("Scheduling:", status.Policy)
	if status.TotalWaiting == 0 {
		fmt.Println("GPU Reservation Queue")
		fmt.Println("=====================")
		fmt.Println("No entries waiting in queue.")
		return nil
	}

	fmt.Println("GPU Reservation Queue")
	fmt.Println("=====================")
	fmt.Println()

	// Print header
	fmt.Printf("%-4s %-10s %-15s %-15s %-12s %s\n",
		"Rank", "ID", "User", "Requested", "Allocated", "Class / Limit / Waiting")
	fmt.Printf("%-4s %-10s %-15s %-15s %-12s %s\n",
		"---", "--", "----", "---------", "---------", "-------")

	// Print entries
	now := time.Now()
	for i, entry := range status.Entries {
		waitTime := now.Sub(entry.EnqueueTime.ToTime())
		requested := fmt.Sprintf("%d GPUs", entry.GetRequestedGPUCount())
		if len(entry.RequestedIDs) > 0 {
			requested = fmt.Sprintf("IDs: %v", entry.RequestedIDs)
		}
		allocated := fmt.Sprintf("%d/%d", len(entry.AllocatedGPUs), entry.GetRequestedGPUCount())

		fmt.Printf("%-4d %-10s %-15s %-15s %-12s %s\n",
			i+1,
			entry.ShortID(),
			truncateString(entry.User, 15),
			truncateString(requested, 15),
			allocated,
			fmt.Sprintf("%s / %s / %s", entry.Class, formatLimit(entry.RuntimeSeconds), utils.FormatDuration(waitTime)))
	}

	fmt.Println()
	fmt.Printf("Total: %d entries waiting for %d GPUs (%d partially allocated)\n",
		status.TotalWaiting,
		status.TotalGPUsRequested-status.TotalGPUsAllocated,
		status.TotalGPUsAllocated)

	return nil
}

func truncateString(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen-3] + "..."
}

func formatLimit(s int64) string {
	if s <= 0 {
		return "-"
	}
	return (time.Duration(s) * time.Second).String()
}
