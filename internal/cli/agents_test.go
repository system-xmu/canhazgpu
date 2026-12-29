package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAgentsCommandStructure(t *testing.T) {
	require.NotNil(t, agentsCmd)
	assert.Equal(t, "agents", agentsCmd.Use)
	assert.NotNil(t, agentsCmd.PersistentFlags().Lookup("client"))
	assert.NotNil(t, agentsCmd.PersistentFlags().Lookup("policy"))
	assert.NotNil(t, agentsCmd.PersistentFlags().Lookup("json"))

	subNames := map[string]bool{}
	for _, sub := range agentsCmd.Commands() {
		subNames[sub.Name()] = true
	}
	assert.True(t, subNames["check"])
	assert.True(t, subNames["install"])
	assert.True(t, subNames["uninstall"])
}

func TestAgentsCLIEndToEnd(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", filepath.Join(home, ".codex"))
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, ".claude"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))

	policyPath := filepath.Join(t.TempDir(), "AGENTS.md")
	require.NoError(t, os.WriteFile(policyPath, []byte("# Test CHG Policy\n"), 0o644))

	// Reset package-level flag state after test
	t.Cleanup(func() {
		agentsClients = nil
		agentsPolicy = ""
		agentsJSON = false
		agentsAll = false
		agentsDryRun = false
	})

	// Install for codex and claude with JSON output
	agentsClients = []string{"codex", "claude"}
	agentsPolicy = policyPath
	agentsJSON = true
	agentsAll = false
	agentsDryRun = false

	var buf bytes.Buffer
	agentsInstallCmd.SetOut(&buf)
	require.NoError(t, runAgentsInstall(agentsInstallCmd, nil))

	var out agentsOutput
	require.NoError(t, json.Unmarshal(buf.Bytes(), &out))
	assert.Equal(t, policyPath, out.Policy)
	require.Len(t, out.Clients, 2)
	assert.Equal(t, "installed", string(out.Clients[0].Action))
	assert.Equal(t, "installed", string(out.Clients[1].Action))

	// Status should now report both configured
	buf.Reset()
	agentsCmd.SetOut(&buf)
	require.NoError(t, runAgentsStatus(agentsCmd, nil))

	var statusOut agentsOutput
	require.NoError(t, json.Unmarshal(buf.Bytes(), &statusOut))
	require.Len(t, statusOut.Clients, 2)
	assert.Equal(t, "configured", string(statusOut.Clients[0].State))
	assert.Equal(t, "configured", string(statusOut.Clients[1].State))

	// Uninstall cleans them back up
	buf.Reset()
	agentsUninstallCmd.SetOut(&buf)
	require.NoError(t, runAgentsUninstall(agentsUninstallCmd, nil))

	var uninstallOut agentsOutput
	require.NoError(t, json.Unmarshal(buf.Bytes(), &uninstallOut))
	require.Len(t, uninstallOut.Clients, 2)
	assert.Equal(t, "removed", string(uninstallOut.Clients[0].Action))
	assert.Equal(t, "removed", string(uninstallOut.Clients[1].Action))
}
