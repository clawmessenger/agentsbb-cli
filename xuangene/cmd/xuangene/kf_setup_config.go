package main

import (
	"fmt"
	"strings"

	"github.com/xuangene/xuangene/server/internal/cli"
)

// kfConfigForSetup returns the configuration `xuangene setup` persists: the
// existing one with only the server connection replaced. Everything else is a
// property of this machine (workspaces_root, device name, intervals, backend
// overrides, ...), not of the server, so a re-run must not clear it. Building
// the config from the existing value instead of a field allow-list is what
// keeps future fields safe by default.
func kfConfigForSetup(existing cli.CLIConfig, serverURL, appURL string) cli.CLIConfig {
	cfg := existing
	cfg.ServerURL = serverURL
	cfg.AppURL = appURL
	cfg.Token = ""       // re-established by the login step that follows setup
	cfg.WorkspaceID = "" // server-scoped; may not exist on the new server
	return cfg
}

// kfFormatSetupOverwritePrompt renders the confirmation shown before setup
// overwrites an existing configuration. Pure, so the wording — including the
// fact that local settings survive — is testable without stdin.
func kfFormatSetupOverwritePrompt(cfg cli.CLIConfig, newServerURL, newAppURL string) string {
	var b strings.Builder
	b.WriteString("Current configuration:\n")
	fmt.Fprintf(&b, "  server_url: %s\n", formatURLChange(cfg.ServerURL, newServerURL))
	fmt.Fprintf(&b, "  app_url:    %s\n", formatURLChange(cfg.AppURL, newAppURL))
	if cfg.WorkspaceID != "" {
		fmt.Fprintf(&b, "  workspace:  %s\n", cfg.WorkspaceID)
	}
	if cfg.WorkspacesRoot != "" {
		fmt.Fprintf(&b, "  workspaces_root: %s (kept)\n", cfg.WorkspacesRoot)
	}
	b.WriteString("\n")
	b.WriteString("This resets the server connection and credentials; local settings such as workspaces_root are kept. Continue? [y/N] ")
	return b.String()
}
