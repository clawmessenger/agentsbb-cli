package main

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
	"unicode"

	deviceapi "github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/api"
	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/daemon"
	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/install"
	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/selfupdate"
	"github.com/spf13/cobra"
)

func handleLegacyCompatForwarding() {
	if runtime.GOOS != "windows" {
		return
	}
	exe, err := os.Executable()
	if err != nil || !install.IsLegacyExeName(exe, runtime.GOOS) {
		return
	}
	sibling := filepath.Join(filepath.Dir(exe), "agentsbb.exe")
	if _, err := os.Stat(sibling); err != nil {
		return
	}
	fmt.Fprint(os.Stderr, "警告：clawmessenger 命令已更名为 agentsbb，本入口将在未来一至两个版本移除。\n"+
		"Warning: the 'clawmessenger' command has been renamed to 'agentsbb'; this shim will be removed in an upcoming release.\n")
	forwarded := exec.Command(sibling, os.Args[1:]...)
	forwarded.Stdin = os.Stdin
	forwarded.Stdout = os.Stdout
	forwarded.Stderr = os.Stderr
	if err := forwarded.Run(); err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			os.Exit(exitErr.ExitCode())
		}
		os.Exit(1)
	}
	os.Exit(0)
}

func runStartupMaintenance() (string, *install.InstallResult) {
	if strings.TrimSpace(os.Getenv("AGENTSBB_DISABLE_STARTUP_MAINTENANCE")) != "" {
		return "", nil
	}
	exe, err := os.Executable()
	if err != nil || exe == "" {
		return "", nil
	}
	if healed := selfupdate.HealInstall(exe); healed.Healed {
		from := healed.Staged
		if from == "" {
			from = healed.From
		}
		fmt.Fprintf(os.Stderr, "agentsbb: restored %s from %s\n", exe, from)
	}
	stagedVersion := ""
	if applied := selfupdate.ApplyStagedUpdate(exe, runtime.GOOS); applied.Applied {
		stagedVersion = applied.Version
	}
	selfupdate.CleanupStaleBackups(exe, 1)
	installNote := install.EnsureInstalled()
	if install.IsLegacyExeName(exe, runtime.GOOS) {
		_, _ = install.TakeOverLegacy(daemon.DefaultPaths(), daemon.StartOptions{})
	}
	return stagedVersion, installNote
}

func newUpdateCommand() *cobra.Command {
	var check, force, noRestart bool
	cmd := &cobra.Command{
		Use:           "update",
		Short:         "Download the latest build, verify it, and restart the supervisor into it",
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runUpdateCommand(cmd, check, force, noRestart)
		},
	}
	cmd.Flags().BoolVar(&check, "check", false, "only report whether a newer version is available")
	cmd.Flags().BoolVar(&force, "force", false, "install even when the release is not newer than this build")
	cmd.Flags().BoolVar(&noRestart, "no-restart", false, "download and stage only; take effect on the next start")
	return cmd
}

func resolveServerUpgradeIntent(ctx context.Context, current string) (*deviceapi.DeviceUpgradeIntent, string) {
	creds, err := loadDeviceCredentials()
	if err != nil || creds == nil || creds.CredentialID == "" || creds.DeviceSecret == "" {
		return nil, ""
	}
	client := deviceapi.New(normalizeServer(creds.ServerURL))
	snapshot, err := client.FetchDeviceControl(ctx, creds.NodeID, creds.CredentialID, creds.DeviceSecret, deviceapi.DeviceControlReport{
		Version: current, Platform: platformName(),
	})
	if err != nil || snapshot.Upgrade == nil {
		return nil, ""
	}
	return snapshot.Upgrade, creds.ServerURL
}

// normalizeReportedAgents expands comma-separated / repeated --agents values
// and de-duplicates them in order. Empty input falls back to PATH discovery.
func normalizeReportedAgents(values []string) []string {
	seen := make(map[string]bool)
	out := make([]string, 0, len(values))
	for _, value := range values {
		for _, part := range strings.FieldsFunc(value, func(r rune) bool {
			return r == ',' || unicode.IsSpace(r)
		}) {
			name := strings.TrimSpace(part)
			if name == "" || seen[name] {
				continue
			}
			seen[name] = true
			out = append(out, name)
		}
	}
	return out
}

// explicitAgentsFromCommand mirrors the legacy Commander variadic option
// `--agents <agents...>`: values may be comma separated, repeated, or passed
// as multiple space-separated tokens after the flag.
func explicitAgentsFromCommand(cmd *cobra.Command) []string {
	values, _ := cmd.Flags().GetStringSlice("agents")
	if cmd.Flags().Changed("agents") {
		values = append(values, cmd.Flags().Args()...)
	}
	return normalizeReportedAgents(values)
}

func runUpdateCommand(cmd *cobra.Command, check, force, noRestart bool) error {
	ctx := cmd.Context()
	if ctx == nil {
		ctx = context.Background()
	}
	out := cmd.OutOrStdout()
	errOut := cmd.ErrOrStderr()
	current := version
	if current == "" || current == "dev" {
		current = "0.0.0"
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	target := install.UpgradeTargetPath(runtime.GOOS, exe, "", "")
	client := &http.Client{Timeout: 5 * time.Minute}
	var staged selfupdate.StageResult
	var planErr error
	plan, err := selfupdate.CheckForUpdate(ctx, client, current, platformName(), runtime.GOARCH)
	if err != nil {
		planErr = err
	} else {
		fmt.Fprintf(out, "current: %s\nlatest:  %s\n", plan.CurrentVersion, plan.LatestVersion)
		if plan.Release.Source == "cdn" {
			fmt.Fprintln(out, "note: GitHub's API was unavailable (rate limit?), so the version came from the release CDN.")
			fmt.Fprintln(out, "      set AGENTSBB_UPDATE_TOKEN to raise the API quota.")
		}
		if !plan.UpdateAvailable && !force {
			fmt.Fprintln(out, "already up to date")
			return nil
		}
		if check {
			fmt.Fprintln(out, "update available")
			return nil
		}
		staged, err = selfupdate.StageUpdate(ctx, client, plan.Release, target, platformName(), runtime.GOARCH)
		if err != nil {
			planErr = err
		}
	}
	if planErr != nil {
		intent, serverURL := resolveServerUpgradeIntent(ctx, current)
		if intent == nil {
			return fmt.Errorf("update check failed: %v\nhint: no upgrade was scheduled for this device on the server either — ask the admin page to schedule one, or set AGENTSBB_UPDATE_API / _WEB to a reachable mirror", planErr)
		}
		newer := selfupdate.CompareVersions(intent.TargetVersion, current) > 0
		fmt.Fprintf(out, "release lookup failed (%v)\nusing the server's upgrade intent: %s\n", planErr, intent.TargetVersion)
		if !newer && !force {
			fmt.Fprintln(out, "already up to date")
			return nil
		}
		if check {
			fmt.Fprintln(out, "update available")
			return nil
		}
		staged, err = selfupdate.StageUpdateFromMirrors(ctx, client, selfupdate.MirrorPlan{
			Version: intent.TargetVersion, AssetName: intent.AssetName,
			Sha256: intent.SHA256, Mirrors: intent.Mirrors,
		}, target, serverURL, nil)
		if err != nil {
			return err
		}
	}
	fmt.Fprintf(out, "staged %s (%s, %d bytes)\n", staged.Version, staged.Asset, staged.Bytes)
	if planErr != nil {
		fmt.Fprintln(out, "note: the version above came from the server, not from the release channel.")
	}
	if noRestart {
		fmt.Fprintln(out, "it takes effect on the next start — run `agentsbb restart`")
		return nil
	}
	selfKill := supervisedSelfKillRejection("update")
	applied := selfupdate.ApplyStagedUpdate(target, runtime.GOOS)
	if !applied.Applied {
		message := fmt.Sprintf("could not swap in %s: %s", staged.Version, applied.Reason)
		if healed := selfupdate.HealInstall(target); healed.Healed {
			from := healed.Staged
			if from == "" {
				from = healed.From
			}
			message += fmt.Sprintf("\nrestored %s from %s", target, from)
		}
		return fmt.Errorf("%s", message)
	}
	fmt.Fprintf(out, "applied %s to %s\n", staged.Version, target)
	if selfKill != "" {
		fmt.Fprintln(out, selfKill)
		return nil
	}
	paths := daemon.DefaultPaths()
	running := daemon.FindLiveSupervisor(paths)
	if running == nil {
		fmt.Fprintln(out, "no supervisor is running — the new build starts with the next start")
		return nil
	}
	state := running.State
	if state == nil {
		state = daemon.ReadState(paths)
	}
	opts := daemon.StartOptions{}
	if state != nil {
		opts.Model = state.Model
		opts.Workdir = state.Cwd
	}
	fmt.Fprintf(out, "restarting supervisor PID %d into %s...\n", running.PID, staged.Version)
	if err := daemon.Restart(ctx, paths, opts, out, errOut); err != nil {
		return err
	}
	fmt.Fprintf(out, "updated to %s and restarted\n", staged.Version)
	return nil
}

func newRelaunchCommand() *cobra.Command {
	var waitPID, timeoutMs int
	var target, model, workdir string
	cmd := &cobra.Command{
		Use:           "__relaunch",
		Short:         "internal: relaunch the supervisor after an in-place exe swap",
		Hidden:        true,
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			out := cmd.OutOrStdout()
			if waitPID <= 0 {
				return fmt.Errorf("relaunch: --wait-pid must be a positive pid")
			}
			exe, err := os.Executable()
			if err != nil {
				return err
			}
			if target == "" {
				target = exe
			}
			if timeoutMs <= 0 {
				timeoutMs = 60000
			}
			deadline := time.Now().Add(time.Duration(timeoutMs) * time.Millisecond)
			for daemon.ProcessAlive(waitPID) {
				if time.Now().After(deadline) {
					daemon.ForceStopPID(waitPID)
					if daemon.ProcessAlive(waitPID) {
						return fmt.Errorf("relaunch: could not stop old supervisor pid %d; not starting", waitPID)
					}
					break
				}
				time.Sleep(200 * time.Millisecond)
			}
			if healed := selfupdate.HealInstall(target); healed.Healed {
				from := healed.Staged
				if from == "" {
					from = healed.From
				}
				fmt.Fprintf(out, "relaunch: restored %s from %s\n", target, from)
			}
			if _, err := os.Stat(target); err != nil {
				return fmt.Errorf("relaunch: %s is missing and no backup could be restored", target)
			}
			paths := daemon.DefaultPaths()
			lockDeadline := time.Now().Add(time.Duration(timeoutMs) * time.Millisecond)
			for {
				lock, err := daemon.AcquireSupervisorLock(paths, daemon.SupervisorLockPort)
				if err == nil {
					lock.Release()
					break
				}
				if time.Now().After(lockDeadline) {
					return fmt.Errorf("relaunch: supervisor port is still held; not starting")
				}
				time.Sleep(200 * time.Millisecond)
			}
			opts := daemon.StartOptions{Model: model, Workdir: workdir}
			var startErr error
			for attempt := 0; attempt < 2; attempt++ {
				if live := daemon.FindLiveSupervisor(paths); live != nil {
					fmt.Fprintf(out, "relaunch: supervisor already running (PID %d), leaving it in place\n", live.PID)
					return nil
				}
				startErr = daemon.StartExe(paths, opts, target, out, cmd.ErrOrStderr())
				if startErr == nil {
					fmt.Fprintf(out, "relaunch: started %s run, lock handed over\n", target)
					return nil
				}
				time.Sleep(500 * time.Millisecond)
			}
			return fmt.Errorf("relaunch: could not keep %s alive: %v", target, startErr)
		},
	}
	cmd.Flags().IntVar(&waitPID, "wait-pid", 0, "pid of the supervisor that is exiting")
	cmd.Flags().StringVar(&target, "target", "", "installed exe path")
	cmd.Flags().IntVar(&timeoutMs, "timeout", 60000, "how long to wait for the old pid to disappear (ms)")
	cmd.Flags().StringVar(&model, "model", "", "model override passed through to the supervisor")
	cmd.Flags().StringVar(&workdir, "workdir", "", "working directory for agent turns")
	return cmd
}
