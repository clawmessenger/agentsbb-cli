// Command agentsbb is the Go entrypoint for the AgentsBB CLI refactor.
//
// The RongCloud client SDK has no Go port, so the official JS SDK runs in a
// small sidecar process (packages/agentsbb-sidecar/src/rongcloud-bridge.ts) and
// this binary talks to it over stdin/stdout JSON RPC. Workspace commands from
// the legacy Go CLI will be merged into this root command in later phases.
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/agentinfo"
	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/agents"
	deviceapi "github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/api"
	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/daemon"
	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/rongcloudbridge"
	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/state"
	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/supervisor"
	"github.com/clawmessenger/agentsbb-cli/server/internal/legacycli"
)

var (
	version = "dev"
	commit  = "unknown"
	date    = "unknown"
)

func normalizeServer(raw string) string {
	if strings.TrimSpace(raw) == "" {
		return state.DefaultServer
	}
	return strings.TrimRight(strings.TrimSpace(raw), "/")
}

func platformName() string {
	switch runtime.GOOS {
	case "windows":
		return "win32"
	case "darwin":
		return "darwin"
	default:
		return runtime.GOOS
	}
}

func platformTag() string {
	arch := runtime.GOARCH
	switch arch {
	case "amd64":
		arch = "x64"
	case "386":
		arch = "ia32"
	}
	return platformName() + "-" + arch
}

func pairIdempotencyKey(ticket, machineID string) string {
	sum := sha256.Sum256([]byte(ticket + ":" + machineID))
	return "idem-" + hex.EncodeToString(sum[:])[:24]
}

func main() {
	state.EnsureStateHome()
	if legacycli.RunPreparationHelperIfRequested() {
		return
	}
	legacycli.CleanupStaleUpdateArtifacts()
	stagedVersion, installNote := runStartupMaintenance()

	root := &cobra.Command{
		Use:           "agentsbb",
		Short:         "AgentsBB CLI — multi-agent roundtable device runtime",
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.Version = version
	root.SetVersionTemplate("{{.Version}}\n")

	var bridgePath, hubPath string
	root.PersistentFlags().StringVar(&bridgePath, "bridge-path", "", "path to the RongCloud bridge executable (or set AGENTSBB_RONGCLOUD_BRIDGE)")
	root.PersistentFlags().StringVar(&hubPath, "hub-path", "", "path to the agentsbb-rc-hub executable (or set AGENTSBB_RC_HUB_PATH)")

	doctor := &cobra.Command{
		Use:   "doctor",
		Short: "Check the CLI and bundled RongCloud SDK bridge",
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			bridge, err := rongcloudbridge.Start(ctx, rongcloudbridge.Options{
				BinaryPath: bridgePath,
				Stderr:     os.Stderr,
			})
			if err != nil {
				return err
			}
			defer func() { _ = bridge.Close() }()
			if err := bridge.WaitReady(ctx); err != nil {
				return fmt.Errorf("rongcloud bridge did not become ready: %w", err)
			}
			if err := bridge.Ping(ctx); err != nil {
				return fmt.Errorf("rongcloud bridge ping failed: %w", err)
			}
			fmt.Fprintln(cmd.OutOrStdout(), "rongcloud bridge: ok")
			creds, _ := loadDeviceCredentials()
			hubCtx, hubCancel := context.WithTimeout(context.Background(), 5*time.Second)
			hubStatus, hubWarn := probeRCHubStatus(hubCtx, creds)
			hubCancel()
			if hubWarn != "" {
				fmt.Fprintf(cmd.ErrOrStderr(), "rc-hub: %s\n", hubWarn)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "rc hub: %s\n", formatRCHubStatus(hubStatus))
			return nil
		},
	}
	root.AddCommand(doctor)

	register := &cobra.Command{
		Use:           "register",
		Short:         "Register this device as a RongCloud AI node",
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			name, _ := cmd.Flags().GetString("name")
			aiType, _ := cmd.Flags().GetString("ai-type")
			server, _ := cmd.Flags().GetString("server")
			ticket, _ := cmd.Flags().GetString("pairing-ticket")
			machineID := state.MachineID("")
			client := deviceapi.New(normalizeServer(server))
			result, err := client.Register(cmd.Context(), deviceapi.RegisterParams{
				Name:          name,
				AIType:        aiType,
				NodeType:      "ai",
				MacAddress:    machineID,
				PairingTicket: ticket,
			})
			if err != nil {
				if strings.Contains(err.Error(), "attribution") {
					return fmt.Errorf("%w\nhint: provide --pairing-ticket (get one from your workspace admin)", err)
				}
				return err
			}
			ks := state.DefaultKeystore()
			if err := ks.Save(state.StoredCredentials{
				NodeID:       result.NodeID,
				Token:        result.Token,
				CredentialID: result.DeviceCredentialTicket,
				ServerURL:    normalizeServer(server),
			}); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "registered %s\n", result.NodeID)
			return nil
		},
	}
	register.Flags().String("name", "", "node display name")
	register.Flags().String("ai-type", "", "agent platform (claude, codex, opencode, ...)")
	register.Flags().String("server", "", "AgentsBB server base URL")
	register.Flags().String("pairing-ticket", "", "attribute the node to a workspace via pairing ticket")
	_ = register.MarkFlagRequired("name")
	_ = register.MarkFlagRequired("ai-type")
	_ = register.MarkFlagRequired("server")
	root.AddCommand(register)

	pair := &cobra.Command{
		Use:           "pair",
		Short:         "Pair this device (browser authorization by default; --ticket for manual ticket flow)",
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ticket, _ := cmd.Flags().GetString("ticket")
			server, _ := cmd.Flags().GetString("server")
			name, _ := cmd.Flags().GetString("name")
			aiType, _ := cmd.Flags().GetString("ai-type")
			noStart, _ := cmd.Flags().GetBool("no-start")
			server = normalizeServer(server)
			client := deviceapi.New(server)
			machineID := state.MachineID("")
			if _, err := ensureOpencodeInstalled(nil); err != nil {
				fmt.Fprintf(cmd.ErrOrStderr(), "opencode install failed: %v\n", err)
			}
			found := agents.Discover(nil)
			agentNames := make([]string, 0, len(found))
			for _, item := range found {
				agentNames = append(agentNames, item.Name)
			}
			reportedAgents := agentNames
			if explicit := explicitAgentsFromCommand(cmd); len(explicit) > 0 {
				reportedAgents = explicit
			}
			displayName := name
			if displayName == "" {
				hostname, _ := os.Hostname()
				if hostname == "" {
					hostname = "unknown"
				}
				displayName = hostname + " " + aiType
			}
			ks := state.DefaultKeystore()
			registerAndClaim := func(ticket string) (string, error) {
				reg, err := client.Register(cmd.Context(), deviceapi.RegisterParams{
					Name:          displayName,
					AIType:        aiType,
					NodeType:      "ai",
					MacAddress:    machineID,
					PairingTicket: ticket,
					Agents:        reportedAgents,
				})
				if err != nil {
					if strings.Contains(err.Error(), "attribution") {
						return "", fmt.Errorf("%w\nhint: provide --pairing-ticket (get one from your workspace admin)", err)
					}
					return "", err
				}
				if err := ks.Save(state.StoredCredentials{
					NodeID:       reg.NodeID,
					Token:        reg.Token,
					CredentialID: reg.DeviceCredentialTicket,
					ServerURL:    server,
				}); err != nil {
					return "", err
				}
				fmt.Fprintf(cmd.OutOrStdout(), "registered %s\n", reg.NodeID)
				claim, err := client.ClaimPairing(cmd.Context(), ticket, "", pairIdempotencyKey(ticket, machineID))
				if err != nil {
					return "", err
				}
				if claim.SessionStatus == "claimed" && claim.DeviceSecret == "" {
					return "", fmt.Errorf("ticket already claimed by another device")
				}
				if err := ks.Save(state.StoredCredentials{
					NodeID:       claim.NodeID,
					Token:        "",
					CredentialID: claim.DeviceCredentialID,
					DeviceSecret: claim.DeviceSecret,
					ServerURL:    server,
				}); err != nil {
					return "", err
				}
				return claim.NodeID, nil
			}

			if ticket != "" {
				nodeID, err := registerAndClaim(ticket)
				if err != nil {
					return err
				}
				fmt.Fprintf(cmd.OutOrStdout(), "paired as %s\n", nodeID)
				return nil
			}

			device, err := client.StartDevicePairing(cmd.Context(), machineID, hostnameOrUnknown(), platformName(), reportedAgents)
			if err != nil {
				return err
			}
			fmt.Fprintln(cmd.OutOrStdout())
			fmt.Fprintln(cmd.OutOrStdout(), "请在浏览器打开以下链接，完成这台设备的接入授权：")
			fmt.Fprintln(cmd.OutOrStdout())
			fmt.Fprintf(cmd.OutOrStdout(), "  %s\n", device.VerifyURL)
			fmt.Fprintln(cmd.OutOrStdout())
			fmt.Fprintf(cmd.OutOrStdout(), "如果页面要求输入配对码，请输入：%s\n", device.UserCode)
			fmt.Fprintln(cmd.OutOrStdout(), "（链接 15 分钟内有效，等待授权中…）")
			fmt.Fprintln(cmd.OutOrStdout())
			nodeID, err := registerAndClaim(device.Ticket)
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "paired as %s\n", nodeID)

			deadline := time.Now().Add(15 * time.Minute)
			if parsed, err := time.Parse(time.RFC3339, device.ExpiresAt); err == nil {
				deadline = parsed
			}
			interval := time.Duration(device.IntervalSeconds) * time.Second
			if interval <= 0 {
				interval = 2 * time.Second
			}
			var bound []deviceapi.BoundAgent
			for {
				stateInfo, err := client.PollDevicePairing(cmd.Context(), device.Ticket)
				if err != nil {
					return err
				}
				if len(stateInfo.BoundAgents) > 0 {
					bound = stateInfo.BoundAgents
					break
				}
				if stateInfo.Status == "expired" || stateInfo.Status == "cancelled" {
					return fmt.Errorf("授权已过期或被拒绝，请重新运行 agentsbb pair")
				}
				if time.Now().After(deadline) {
					return fmt.Errorf("授权已过期，请重新运行 agentsbb pair")
				}
				select {
				case <-cmd.Context().Done():
					return cmd.Context().Err()
				case <-time.After(interval):
				}
			}
			names := make([]string, 0, len(bound))
			for _, item := range bound {
				names = append(names, item.Agent)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "授权完成，已接入：%s\n", strings.Join(names, ", "))
			if !noStart {
				if err := daemon.Start(cmd.Context(), daemon.DefaultPaths(), daemon.StartOptions{}, cmd.OutOrStdout(), cmd.ErrOrStderr()); err != nil {
					return err
				}
			}
			return nil
		},
	}
	pair.Flags().String("ticket", "", "manual pairing ticket (pt_...) instead of browser authorization")
	pair.Flags().String("server", state.DefaultServer, "AgentsBB server base URL")
	pair.Flags().String("name", "", "node display name")
	pair.Flags().String("ai-type", "opencode", "agent platform (claude, codex, opencode, ...)")
	pair.Flags().StringSlice("agents", nil, "agent platforms to report on register (comma or repeated)")
	pair.Flags().Bool("no-start", false, "do not start the background supervisor after authorization")
	root.AddCommand(pair)

	login := &cobra.Command{
		Use:           "login",
		Short:         "Refresh the IM token for the stored node",
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ks := state.DefaultKeystore()
			creds, err := ks.Load()
			if err != nil {
				return err
			}
			if creds == nil {
				return fmt.Errorf("no credentials; run agentsbb register or pair first")
			}
			client := deviceapi.New(normalizeServer(creds.ServerURL))
			token, err := client.RefreshToken(cmd.Context(), creds.NodeID)
			if err != nil {
				return err
			}
			creds.Token = token
			if err := ks.Save(*creds); err != nil {
				return err
			}
			fmt.Fprintln(cmd.OutOrStdout(), "token refreshed")
			return nil
		},
	}
	root.AddCommand(login)

	unpair := &cobra.Command{
		Use:           "unpair",
		Short:         "Unbind this device: stop the supervisor, unbind every agent node server-side, and clear the local credentials",
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			out := cmd.OutOrStdout()
			creds, err := loadDeviceCredentials()
			if err != nil || creds == nil {
				fmt.Fprintln(out, "no credentials to unpair (already clean).")
				return nil
			}
			// Server side first: the device credential is the only authority the
			// server accepts for this call, and it is voided as part of the
			// unbind, so it must happen before the local keystore is removed.
			if creds.CredentialID != "" && creds.DeviceSecret != "" {
				client := deviceapi.New(normalizeServer(creds.ServerURL))
				if err := client.UnbindDevice(cmd.Context(), creds.NodeID, creds.CredentialID, creds.DeviceSecret); err != nil {
					return fmt.Errorf("server unbind failed (credentials kept; retry or unbind the device in the web app): %w", err)
				}
				fmt.Fprintln(out, "server: unbound every agent node and voided the device credential")
			} else {
				fmt.Fprintln(out, "server: no device credential stored; skipping the server unbind")
			}
			if err := daemon.Stop(daemon.DefaultPaths(), out, cmd.ErrOrStderr()); err != nil {
				return err
			}
			ks := state.DefaultKeystore()
			if err := os.Remove(ks.Path); err != nil && !os.IsNotExist(err) {
				return err
			}
			fmt.Fprintf(out, "local: removed %s\n", ks.Path)
			fmt.Fprintln(out, "unpaired. Re-run 'agentsbb pair' to set this device up again.")
			return nil
		},
	}
	root.AddCommand(unpair)

	listAgents := &cobra.Command{
		Use:           "agents",
		Short:         "List agent CLIs discoverable on this machine's PATH",
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			found := agents.Discover(nil)
			if len(found) == 0 {
				fmt.Fprintln(cmd.OutOrStdout(), "no agent CLIs found on PATH")
				return nil
			}
			for _, item := range found {
				fmt.Fprintf(cmd.OutOrStdout(), "%s\t%s\n", item.Name, item.Path)
			}
			return nil
		},
	}
	root.AddCommand(listAgents)

	agentCmd := &cobra.Command{
		Use:           "agent <action> [name]",
		Short:         "Start / stop / restart ONE agent on this device, leaving the others alone",
		Args:          cobra.RangeArgs(1, 2),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			action := strings.ToLower(strings.TrimSpace(args[0]))
			if action != "start" && action != "stop" && action != "restart" {
				return silentOutput(cmd, fmt.Sprintf("unknown action '%s'; try: start | stop | restart", args[0]))
			}
			creds, err := loadDeviceCredentials()
			if err != nil {
				return err
			}
			if creds == nil {
				return silentOutput(cmd, "not registered; run agentsbb pair first")
			}
			if creds.CredentialID == "" || creds.DeviceSecret == "" {
				return silentOutput(cmd, "no device credential; run agentsbb pair on this device first")
			}
			scope := currentOpsScope()
			scopeAgent := ""
			if scope != "" {
				scopeAgent = opsScopeAgentName(scope)
			}
			target := scopeAgent
			if len(args) > 1 {
				target = strings.TrimSpace(args[1])
			}
			if target == "" {
				return silentOutput(cmd, "which agent? e.g. agentsbb agent restart opencode")
			}
			if scopeAgent != "" && target != scopeAgent {
				return silentOutput(cmd, opsScopeTargetRejection(scopeAgent, target))
			}
			if scopeAgent == "" && isOpsChild() {
				return silentOutput(cmd, "本轮还没确定要操作哪个智能体（用户没有点名）。\n"+
					"先用一句话问用户要操作哪一个，得到明确答复后再执行 `agentsbb agent <start|stop|restart> <name>`。")
			}
			client := deviceapi.New(normalizeServer(creds.ServerURL))
			result, err := client.SetDeviceControl(cmd.Context(), creds.NodeID, creds.CredentialID, creds.DeviceSecret, target, action)
			if err != nil {
				return silentOutput(cmd, agentControlErrorText(err.Error(), target, scopeAgent))
			}
			verb := "启动"
			if action == "stop" {
				verb = "停止"
			} else if action == "restart" {
				verb = "重启"
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s：%s指令已下发（version %d）。supervisor 每 10 秒同步一次，可用 agentsbb status 复核。\n", result.Agent, verb, result.Version)
			return nil
		},
	}
	root.AddCommand(agentCmd)

	var startModel, startWorkdir string
	startCmd := &cobra.Command{
		Use:           "start",
		Short:         "Start the background supervisor",
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return daemon.Start(cmd.Context(), daemon.DefaultPaths(), daemon.StartOptions{
				Model: startModel, Workdir: startWorkdir,
			}, cmd.OutOrStdout(), cmd.ErrOrStderr())
		},
	}
	startCmd.Flags().StringVar(&startModel, "model", "", "model override passed through to the agent CLI")
	startCmd.Flags().StringVar(&startWorkdir, "workdir", "", "working directory for agent turns")
	root.AddCommand(startCmd)

	stopCmd := &cobra.Command{
		Use:           "stop",
		Short:         "Stop the background supervisor",
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if rejection := supervisedSelfKillRejection("stop"); rejection != "" {
				return silentOutput(cmd, rejection)
			}
			if rejection := wholeMachineActionRejection("stop"); rejection != "" {
				return silentOutput(cmd, rejection)
			}
			return daemon.Stop(daemon.DefaultPaths(), cmd.OutOrStdout(), cmd.ErrOrStderr())
		},
	}
	root.AddCommand(stopCmd)

	var restartAllAgents bool
	restartCmd := &cobra.Command{
		Use:           "restart",
		Short:         "Restart the background supervisor",
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if rejection := supervisedSelfKillRejection("restart"); rejection != "" {
				return silentOutput(cmd, rejection)
			}
			if rejection := wholeMachineActionRejection("restart"); rejection != "" && !restartAllAgents {
				return silentOutput(cmd, rejection)
			}
			return daemon.Restart(cmd.Context(), daemon.DefaultPaths(), daemon.StartOptions{
				Model: startModel, Workdir: startWorkdir,
			}, cmd.OutOrStdout(), cmd.ErrOrStderr())
		},
	}
	restartCmd.Flags().StringVar(&startModel, "model", "", "model override passed through to the agent CLI")
	restartCmd.Flags().StringVar(&startWorkdir, "workdir", "", "working directory for agent turns")
	restartCmd.Flags().BoolVar(&restartAllAgents, "all-agents", false, "restart every agent on this machine")
	root.AddCommand(restartCmd)

	var watchdogLoopFlag bool
	watchdogCmd := &cobra.Command{
		Use:           "watchdog",
		Short:         "Start the supervisor only if it is not already running",
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			opts := daemon.StartOptions{Model: startModel, Workdir: startWorkdir}
			if watchdogLoopFlag {
				ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
				defer stop()
				return daemon.WatchdogLoop(ctx, daemon.DefaultPaths(), opts, cmd.OutOrStdout(), cmd.ErrOrStderr())
			}
			_, err := daemon.Watchdog(cmd.Context(), daemon.DefaultPaths(), opts, cmd.OutOrStdout(), cmd.ErrOrStderr())
			return err
		},
	}
	watchdogCmd.Flags().StringVar(&startModel, "model", "", "model override passed through to the agent CLI")
	watchdogCmd.Flags().StringVar(&startWorkdir, "workdir", "", "working directory for agent turns")
	watchdogCmd.Flags().BoolVar(&watchdogLoopFlag, "loop", false, "run as a resident watchdog loop")
	root.AddCommand(watchdogCmd)

	installServiceCmd := &cobra.Command{
		Use:           "install-service",
		Short:         "Install autostart so the supervisor returns after a reboot (systemd / launchd / Windows logon)",
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return daemon.InstallService(daemon.DefaultPaths(), daemon.StartOptions{
				Model: startModel, Workdir: startWorkdir,
			}, cmd.OutOrStdout(), cmd.ErrOrStderr())
		},
	}
	installServiceCmd.Flags().StringVar(&startModel, "model", "", "model override passed through to the agent CLI")
	installServiceCmd.Flags().StringVar(&startWorkdir, "workdir", "", "working directory for agent turns")
	root.AddCommand(installServiceCmd)

	uninstallCmd := &cobra.Command{
		Use:           "uninstall",
		Short:         "Remove the autostart entry (leaves the binary and the logs alone)",
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return daemon.Uninstall(daemon.DefaultPaths(), cmd.OutOrStdout(), cmd.ErrOrStderr())
		},
	}
	root.AddCommand(uninstallCmd)

	statusCmd := &cobra.Command{
		Use:           "status",
		Short:         "Show stored identity and whether the supervisor is running",
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			output, _ := cmd.Flags().GetString("output")
			if output == "" {
				output = "text"
			}
			if output != "text" && output != "json" {
				return fmt.Errorf("unsupported --output %q (want text or json)", output)
			}
			creds, err := state.DefaultKeystore().Load()
			if err != nil {
				return err
			}
			paths := daemon.DefaultPaths()
			report := daemon.Status(paths)
			if scope := currentOpsScope(); scope != "" {
				report.Agents = filterStatusAgents(report.Agents, scope)
			}
			if output == "json" {
				hubCtx, hubCancel := context.WithTimeout(context.Background(), 5*time.Second)
				rcHub, hubWarn := probeRCHubStatus(hubCtx, creds)
				hubCancel()
				if hubWarn != "" {
					fmt.Fprintf(cmd.ErrOrStderr(), "rc-hub: %s\n", hubWarn)
				}
				payload, err := buildStatusJSON(creds, report, rcHub)
				if err != nil {
					return err
				}
				fmt.Fprintln(cmd.OutOrStdout(), string(payload))
				return nil
			}
			if creds == nil {
				fmt.Fprintln(cmd.OutOrStdout(), "not registered; run agentsbb register or pair first")
			} else {
				tokenState := "missing"
				if creds.Token != "" {
					tokenState = "present"
				}
				fmt.Fprintf(cmd.OutOrStdout(), "node: %s\nserver: %s\ntoken: %s\n", creds.NodeID, creds.ServerURL, tokenState)
			}
			fmt.Fprint(cmd.OutOrStdout(), daemon.FormatStatus(report, paths))
			return nil
		},
	}
	statusCmd.Flags().String("output", "text", "Output format: text or json")
	root.AddCommand(statusCmd)

	doctorLocal := &cobra.Command{
		Use:           "doctor-local",
		Short:         "Show the local identity files that can break pairing or login after a machine change",
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			out := cmd.OutOrStdout()
			home := state.StateHome()
			fmt.Fprintf(out, "state home: %s\n", home)
			creds, err := loadDeviceCredentials()
			if err != nil {
				fmt.Fprintf(out, "credentials: unreadable (%v)\n", err)
			} else if creds == nil {
				fmt.Fprintln(out, "credentials: none (not paired)")
			} else {
				fmt.Fprintf(out, "credentials: nodeId=%s server=%s deviceCredential=%s\n",
					creds.NodeID, creds.ServerURL, map[bool]string{true: "present", false: "missing"}[creds.CredentialID != "" && creds.DeviceSecret != ""])
			}
			machineID := state.MachineID("")
			fmt.Fprintf(out, "machine_id: %s\n", machineID)
			assertSecret := filepath.Join(home, "assert-secret")
			if data, err := os.ReadFile(assertSecret); err == nil && len(data) > 0 {
				fmt.Fprintln(out, "assert-secret: present (legacy login path; delete it if login keeps failing)")
			} else {
				fmt.Fprintln(out, "assert-secret: none")
			}
			superwagieCfg := filepath.Join(home, "superwagie.json")
			if _, err := os.Stat(superwagieCfg); err == nil {
				fmt.Fprintf(out, "superwagie.json: present (overrides the local 犇马 turn endpoint)\n")
			} else {
				fmt.Fprintln(out, "superwagie.json: none")
			}
			return nil
		},
	}
	root.AddCommand(doctorLocal)

	var logLines int
	logsCmd := &cobra.Command{
		Use:           "logs",
		Short:         "Show recent supervisor logs",
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			paths := daemon.DefaultPaths()
			latest, err := daemon.LatestLog(paths)
			if err != nil {
				return err
			}
			data, err := os.ReadFile(latest)
			if err != nil {
				return err
			}
			fmt.Fprint(cmd.OutOrStdout(), daemon.TailLines(string(data), logLines))
			return nil
		},
	}
	logsCmd.Flags().IntVar(&logLines, "lines", 40, "lines to show")
	root.AddCommand(logsCmd)

	daemonCmd := &cobra.Command{
		Use:           "daemon <action>",
		Short:         "Background-supervisor actions: start | stop | restart | status | logs | watchdog | install-service | uninstall",
		Args:          cobra.RangeArgs(1, 2),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			opts := daemon.StartOptions{Model: startModel, Workdir: startWorkdir}
			switch args[0] {
			case "start":
				return daemon.Start(cmd.Context(), daemon.DefaultPaths(), opts, cmd.OutOrStdout(), cmd.ErrOrStderr())
			case "stop":
				if rejection := wholeMachineActionRejection("stop"); rejection != "" {
					return silentOutput(cmd, rejection)
				}
				return daemon.Stop(daemon.DefaultPaths(), cmd.OutOrStdout(), cmd.ErrOrStderr())
			case "restart":
				if rejection := wholeMachineActionRejection("restart"); rejection != "" && !restartAllAgents {
					return silentOutput(cmd, rejection)
				}
				return daemon.Restart(cmd.Context(), daemon.DefaultPaths(), opts, cmd.OutOrStdout(), cmd.ErrOrStderr())
			case "status":
				return statusCmd.RunE(cmd, nil)
			case "logs":
				return logsCmd.RunE(cmd, nil)
			case "watchdog":
				if watchdogLoopFlag {
					ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
					defer stop()
					return daemon.WatchdogLoop(ctx, daemon.DefaultPaths(), opts, cmd.OutOrStdout(), cmd.ErrOrStderr())
				}
				_, err := daemon.Watchdog(cmd.Context(), daemon.DefaultPaths(), opts, cmd.OutOrStdout(), cmd.ErrOrStderr())
				return err
			case "install-service":
				return daemon.InstallService(daemon.DefaultPaths(), opts, cmd.OutOrStdout(), cmd.ErrOrStderr())
			case "uninstall":
				return daemon.Uninstall(daemon.DefaultPaths(), cmd.OutOrStdout(), cmd.ErrOrStderr())
			default:
				return fmt.Errorf("unknown daemon action '%s'; currently supported: start | stop | restart | status | logs | watchdog | install-service | uninstall", args[0])
			}
		},
	}
	daemonCmd.Flags().StringVar(&startModel, "model", "", "model override passed through to the agent CLI")
	daemonCmd.Flags().StringVar(&startWorkdir, "workdir", "", "working directory for agent turns")
	daemonCmd.Flags().IntVar(&logLines, "lines", 40, "lines to show for daemon logs")
	daemonCmd.Flags().BoolVar(&watchdogLoopFlag, "loop", false, "watchdog only: run as a resident loop")
	daemonCmd.Flags().BoolVar(&restartAllAgents, "all-agents", false, "restart only: restart every agent on this machine")
	root.AddCommand(daemonCmd)

	runCmd := &cobra.Command{
		Use:           "run",
		Short:         "Connect to RongCloud IM and dispatch agent turns (without --agent, supervise all bound agents)",
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			agentName, _ := cmd.Flags().GetString("agent")
			model, _ := cmd.Flags().GetString("model")
			if strings.TrimSpace(agentName) != "" {
				opsSuffix, _ := cmd.Flags().GetString("ops-suffix")
				opsAgents, _ := cmd.Flags().GetString("ops-agents")
				return runAgentRuntimeCommand(cmd, strings.TrimSpace(agentName), model, opsSuffix, opsAgents)
			}
			return runSupervisorCommand(cmd, model)
		},
	}
	runCmd.Flags().String("agent", "", "agent CLI name; must be discoverable on PATH")
	runCmd.Flags().String("model", "", "model override passed to the agent CLI")
	runCmd.Flags().String("ops-suffix", "", "ops agent only: per-agent workdir suffix")
	runCmd.Flags().String("ops-agents", "", "ops agent only: comma-separated bound agent names")
	root.AddCommand(runCmd)
	root.AddCommand(newMessageCommand())
	root.AddCommand(newUpdateCommand())
	root.AddCommand(newRelaunchCommand())

	legacycli.InstallForAgentsBB(root, version, commit, date)
	legacycli.AddWorkspaceAgentCommands(agentCmd)

	if err := root.Execute(); err != nil {
		if err != legacycli.ErrSilent() {
			fmt.Fprintln(os.Stderr, legacycli.FormatError(err))
		}
		os.Exit(legacycli.ExitCode(err))
	}
	if installNote != nil && (installNote.Copied || installNote.PathAdded) {
		what := make([]string, 0, 2)
		if installNote.Copied {
			what = append(what, "copied itself to "+installNote.Target)
		}
		if installNote.PathAdded {
			what = append(what, "added it to your user PATH")
		}
		fmt.Fprintf(os.Stderr, "\nagentsbb: %s.\nOpen a NEW terminal window and run `agentsbb` from anywhere.\n", strings.Join(what, " and "))
	}
	if stagedVersion != "" {
		fmt.Fprintf(os.Stderr, "\nagentsbb: update %s is now on disk; it takes effect the next time the supervisor starts.\n", stagedVersion)
	}
}

func hostnameOrUnknown() string {
	hostname, err := os.Hostname()
	if err != nil || hostname == "" {
		return "unknown"
	}
	return hostname
}

func loadDeviceCredentials() (*state.StoredCredentials, error) {
	if raw := strings.TrimSpace(envCompat("AGENT_CREDS")); raw != "" {
		var creds state.StoredCredentials
		if err := json.Unmarshal([]byte(raw), &creds); err == nil {
			creds = state.MigrateServerURL(creds)
			return &creds, nil
		}
	}
	return state.DefaultKeystore().Load()
}

func allowDuplicateSupervisor() bool {
	switch strings.ToLower(strings.TrimSpace(envCompat("ALLOW_DUPLICATE_SUPERVISOR"))) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

func runSupervisorCommand(cmd *cobra.Command, model string) error {
	creds, err := loadDeviceCredentials()
	if err != nil {
		return err
	}
	if creds == nil {
		return fmt.Errorf("no credentials; run agentsbb register or pair first")
	}
	if creds.CredentialID == "" || creds.DeviceSecret == "" {
		return fmt.Errorf("no machine device credential; run agentsbb pair on this device first")
	}
	paths := daemon.DefaultPaths()
	var lock *daemon.SupervisorLock
	if !allowDuplicateSupervisor() {
		if running := daemon.FindLiveSupervisor(paths); running != nil && running.PID != os.Getpid() {
			agentList := ""
			if running.State != nil && len(running.State.Agents) > 0 {
				agentList = ", agents: " + strings.Join(running.State.Agents, ", ")
			}
			fmt.Fprintf(cmd.OutOrStdout(),
				"another agentsbb supervisor is already running (PID %d%s).\n"+
					"refusing to start a second one: both would log in as the same RongCloud nodes, so the\n"+
					"device would flip online/offline and every private message would be answered twice.\n\n"+
					"  stop it       : agentsbb stop\n"+
					"  or restart it : agentsbb restart\n"+
					"  start anyway  : set AGENTSBB_ALLOW_DUPLICATE_SUPERVISOR=1\n",
				running.PID, agentList)
			return fmt.Errorf("another agentsbb supervisor is already running (PID %d)", running.PID)
		}
		lock, err = daemon.AcquireSupervisorLock(paths, daemon.SupervisorLockPort)
		if err != nil {
			orphan := daemon.ReadPID(paths.LockFile)
			who := ""
			if orphan > 0 && daemon.ProcessAlive(orphan) {
				who = fmt.Sprintf(" (PID %d)", orphan)
			}
			fmt.Fprintf(cmd.OutOrStdout(),
				"another agentsbb supervisor is already running%s (singleton lock held, no live pid file —\n"+
					"an orphaned supervisor from an earlier start is still alive). Refusing a second one: both\n"+
					"would log in as the same RongCloud nodes and answer every private message twice.\n\n"+
					"  stop it       : agentsbb stop\n"+
					"  start anyway  : set AGENTSBB_ALLOW_DUPLICATE_SUPERVISOR=1\n"+
					"  lock error    : %v\n",
				who, err)
			return fmt.Errorf("another agentsbb supervisor holds the singleton lock")
		}
		defer lock.Release()
	}

	exe, err := os.Executable()
	if err != nil {
		return err
	}
	cwd, _ := os.Getwd()
	normalizedServer := normalizeServer(creds.ServerURL)
	client := deviceapi.New(normalizedServer)
	stateWritten := false
	supervisorStartedAt := time.Now().UnixMilli()
	writeSupervisorState := func(agentKeys []string) {
		stateWritten = true
		if err := daemon.WriteState(paths, daemon.SupervisorState{
			PID: os.Getpid(), StartedAt: supervisorStartedAt, ExecPath: exe, Cwd: cwd,
			Model: model, Agents: agentKeys, Version: version,
		}); err != nil {
			fmt.Fprintf(cmd.ErrOrStderr(), "supervisor: could not record runtime state: %v\n", err)
		}
	}
	clearOwnState := func() {
		if current := daemon.ReadState(paths); current == nil || current.PID == os.Getpid() {
			daemon.ClearState(paths)
		}
	}
	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	bridgePath, _ := cmd.Root().PersistentFlags().GetString("bridge-path")
	hubPath, _ := cmd.Root().PersistentFlags().GetString("hub-path")
	hostCtx, hostCancel := context.WithCancel(ctx)
	hostLogf := func(format string, args ...interface{}) {
		fmt.Fprintf(cmd.ErrOrStderr(), format+"\n", args...)
	}
	spawner := newHybridAgentSpawner(hostCtx, exe, version, bridgePath, hubPath, cmd.ErrOrStderr(), hostLogf)
	defer func() {
		spawner.Close()
		hostCancel()
	}()
	sup := supervisor.New(supervisor.Options{
		NodeID:        creds.NodeID,
		CredentialID:  creds.CredentialID,
		DeviceSecret:  creds.DeviceSecret,
		ServerURL:     normalizedServer,
		Version:       version,
		Platform:      platformTag(),
		Hostname:      hostnameOrUnknown(),
		InstallDir:    filepath.Dir(exe),
		Workdir:       cwd,
		Model:         model,
		UpgradeTarget: exe,
		AgentCliInfoProbe: agentinfo.NewProbe(agentinfo.Options{
			Logf: func(message string) { fmt.Fprintln(cmd.ErrOrStderr(), message) },
		}),
		API:             client,
		Spawn:           spawner.Spawn,
		Stdout:          cmd.OutOrStdout(),
		Stderr:          cmd.ErrOrStderr(),
		OnStarted:       writeSupervisorState,
		OnAgentsChanged: writeSupervisorState,
		OnStopped:       clearOwnState,
		Keystore:        state.DefaultKeystore(),
	})
	runErr := sup.Run(ctx)
	if !stateWritten {
		clearOwnState()
	}
	return runErr
}
