package main

import (
	"context"
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"github.com/xuangene/xuangene/server/internal/cli"
)

// === KF-BEGIN (a4e8b2f6-3c9d-4f17-8b5e-2d7a1c6f9e04) ===
// tryResolveAppURL removed: workspace auto-create no longer opens the browser
// or waits for manual workspace creation.
// === KF-END (b5f9c3a7-4d0e-4a28-9c6f-3e8b2d7a0f15) ===

var loginCmd = &cobra.Command{
	Use:   "login",
	Short: "Authenticate and set up workspaces",
	Long:  "Log in to Xuangene, then automatically discover and watch all your workspaces.",
	// Up to one positional is accepted so `--token mul_...` / `--token mcn_...`
	// (space form) can recover the token in runAuthLogin even though pflag
	// won't bind it.
	Args: cobra.MaximumNArgs(1),
	RunE: runLogin,
}

// tokenPromptSentinel is the value pflag assigns to `--token` when the flag
// is supplied without an explicit value. runAuthLoginToken treats it as
// "prompt me interactively", preserving the legacy `xuangene login --token`
// no-value form alongside the documented `--token mul_...` / `--token mcn_...`
// value form.
//
// The sentinel must be printable: pflag renders NoOptDefVal verbatim in help
// output ("--token string[=\"prompt\"]") and uses "\x00" internally as its
// column-alignment marker, so a NUL-prefixed sentinel corrupts `login -h`.
// Colliding with a user literally typing `--token prompt` is harmless — that
// string is never a valid PAT, and prompting is a reasonable response.
const tokenPromptSentinel = "prompt"

func init() {
	// No backticks in the usage string: pflag's UnquoteUsage treats the first
	// backquoted segment as the flag's value placeholder in help output.
	loginCmd.Flags().String("token", "", "Authenticate using a personal access token (mul_... user PAT or mcn_... Cloud Node PAT). Pass --token mul_... / --token mcn_... to supply it inline, or --token alone to be prompted interactively.")
	// NoOptDefVal lets `--token` (no value) keep its old prompt-mode behavior
	// while `--token mul_...` / `--token mcn_...` and the `=value` form
	// consume the value normally.
	loginCmd.Flags().Lookup("token").NoOptDefVal = tokenPromptSentinel
	loginCmd.Flags().String(callbackHostFlag, "", callbackHostFlagHelp)
	// === KF-BEGIN (f2b6c8d1-4e9a-4f27-8b13-7c5d0a3e6f92) UniHub handoff 登录 flag ===
	loginCmd.Flags().Bool(kfUnihubHandoffFlag, false, "Authenticate using a one-time UniHub handoff code from XUANGENE_UNIHUB_HANDOFF (non-interactive)")
	// === KF-END (a3c7d9e2-5f0b-4a38-9c24-8d6e1b4f7a03) ===
}

func runLogin(cmd *cobra.Command, args []string) error {
	if err := requireHumanLocalCommand("login"); err != nil {
		return err
	}
	// Run the standard auth login flow.
	if err := runAuthLogin(cmd, args); err != nil {
		return err
	}

	// Auto-discover and watch all workspaces.
	if err := autoWatchWorkspaces(cmd); err != nil {
		fmt.Fprintf(os.Stderr, "\nCould not auto-configure workspaces: %v\n", err)
		fmt.Fprintf(os.Stderr, "Run 'xuangene workspace list' and 'xuangene workspace watch <id>' to set up manually.\n")
		return nil
	}

	fmt.Fprintf(os.Stderr, "\n→ Run 'xuangene daemon start' to start your local agent runtime.\n")
	return nil
}

func autoWatchWorkspaces(cmd *cobra.Command) error {
	// runLogin has already passed the human/local command guard and saved the
	// newly authenticated profile. Read that exact profile here rather than the
	// general task-safe resolvers, which intentionally fail closed on a lone
	// XUANGENE_DAEMON_PORT signal.
	profile := resolveProfile(cmd)
	cfg, err := cli.LoadCLIConfigForProfile(profile)
	if err != nil {
		return err
	}
	if cfg.Token == "" {
		return fmt.Errorf("not authenticated")
	}
	if cfg.ServerURL == "" {
		return fmt.Errorf("server URL not configured")
	}

	client := cli.NewAPIClient(normalizeAPIBaseURL(cfg.ServerURL), "", cfg.Token)
	ctx, cancel := cli.APIContext(context.Background())
	defer cancel()

	var workspaces []struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	if err := client.GetJSON(ctx, "/api/workspaces", &workspaces); err != nil {
		return fmt.Errorf("list workspaces: %w", err)
	}

	if len(workspaces) == 0 {
		// === KF-BEGIN (c6a0d4b8-5e1f-4b39-ad70-4f9c3e8b1a26) 无 workspace 自动建默认空间 ===
		created, reused, err := kfCreateDefaultWorkspace(ctx, client)
		if err != nil {
			fmt.Fprintf(os.Stderr, "\nCould not create a default workspace: %s\nCreate or join a workspace in the web dashboard, then run 'xuangene login' again.\n", kfDefaultWorkspaceErrorMessage(err))
			return nil
		}
		if !reused {
			fmt.Fprintf(os.Stderr, "\nCreated default workspace: %s (%s)\n", created.Name, created.ID)
		}
		workspaces = []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		}{{ID: created.ID, Name: created.Name}}
		// === KF-END (d7b1e5c9-6f20-4c40-be81-50ad4f9c2b37) ===
	}

	// Set default workspace if not set.
	if cfg.WorkspaceID == "" {
		cfg.WorkspaceID = workspaces[0].ID
	}

	if err := cli.SaveCLIConfigForProfile(cfg, profile); err != nil {
		return err
	}

	fmt.Fprintf(os.Stderr, "\nFound %d workspace(s):\n", len(workspaces))
	for _, ws := range workspaces {
		marker := "  "
		if ws.ID == cfg.WorkspaceID {
			marker = "* "
		}
		fmt.Fprintf(os.Stderr, "%s%s (%s)\n", marker, ws.Name, ws.ID)
	}
	if len(workspaces) > 1 {
		fmt.Fprintln(os.Stderr, "\nUse 'xuangene workspace switch <id|slug>' to change the default workspace.")
	}

	return nil
}

// === KF-BEGIN (e8c2f6da-7a31-4d51-cf92-61be50ad3c48) ===
// waitForWorkspaceCreation removed: login now auto-creates the default
// workspace instead of opening /workspaces/new and polling five minutes.
// === KF-END (f9d3a7eb-8b42-4e62-d0a3-72cf61be4d59) ===
