package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"

	"github.com/russellb/canhazgpu/internal/agents"
	"github.com/spf13/cobra"
)

var (
	agentsClients []string
	agentsPolicy  string
	agentsJSON    bool
	agentsAll     bool
	agentsDryRun  bool
	agentsYes     bool
)

var agentsCmd = &cobra.Command{
	Use:     "agents",
	Aliases: []string{"agent"},
	Short:   "Configure AI coding CLIs to use the shared GPU policy",
	Long: `Inspect and configure AI coding CLIs (Codex, Claude Code, OpenCode,
Gemini CLI, Antigravity, GitHub Copilot CLI) to load the shared canhazgpu
GPU policy file.

Running 'canhazgpu agents' without a subcommand shows the current status for
all supported CLIs. Running 'canhazgpu agents install' in an interactive
terminal opens a multi-select picker (similar to 'npx skills') with detected
CLIs pre-selected. Pass -y, --all, or --client for non-interactive use.`,
	Args: cobra.NoArgs,
	RunE: runAgentsStatus,
}

var agentsCheckCmd = &cobra.Command{
	Use:     "check",
	Aliases: []string{"status"},
	Short:   "Show agent CLI policy configuration status",
	Args:    cobra.NoArgs,
	RunE:    runAgentsStatus,
}

var agentsInstallCmd = &cobra.Command{
	Use:     "install",
	Aliases: []string{"setup", "sync"},
	Short:   "Install or update the shared GPU policy for agent CLIs",
	Long: `Install or update the shared canhazgpu GPU policy in global instruction
files for supported AI coding CLIs.

In an interactive terminal (when neither --client, --all, --yes, nor --json is
passed), opens a multi-select picker with detected CLIs pre-selected. In
non-interactive mode (or with -y/--yes), configures all detected CLIs.`,
	Args: cobra.NoArgs,
	RunE: runAgentsInstall,
}

var agentsUninstallCmd = &cobra.Command{
	Use:     "uninstall",
	Aliases: []string{"remove"},
	Short:   "Remove the shared GPU policy from agent CLIs",
	Long: `Remove the shared canhazgpu GPU policy from global instruction files
while preserving your personal rules.

In an interactive terminal (when neither --client, --yes, nor --json is passed),
opens a multi-select picker listing currently configured CLIs.`,
	Args: cobra.NoArgs,
	RunE: runAgentsUninstall,
}

func init() {
	supported := strings.Join(agents.SupportedClientIDs(), ", ")

	agentsCmd.PersistentFlags().StringSliceVarP(&agentsClients, "client", "c", nil,
		"Target specific CLI(s), comma-separated or repeatable ("+supported+")")
	agentsCmd.PersistentFlags().StringVar(&agentsPolicy, "policy", "",
		"Path to the shared canhazgpu AGENTS.md policy file (auto-detected by default)")
	agentsCmd.PersistentFlags().BoolVarP(&agentsJSON, "json", "j", false,
		"Output in JSON format")

	agentsInstallCmd.Flags().BoolVar(&agentsAll, "all", false,
		"Configure all supported CLIs without prompting")
	agentsInstallCmd.Flags().BoolVar(&agentsDryRun, "dry-run", false,
		"Preview changes without writing any files")
	agentsInstallCmd.Flags().BoolVarP(&agentsYes, "yes", "y", false,
		"Skip interactive selection and configure detected CLIs")

	agentsUninstallCmd.Flags().BoolVar(&agentsDryRun, "dry-run", false,
		"Preview removals without modifying any files")
	agentsUninstallCmd.Flags().BoolVarP(&agentsYes, "yes", "y", false,
		"Skip interactive selection and remove from all configured CLIs")

	agentsCmd.AddCommand(agentsCheckCmd)
	agentsCmd.AddCommand(agentsInstallCmd)
	agentsCmd.AddCommand(agentsUninstallCmd)
	rootCmd.AddCommand(agentsCmd)
}

type agentsOutput struct {
	Policy  string          `json:"policy,omitempty"`
	DryRun  bool            `json:"dry_run,omitempty"`
	Clients []agents.Result `json:"clients"`
}

func runAgentsStatus(cmd *cobra.Command, _ []string) error {
	env, err := agents.DefaultEnv()
	if err != nil {
		return err
	}
	policyPath, results, err := agents.Status(env, agents.Options{
		Clients:    agentsClients,
		PolicyPath: agentsPolicy,
	})
	if err != nil {
		return err
	}
	if err := writeAgentsOutput(cmd.OutOrStdout(), agentsOutput{
		Policy:  policyPath,
		Clients: results,
	}, false); err != nil {
		return err
	}

	if !agentsJSON {
		needsAttention := false
		for _, r := range results {
			if r.State == agents.StateOutdated || (r.Detected && r.State == agents.StateNotConfigured) {
				needsAttention = true
				break
			}
		}
		if needsAttention {
			_, _ = fmt.Fprintln(cmd.OutOrStdout(), "\nRun 'chg agents install' to configure or update interactively.")
		}
	}
	return nil
}

func runAgentsInstall(cmd *cobra.Command, _ []string) error {
	env, err := agents.DefaultEnv()
	if err != nil {
		return err
	}

	selectedClients := agentsClients
	all := agentsAll

	shouldPrompt := !agentsJSON && !agentsYes && !agentsAll && len(agentsClients) == 0 &&
		isInteractiveTTY(cmd.InOrStdin(), cmd.OutOrStdout())

	if shouldPrompt {
		policyPath, statuses, err := agents.Status(env, agents.Options{
			PolicyPath: agentsPolicy,
		})
		if err != nil {
			return err
		}
		items := buildInstallPickerItems(statuses, env.HomeDir)
		title := "Select agents to configure"
		if agentsDryRun {
			title = "Select agents to configure (dry-run)"
		}
		picked, err := runMultiSelect(cmd.InOrStdin(), cmd.OutOrStdout(), title, "Policy: "+policyPath, items)
		if errors.Is(err, errPickerCancelled) {
			return nil
		}
		if err != nil {
			return err
		}
		selectedClients = picked
		all = false
		_, _ = fmt.Fprintln(cmd.OutOrStdout())
	}

	policyPath, results, err := agents.Install(env, agents.Options{
		Clients:    selectedClients,
		All:        all,
		DryRun:     agentsDryRun,
		PolicyPath: agentsPolicy,
	})
	if err != nil {
		return err
	}
	if err := writeAgentsOutput(cmd.OutOrStdout(), agentsOutput{
		Policy:  policyPath,
		DryRun:  agentsDryRun,
		Clients: results,
	}, true); err != nil {
		return err
	}

	if !agentsJSON {
		configuredAny := false
		for _, r := range results {
			if r.Action != agents.ActionSkipped {
				configuredAny = true
				break
			}
		}
		if !configuredAny {
			_, _ = fmt.Fprintln(cmd.OutOrStdout(), "\nNo supported agent CLIs were detected. Run with --all or --client <name> to configure anyway.")
		} else if !agentsDryRun {
			_, _ = fmt.Fprintln(cmd.OutOrStdout(), "\nRestart running agent CLI sessions for the updated policy to take effect.")
		}
	}
	return nil
}

func runAgentsUninstall(cmd *cobra.Command, _ []string) error {
	env, err := agents.DefaultEnv()
	if err != nil {
		return err
	}

	selectedClients := agentsClients
	shouldPrompt := !agentsJSON && !agentsYes && len(agentsClients) == 0 &&
		isInteractiveTTY(cmd.InOrStdin(), cmd.OutOrStdout())

	if shouldPrompt {
		policyPath, statuses, err := agents.Status(env, agents.Options{
			PolicyPath: agentsPolicy,
		})
		if err == nil {
			items := buildUninstallPickerItems(statuses, env.HomeDir)
			if len(items) == 0 {
				_, _ = fmt.Fprintln(cmd.OutOrStdout(), "No agent CLIs currently have the canhazgpu policy configured.")
				return nil
			}
			title := "Select agents to uninstall"
			if agentsDryRun {
				title = "Select agents to uninstall (dry-run)"
			}
			picked, err := runMultiSelect(cmd.InOrStdin(), cmd.OutOrStdout(), title, "Policy: "+policyPath, items)
			if errors.Is(err, errPickerCancelled) {
				return nil
			}
			if err != nil {
				return err
			}
			selectedClients = picked
			_, _ = fmt.Fprintln(cmd.OutOrStdout())
		}
	}

	results, err := agents.Uninstall(env, agents.Options{
		Clients:    selectedClients,
		DryRun:     agentsDryRun,
		PolicyPath: agentsPolicy,
	})
	if err != nil {
		return err
	}
	return writeAgentsOutput(cmd.OutOrStdout(), agentsOutput{
		DryRun:  agentsDryRun,
		Clients: results,
	}, true)
}

func buildInstallPickerItems(statuses []agents.Result, home string) []pickerItem {
	items := make([]pickerItem, 0, len(statuses))
	for _, r := range statuses {
		hint := ""
		if len(r.Paths) > 0 {
			hint = shortenHomePath(r.Paths[0], home)
			if len(r.Paths) > 1 {
				hint += fmt.Sprintf(" (+%d)", len(r.Paths)-1)
			}
		}
		preselect := r.Detected
		items = append(items, pickerItem{
			ID:              r.Client,
			Label:           r.DisplayName,
			Badge:           string(r.State),
			Hint:            hint,
			Selected:        preselect,
			DefaultSelected: preselect,
		})
	}
	return items
}

func buildUninstallPickerItems(statuses []agents.Result, home string) []pickerItem {
	var items []pickerItem
	for _, r := range statuses {
		if r.State != agents.StateConfigured && r.State != agents.StateOutdated {
			continue
		}
		hint := ""
		if len(r.Paths) > 0 {
			hint = shortenHomePath(r.Paths[0], home)
		}
		items = append(items, pickerItem{
			ID:              r.Client,
			Label:           r.DisplayName,
			Badge:           string(r.State),
			Hint:            hint,
			Selected:        true,
			DefaultSelected: true,
		})
	}
	return items
}

func writeAgentsOutput(w io.Writer, out agentsOutput, showAction bool) error {
	if agentsJSON {
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		return enc.Encode(out)
	}

	if out.Policy != "" {
		_, _ = fmt.Fprintf(w, "Policy: %s\n", out.Policy)
	}
	if out.DryRun {
		_, _ = fmt.Fprintln(w, "Mode:   dry-run (no files modified)")
	}
	if out.Policy != "" || out.DryRun {
		_, _ = fmt.Fprintln(w)
	}

	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	if showAction {
		_, _ = fmt.Fprintln(tw, "CLIENT\tACTION\tSTATE\tTARGET\tDETAIL")
		for _, r := range out.Clients {
			_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n",
				r.Client, r.Action, r.State, strings.Join(r.Paths, ", "), r.Detail)
		}
	} else {
		_, _ = fmt.Fprintln(tw, "CLIENT\tDETECTED\tSTATE\tTARGET\tDETAIL")
		for _, r := range out.Clients {
			detected := "no"
			if r.Detected {
				detected = "yes"
			}
			_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n",
				r.Client, detected, r.State, strings.Join(r.Paths, ", "), r.Detail)
		}
	}
	return tw.Flush()
}
