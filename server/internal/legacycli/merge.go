package legacycli

import (
	"sync"

	"github.com/spf13/cobra"
)

var (
	installOnce sync.Once
	agentOnce   sync.Once
)

// InstallForAgentsBB mounts the workspace commands onto the unified agentsbb
// root. Commands whose names collide with device commands are placed on a
// non-conflicting path:
//   - workspace login  -> auth login
//   - workspace agent  -> merged into the existing `agent` command
//   - workspace daemon -> workspace daemon
//   - legacy update    -> intentionally omitted (it targets the old
//     multica-ai/multica release repo and would replace the wrong binary)
func InstallForAgentsBB(target *cobra.Command, appVersion, commitSHA, built string) {
	installOnce.Do(func() {
		SetVersion(appVersion, commitSHA, built)
		versionBrand = "agentsbb"

		if target.PersistentFlags().Lookup("server-url") == nil {
			target.PersistentFlags().String("server-url", "", "Workspace server URL (env: MULTICA_SERVER_URL)")
		}
		if target.PersistentFlags().Lookup("workspace-id") == nil {
			target.PersistentFlags().String("workspace-id", "", "Workspace ID (env: MULTICA_WORKSPACE_ID)")
		}
		if target.PersistentFlags().Lookup("profile") == nil {
			target.PersistentFlags().String("profile", "", "Configuration profile name (e.g. dev) — isolates config, daemon state, and workspaces")
		}
		if target.PersistentFlags().Lookup("debug") == nil {
			target.PersistentFlags().BoolVar(&debugFlag, "debug", false, "Print full error details on failure (env: MULTICA_DEBUG)")
		}

		existingGroups := map[string]bool{}
		for _, group := range target.Groups() {
			existingGroups[group.ID] = true
		}
		for _, group := range []*cobra.Group{
			{ID: groupCore, Title: "WORKSPACE COMMANDS"},
			{ID: groupRuntime, Title: "WORKSPACE RUNTIME"},
			{ID: groupAdditional, Title: "WORKSPACE TOOLS"},
		} {
			if !existingGroups[group.ID] {
				target.AddGroup(group)
			}
		}

		// Workspace login lives under `auth login`; device `login` keeps its name.
		loginCmd.GroupID = ""
		authCmd.AddCommand(loginCmd)
		// The workspace task daemon lives under `workspace daemon`; device
		// `daemon` supervises agents on this machine.
		daemonCmd.GroupID = ""
		workspaceCmd.AddCommand(daemonCmd)

		for _, command := range []*cobra.Command{
			issueCmd, projectCmd, labelCmd, propertyCmd, autopilotCmd, workspaceCmd,
			repoCmd, skillCmd, squadCmd, chatCmd, runtimeCmd, authCmd, userCmd,
			setupCmd, attachmentCmd, configCmd, versionCmd,
		} {
			target.AddCommand(command)
		}
	})
}

// AddWorkspaceAgentCommands merges the legacy workspace agent subcommands
// (list/get/create/update/...) into the unified `agent` command. Device
// actions (start/stop/restart) remain handled by the parent command itself.
func AddWorkspaceAgentCommands(parent *cobra.Command) {
	agentOnce.Do(func() {
		for _, child := range agentCmd.Commands() {
			child.GroupID = ""
			parent.AddCommand(child)
		}
	})
}
