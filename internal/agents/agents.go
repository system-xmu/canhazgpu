package agents

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

const (
	blockBeginPrefix = "<!-- canhazgpu:begin"
	blockEndMarker   = "<!-- canhazgpu:end -->"
	policyRelSuffix  = "/share/canhazgpu/AGENTS.md"
)

// Mode describes how a client loads the shared GPU policy.
type Mode string

const (
	ModeImport Mode = "import" // CLI natively expands @<path> import lines
	ModeBlock  Mode = "block"  // CLI reads markdown literally; embed a managed block
	ModePlugin Mode = "plugin" // Antigravity global plugin with always_on rule
)

// State describes the current configuration status of a client.
type State string

const (
	StateConfigured    State = "configured"
	StateOutdated      State = "outdated"
	StateNotConfigured State = "not-configured"
	StateNotDetected   State = "not-detected"
)

// Action describes what an install or uninstall operation did for a client.
type Action string

const (
	ActionInstalled Action = "installed"
	ActionUpdated   Action = "updated"
	ActionUnchanged Action = "unchanged"
	ActionRemoved   Action = "removed"
	ActionSkipped   Action = "skipped"
)

// Env abstracts host environment lookups for testing.
type Env struct {
	HomeDir    string
	LookupEnv  func(string) (string, bool)
	LookPath   func(string) (string, error)
	Executable func() (string, error)
}

// DefaultEnv returns an Env backed by the current OS process.
func DefaultEnv() (Env, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return Env{}, fmt.Errorf("failed to determine home directory: %w", err)
	}
	return Env{
		HomeDir:    home,
		LookupEnv:  os.LookupEnv,
		LookPath:   exec.LookPath,
		Executable: os.Executable,
	}, nil
}

func (e Env) envOr(key, fallback string) string {
	if e.LookupEnv != nil {
		if v, ok := e.LookupEnv(key); ok && strings.TrimSpace(v) != "" {
			return v
		}
	}
	return fallback
}

func (e Env) hasBinary(names ...string) bool {
	if e.LookPath == nil {
		return false
	}
	for _, name := range names {
		if _, err := e.LookPath(name); err == nil {
			return true
		}
	}
	return false
}

// Client describes one supported AI coding CLI.
type Client struct {
	ID          string
	Aliases     []string
	DisplayName string
	Mode        Mode

	detect  func(Env) bool
	targets func(Env) []string
}

// Result summarizes status or mutation for one client.
type Result struct {
	Client      string   `json:"client"`
	DisplayName string   `json:"display_name"`
	Mode        Mode     `json:"mode"`
	Detected    bool     `json:"detected"`
	State       State    `json:"state"`
	Action      Action   `json:"action,omitempty"`
	Paths       []string `json:"paths"`
	Detail      string   `json:"detail,omitempty"`
}

// Options controls install/uninstall selection and behavior.
type Options struct {
	Clients    []string
	All        bool
	DryRun     bool
	PolicyPath string
}

var allClients = []Client{
	{
		ID:          "codex",
		Aliases:     []string{"codex-cli"},
		DisplayName: "Codex CLI",
		Mode:        ModeBlock,
		detect: func(e Env) bool {
			dir := codexDir(e)
			return e.hasBinary("codex") || pathExists(dir)
		},
		targets: func(e Env) []string {
			dir := codexDir(e)
			paths := []string{filepath.Join(dir, "AGENTS.md")}
			override := filepath.Join(dir, "AGENTS.override.md")
			if fi, err := os.Stat(override); err == nil && !fi.IsDir() && fi.Size() > 0 {
				paths = append(paths, override)
			}
			return paths
		},
	},
	{
		ID:          "claude",
		Aliases:     []string{"claude-code"},
		DisplayName: "Claude Code",
		Mode:        ModeImport,
		detect: func(e Env) bool {
			dir := claudeDir(e)
			return e.hasBinary("claude") || pathExists(dir)
		},
		targets: func(e Env) []string {
			return []string{filepath.Join(claudeDir(e), "CLAUDE.md")}
		},
	},
	{
		ID:          "opencode",
		DisplayName: "OpenCode",
		Mode:        ModeBlock,
		detect: func(e Env) bool {
			dir := opencodeDir(e)
			return e.hasBinary("opencode") || pathExists(dir)
		},
		targets: func(e Env) []string {
			return []string{filepath.Join(opencodeDir(e), "AGENTS.md")}
		},
	},
	{
		ID:          "gemini",
		Aliases:     []string{"gemini-cli"},
		DisplayName: "Gemini CLI",
		Mode:        ModeImport,
		detect: func(e Env) bool {
			geminiDir := filepath.Join(e.HomeDir, ".gemini")
			return e.hasBinary("gemini") ||
				pathExists(filepath.Join(geminiDir, "GEMINI.md")) ||
				pathExists(filepath.Join(geminiDir, "settings.json"))
		},
		targets: func(e Env) []string {
			return []string{filepath.Join(e.HomeDir, ".gemini", "GEMINI.md")}
		},
	},
	{
		ID:          "antigravity",
		Aliases:     []string{"agy"},
		DisplayName: "Antigravity",
		Mode:        ModePlugin,
		detect: func(e Env) bool {
			return e.hasBinary("agy", "antigravity") ||
				pathExists(filepath.Join(e.HomeDir, ".gemini", "antigravity-cli")) ||
				pathExists(filepath.Join(e.HomeDir, ".gemini", "config"))
		},
		targets: func(e Env) []string {
			return []string{filepath.Join(e.HomeDir, ".gemini", "config", "plugins", "canhazgpu", "rules", "AGENTS.md")}
		},
	},
	{
		ID:          "copilot",
		Aliases:     []string{"github-copilot"},
		DisplayName: "GitHub Copilot CLI",
		Mode:        ModeBlock,
		detect: func(e Env) bool {
			dir := filepath.Join(e.HomeDir, ".copilot")
			return e.hasBinary("copilot") || pathExists(dir)
		},
		targets: func(e Env) []string {
			return []string{filepath.Join(e.HomeDir, ".copilot", "copilot-instructions.md")}
		},
	},
}

func codexDir(e Env) string {
	return e.envOr("CODEX_HOME", filepath.Join(e.HomeDir, ".codex"))
}

func claudeDir(e Env) string {
	return e.envOr("CLAUDE_CONFIG_DIR", filepath.Join(e.HomeDir, ".claude"))
}

func opencodeDir(e Env) string {
	xdg := e.envOr("XDG_CONFIG_HOME", filepath.Join(e.HomeDir, ".config"))
	return filepath.Join(xdg, "opencode")
}

// SupportedClientIDs returns the canonical IDs of all supported agent CLIs.
func SupportedClientIDs() []string {
	ids := make([]string, len(allClients))
	for i, c := range allClients {
		ids[i] = c.ID
	}
	return ids
}

// ResolveClients normalizes and deduplicates user-supplied client names.
func ResolveClients(names []string) ([]Client, error) {
	if len(names) == 0 {
		out := make([]Client, len(allClients))
		copy(out, allClients)
		return out, nil
	}

	byKey := make(map[string]Client, len(allClients)*2)
	for _, c := range allClients {
		byKey[c.ID] = c
		for _, alias := range c.Aliases {
			byKey[alias] = c
		}
	}

	seen := make(map[string]bool)
	var resolved []Client
	for _, raw := range names {
		for _, part := range strings.Split(raw, ",") {
			key := strings.ToLower(strings.TrimSpace(part))
			if key == "" {
				continue
			}
			c, ok := byKey[key]
			if !ok {
				return nil, fmt.Errorf("unknown agent client %q (supported: %s)", part, strings.Join(SupportedClientIDs(), ", "))
			}
			if !seen[c.ID] {
				seen[c.ID] = true
				resolved = append(resolved, c)
			}
		}
	}
	if len(resolved) == 0 {
		return nil, fmt.Errorf("no valid agent clients specified (supported: %s)", strings.Join(SupportedClientIDs(), ", "))
	}
	return resolved, nil
}

// ResolvePolicyPath locates the installed canhazgpu AGENTS.md policy file.
func ResolvePolicyPath(explicit string, env Env) (string, error) {
	if strings.TrimSpace(explicit) != "" {
		abs, err := filepath.Abs(explicit)
		if err != nil {
			return "", fmt.Errorf("invalid policy path %q: %w", explicit, err)
		}
		if !isReadableFile(abs) {
			return "", fmt.Errorf("cannot read policy file: %s", abs)
		}
		return abs, nil
	}

	var candidates []string
	if env.Executable != nil {
		if exe, err := env.Executable(); err == nil && exe != "" {
			if realExe, err := filepath.EvalSymlinks(exe); err == nil {
				exe = realExe
			}
			exeDir := filepath.Dir(exe)
			candidates = append(candidates,
				filepath.Join(exeDir, "..", "share", "canhazgpu", "AGENTS.md"),
				filepath.Join(exeDir, "..", "..", "share", "canhazgpu", "AGENTS.md"),
			)
		}
	}
	candidates = append(candidates,
		"/usr/local/share/canhazgpu/AGENTS.md",
		"/opt/canhazgpu/share/canhazgpu/AGENTS.md",
	)

	seen := make(map[string]bool)
	var checked []string
	for _, c := range candidates {
		clean := filepath.Clean(c)
		if seen[clean] {
			continue
		}
		seen[clean] = true
		checked = append(checked, clean)
		if isReadableFile(clean) {
			return clean, nil
		}
	}

	return "", fmt.Errorf("could not find shared canhazgpu agent policy (checked: %s); pass --policy <path>", strings.Join(checked, ", "))
}

// Status inspects the current configuration state of selected (or all) clients.
func Status(env Env, opts Options) (string, []Result, error) {
	policyPath, err := ResolvePolicyPath(opts.PolicyPath, env)
	if err != nil {
		return "", nil, err
	}
	policyBytes, err := os.ReadFile(policyPath)
	if err != nil {
		return "", nil, fmt.Errorf("failed to read policy file %s: %w", policyPath, err)
	}
	policyText := strings.TrimSpace(string(policyBytes))

	clients, err := ResolveClients(opts.Clients)
	if err != nil {
		return "", nil, err
	}

	results := make([]Result, 0, len(clients))
	for _, c := range clients {
		res, err := inspectClient(env, c, policyPath, policyText)
		if err != nil {
			return "", nil, fmt.Errorf("%s: %w", c.ID, err)
		}
		results = append(results, res)
	}
	return policyPath, results, nil
}

// Install configures the selected (or auto-detected) clients to use the shared policy.
func Install(env Env, opts Options) (string, []Result, error) {
	policyPath, err := ResolvePolicyPath(opts.PolicyPath, env)
	if err != nil {
		return "", nil, err
	}
	policyBytes, err := os.ReadFile(policyPath)
	if err != nil {
		return "", nil, fmt.Errorf("failed to read policy file %s: %w", policyPath, err)
	}
	policyText := strings.TrimSpace(string(policyBytes))

	explicitSelection := len(opts.Clients) > 0
	clients, err := ResolveClients(opts.Clients)
	if err != nil {
		return "", nil, err
	}

	results := make([]Result, 0, len(clients))
	for _, c := range clients {
		detected := c.detect(env)
		if !explicitSelection && !opts.All && !detected {
			results = append(results, Result{
				Client:      c.ID,
				DisplayName: c.DisplayName,
				Mode:        c.Mode,
				Detected:    false,
				State:       StateNotDetected,
				Action:      ActionSkipped,
				Paths:       c.targets(env),
				Detail:      "not detected (use --all or --client " + c.ID + " to configure anyway)",
			})
			continue
		}

		res, err := installClient(env, c, detected, policyPath, policyText, opts.DryRun)
		if err != nil {
			return "", nil, fmt.Errorf("%s: %w", c.ID, err)
		}
		results = append(results, res)
	}
	return policyPath, results, nil
}

// Uninstall removes the canhazgpu policy from the selected (or all configured) clients.
func Uninstall(env Env, opts Options) ([]Result, error) {
	policyPath, _ := ResolvePolicyPath(opts.PolicyPath, env)
	if strings.TrimSpace(opts.PolicyPath) != "" {
		var err error
		policyPath, err = filepath.Abs(opts.PolicyPath)
		if err != nil {
			return nil, fmt.Errorf("invalid policy path %q: %w", opts.PolicyPath, err)
		}
	}

	clients, err := ResolveClients(opts.Clients)
	if err != nil {
		return nil, err
	}

	results := make([]Result, 0, len(clients))
	for _, c := range clients {
		res, err := uninstallClient(env, c, policyPath, opts.DryRun)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", c.ID, err)
		}
		results = append(results, res)
	}
	return results, nil
}

func inspectClient(env Env, c Client, policyPath, policyText string) (Result, error) {
	detected := c.detect(env)
	paths := c.targets(env)
	res := Result{
		Client:      c.ID,
		DisplayName: c.DisplayName,
		Mode:        c.Mode,
		Detected:    detected,
		Paths:       paths,
	}

	switch c.Mode {
	case ModeImport:
		state, detail, err := inspectImportFile(paths[0], policyPath)
		if err != nil {
			return res, err
		}
		if state == StateNotConfigured && !detected {
			state = StateNotDetected
		}
		res.State = state
		res.Detail = detail
		return res, nil

	case ModeBlock:
		var states []State
		var details []string
		for _, p := range paths {
			st, det, err := inspectBlockFile(p, policyPath, policyText)
			if err != nil {
				return res, err
			}
			states = append(states, st)
			if det != "" {
				if len(paths) > 1 {
					details = append(details, filepath.Base(p)+": "+det)
				} else {
					details = append(details, det)
				}
			}
		}
		res.State = aggregateStates(states, detected)
		res.Detail = strings.Join(details, "; ")
		return res, nil

	case ModePlugin:
		state, detail, err := inspectAntigravityPlugin(paths[0], policyPath, policyText)
		if err != nil {
			return res, err
		}
		if state == StateNotConfigured && !detected {
			state = StateNotDetected
		}
		res.State = state
		res.Detail = detail
		return res, nil
	}

	return res, fmt.Errorf("unsupported client mode: %s", c.Mode)
}

func installClient(env Env, c Client, detected bool, policyPath, policyText string, dryRun bool) (Result, error) {
	paths := c.targets(env)
	res := Result{
		Client:      c.ID,
		DisplayName: c.DisplayName,
		Mode:        c.Mode,
		Detected:    detected,
		Paths:       paths,
	}

	switch c.Mode {
	case ModeImport:
		action, detail, err := installImportFile(paths[0], policyPath, dryRun)
		if err != nil {
			return res, err
		}
		res.State = StateConfigured
		res.Action = action
		res.Detail = detail
		return res, nil

	case ModeBlock:
		overallAction := ActionUnchanged
		var details []string
		for _, p := range paths {
			act, det, err := installBlockFile(p, policyPath, policyText, dryRun)
			if err != nil {
				return res, err
			}
			overallAction = mergeInstallActions(overallAction, act)
			if det != "" {
				if len(paths) > 1 {
					details = append(details, filepath.Base(p)+": "+det)
				} else {
					details = append(details, det)
				}
			}
		}
		res.State = StateConfigured
		res.Action = overallAction
		res.Detail = strings.Join(details, "; ")
		return res, nil

	case ModePlugin:
		action, detail, err := installAntigravityPlugin(paths[0], policyPath, policyText, dryRun)
		if err != nil {
			return res, err
		}
		res.State = StateConfigured
		res.Action = action
		res.Detail = detail
		return res, nil
	}

	return res, fmt.Errorf("unsupported client mode: %s", c.Mode)
}

func uninstallClient(env Env, c Client, policyPath string, dryRun bool) (Result, error) {
	detected := c.detect(env)
	paths := c.targets(env)
	res := Result{
		Client:      c.ID,
		DisplayName: c.DisplayName,
		Mode:        c.Mode,
		Detected:    detected,
		Paths:       paths,
	}

	switch c.Mode {
	case ModeImport:
		action, detail, err := uninstallImportFile(paths[0], policyPath, dryRun)
		if err != nil {
			return res, err
		}
		res.Action = action
		res.State = uninstalledState(detected)
		res.Detail = detail
		return res, nil

	case ModeBlock:
		overallAction := ActionUnchanged
		var details []string
		for _, p := range paths {
			act, det, err := uninstallBlockFile(p, policyPath, dryRun)
			if err != nil {
				return res, err
			}
			if act == ActionRemoved {
				overallAction = ActionRemoved
			}
			if det != "" {
				if len(paths) > 1 {
					details = append(details, filepath.Base(p)+": "+det)
				} else {
					details = append(details, det)
				}
			}
		}
		res.Action = overallAction
		res.State = uninstalledState(detected)
		res.Detail = strings.Join(details, "; ")
		return res, nil

	case ModePlugin:
		action, detail, err := uninstallAntigravityPlugin(paths[0], policyPath, dryRun)
		if err != nil {
			return res, err
		}
		res.Action = action
		res.State = uninstalledState(detected)
		res.Detail = detail
		return res, nil
	}

	return res, fmt.Errorf("unsupported client mode: %s", c.Mode)
}

func uninstalledState(detected bool) State {
	if detected {
		return StateNotConfigured
	}
	return StateNotDetected
}

func aggregateStates(states []State, detected bool) State {
	allConfigured := true
	anyConfiguredOrOutdated := false
	for _, s := range states {
		if s != StateConfigured {
			allConfigured = false
		}
		if s == StateConfigured || s == StateOutdated {
			anyConfiguredOrOutdated = true
		}
	}
	if allConfigured && len(states) > 0 {
		return StateConfigured
	}
	if anyConfiguredOrOutdated {
		return StateOutdated
	}
	if detected {
		return StateNotConfigured
	}
	return StateNotDetected
}

func mergeInstallActions(a, b Action) Action {
	if a == ActionUpdated || b == ActionUpdated {
		return ActionUpdated
	}
	if a == ActionInstalled || b == ActionInstalled {
		return ActionInstalled
	}
	return ActionUnchanged
}

// --- Import mode (@<policyPath>) ---

func inspectImportFile(path, policyPath string) (State, string, error) {
	if isSymlinkTo(path, policyPath) {
		return StateConfigured, "symlink to policy", nil
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return StateNotConfigured, "not configured", nil
	}
	if err != nil {
		return "", "", err
	}

	wantLine := "@" + policyPath
	hasExact := false
	hasOtherPolicyRef := false
	for _, line := range splitLines(string(data)) {
		trimmed := strings.TrimSpace(line)
		if trimmed == wantLine {
			hasExact = true
		} else if isPolicyImportLine(trimmed, policyPath) {
			hasOtherPolicyRef = true
		}
	}

	if hasExact && !hasOtherPolicyRef {
		return StateConfigured, "@import configured", nil
	}
	if hasOtherPolicyRef {
		return StateOutdated, "references a different policy path; run 'chg agents install' to update", nil
	}
	return StateNotConfigured, "not configured", nil
}

func installImportFile(path, policyPath string, dryRun bool) (Action, string, error) {
	if isSymlinkTo(path, policyPath) {
		return ActionUnchanged, "symlink to policy", nil
	}

	origBytes, err := os.ReadFile(path)
	existed := true
	if errors.Is(err, os.ErrNotExist) {
		existed = false
		origBytes = nil
	} else if err != nil {
		return "", "", err
	}

	wantLine := "@" + policyPath
	next, action := upsertImportLine(string(origBytes), wantLine, policyPath)
	if action == ActionUnchanged {
		return ActionUnchanged, "@import already configured", nil
	}
	if !dryRun {
		if err := writeFileAtomic(path, []byte(next), 0o644); err != nil {
			return "", "", err
		}
	}
	if action == ActionUpdated {
		return ActionUpdated, "updated @import path", nil
	}
	if !existed {
		return ActionInstalled, "created with @import", nil
	}
	return ActionInstalled, "added @import", nil
}

func uninstallImportFile(path, policyPath string, dryRun bool) (Action, string, error) {
	if isSymlinkTo(path, policyPath) {
		if !dryRun {
			if err := os.Remove(path); err != nil {
				return "", "", err
			}
		}
		return ActionRemoved, "removed symlink to policy", nil
	}

	origBytes, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return ActionUnchanged, "not configured", nil
	}
	if err != nil {
		return "", "", err
	}

	next, changed := removeImportLines(string(origBytes), policyPath)
	if !changed {
		return ActionUnchanged, "not configured", nil
	}
	if !dryRun {
		if strings.TrimSpace(next) == "" {
			if err := removeRealOrLink(path); err != nil {
				return "", "", err
			}
		} else if err := writeFileAtomic(path, []byte(next), 0o644); err != nil {
			return "", "", err
		}
	}
	return ActionRemoved, "removed @import", nil
}

func upsertImportLine(content, wantLine, policyPath string) (string, Action) {
	lines := splitLines(content)
	hasExact := false
	hasOther := false
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == wantLine {
			hasExact = true
		} else if isPolicyImportLine(trimmed, policyPath) {
			hasOther = true
		}
	}
	if hasExact && !hasOther {
		return content, ActionUnchanged
	}

	if hasOther {
		var out []string
		wrote := false
		for _, line := range lines {
			trimmed := strings.TrimSpace(line)
			if trimmed == wantLine || isPolicyImportLine(trimmed, policyPath) {
				if !wrote {
					out = append(out, wantLine)
					wrote = true
				}
				continue
			}
			out = append(out, line)
		}
		return strings.Join(out, "\n") + "\n", ActionUpdated
	}

	trimmed := strings.TrimRight(content, "\r\n")
	if trimmed == "" {
		return wantLine + "\n", ActionInstalled
	}
	return trimmed + "\n\n" + wantLine + "\n", ActionInstalled
}

func removeImportLines(content, policyPath string) (string, bool) {
	lines := splitLines(content)
	var kept []string
	removed := false
	for _, line := range lines {
		if isPolicyImportLine(strings.TrimSpace(line), policyPath) {
			removed = true
			continue
		}
		kept = append(kept, line)
	}
	if !removed {
		return content, false
	}
	return normalizeAfterRemoval(kept), true
}

// --- Managed Block mode ---

func renderManagedBlock(policyPath, policyText string) string {
	return fmt.Sprintf("%s source=%s -->\n%s\n%s",
		blockBeginPrefix, policyPath, strings.TrimSpace(policyText), blockEndMarker)
}

func inspectBlockFile(path, policyPath, policyText string) (State, string, error) {
	if isSymlinkTo(path, policyPath) {
		return StateConfigured, "symlink to policy", nil
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return StateNotConfigured, "not configured", nil
	}
	if err != nil {
		return "", "", err
	}

	content := string(data)
	start, end, found, err := findManagedBlock(splitLines(content))
	if err != nil {
		return StateOutdated, err.Error(), nil
	}
	wantBlock := renderManagedBlock(policyPath, policyText)
	if found {
		existing := strings.Join(splitLines(content)[start:end+1], "\n")
		if existing == wantBlock {
			return StateConfigured, "managed block up to date", nil
		}
		return StateOutdated, "managed block outdated; run 'chg agents install' to sync", nil
	}

	if hasLegacyPolicyImport(content, policyPath) {
		return StateOutdated, "legacy @import found (not expanded by this CLI); run 'chg agents install' to inline", nil
	}
	return StateNotConfigured, "not configured", nil
}

func installBlockFile(path, policyPath, policyText string, dryRun bool) (Action, string, error) {
	if isSymlinkTo(path, policyPath) {
		return ActionUnchanged, "symlink to policy", nil
	}

	origBytes, err := os.ReadFile(path)
	existed := true
	if errors.Is(err, os.ErrNotExist) {
		existed = false
		origBytes = nil
	} else if err != nil {
		return "", "", err
	}

	wantBlock := renderManagedBlock(policyPath, policyText)
	next, action, detail, err := upsertManagedBlock(string(origBytes), wantBlock, policyPath, existed)
	if err != nil {
		return "", "", err
	}
	if action == ActionUnchanged {
		return ActionUnchanged, detail, nil
	}
	if !dryRun {
		if err := writeFileAtomic(path, []byte(next), 0o644); err != nil {
			return "", "", err
		}
	}
	return action, detail, nil
}

func uninstallBlockFile(path, policyPath string, dryRun bool) (Action, string, error) {
	if isSymlinkTo(path, policyPath) {
		if !dryRun {
			if err := os.Remove(path); err != nil {
				return "", "", err
			}
		}
		return ActionRemoved, "removed symlink to policy", nil
	}

	origBytes, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return ActionUnchanged, "not configured", nil
	}
	if err != nil {
		return "", "", err
	}

	next, changed, err := removeManagedBlockAndLegacy(string(origBytes), policyPath)
	if err != nil {
		return "", "", err
	}
	if !changed {
		return ActionUnchanged, "not configured", nil
	}
	if !dryRun {
		if strings.TrimSpace(next) == "" {
			if err := removeRealOrLink(path); err != nil {
				return "", "", err
			}
		} else if err := writeFileAtomic(path, []byte(next), 0o644); err != nil {
			return "", "", err
		}
	}
	return ActionRemoved, "removed managed policy", nil
}

func upsertManagedBlock(content, wantBlock, policyPath string, existed bool) (string, Action, string, error) {
	lines := splitLines(content)
	start, end, found, err := findManagedBlock(lines)
	if err != nil {
		return "", "", "", err
	}

	blockLines := strings.Split(wantBlock, "\n")

	if found {
		existing := strings.Join(lines[start:end+1], "\n")
		// Also strip any stray legacy @import lines if present alongside the block.
		hasLegacy := false
		for i, line := range lines {
			if i >= start && i <= end {
				continue
			}
			if isPolicyImportLine(strings.TrimSpace(line), policyPath) {
				hasLegacy = true
				break
			}
		}
		if existing == wantBlock && !hasLegacy {
			return content, ActionUnchanged, "managed block already up to date", nil
		}
		var out []string
		for i := 0; i < start; i++ {
			if !isPolicyImportLine(strings.TrimSpace(lines[i]), policyPath) {
				out = append(out, lines[i])
			}
		}
		out = append(out, blockLines...)
		for i := end + 1; i < len(lines); i++ {
			if !isPolicyImportLine(strings.TrimSpace(lines[i]), policyPath) {
				out = append(out, lines[i])
			}
		}
		return strings.Join(out, "\n") + "\n", ActionUpdated, "updated managed block", nil
	}

	// Replace legacy @import line in-place when migrating old setups.
	if hasLegacyPolicyImport(content, policyPath) {
		var out []string
		replaced := false
		for _, line := range lines {
			if isPolicyImportLine(strings.TrimSpace(line), policyPath) {
				if !replaced {
					out = append(out, blockLines...)
					replaced = true
				}
				continue
			}
			out = append(out, line)
		}
		return strings.Join(out, "\n") + "\n", ActionUpdated, "migrated legacy @import to managed block", nil
	}

	trimmed := strings.TrimRight(content, "\r\n")
	if trimmed == "" {
		detail := "created with managed block"
		if existed {
			detail = "added managed block"
		}
		return wantBlock + "\n", ActionInstalled, detail, nil
	}
	return trimmed + "\n\n" + wantBlock + "\n", ActionInstalled, "added managed block", nil
}

func removeManagedBlockAndLegacy(content, policyPath string) (string, bool, error) {
	lines := splitLines(content)
	start, end, found, err := findManagedBlock(lines)
	if err != nil {
		return "", false, err
	}

	var kept []string
	changed := false
	for i, line := range lines {
		if found && i >= start && i <= end {
			changed = true
			continue
		}
		if isPolicyImportLine(strings.TrimSpace(line), policyPath) {
			changed = true
			continue
		}
		kept = append(kept, line)
	}
	if !changed {
		return content, false, nil
	}
	return normalizeAfterRemoval(kept), true, nil
}

func findManagedBlock(lines []string) (start int, end int, found bool, err error) {
	start, end = -1, -1
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, blockBeginPrefix) && strings.HasSuffix(trimmed, "-->") {
			if start != -1 {
				return -1, -1, false, fmt.Errorf("malformed canhazgpu markers: duplicate begin marker")
			}
			start = i
		} else if trimmed == blockEndMarker {
			if start == -1 {
				return -1, -1, false, fmt.Errorf("malformed canhazgpu markers: end marker before begin marker")
			}
			if end != -1 {
				return -1, -1, false, fmt.Errorf("malformed canhazgpu markers: duplicate end marker")
			}
			end = i
		}
	}
	if start != -1 && end == -1 {
		return -1, -1, false, fmt.Errorf("malformed canhazgpu markers: missing end marker")
	}
	if start == -1 {
		return -1, -1, false, nil
	}
	return start, end, true, nil
}

// --- Antigravity global plugin mode ---

type antigravityPluginManifest struct {
	Name        string `json:"name"`
	DisplayName string `json:"displayName"`
	Version     string `json:"version"`
	Description string `json:"description"`
}

func renderAntigravityManifest() []byte {
	m := antigravityPluginManifest{
		Name:        "canhazgpu",
		DisplayName: "canhazgpu GPU Policy",
		Version:     "1.0.0",
		Description: "Shared GPU reservation policy for canhazgpu (chg).",
	}
	data, _ := json.MarshalIndent(m, "", "  ")
	return append(data, '\n')
}

func renderAntigravityRule(policyPath, policyText string) string {
	return "---\ntrigger: always_on\n---\n\n" + renderManagedBlock(policyPath, policyText) + "\n"
}

func antigravityPluginDir(rulePath string) string {
	// rulePath is .../plugins/canhazgpu/rules/AGENTS.md
	return filepath.Dir(filepath.Dir(rulePath))
}

func inspectAntigravityPlugin(rulePath, policyPath, policyText string) (State, string, error) {
	pluginDir := antigravityPluginDir(rulePath)
	manifestPath := filepath.Join(pluginDir, "plugin.json")

	ruleBytes, ruleErr := os.ReadFile(rulePath)
	manifestBytes, manifestErr := os.ReadFile(manifestPath)

	if errors.Is(ruleErr, os.ErrNotExist) && errors.Is(manifestErr, os.ErrNotExist) {
		return StateNotConfigured, "not configured", nil
	}
	if ruleErr != nil && !errors.Is(ruleErr, os.ErrNotExist) {
		return "", "", ruleErr
	}
	if manifestErr != nil && !errors.Is(manifestErr, os.ErrNotExist) {
		return "", "", manifestErr
	}

	wantRule := renderAntigravityRule(policyPath, policyText)
	wantManifest := renderAntigravityManifest()
	if string(ruleBytes) == wantRule && bytes.Equal(manifestBytes, wantManifest) {
		return StateConfigured, "global plugin up to date", nil
	}
	return StateOutdated, "global plugin outdated; run 'chg agents install' to sync", nil
}

func installAntigravityPlugin(rulePath, policyPath, policyText string, dryRun bool) (Action, string, error) {
	pluginDir := antigravityPluginDir(rulePath)
	manifestPath := filepath.Join(pluginDir, "plugin.json")

	wantRule := []byte(renderAntigravityRule(policyPath, policyText))
	wantManifest := renderAntigravityManifest()

	existingRule, ruleErr := os.ReadFile(rulePath)
	existingManifest, manifestErr := os.ReadFile(manifestPath)

	existed := !errors.Is(ruleErr, os.ErrNotExist) || !errors.Is(manifestErr, os.ErrNotExist)
	if ruleErr == nil && manifestErr == nil && bytes.Equal(existingRule, wantRule) && bytes.Equal(existingManifest, wantManifest) {
		return ActionUnchanged, "global plugin already up to date", nil
	}

	if !dryRun {
		if err := writeFileAtomic(manifestPath, wantManifest, 0o644); err != nil {
			return "", "", err
		}
		if err := writeFileAtomic(rulePath, wantRule, 0o644); err != nil {
			return "", "", err
		}
	}
	if existed {
		return ActionUpdated, "updated global plugin", nil
	}
	return ActionInstalled, "installed global plugin", nil
}

func uninstallAntigravityPlugin(rulePath, policyPath string, dryRun bool) (Action, string, error) {
	pluginDir := antigravityPluginDir(rulePath)
	manifestPath := filepath.Join(pluginDir, "plugin.json")
	rulesDir := filepath.Dir(rulePath)

	if !pathExists(rulePath) && !pathExists(manifestPath) {
		return ActionUnchanged, "not configured", nil
	}

	if !dryRun {
		if err := os.Remove(rulePath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", "", err
		}
		_ = os.Remove(rulesDir) // only removes if empty
		if err := os.Remove(manifestPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", "", err
		}
		_ = os.Remove(pluginDir) // only removes if empty
	}
	return ActionRemoved, "removed global plugin", nil
}

// --- Helpers ---

func splitLines(content string) []string {
	content = strings.ReplaceAll(content, "\r\n", "\n")
	if content == "" {
		return nil
	}
	content = strings.TrimSuffix(content, "\n")
	return strings.Split(content, "\n")
}

func isPolicyImportLine(trimmed, policyPath string) bool {
	if trimmed == "" || !strings.HasPrefix(trimmed, "@") {
		return false
	}
	ref := trimmed[1:]
	if policyPath != "" && filepath.Clean(ref) == filepath.Clean(policyPath) {
		return true
	}
	return strings.HasSuffix(filepath.ToSlash(filepath.Clean(ref)), policyRelSuffix)
}

func hasLegacyPolicyImport(content, policyPath string) bool {
	for _, line := range splitLines(content) {
		if isPolicyImportLine(strings.TrimSpace(line), policyPath) {
			return true
		}
	}
	return false
}

func normalizeAfterRemoval(lines []string) string {
	// Trim leading and trailing blank lines and collapse consecutive blank lines > 1.
	var out []string
	blankRun := 0
	for _, line := range lines {
		if strings.TrimSpace(line) == "" {
			if len(out) == 0 {
				continue
			}
			blankRun++
			if blankRun <= 1 {
				out = append(out, "")
			}
			continue
		}
		blankRun = 0
		out = append(out, line)
	}
	for len(out) > 0 && strings.TrimSpace(out[len(out)-1]) == "" {
		out = out[:len(out)-1]
	}
	if len(out) == 0 {
		return ""
	}
	return strings.Join(out, "\n") + "\n"
}

func pathExists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func isReadableFile(path string) bool {
	fi, err := os.Stat(path)
	if err != nil || fi.IsDir() {
		return false
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	_ = f.Close()
	return true
}

func isSymlinkTo(path, policyPath string) bool {
	if policyPath == "" {
		return false
	}
	fi, err := os.Lstat(path)
	if err != nil || fi.Mode()&os.ModeSymlink == 0 {
		return false
	}
	target, err := filepath.EvalSymlinks(path)
	if err != nil {
		return false
	}
	policyReal, err := filepath.EvalSymlinks(policyPath)
	if err != nil {
		policyReal = policyPath
	}
	if fi1, err1 := os.Stat(target); err1 == nil {
		if fi2, err2 := os.Stat(policyReal); err2 == nil {
			return os.SameFile(fi1, fi2)
		}
	}
	return filepath.Clean(target) == filepath.Clean(policyReal)
}

func removeRealOrLink(path string) error {
	fi, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		// Leave a user's dotfiles symlink intact; write empty content instead of deleting link.
		if realPath, err := filepath.EvalSymlinks(path); err == nil {
			return writeFileAtomic(realPath, nil, 0o644)
		}
	}
	return os.Remove(path)
}

func writeFileAtomic(path string, content []byte, defaultMode os.FileMode) error {
	realPath := path
	mode := defaultMode

	if fi, err := os.Lstat(path); err == nil {
		if fi.Mode()&os.ModeSymlink != 0 {
			if resolved, err := filepath.EvalSymlinks(path); err == nil {
				realPath = resolved
			}
		}
		if targetInfo, err := os.Stat(realPath); err == nil {
			mode = targetInfo.Mode().Perm()
		}
	}

	dir := filepath.Dir(realPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}

	tmp, err := os.CreateTemp(dir, ".canhazgpu-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(content); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, realPath); err != nil {
		return err
	}
	cleanup = false
	return nil
}
