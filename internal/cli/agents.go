package cli

import (
	"encoding/json"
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
)

var agentsCmd = &cobra.Command{
	Use:     "agents",
	Aliases: []string{"agent"},
	Short:   "Configure AI coding CLIs to use the shared GPU policy",
	Long: `Inspect and configure AI coding CLIs (Codex, Claude Code, OpenCode,
Gemini CLI, Antigravity, GitHub Copilot CLI) to load the shared canhazgpu
GPU policy file.

Running 'canhazgpu agents' without a subcommand shows the current status for
all supported CLIs. Use 'canhazgpu agents install' to configure detected CLIs
automatically, or pass --all / --client to select specific CLIs.`,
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

By default, only CLIs detected on this machine (binary in PATH or existing
config directory) are configured. Pass --all to configure every supported CLI,
or --client to target specific CLIs.`,
	Args: cobra.NoArgs,
	RunE: runAgentsInstall,
}

var agentsUninstallCmd = &cobra.Command{
	Use:     "uninstall",
	Aliases: []string{"remove"},
	Short:   "Remove the shared GPU policy from agent CLIs",
	Args:    cobra.NoArgs,
	RunE:    runAgentsUninstall,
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
		"Configure all supported CLIs even if not currently detected")
	agentsInstallCmd.Flags().BoolVar(&agentsDryRun, "dry-run", false,
		"Preview changes without writing any files")

	agentsUninstallCmd.Flags().BoolVar(&agentsDryRun, "dry-run", false,
		"Preview removals without modifying any files")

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
	return writeAgentsOutput(cmd.OutOrStdout(), agentsOutput{
		Policy:  policyPath,
		Clients: results,
	}, false)
}

func runAgentsInstall(cmd *cobra.Command, _ []string) error {
	env, err := agents.DefaultEnv()
	if err != nil {
		return err
	}
	policyPath, results, err := agents.Install(env, agents.Options{
		Clients:    agentsClients,
		All:        agentsAll,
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
	results, err := agents.Uninstall(env, agents.Options{
		Clients:    agentsClients,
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
