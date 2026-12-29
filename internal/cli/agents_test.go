package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mattn/go-runewidth"
	"github.com/russellb/canhazgpu/internal/agents"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAgentsCommandStructure(t *testing.T) {
	require.NotNil(t, agentsCmd)
	assert.Equal(t, "agents", agentsCmd.Use)
	assert.NotNil(t, agentsCmd.PersistentFlags().Lookup("client"))
	assert.NotNil(t, agentsCmd.PersistentFlags().Lookup("policy"))
	assert.NotNil(t, agentsCmd.PersistentFlags().Lookup("json"))
	assert.NotNil(t, agentsInstallCmd.Flags().Lookup("yes"))
	assert.NotNil(t, agentsInstallCmd.Flags().Lookup("all"))
	assert.NotNil(t, agentsUninstallCmd.Flags().Lookup("yes"))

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

	t.Cleanup(func() {
		agentsClients = nil
		agentsPolicy = ""
		agentsJSON = false
		agentsAll = false
		agentsDryRun = false
		agentsYes = false
	})

	agentsClients = []string{"codex", "claude"}
	agentsPolicy = policyPath
	agentsJSON = true
	agentsAll = false
	agentsDryRun = false
	agentsYes = false

	var buf bytes.Buffer
	agentsInstallCmd.SetOut(&buf)
	require.NoError(t, runAgentsInstall(agentsInstallCmd, nil))

	var out agentsOutput
	require.NoError(t, json.Unmarshal(buf.Bytes(), &out))
	assert.Equal(t, policyPath, out.Policy)
	require.Len(t, out.Clients, 2)
	assert.Equal(t, "installed", string(out.Clients[0].Action))
	assert.Equal(t, "installed", string(out.Clients[1].Action))

	buf.Reset()
	agentsCmd.SetOut(&buf)
	require.NoError(t, runAgentsStatus(agentsCmd, nil))

	var statusOut agentsOutput
	require.NoError(t, json.Unmarshal(buf.Bytes(), &statusOut))
	require.Len(t, statusOut.Clients, 2)
	assert.Equal(t, "configured", string(statusOut.Clients[0].State))
	assert.Equal(t, "configured", string(statusOut.Clients[1].State))

	buf.Reset()
	agentsUninstallCmd.SetOut(&buf)
	require.NoError(t, runAgentsUninstall(agentsUninstallCmd, nil))

	var uninstallOut agentsOutput
	require.NoError(t, json.Unmarshal(buf.Bytes(), &uninstallOut))
	require.Len(t, uninstallOut.Clients, 2)
	assert.Equal(t, "removed", string(uninstallOut.Clients[0].Action))
	assert.Equal(t, "removed", string(uninstallOut.Clients[1].Action))
}

func TestMultiSelectModelNavigationToggleAndConfirm(t *testing.T) {
	items := []pickerItem{
		{ID: "codex", Label: "Codex CLI", Badge: "outdated", Hint: "~/.codex/AGENTS.md", Selected: true, DefaultSelected: true},
		{ID: "claude", Label: "Claude Code", Badge: "not-configured", Hint: "~/.claude/CLAUDE.md", Selected: true, DefaultSelected: true},
		{ID: "opencode", Label: "OpenCode", Badge: "not-detected", Hint: "~/.config/opencode/AGENTS.md", Selected: false, DefaultSelected: false},
	}

	m := newMultiSelectModel("Select agents to configure", "Policy: /usr/local/share/canhazgpu/AGENTS.md", items, 100, false)
	assert.Equal(t, 0, m.Cursor)
	assert.Equal(t, []string{"codex", "claude"}, m.selectedIDs())

	// Wrap upward from index 0 -> index 2
	assert.False(t, m.handleKey(keyUp))
	assert.Equal(t, 2, m.Cursor)

	// Toggle opencode on
	assert.False(t, m.handleKey(keySpace))
	assert.Equal(t, []string{"codex", "claude", "opencode"}, m.selectedIDs())

	// Toggle all -> since all 3 are selected, deselects all
	assert.False(t, m.handleKey(keyToggleAll))
	assert.Empty(t, m.selectedIDs())

	// Enter with 0 selected shows warning and does not finish
	assert.False(t, m.handleKey(keyEnter))
	assert.False(t, m.Done)
	assert.Contains(t, m.Warning, "Select at least one CLI")

	// Reset to default restores detected items
	assert.False(t, m.handleKey(keyResetDefault))
	assert.Equal(t, []string{"codex", "claude"}, m.selectedIDs())
	assert.Empty(t, m.Warning)

	// Toggle all -> selects all 3
	assert.False(t, m.handleKey(keyToggleAll))
	assert.Equal(t, []string{"codex", "claude", "opencode"}, m.selectedIDs())

	// Move home & deselect codex
	assert.False(t, m.handleKey(keyHome))
	assert.Equal(t, 0, m.Cursor)
	assert.False(t, m.handleKey(keySpace))
	assert.Equal(t, []string{"claude", "opencode"}, m.selectedIDs())

	// Confirm finishes cleanly
	assert.True(t, m.handleKey(keyEnter))
	assert.True(t, m.Done)
	assert.False(t, m.Cancelled)

	summary := strings.Join(m.renderLines(), "\n")
	assert.Contains(t, summary, "Claude Code, OpenCode")
}

func TestMultiSelectModelCancelAndWidthTruncation(t *testing.T) {
	items := []pickerItem{
		{ID: "antigravity", Label: "Antigravity", Badge: "not-configured", Hint: "~/.gemini/config/plugins/canhazgpu/rules/AGENTS.md", Selected: true, DefaultSelected: true},
	}

	m := newMultiSelectModel("Select agents to configure", "Policy: /usr/local/share/canhazgpu/AGENTS.md", items, 50, false)
	for _, line := range m.renderLines() {
		assert.LessOrEqual(t, runewidth.StringWidth(line), 49, "rendered line should fit terminal width: %q", line)
	}

	assert.True(t, m.handleKey(keyCancel))
	assert.True(t, m.Done)
	assert.True(t, m.Cancelled)
	assert.Contains(t, strings.Join(m.renderLines(), "\n"), "Cancelled.")
}

func TestBuildPickerItemsAndShortenHomePath(t *testing.T) {
	assert.Equal(t, "~/.codex/AGENTS.md", shortenHomePath("/home/alice/.codex/AGENTS.md", "/home/alice"))
	assert.Equal(t, "/etc/foo", shortenHomePath("/etc/foo", "/home/alice"))

	statuses := []agents.Result{
		{Client: "codex", DisplayName: "Codex CLI", Detected: true, State: agents.StateOutdated, Paths: []string{"/home/alice/.codex/AGENTS.md", "/home/alice/.codex/AGENTS.override.md"}},
		{Client: "claude", DisplayName: "Claude Code", Detected: true, State: agents.StateConfigured, Paths: []string{"/home/alice/.claude/CLAUDE.md"}},
		{Client: "opencode", DisplayName: "OpenCode", Detected: false, State: agents.StateNotDetected, Paths: []string{"/home/alice/.config/opencode/AGENTS.md"}},
	}

	installItems := buildInstallPickerItems(statuses, "/home/alice")
	require.Len(t, installItems, 3)
	assert.True(t, installItems[0].Selected)
	assert.Equal(t, "~/.codex/AGENTS.md (+1)", installItems[0].Hint)
	assert.True(t, installItems[1].Selected)
	assert.False(t, installItems[2].Selected)

	uninstallItems := buildUninstallPickerItems(statuses, "/home/alice")
	require.Len(t, uninstallItems, 2)
	assert.Equal(t, "codex", uninstallItems[0].ID)
	assert.Equal(t, "claude", uninstallItems[1].ID)
}
