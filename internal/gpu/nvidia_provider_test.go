package gpu

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseNVIDIASMIQueryXML(t *testing.T) {
	data := []byte(`<?xml version="1.0" ?>
<nvidia_smi_log>
  <gpu>
    <product_name>NVIDIA A100 80GB PCIe</product_name>
    <uuid>GPU-00000000-0000-0000-0000-000000000000</uuid>
    <minor_number>0</minor_number>
    <fb_memory_usage><used>1024 MiB</used></fb_memory_usage>
    <utilization><gpu_util>42 %</gpu_util></utilization>
    <processes>
      <process_info>
        <pid>999999999</pid>
        <type>C</type>
        <process_name>python3</process_name>
        <used_memory>768 MiB</used_memory>
      </process_info>
      <process_info>
        <pid>999999998</pid>
        <type>G</type>
        <process_name>Xorg</process_name>
        <used_memory>256 MiB</used_memory>
      </process_info>
    </processes>
  </gpu>
  <gpu>
    <product_name>NVIDIA A800 80GB PCIe</product_name>
    <uuid>GPU-11111111-1111-1111-1111-111111111111</uuid>
    <minor_number>1</minor_number>
    <fb_memory_usage><used>0 MiB</used></fb_memory_usage>
    <utilization><gpu_util>N/A</gpu_util></utilization>
    <processes></processes>
  </gpu>
</nvidia_smi_log>`)

	usage, err := parseNVIDIASMIQueryXML(data)
	require.NoError(t, err)
	require.Len(t, usage, 2)

	assert.Equal(t, 0, usage[0].GPUID)
	assert.Equal(t, "A100 80GB PCIe", usage[0].Model)
	assert.Equal(t, 1024, usage[0].MemoryMB)
	assert.Equal(t, 42, usage[0].UtilizationPercent)
	require.Len(t, usage[0].Processes, 1, "graphics-only processes must remain excluded")
	assert.Equal(t, 999999999, usage[0].Processes[0].PID)
	assert.Equal(t, "python3", usage[0].Processes[0].ProcessName)
	assert.Equal(t, "unknown", usage[0].Processes[0].User)
	assert.Equal(t, 768, usage[0].Processes[0].MemoryMB)
	assert.True(t, usage[0].Users["unknown"])

	assert.Equal(t, 1, usage[1].GPUID)
	assert.Equal(t, "A800 80GB PCIe", usage[1].Model)
	assert.Equal(t, 0, usage[1].MemoryMB)
	assert.Equal(t, 0, usage[1].UtilizationPercent)
	assert.Empty(t, usage[1].Processes)
}

func TestParseNVIDIASMIQueryXMLRejectsInvalidMinorNumber(t *testing.T) {
	_, err := parseNVIDIASMIQueryXML([]byte(`<nvidia_smi_log><gpu><minor_number>N/A</minor_number></gpu></nvidia_smi_log>`))
	require.ErrorContains(t, err, "invalid GPU minor number")
}
