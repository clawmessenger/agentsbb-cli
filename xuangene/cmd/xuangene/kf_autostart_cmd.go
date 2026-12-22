package main

import (
	"context"
	"fmt"
	"runtime"
	"time"

	"github.com/spf13/cobra"
)

var kfDaemonAutostartCmd = &cobra.Command{
	Use:   "autostart",
	Short: "Control whether the daemon starts automatically at login",
}

func init() {
	kfDaemonAutostartCmd.AddCommand(&cobra.Command{
		Use:   "enable",
		Short: "Register the daemon to start automatically at login",
		RunE: func(cmd *cobra.Command, _ []string) error {
			line, isError := kfAutostartEnableMessage(kfEnableAutostart())
			if isError {
				return fmt.Errorf("%s", line)
			}
			if line == "" {
				return nil // kfAutostartDegraded：loginctl 缺失，维持静默
			}
			fmt.Fprintln(cmd.ErrOrStderr(), line)
			fmt.Fprintln(cmd.ErrOrStderr(), "  Use 'xuangene daemon stop' if you also want to stop the currently running daemon.")
			return nil
		},
	})
	kfDaemonAutostartCmd.AddCommand(&cobra.Command{
		Use:   "disable",
		Short: "Remove the daemon's login autostart registration",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if w := kfDisableAutostart(); w != "" {
				if w == kfAutostartNotEnabled {
					fmt.Fprintln(cmd.ErrOrStderr(), "Daemon autostart is not enabled; nothing to remove.")
					return nil
				}
				return fmt.Errorf("%s", w)
			}
			fmt.Fprintln(cmd.ErrOrStderr(), "Daemon autostart removed.")
			// disable 不动 linger（系统级变更，可能影响该用户其它服务）；如实告知。
			if runtime.GOOS == "linux" {
				if state, available := kfLingerQuery(); available && state == "yes" {
					fmt.Fprintln(cmd.ErrOrStderr(), "  Note: loginctl linger 仍为开启状态（本命令未改动）；如需完全关闭请以 root 执行 'sudo loginctl disable-linger "+kfLingerUsername()+"'。")
				}
			}
			profile := resolveProfile(cmd)
			ctx, cancel := context.WithTimeout(cmd.Context(), 2*time.Second)
			defer cancel()
			if daemonAlive(checkDaemonHealthOnPort(ctx, healthPortForProfile(profile))) {
				fmt.Fprintln(cmd.ErrOrStderr(), "  Current daemon is still running; use 'xuangene daemon stop' to stop it now.")
			}
			return nil
		},
	})
	kfDaemonAutostartCmd.AddCommand(&cobra.Command{
		Use:   "status",
		Short: "Show whether the daemon starts automatically at login",
		RunE: func(cmd *cobra.Command, _ []string) error {
			enabled, detail := kfAutostartStatus()
			if enabled {
				fmt.Fprintf(cmd.OutOrStdout(), "Autostart: enabled (%s)\n", detail)
			} else {
				// 说真话：unit 文件存在但未链接时 detail 会解释「not enabled」，
				// 不能笼统打印 not registered 掩盖原因。
				if detail != "" && detail != "not registered" {
					fmt.Fprintf(cmd.OutOrStdout(), "Autostart: not enabled (%s)\n", detail)
				} else {
					fmt.Fprintln(cmd.OutOrStdout(), "Autostart: not registered")
				}
			}
			kfPrintAutostartNote(cmd.OutOrStdout(), runtime.GOOS == "linux", enabled)
			kfPrintAutostartTrace(cmd.OutOrStdout(), enabled, daemonDirForProfile(resolveProfile(cmd)))
			return nil
		},
	})
	daemonCmd.AddCommand(kfDaemonAutostartCmd)
}
