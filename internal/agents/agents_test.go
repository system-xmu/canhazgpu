package agents

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newTestEnv(t *testing.T, binaries map[string]bool, envs map[string]string) (Env, string) {
	t.Helper()
	home := t.TempDir()
	policyDir := filepath.Join(t.TempDir(), "share", "canhazgpu")
	require.NoError(t, os.MkdirAll(policyDir, 0o755))
	policyPath := filepath.Join(policyDir, "AGENTS.md")
	require.NoError(t, os.WriteFile(policyPath, []byte("# canhazgpu GPU Policy\n\nAlways reserve GPUs.\n"), 0o644))

	env := Env{
		HomeDir: home,
		LookupEnv: func(k string) (string, bool) {
			if envs == nil {
				return "", false
			}
			v, ok := envs[k]
			return v, ok
		},
		LookPath: func(name string) (string, error) {
			if binaries != nil && binaries[name] {
				return "/usr/local/bin/" + name, nil
			}
			return "", os.ErrNotExist
		},
		Executable: func() (string, error) {
			return filepath.Join(filepath.Dir(filepath.Dir(policyDir)), "bin", "canhazgpu"), nil
		},
	}
	return env, policyPath
}

func TestResolveClients(t *testing.T) {
	all, err := ResolveClients(nil)
	require.NoError(t, err)
	assert.Len(t, all, 6)

	resolved, err := ResolveClients([]string{"codex,claude-code", "agy", "codex-cli"})
	require.NoError(t, err)
	require.Len(t, resolved, 3)
	assert.Equal(t, "codex", resolved[0].ID)
	assert.Equal(t, "claude", resolved[1].ID)
	assert.Equal(t, "antigravity", resolved[2].ID)

	_, err = ResolveClients([]string{"nonexistent"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unknown agent client")
}

func TestResolvePolicyPath(t *testing.T) {
	prefix := t.TempDir()
	policyPath := filepath.Join(prefix, "share", "canhazgpu", "AGENTS.md")
	require.NoError(t, os.MkdirAll(filepath.Dir(policyPath), 0o755))
	require.NoError(t, os.WriteFile(policyPath, []byte("policy\n"), 0o644))

	// <prefix>/lib/canhazgpu/canhazgpu -> <prefix>/share/canhazgpu/AGENTS.md
	env := Env{
		HomeDir: t.TempDir(),
		Executable: func() (string, error) {
			return filepath.Join(prefix, "lib", "canhazgpu", "canhazgpu"), nil
		},
	}
	got, err := ResolvePolicyPath("", env)
	require.NoError(t, err)
	assert.Equal(t, policyPath, got)

	// Explicit override
	custom := filepath.Join(t.TempDir(), "custom.md")
	require.NoError(t, os.WriteFile(custom, []byte("custom\n"), 0o644))
	got, err = ResolvePolicyPath(custom, env)
	require.NoError(t, err)
	assert.Equal(t, custom, got)

	// Missing explicit file errors clearly
	_, err = ResolvePolicyPath(filepath.Join(t.TempDir(), "missing.md"), env)
	require.Error(t, err)
}

func TestInstallAutoDetectAndAll(t *testing.T) {
	env, policyPath := newTestEnv(t, map[string]bool{"claude": true}, nil)
	// Create ~/.codex and ~/.gemini/config (Antigravity only, NOT Gemini CLI)
	require.NoError(t, os.MkdirAll(filepath.Join(env.HomeDir, ".codex"), 0o700))
	require.NoError(t, os.MkdirAll(filepath.Join(env.HomeDir, ".gemini", "config"), 0o700))

	gotPolicy, results, err := Install(env, Options{})
	require.NoError(t, err)
	assert.Equal(t, policyPath, gotPolicy)

	byID := map[string]Result{}
	for _, r := range results {
		byID[r.Client] = r
	}
	assert.Equal(t, ActionInstalled, byID["codex"].Action)
	assert.Equal(t, ActionInstalled, byID["claude"].Action)
	assert.Equal(t, ActionInstalled, byID["antigravity"].Action)
	assert.Equal(t, ActionSkipped, byID["opencode"].Action)
	assert.Equal(t, ActionSkipped, byID["gemini"].Action)
	assert.Equal(t, ActionSkipped, byID["copilot"].Action)

	// Re-running is idempotent
	_, results2, err := Install(env, Options{})
	require.NoError(t, err)
	for _, r := range results2 {
		if r.Client == "codex" || r.Client == "claude" || r.Client == "antigravity" {
			assert.Equal(t, ActionUnchanged, r.Action, "client %s should be unchanged", r.Client)
		}
	}

	// --all configures the remaining clients too
	_, resultsAll, err := Install(env, Options{All: true})
	require.NoError(t, err)
	for _, r := range resultsAll {
		assert.Equal(t, StateConfigured, r.State, "client %s should be configured", r.Client)
	}
}

func TestCodexLegacyMigrationOverrideAndPermissions(t *testing.T) {
	env, policyPath := newTestEnv(t, nil, nil)
	codexHome := filepath.Join(env.HomeDir, ".codex")
	require.NoError(t, os.MkdirAll(codexHome, 0o700))

	agentsFile := filepath.Join(codexHome, "AGENTS.md")
	initial := "\n@" + policyPath + "\n\nKeep commits conventional.\n"
	require.NoError(t, os.WriteFile(agentsFile, []byte(initial), 0o600))

	overrideFile := filepath.Join(codexHome, "AGENTS.override.md")
	require.NoError(t, os.WriteFile(overrideFile, []byte("Personal override.\n"), 0o600))

	// Status should flag legacy @import as outdated for Codex
	_, statuses, err := Status(env, Options{Clients: []string{"codex"}})
	require.NoError(t, err)
	require.Len(t, statuses, 1)
	assert.Equal(t, StateOutdated, statuses[0].State)
	assert.Contains(t, statuses[0].Detail, "legacy @import")

	// Install migrates AGENTS.md in-place and adds block to AGENTS.override.md
	_, installed, err := Install(env, Options{Clients: []string{"codex"}})
	require.NoError(t, err)
	require.Len(t, installed, 1)
	assert.Equal(t, ActionUpdated, installed[0].Action)

	gotMain, err := os.ReadFile(agentsFile)
	require.NoError(t, err)
	assert.NotContains(t, string(gotMain), "\n@"+policyPath+"\n")
	assert.Contains(t, string(gotMain), "<!-- canhazgpu:begin source="+policyPath+" -->")
	assert.Contains(t, string(gotMain), "Always reserve GPUs.")
	assert.Contains(t, string(gotMain), "Keep commits conventional.")

	// Existing 0600 permissions preserved
	fi, err := os.Stat(agentsFile)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), fi.Mode().Perm())

	gotOverride, err := os.ReadFile(overrideFile)
	require.NoError(t, err)
	assert.Contains(t, string(gotOverride), "Personal override.")
	assert.Contains(t, string(gotOverride), "Always reserve GPUs.")

	// Update policy file -> status reports outdated -> install updates cleanly
	require.NoError(t, os.WriteFile(policyPath, []byte("# canhazgpu GPU Policy\n\nUpdated policy text.\n"), 0o644))
	_, statuses2, err := Status(env, Options{Clients: []string{"codex"}})
	require.NoError(t, err)
	assert.Equal(t, StateOutdated, statuses2[0].State)

	_, updated, err := Install(env, Options{Clients: []string{"codex"}})
	require.NoError(t, err)
	assert.Equal(t, ActionUpdated, updated[0].Action)

	gotMain2, err := os.ReadFile(agentsFile)
	require.NoError(t, err)
	assert.Contains(t, string(gotMain2), "Updated policy text.")
	assert.NotContains(t, string(gotMain2), "Always reserve GPUs.")
	assert.Contains(t, string(gotMain2), "Keep commits conventional.")

	// Uninstall preserves user rules in both files
	uninstalled, err := Uninstall(env, Options{Clients: []string{"codex"}})
	require.NoError(t, err)
	assert.Equal(t, ActionRemoved, uninstalled[0].Action)

	gotMainAfter, err := os.ReadFile(agentsFile)
	require.NoError(t, err)
	assert.Equal(t, "Keep commits conventional.\n", string(gotMainAfter))

	gotOverrideAfter, err := os.ReadFile(overrideFile)
	require.NoError(t, err)
	assert.Equal(t, "Personal override.\n", string(gotOverrideAfter))
}

func TestClaudeImportPreservesUserContentAndUninstalls(t *testing.T) {
	env, policyPath := newTestEnv(t, map[string]bool{"claude": true}, nil)
	claudeFile := filepath.Join(env.HomeDir, ".claude", "CLAUDE.md")
	require.NoError(t, os.MkdirAll(filepath.Dir(claudeFile), 0o700))
	require.NoError(t, os.WriteFile(claudeFile, []byte("@RTK.md\n"), 0o644))

	_, res, err := Install(env, Options{Clients: []string{"claude"}})
	require.NoError(t, err)
	assert.Equal(t, ActionInstalled, res[0].Action)

	content, err := os.ReadFile(claudeFile)
	require.NoError(t, err)
	assert.Equal(t, "@RTK.md\n\n@"+policyPath+"\n", string(content))

	// Uninstall restores @RTK.md cleanly
	unres, err := Uninstall(env, Options{Clients: []string{"claude"}})
	require.NoError(t, err)
	assert.Equal(t, ActionRemoved, unres[0].Action)

	after, err := os.ReadFile(claudeFile)
	require.NoError(t, err)
	assert.Equal(t, "@RTK.md\n", string(after))
}

func TestAntigravityPluginLifecycle(t *testing.T) {
	env, policyPath := newTestEnv(t, map[string]bool{"agy": true}, nil)
	pluginDir := filepath.Join(env.HomeDir, ".gemini", "config", "plugins", "canhazgpu")
	manifestPath := filepath.Join(pluginDir, "plugin.json")
	rulePath := filepath.Join(pluginDir, "rules", "AGENTS.md")

	_, res, err := Install(env, Options{Clients: []string{"antigravity"}})
	require.NoError(t, err)
	assert.Equal(t, ActionInstalled, res[0].Action)

	manifestBytes, err := os.ReadFile(manifestPath)
	require.NoError(t, err)
	assert.Contains(t, string(manifestBytes), `"name": "canhazgpu"`)

	ruleBytes, err := os.ReadFile(rulePath)
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(string(ruleBytes), "---\ntrigger: always_on\n---\n"))
	assert.Contains(t, string(ruleBytes), "Always reserve GPUs.")

	// Policy update triggers outdated + updated
	require.NoError(t, os.WriteFile(policyPath, []byte("# Policy v2\n"), 0o644))
	_, st, err := Status(env, Options{Clients: []string{"agy"}})
	require.NoError(t, err)
	assert.Equal(t, StateOutdated, st[0].State)

	_, upd, err := Install(env, Options{Clients: []string{"agy"}})
	require.NoError(t, err)
	assert.Equal(t, ActionUpdated, upd[0].Action)

	// Uninstall removes files and empty plugin directory
	unres, err := Uninstall(env, Options{Clients: []string{"agy"}})
	require.NoError(t, err)
	assert.Equal(t, ActionRemoved, unres[0].Action)
	assert.NoFileExists(t, manifestPath)
	assert.NoFileExists(t, rulePath)
	assert.NoDirExists(t, pluginDir)
}

func TestDryRunMakesNoChanges(t *testing.T) {
	env, _ := newTestEnv(t, nil, nil)
	_, res, err := Install(env, Options{All: true, DryRun: true})
	require.NoError(t, err)
	for _, r := range res {
		assert.Equal(t, ActionInstalled, r.Action)
		for _, p := range r.Paths {
			assert.NoFileExists(t, p)
		}
	}
}

func TestSymlinkHandling(t *testing.T) {
	env, policyPath := newTestEnv(t, nil, nil)

	// Case 1: Symlink directly to policy file is treated as configured and not overwritten.
	opencodeFile := filepath.Join(env.HomeDir, ".config", "opencode", "AGENTS.md")
	require.NoError(t, os.MkdirAll(filepath.Dir(opencodeFile), 0o755))
	require.NoError(t, os.Symlink(policyPath, opencodeFile))

	_, st, err := Status(env, Options{Clients: []string{"opencode"}})
	require.NoError(t, err)
	assert.Equal(t, StateConfigured, st[0].State)
	assert.Contains(t, st[0].Detail, "symlink")

	_, inst, err := Install(env, Options{Clients: []string{"opencode"}})
	require.NoError(t, err)
	assert.Equal(t, ActionUnchanged, inst[0].Action)

	// Case 2: Symlink to a dotfiles file preserves the symlink across install & uninstall.
	dotfilesTarget := filepath.Join(t.TempDir(), "copilot.md")
	require.NoError(t, os.WriteFile(dotfilesTarget, []byte("My dotfiles rules.\n"), 0o644))
	copilotFile := filepath.Join(env.HomeDir, ".copilot", "copilot-instructions.md")
	require.NoError(t, os.MkdirAll(filepath.Dir(copilotFile), 0o755))
	require.NoError(t, os.Symlink(dotfilesTarget, copilotFile))

	_, inst2, err := Install(env, Options{Clients: []string{"copilot"}})
	require.NoError(t, err)
	assert.Equal(t, ActionInstalled, inst2[0].Action)

	fi, err := os.Lstat(copilotFile)
	require.NoError(t, err)
	assert.NotZero(t, fi.Mode()&os.ModeSymlink, "dotfiles symlink should remain a symlink")

	dotContent, err := os.ReadFile(dotfilesTarget)
	require.NoError(t, err)
	assert.Contains(t, string(dotContent), "My dotfiles rules.")
	assert.Contains(t, string(dotContent), "Always reserve GPUs.")
}

func TestMalformedMarkersReturnError(t *testing.T) {
	env, _ := newTestEnv(t, nil, nil)
	codexFile := filepath.Join(env.HomeDir, ".codex", "AGENTS.md")
	require.NoError(t, os.MkdirAll(filepath.Dir(codexFile), 0o755))
	require.NoError(t, os.WriteFile(codexFile, []byte("<!-- canhazgpu:begin -->\nbroken\n"), 0o644))

	_, _, err := Install(env, Options{Clients: []string{"codex"}})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "missing end marker")
}
