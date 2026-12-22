package main

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/xuangene/xuangene/server/internal/cli"
)

var setupCmd = &cobra.Command{
	Use:   "setup",
	Short: "Configure the CLI, authenticate, and start the daemon",
	Long: `Configures the CLI to connect to Xuangene Cloud (xuangene.local), then
authenticates via browser and starts the agent daemon.

If a configuration already exists, you will be prompted before overwriting.

Use 'xuangene setup self-host' to connect to a self-hosted server instead.

If you run this command over SSH on a remote machine, keep the localhost
callback and follow the SSH tunnel hint printed during browser login. If your
browser can reach this CLI directly on a private network address, pass
--callback-host <host-or-ip>.

Use --profile to create an isolated configuration for a separate environment:
  xuangene setup self-host --profile staging --server-url https://api-staging.co`,
	RunE: runSetupCloud,
}

var setupCloudCmd = &cobra.Command{
	Use:   "cloud",
	Short: "Configure the CLI for Xuangene Cloud (xuangene.local)",
	Long: `Explicitly configures the CLI to connect to Xuangene Cloud (xuangene.local).

If you run this command over SSH on a remote machine, keep the localhost
callback and follow the SSH tunnel hint printed during browser login. If your
browser can reach this CLI directly on a private network address, pass
--callback-host <host-or-ip>.

This is equivalent to running 'xuangene setup' without a subcommand.`,
	RunE: runSetupCloud,
}

var setupSelfHostCmd = &cobra.Command{
	Use:   "self-host",
	Short: "Configure the CLI for a self-hosted Xuangene server",
	Long: `Configures the CLI to connect to a self-hosted Xuangene server.

By default, connects to http://localhost:8080 (backend) and http://localhost:3000 (frontend).
Use --server-url and --app-url to specify a custom server (e.g. an on-premise deployment).

If you run this command from a different machine than the server, also pass
--callback-host <host-or-ip-the-browser-can-reach-back-to-this-machine-on> so
the OAuth login flow can return the token to the CLI.

Examples:
  xuangene setup self-host
  xuangene setup self-host --server-url https://api.internal.co --app-url https://app.internal.co
  xuangene setup self-host --port 9090 --frontend-port 4000`,
	RunE: runSetupSelfHost,
}

func init() {
	// === KF-BEGIN (b5d9e3a7-2c8f-4d41-9e63-7a1f4c8b2d05) UniHub handoff flag（setup 及子命令继承） ===
	setupCmd.PersistentFlags().Bool(kfUnihubHandoffFlag, false, "Authenticate using a one-time UniHub handoff code from XUANGENE_UNIHUB_HANDOFF (non-interactive)")
	// === KF-END (d6e0f4b8-3d9a-4b52-8f74-8b2a5d9c3e16) ===
	setupCmd.Flags().String(callbackHostFlag, "", callbackHostFlagHelp)
	setupCloudCmd.Flags().String(callbackHostFlag, "", callbackHostFlagHelp)

	setupSelfHostCmd.Flags().String("server-url", "", "Backend server URL (e.g. https://api.internal.co) (env: XUANGENE_SERVER_URL)")
	setupSelfHostCmd.Flags().String("app-url", "", "Frontend app URL (e.g. https://app.internal.co) (env: XUANGENE_APP_URL)")
	setupSelfHostCmd.Flags().Int("port", 8080, "Backend server port (used when --server-url is not set)")
	setupSelfHostCmd.Flags().Int("frontend-port", 3000, "Frontend port (used when --app-url is not set)")
	setupSelfHostCmd.Flags().String(callbackHostFlag, "", callbackHostFlagHelp)

	setupCmd.AddCommand(setupCloudCmd)
	setupCmd.AddCommand(setupSelfHostCmd)
}

// printConfigLocation prints the config file path and profile name.
func printConfigLocation(profile string) {
	path, err := cli.CLIConfigPathForProfile(profile)
	if err != nil {
		return
	}
	if profile != "" {
		fmt.Fprintf(os.Stderr, "  profile:    %s\n", profile)
	}
	fmt.Fprintf(os.Stderr, "  config:     %s\n", path)
}

// confirmOverwrite checks for an existing config and prompts the user before
// overwriting it. newServerURL/newAppURL are the values setup is about to
// write; they are shown as "old -> new" when they differ from the current
// config so the user can see the passed flags/env were received rather than
// silently ignored. Returns true if we should proceed, false if the user
// declined.
func confirmOverwrite(profile, newServerURL, newAppURL string) (bool, error) {
	cfg, err := cli.LoadCLIConfigForProfile(profile)
	if err != nil {
		return true, nil // can't load → treat as no config
	}
	if cfg.ServerURL == "" {
		return true, nil // no server configured → fresh config
	}

	// === KF-BEGIN (8c4d5e6f-7a8b-4c9d-a0e1-f2a3b4c5d6e7) ===
	// Only the server connection is replaced; say so, and show the workspace
	// root the user would otherwise assume was about to be lost.
	fmt.Fprint(os.Stderr, kfFormatSetupOverwritePrompt(cfg, newServerURL, newAppURL))
	// === KF-END (9d5e6f7a-8b9c-4dae-b1f2-a3b4c5d6e7f8) ===

	reader := bufio.NewReader(os.Stdin)
	answer, _ := reader.ReadString('\n')
	answer = strings.TrimSpace(strings.ToLower(answer))
	if answer != "y" && answer != "yes" {
		fmt.Fprintln(os.Stderr, "Aborted.")
		return false, nil
	}
	return true, nil
}

// formatURLChange renders "old -> new" when setup is about to change the value,
// or just the current value when it stays the same.
func formatURLChange(oldVal, newVal string) string {
	if newVal != "" && newVal != oldVal {
		return fmt.Sprintf("%s  ->  %s", oldVal, newVal)
	}
	return oldVal
}

func runSetupCloud(cmd *cobra.Command, args []string) error {
	if err := requireHumanLocalCommand("setup"); err != nil {
		return err
	}
	// === KF-BEGIN (1b2c3d4e-5f60-4a71-8b92-9c0d1e2f3a4b) handoff setup 先消费并清除 env ===
	if kfUnihubHandoffFlagValue(cmd) {
		if err := kfPrepareSetupHandoffCode(cmd); err != nil {
			return err
		}
	}
	// === KF-END (2c3d4e5f-6071-4b82-9ca3-0d1e2f3a4b5c) ===
	profile := resolveProfile(cmd)

	// === KF-BEGIN (114c266f-02ba-4b19-8117-ad395ed1d6b9) ===
	// 私有部署：默认地址由构建期嵌入的 kf_cloud_defaults.json 决定，不写死官方云。
	serverURL, appURL, err := cloudDefaults()
	if err != nil {
		return err
	}
	// 以现有配置为基底，只替换服务器连接：workspaces_root 等本机偏好必须保留，
	// 否则重跑 setup 会把 daemon 正在用的工作目录静默清回默认值。
	existing, _ := cli.LoadCLIConfigForProfile(profile)
	cfg := kfConfigForSetup(existing, serverURL, appURL)
	// === KF-END (f38afe23-a49b-458d-a86e-30b0ba1ce366) ===

	// === KF-BEGIN (e9b1c5d3-4a0e-4c63-9d85-6f3b2a1e7c04) handoff setup 不读 stdin ===
	if ok, err := kfConfirmOverwriteForSetup(cmd, profile, cfg.ServerURL, cfg.AppURL); err != nil {
		return err
	} else if !ok {
		return nil
	}
	// === KF-END (f1c2d6e4-5b1f-4d74-8e96-7a4c3b2f8d15) ===

	if err := cli.SaveCLIConfigForProfile(cfg, profile); err != nil {
		return fmt.Errorf("save config: %w", err)
	}

	// === KF-BEGIN (9a51e127-a9ca-48dd-872a-353c6e988ea8) ===
	fmt.Fprintf(os.Stderr, "Configured for Xuangene Cloud (%s).\n", cfg.AppURL)
	// === KF-END (b5fac6f1-b3d5-4a50-8f63-dd8fe733cad3) ===
	fmt.Fprintf(os.Stderr, "  server_url: %s\n", cfg.ServerURL)
	fmt.Fprintf(os.Stderr, "  app_url:    %s\n", cfg.AppURL)
	printConfigLocation(profile)

	// Authenticate.
	fmt.Fprintln(os.Stderr, "")
	if err := runLogin(cmd, args); err != nil {
		return err
	}

	if err := runDaemonAfterSetup(cmd, args); err != nil {
		return fmt.Errorf("start or restart daemon: %w", err)
	}
	// === KF-BEGIN (c1d2e3f4-5a6b-4c7d-8e9f-0a1b2c3d4e5f) ===
	fmt.Fprintln(os.Stderr, "Tip: run 'xuangene daemon autostart enable' to start the daemon at login.")
	// === KF-END (d2e3f4a5-6b7c-4d8e-9fa0-1b2c3d4e5f6a) ===
	fmt.Fprintln(os.Stderr, "\n✓ Setup complete! Your machine is now connected to Xuangene.")

	return nil
}

func runSetupSelfHost(cmd *cobra.Command, args []string) error {
	if err := requireHumanLocalCommand("setup"); err != nil {
		return err
	}
	// === KF-BEGIN (3d4e5f60-7182-4c93-8db4-1e2f3a4b5c6d) handoff setup 先消费并清除 env ===
	if kfUnihubHandoffFlagValue(cmd) {
		if err := kfPrepareSetupHandoffCode(cmd); err != nil {
			return err
		}
	}
	// === KF-END (4e5f6071-8293-4da4-9ec5-2f3a4b5c6d7e) ===
	profile := resolveProfile(cmd)

	// Resolve the target URLs before confirming the overwrite so the prompt can
	// show the incoming values ("old -> new"), making it clear the passed flags
	// were received.
	//
	// Honor XUANGENE_SERVER_URL / XUANGENE_APP_URL when the matching flag is not
	// set — consistent with the rest of the CLI (resolveServerURL) and with the
	// env vars documented on the root --server-url flag and in `xuangene --help`.
	// Before this, setup self-host read only the flags, so a self-hoster who set
	// XUANGENE_SERVER_URL still got the localhost default and an "unreachable"
	// error (GitHub #3912).
	existing, _ := cli.LoadCLIConfigForProfile(profile)
	serverURL, userProvidedServerURL := resolveSelfHostServerURL(cmd, existing)
	appURL := resolveSelfHostAppURL(cmd, existing)
	frontendPort, _ := cmd.Flags().GetInt("frontend-port")

	if appURL == "" {
		if userProvidedServerURL && !serverHostIsLocal(serverURL) {
			// We can't guess the frontend URL for a remote server: api.x.co
			// and app.x.co, or an https-fronted deployment, would silently
			// produce a broken login URL. Ask the user instead.
			// === KF-BEGIN (a2d3e7f5-6c20-4e85-9fa7-8b5d4c3a9e26) handoff 不读 stdin ===
			// 已有 config 的 AppURL 由 resolveSelfHostAppURL 沿用；此处仅 appURL 确实为空才报错。
			if kfUnihubHandoffFlagValue(cmd) {
				return fmt.Errorf("--app-url is required when --server-url points at a remote host (e.g. --app-url https://app.internal.co)")
			}
			// === KF-END (b3e4f8a6-7d31-4f96-a0b8-9c6e5d4b0f37) ===
			entered, err := promptAppURL(serverURL)
			if err != nil {
				return err
			}
			if entered == "" {
				return fmt.Errorf("--app-url is required when --server-url points at a remote host (e.g. --app-url https://app.internal.co)")
			}
			appURL = entered
		} else {
			appURL = fmt.Sprintf("http://localhost:%d", frontendPort)
		}
	}

	// === KF-BEGIN (c4f5a9b7-8e42-4a07-b1c9-0d7f6e5c1a48) handoff setup 不读 stdin ===
	if ok, err := kfConfirmOverwriteForSetup(cmd, profile, serverURL, appURL); err != nil {
		return err
	} else if !ok {
		return nil
	}
	// === KF-END (d5a6b0c8-9f53-4b18-c2da-1e8a7f6d2b59) ===

	// Probe before persisting anything. A failed setup must never overwrite a
	// working config or wipe the saved token: persistSelfHostConfigIfReachable
	// writes only when the server answers, so an unreachable host leaves the
	// existing config untouched and the user stays logged in.
	reachable, err := persistSelfHostConfigIfReachable(serverURL, appURL, profile, probeServer)
	if err != nil {
		return fmt.Errorf("save config: %w", err)
	}
	if !reachable {
		fmt.Fprintf(os.Stderr, "\n⚠ Server at %s is not reachable.\n", serverURL)
		fmt.Fprintln(os.Stderr, "  Your existing configuration was left unchanged.")
		fmt.Fprintln(os.Stderr, "  Verify the URL, then re-run 'xuangene setup self-host' once it's reachable.")
		// === KF-BEGIN (5f607182-93a4-4eb5-8fd6-3a4b5c6d7e8f) handoff 不可达必须非零退出 ===
		if kfUnihubHandoffFlagValue(cmd) {
			return fmt.Errorf("server at %s is not reachable", serverURL)
		}
		// === KF-END (60718293-a4b5-4fc6-90e7-4b5c6d7e8f90) ===
		return nil
	}

	fmt.Fprintln(os.Stderr, "Configured for self-hosted server.")
	fmt.Fprintf(os.Stderr, "  server_url: %s\n", serverURL)
	fmt.Fprintf(os.Stderr, "  app_url:    %s\n", appURL)
	printConfigLocation(profile)

	// Authenticate.
	fmt.Fprintln(os.Stderr, "")
	if err := runLogin(cmd, args); err != nil {
		return err
	}

	if err := runDaemonAfterSetup(cmd, args); err != nil {
		return fmt.Errorf("start or restart daemon: %w", err)
	}
	// === KF-BEGIN (a2b3c4d5-6e7f-4a8b-9c0d-1e2f3a4b5c6d) ===
	fmt.Fprintln(os.Stderr, "Tip: run 'xuangene daemon autostart enable' to start the daemon at login.")
	// === KF-END (b3c4d5e6-7f8a-4b9c-0d1e-2f3a4b5c6d7e) ===
	fmt.Fprintln(os.Stderr, "\n✓ Setup complete! Your machine is now connected to Xuangene.")

	return nil
}

// runDaemonAfterSetup makes the freshly authenticated profile effective in
// the daemon process. A daemon reads its server URL and token only at startup,
// so merely overwriting config.json while one is already running leaves it
// connected to the previous deployment. Restart that profile when needed;
// otherwise perform the normal first start.
func runDaemonAfterSetup(cmd *cobra.Command, args []string) error {
	profile := resolveProfile(cmd)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	health := checkDaemonHealthOnPort(ctx, healthPortForProfile(profile))

	return dispatchDaemonAfterSetup(
		cmd,
		args,
		health,
		func(cmd *cobra.Command, _ []string) error {
			return runDaemonBackground(cmd)
		},
		runDaemonRestart,
	)
}

type setupDaemonRunner func(*cobra.Command, []string) error

func dispatchDaemonAfterSetup(
	cmd *cobra.Command,
	args []string,
	health map[string]any,
	start setupDaemonRunner,
	restart setupDaemonRunner,
) error {
	if daemonAlive(health) {
		if activeTasks := daemonActiveTaskCount(health); activeTasks > 0 {
			taskLabel := "tasks"
			if activeTasks == 1 {
				taskLabel = "task"
			}
			restartCmd := "xuangene daemon restart"
			if profile := resolveProfile(cmd); profile != "" {
				restartCmd += " --profile " + profile
			}
			return fmt.Errorf(
				"daemon has %d active %s; setup saved the new configuration but left the running daemon unchanged to avoid cancelling work. Wait for the active work to finish, then run '%s' to apply the new configuration",
				activeTasks,
				taskLabel,
				restartCmd,
			)
		}
		fmt.Fprintln(os.Stderr, "\nRestarting daemon to apply the new configuration...")
		return restart(cmd, args)
	}

	fmt.Fprintln(os.Stderr, "\nStarting daemon...")
	return start(cmd, args)
}

func daemonActiveTaskCount(health map[string]any) int64 {
	switch count := health["active_task_count"].(type) {
	case float64:
		return int64(count)
	case int:
		return int64(count)
	case int64:
		return count
	default:
		return 0
	}
}

// persistSelfHostConfigIfReachable probes serverURL and, only when it answers,
// overwrites the profile config with the given self-host URLs. When the server
// is unreachable it leaves any existing config — and its auth token — untouched
// and returns false, so a failed `setup self-host` never logs the user out or
// clobbers a working config (the original ordering saved first, then probed,
// then bailed — wiping the token on every failed probe). The prober is injected
// so tests can exercise both branches without real network I/O.
func persistSelfHostConfigIfReachable(serverURL, appURL, profile string, probe func(string) bool) (bool, error) {
	if !probe(serverURL) {
		return false, nil
	}
	// === KF-BEGIN (a4f1c2d3-e4b5-4f60-9a71-b8c9d0e1f2a3) ===
	// Base the write on the existing config so local preferences survive; the
	// probe above already ran, so an unreachable server still writes nothing.
	existing, _ := cli.LoadCLIConfigForProfile(profile)
	cfg := kfConfigForSetup(existing, serverURL, appURL)
	// === KF-END (b5a2d3e4-f5c6-4a71-8b82-c9d0e1f2a3b4) ===
	if err := cli.SaveCLIConfigForProfile(cfg, profile); err != nil {
		return false, err
	}
	return true, nil
}

// resolveSelfHostServerURL picks the backend URL for `setup self-host`: the
// --server-url flag wins, then the XUANGENE_SERVER_URL env var (consistent with
// the rest of the CLI and the env var documented on the root flag), then an
// already-configured server_url from the existing config, then the localhost
// default built from --port. userProvided is true when the URL came from the
// user (flag, env, or an existing config) rather than the localhost fallback —
// the caller uses it to decide whether a remote host needs an explicit app_url.
//
// Falling back to existing.ServerURL means re-running setup self-host (e.g. to
// re-login or restart the daemon) keeps a configured remote deployment instead
// of silently resetting it to http://localhost:8080. An explicit --port opts
// back into the localhost path for the local-dev case.
//
// A user-supplied URL is run through normalizeAPIBaseURL, the same path
// resolveServerURL uses: XUANGENE_SERVER_URL is documented as a ws:// daemon
// address (e.g. ws://localhost:8080/ws), so the ws/wss form and a trailing /ws
// are accepted and converted to the http(s) base that the reachability probe
// and the stored server_url expect.
func resolveSelfHostServerURL(cmd *cobra.Command, existing cli.CLIConfig) (serverURL string, userProvided bool) {
	if v := cli.FlagOrEnv(cmd, "server-url", "XUANGENE_SERVER_URL", ""); v != "" {
		return normalizeAPIBaseURL(v), true
	}
	if !cmd.Flags().Changed("port") && existing.ServerURL != "" {
		// `config set server_url` stores the value as-is, so it may be the
		// documented ws:// daemon form; normalize it to the http(s) base the
		// probe and stored server_url expect, like resolveServerURL does.
		return normalizeAPIBaseURL(existing.ServerURL), true
	}
	port, _ := cmd.Flags().GetInt("port")
	return fmt.Sprintf("http://localhost:%d", port), false
}

// resolveSelfHostAppURL resolves the frontend URL for `setup self-host`: the
// --app-url flag wins, then XUANGENE_APP_URL, then an already-configured app_url
// from the existing config (unless --frontend-port was passed). Returns "" when
// none of those is set, leaving the caller to infer it — prompt for a remote
// host, or fall back to localhost:<frontend-port>.
//
// Mirrors resolveSelfHostServerURL so re-running setup self-host keeps a
// configured remote frontend instead of resetting it to localhost. Unlike
// server_url, app_url is a plain frontend URL rather than a ws:// daemon
// address, so it is used as-is without normalizeAPIBaseURL.
func resolveSelfHostAppURL(cmd *cobra.Command, existing cli.CLIConfig) string {
	if v := cli.FlagOrEnv(cmd, "app-url", "XUANGENE_APP_URL", ""); v != "" {
		return v
	}
	if !cmd.Flags().Changed("frontend-port") && existing.AppURL != "" {
		return existing.AppURL
	}
	return ""
}

// serverHostIsLocal reports whether serverURL points at the same machine as
// the CLI (loopback literal or "localhost"). Used to decide whether to infer
// app_url from server_url or fall back to the local-dev default.
func serverHostIsLocal(serverURL string) bool {
	parsed, err := url.Parse(serverURL)
	if err != nil {
		return false
	}
	h := parsed.Hostname()
	if h == "localhost" {
		return true
	}
	if ip := net.ParseIP(h); ip != nil {
		return ip.IsLoopback()
	}
	return false
}

// promptAppURL asks the user for the frontend URL interactively. We can't
// derive it from a remote server_url — api.example.com ≠ app.example.com in
// most production setups — so guessing would just defer the failure to the
// browser login step. Returns an empty string if the user hits enter.
func promptAppURL(serverURL string) (string, error) {
	fmt.Fprintf(os.Stderr, "No --app-url provided, and --server-url (%s) is remote.\n", serverURL)
	fmt.Fprint(os.Stderr, "Enter the frontend app URL (e.g. https://app.internal.co): ")
	reader := bufio.NewReader(os.Stdin)
	line, err := reader.ReadString('\n')
	if err != nil && line == "" {
		return "", nil
	}
	return strings.TrimRight(strings.TrimSpace(line), "/"), nil
}

// probeServer checks whether a Xuangene backend is reachable at the given URL.
func probeServer(baseURL string) bool {
	url := strings.TrimRight(baseURL, "/") + "/health"
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return false
	}

	resp, err := (&http.Client{Timeout: 2 * time.Second}).Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}
