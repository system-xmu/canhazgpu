package gpu

import (
	"context"
	"encoding/xml"
	"fmt"
	"os/exec"
	"strconv"
	"strings"

	"github.com/russellb/canhazgpu/internal/types"
)

// NVIDIAProvider implements the GPUProvider interface for NVIDIA GPUs using nvidia-smi
type NVIDIAProvider struct{}

// NewNVIDIAProvider creates a new NVIDIA GPU provider
func NewNVIDIAProvider() *NVIDIAProvider {
	return &NVIDIAProvider{}
}

// Name returns the name of the provider
func (n *NVIDIAProvider) Name() string {
	return "nvidia"
}

// IsAvailable checks if nvidia-smi is available on the system
func (n *NVIDIAProvider) IsAvailable() bool {
	cmd := exec.Command("nvidia-smi", "--help")
	err := cmd.Run()
	return err == nil
}

// DetectGPUUsage queries NVIDIA GPU usage with one detailed nvidia-smi query.
func (n *NVIDIAProvider) DetectGPUUsage(ctx context.Context) (map[int]*types.GPUUsage, error) {
	cmd := exec.CommandContext(ctx, "nvidia-smi", "-q", "-x")
	output, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("nvidia-smi detailed query failed: %w", err)
	}

	usage, err := parseNVIDIASMIQueryXML(output)
	if err != nil {
		return nil, fmt.Errorf("failed to parse NVIDIA GPU status: %w", err)
	}

	return usage, nil
}

// GetGPUCount returns the number of NVIDIA GPUs on the system
func (n *NVIDIAProvider) GetGPUCount(ctx context.Context) (int, error) {
	cmd := exec.CommandContext(ctx, "nvidia-smi", "-L")
	output, err := cmd.Output()
	if err != nil {
		return 0, fmt.Errorf("nvidia-smi -L failed: %v", err)
	}

	// Count the number of lines that start with "GPU"
	lines := strings.Split(string(output), "\n")
	count := 0
	for _, line := range lines {
		if strings.HasPrefix(line, "GPU ") {
			count++
		}
	}

	return count, nil
}

type nvidiaSMIQueryXML struct {
	GPUs []nvidiaGPUXML `xml:"gpu"`
}

type nvidiaGPUXML struct {
	ProductName   string `xml:"product_name"`
	MinorNumber   string `xml:"minor_number"`
	FBMemoryUsage struct {
		Used string `xml:"used"`
	} `xml:"fb_memory_usage"`
	Utilization struct {
		GPU string `xml:"gpu_util"`
	} `xml:"utilization"`
	Processes struct {
		Entries []nvidiaProcessXML `xml:"process_info"`
	} `xml:"processes"`
}

type nvidiaProcessXML struct {
	PID         string `xml:"pid"`
	Type        string `xml:"type"`
	ProcessName string `xml:"process_name"`
	UsedMemory  string `xml:"used_memory"`
}

// parseNVIDIASMIQueryXML extracts the fields canhazgpu needs from
// "nvidia-smi -q -x". The detailed query gives card and process information in
// one driver request, unlike the two CSV query modes.
func parseNVIDIASMIQueryXML(data []byte) (map[int]*types.GPUUsage, error) {
	var query nvidiaSMIQueryXML
	if err := xml.Unmarshal(data, &query); err != nil {
		return nil, err
	}

	usage := make(map[int]*types.GPUUsage, len(query.GPUs))
	for _, gpu := range query.GPUs {
		gpuID, err := parseNVIDIASMIInteger(gpu.MinorNumber)
		if err != nil {
			return nil, fmt.Errorf("invalid GPU minor number %q: %w", gpu.MinorNumber, err)
		}

		gpuUsage := &types.GPUUsage{
			GPUID:              gpuID,
			MemoryMB:           parseNVIDIASMIValue(gpu.FBMemoryUsage.Used),
			UtilizationPercent: parseNVIDIASMIValue(gpu.Utilization.GPU),
			Processes:          []types.GPUProcessInfo{},
			Users:              make(map[string]bool),
			Provider:           "NVIDIA",
			Model:              strings.TrimPrefix(strings.TrimSpace(gpu.ProductName), "NVIDIA "),
		}

		for _, process := range gpu.Processes.Entries {
			if !isNVIDIAComputeProcess(process.Type) {
				continue
			}

			pid, err := parseNVIDIASMIInteger(process.PID)
			if err != nil {
				continue
			}

			user, err := getProcessOwner(pid)
			if err != nil {
				user = "unknown"
			}

			procInfo := types.GPUProcessInfo{
				PID:            pid,
				ProcessName:    strings.TrimSpace(process.ProcessName),
				User:           user,
				MemoryMB:       parseNVIDIASMIValue(process.UsedMemory),
				ElapsedSeconds: getProcessElapsedSeconds(pid),
			}
			gpuUsage.Processes = append(gpuUsage.Processes, procInfo)
			gpuUsage.Users[user] = true
		}

		usage[gpuID] = gpuUsage
	}

	return usage, nil
}

func isNVIDIAComputeProcess(processType string) bool {
	return strings.Contains(strings.ToUpper(strings.TrimSpace(processType)), "C")
}

func parseNVIDIASMIValue(value string) int {
	parsed, err := parseNVIDIASMIInteger(value)
	if err != nil {
		return 0
	}
	return parsed
}

func parseNVIDIASMIInteger(value string) (int, error) {
	fields := strings.Fields(strings.TrimSpace(value))
	if len(fields) == 0 {
		return 0, fmt.Errorf("missing value")
	}
	return strconv.Atoi(fields[0])
}
