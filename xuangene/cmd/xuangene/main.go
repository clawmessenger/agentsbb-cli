package main

import (
	"fmt"
	"log/slog"
	"os"
	"runtime"

	"github.com/spf13/cobra"

	"github.com/xuangene/xuangene/server/internal/cli"
	"github.com/xuangene/xuangene/server/internal/daemon/execenv"
)

var (
	version = "dev"
	commit  = "unknown"
	date    = "unknown"
	// === KF-BEGIN (1a7c3e59-6b28-4d04-8f71-2e9a5c8b7d63) ===
	// buildKind 是构建期事实：正式包在 ldflags 里写 release。留空表示不知道，
	// 退回到按版本号猜（见 kf_workbench_status.go 的 kfBuildKind）。
	buildKind = ""
	// === KF-END (2b8d4f60-7c39-4e15-9a82-3f0b6d9c8e74) ===
)

// debugFlag is bound to the persistent --debug flag and, when set, makes
// FormatError emit the full original error chain instead of just the
// user-facing message.
var debugFlag bool

var rootCmd = &cobra.Command{
	Use:           "xuangene",
	Short:         "Xuangene CLI — local agent runtime and management tool",
	Long:          "Work seamlessly with Xuangene from the command line.",
	SilenceUsage:  true,
	SilenceErrors: true,
}

func init() {
	rootCmd.Version = fmt.Sprintf("%s (commit: %s, built: %s)\ngo: %s, os/arch: %s/%s", version, commit, date, runtime.Version(), runtime.GOOS, runtime.GOARCH)
	rootCmd.SetVersionTemplate("xuangene {{.Version}}\n")

	// Tag every CLI HTTP request with this binary's build version so the
	// server can split logs/metrics by client version.
	cli.ClientVersion = version

	rootCmd.PersistentFlags().String("server-url", "", "Xuangene server URL (env: XUANGENE_SERVER_URL)")
	rootCmd.PersistentFlags().String("workspace-id", "", "Workspace ID (env: XUANGENE_WORKSPACE_ID)")
	rootCmd.PersistentFlags().String("profile", "", "Configuration profile name (e.g. dev) — isolates config, daemon state, and workspaces")
	rootCmd.PersistentFlags().BoolVar(&debugFlag, "debug", false, "Print full error details on failure (env: XUANGENE_DEBUG)")

	// Core commands
	issueCmd.GroupID = groupCore
	projectCmd.GroupID = groupCore
	labelCmd.GroupID = groupCore
	propertyCmd.GroupID = groupCore
	agentCmd.GroupID = groupCore
	autopilotCmd.GroupID = groupCore
	workspaceCmd.GroupID = groupCore
	repoCmd.GroupID = groupCore
	skillCmd.GroupID = groupCore
	squadCmd.GroupID = groupCore
	chatCmd.GroupID = groupCore

	// Runtime commands
	daemonCmd.GroupID = groupRuntime
	runtimeCmd.GroupID = groupRuntime

	// Additional commands
	authCmd.GroupID = groupAdditional
	userCmd.GroupID = groupAdditional
	loginCmd.GroupID = groupAdditional
	setupCmd.GroupID = groupAdditional
	attachmentCmd.GroupID = groupAdditional
	configCmd.GroupID = groupAdditional
	updateCmd.GroupID = groupAdditional
	versionCmd.GroupID = groupAdditional

	rootCmd.AddCommand(issueCmd)
	rootCmd.AddCommand(projectCmd)
	rootCmd.AddCommand(labelCmd)
	rootCmd.AddCommand(propertyCmd)
	rootCmd.AddCommand(agentCmd)
	rootCmd.AddCommand(autopilotCmd)
	rootCmd.AddCommand(workspaceCmd)
	rootCmd.AddCommand(repoCmd)
	rootCmd.AddCommand(skillCmd)
	rootCmd.AddCommand(squadCmd)
	rootCmd.AddCommand(chatCmd)
	rootCmd.AddCommand(daemonCmd)
	rootCmd.AddCommand(runtimeCmd)
	rootCmd.AddCommand(authCmd)
	rootCmd.AddCommand(userCmd)
	rootCmd.AddCommand(loginCmd)
	rootCmd.AddCommand(setupCmd)
	rootCmd.AddCommand(attachmentCmd)
	rootCmd.AddCommand(configCmd)
	rootCmd.AddCommand(updateCmd)
	rootCmd.AddCommand(versionCmd)

	// === KF-BEGIN (b4e8d1a7-3c52-4f19-8d64-2a9f7e13c0b5) ===
	// KF: human-collab task CLI（task list / task show），见 kf_cmd_task.go。
	rootCmd.AddCommand(taskCmd)
	// KF: 团队消息 CLI（workflow structure / message，见 kf_cmd_workflow.go）。
	rootCmd.AddCommand(kfWorkflowCmd)
	// === KF-END (e0c6f92b-5a48-4d31-9c07-8f2b6d14e8a3) ===

	// === KF-BEGIN (9d4c2a71-6e38-4b0f-8c57-1a2e9f3b6d84) ===
	// KF: 项目协作配置只读查询（project collab get），人机协同节点的开工前指令
	// 调它读取项目协作规范全文（project_collaboration_guidelines）。见 kf_cmd_project_collab.go。
	projectCmd.AddCommand(kfProjectCollabCmd)
	// === KF-END (f7b3d5e9-0c41-4a86-9e2d-5b8c1f4a7e63) ===

	// === KF-BEGIN (2f8c4a91-7d3e-4b06-8a15-c9d2e7f04b63) ===
	// KF: `set` / `show` shortcuts for the daemon workdir (workdir configurable).
	kfSetCmd.GroupID = groupAdditional
	kfShowCmd.GroupID = groupAdditional
	rootCmd.AddCommand(kfSetCmd)
	rootCmd.AddCommand(kfShowCmd)
	// === KF-END (a71e5c36-90b4-4d28-b3f7-6e8a1d5c2f94) ===

	initHelp(rootCmd)
}

func main() {
	// === KF-BEGIN (fb7ac7cd-c0e3-443c-87d0-96f7a39cfe0e) ===
	// Windows 自启修复：explorer 拉起的调用会被 cobra mousetrap 直接 exit(1)，
	// 必须在 rootCmd.Execute() 之前关闭（有参数时）。
	kfDisableMousetrapWhenInvokedWithArgs(os.Args)
	// === KF-END (2644476e-5ab0-4fc3-9043-057b5c44bb81) ===
	if len(os.Args) == 2 && os.Args[1] == execenv.PreparationHelperArg {
		logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
		if err := execenv.RunPreparationHelper(os.Stdin, os.Stdout, logger); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	cli.CleanupStaleUpdateArtifacts()
	if err := rootCmd.Execute(); err != nil {
		// === KF-BEGIN (7d2a5e91-3b84-4c67-9f10-8a6d4e2b1c75) ===
		// task 子树的失败形状是对外契约：stdout 为空、stderr 一行 JSON、
		// 退出码 2/3/4/5/6 与 code 一一对应。cobra 的散文输出不能用。
		if kfInvokedTaskCommand(os.Args) && err != errSilent {
			os.Exit(kfTaskWriteError(os.Stderr, err))
		}
		// === KF-END (b81f3c46-5d90-4e27-a1b8-2c7e9f04d63a) ===
		if err != errSilent {
			fmt.Fprintln(os.Stderr, cli.FormatError(err, debugFlag))
		}
		os.Exit(cli.ExitCodeFor(err))
	}
}
