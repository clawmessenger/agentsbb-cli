package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/xuangene/xuangene/server/internal/cli"
	"github.com/xuangene/xuangene/server/internal/daemon"
)

// kfWorkdirEnvVar mirrors the env var daemon.ResolveWorkspacesRoot reads. It is
// only used to label the source in `show workdir`; the override *judgement*
// always compares resolver output, so trimming stays consistent.
const kfWorkdirEnvVar = "XUANGENE_WORKSPACES_ROOT"

var kfSetCmd = &cobra.Command{
	Use:   "set <key> [value]",
	Short: "Shortcut for changing the daemon workdir (currently only `workdir`)",
	Long: "Currently the only supported key is `workdir`:\n\n" +
		"  xuangene set workdir D:\\xuangene_workspaces\n" +
		"  xuangene set workdir ~/xuangene_workspaces\n" +
		"  xuangene set workdir --reset\n\n" +
		"The directory is created if missing and the absolute path is persisted " +
		"to config.json. It applies after `xuangene daemon restart`. Other keys " +
		"are set with `xuangene config set <key> <value>`.",
	Args: cobra.ArbitraryArgs,
	RunE: runKfSet,
}

var kfShowCmd = &cobra.Command{
	Use:   "show <key>",
	Short: "Shortcut for inspecting the daemon workdir (currently only `workdir`)",
	Args:  cobra.ArbitraryArgs,
	RunE:  runKfShow,
}

func init() {
	kfSetCmd.Flags().Bool("reset", false, "Clear the configured workdir and fall back to the default")
}

func runKfSet(cmd *cobra.Command, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: xuangene set workdir <directory> (restore the default with: xuangene set workdir --reset)")
	}
	if key := args[0]; key != "workdir" {
		return fmt.Errorf("unknown setting %q: this command only supports workdir (use `xuangene config set %s <value>` for other keys)", key, key)
	}
	return kfSetWorkdir(cmd, args[1:])
}

func runKfShow(cmd *cobra.Command, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: xuangene show workdir")
	}
	if key := args[0]; key != "workdir" {
		return fmt.Errorf("unknown setting %q: this command only supports workdir (use `xuangene config show` for everything else)", key)
	}
	return kfShowWorkdir(cmd)
}

func kfShowWorkdir(cmd *cobra.Command) error {
	if err := requireTaskLocalConfigRoot(); err != nil {
		return err
	}
	profile := resolveProfile(cmd)
	cfg, err := cli.LoadCLIConfigForProfile(profile)
	if err != nil {
		return err
	}
	effective, err := resolveWorkspacesRootForProfile(profile, "")
	if err != nil {
		return err
	}

	// Wording matters: the root is resolved once at daemon start, so a value
	// shown here is what the NEXT start will use, not what the running daemon
	// uses (/health does not expose it).
	fmt.Fprintf(os.Stdout, "Workdir (applies on the next daemon start): %s\n", effective)
	fmt.Fprintf(os.Stdout, "Source: %s\n", kfWorkdirSource(cfg))
	// Compare the config value the same way the resolver reads it (a hand-edited
	// `~/x` must not look like an override) — not the raw string from disk.
	cfgRoot, cfgErr := resolveWorkspacesRootForProfile(profile, cfg.WorkspacesRoot)
	if cfgErr != nil {
		return cfgErr
	}
	if cfg.WorkspacesRoot != "" && !samePath(cfgRoot, effective) {
		fmt.Fprintf(os.Stdout, "Note: config.json sets %s, but an environment variable or a daemon start flag overrides it, so it does not take effect. Clear that and run xuangene daemon restart.\n", cfg.WorkspacesRoot)
	}
	return nil
}

func kfWorkdirSource(cfg cli.CLIConfig) string {
	if !envUnset(kfWorkdirEnvVar) {
		return "env " + kfWorkdirEnvVar
	}
	if cfg.WorkspacesRoot != "" {
		return "config.json"
	}
	return "default"
}

func kfSetWorkdir(cmd *cobra.Command, rest []string) error {
	if err := requireTaskLocalConfigRoot(); err != nil {
		return err
	}
	profile := resolveProfile(cmd)
	reset, _ := cmd.Flags().GetBool("reset")

	// Load before anything else: resolveWorkspacesRootForProfile swallows load
	// errors, so a corrupt config.json would silently yield a wrong old root
	// and therefore wrong cleanup advice.
	cfg, err := cli.LoadCLIConfigForProfile(profile)
	if err != nil {
		return err
	}
	// Capture the old effective root before the config is rewritten (T1): the
	// cleanup reminder has to name the directory the user is leaving behind.
	oldRoot, err := resolveWorkspacesRootForProfile(profile, "")
	if err != nil {
		return err
	}

	if reset {
		if len(rest) > 0 {
			return fmt.Errorf("--reset does not take a directory argument")
		}
		if err := applyConfigSet(&cfg, "workspaces_root", ""); err != nil {
			return err
		}
		if err := cli.SaveCLIConfigForProfile(cfg, profile); err != nil {
			return err
		}
		newRoot, err := resolveWorkspacesRootForProfile(profile, "")
		if err != nil {
			return err
		}
		fmt.Fprintln(os.Stdout, "Cleared workspaces_root.")
		if !envUnset(kfWorkdirEnvVar) {
			fmt.Fprintf(os.Stdout, "Note: %s is still set, so the next daemon start keeps using it.\n", kfWorkdirEnvVar)
		}
		fmt.Fprintf(os.Stdout, "Workdir (applies on the next daemon start): %s\n", newRoot)
		kfPrintWorkdirCleanup(oldRoot, newRoot)
		return nil
	}

	if len(rest) == 0 {
		return fmt.Errorf("missing directory: xuangene set workdir <directory> (restore the default with: xuangene set workdir --reset)")
	}
	if len(rest) > 1 {
		return fmt.Errorf("only one directory argument is accepted")
	}
	raw := strings.TrimSpace(rest[0])
	if raw == "" {
		return fmt.Errorf("directory cannot be empty: use `xuangene set workdir --reset` to restore the default")
	}
	expanded, err := daemon.KfExpandHomePrefix(raw)
	if err != nil {
		return err
	}
	target, err := filepath.Abs(expanded)
	if err != nil {
		return fmt.Errorf("resolve %q to an absolute path: %w", expanded, err)
	}

	if err := os.MkdirAll(target, 0o755); err != nil {
		return fmt.Errorf("cannot create directory %s: %w (check that the drive exists and is writable)", target, err)
	}
	if err := kfProbeWritable(target); err != nil {
		return fmt.Errorf("directory %s is not writable: %w (if the daemon runs as a service account, confirm that account can write there)", target, err)
	}
	// On any later failure the directory created above is deliberately left in
	// place: `target` may be a directory the user already had, and removing it
	// would destroy data.
	if err := applyConfigSet(&cfg, "workspaces_root", target); err != nil {
		return err
	}
	if err := cli.SaveCLIConfigForProfile(cfg, profile); err != nil {
		return err
	}

	fmt.Fprintf(os.Stdout, "Set workspaces_root = %s\n", target)
	fmt.Fprintln(os.Stdout, "Takes effect on the next daemon start: xuangene daemon restart")
	// The probe above ran as this user; the daemon may run under another
	// account, so the success path has to say so too (plan 10.2).
	fmt.Fprintln(os.Stdout, "Note: this check ran as the current user; if the daemon runs under another account (for example a Windows service), confirm that account can write here too.")

	effective, err := resolveWorkspacesRootForProfile(profile, "")
	if err != nil {
		return err
	}
	if !samePath(effective, target) {
		// The value written above is shadowed by the env var or a daemon start
		// flag, so it did not actually move the root. Say that instead of
		// telling the user to clean up a directory that is still in use.
		fmt.Fprintf(os.Stdout, "Note: config written, but the next daemon start still uses %s: check the environment variable or the daemon start flags.\n", effective)
		return nil
	}
	kfPrintWorkdirCleanup(oldRoot, target)
	return nil
}

// kfPrintWorkdirCleanup explains the space the switch leaves behind. It is
// suppressed when the effective root did not actually change, or when the old
// directory does not exist — in both cases the advice would be noise.
func kfPrintWorkdirCleanup(oldRoot, newRoot string) {
	if oldRoot == "" || samePath(oldRoot, newRoot) {
		return
	}
	// Only a missing directory suppresses the reminder. Other stat errors (a
	// protected parent) still deserve it, so they are not swallowed.
	if _, err := os.Stat(oldRoot); err != nil && os.IsNotExist(err) {
		return
	}
	fmt.Fprintln(os.Stdout)
	fmt.Fprintf(os.Stdout, "The previous workdir %s is not moved. After the restart the daemon only reclaims the new directory, so the old one is no longer reclaimed automatically.\n", oldRoot)
	fmt.Fprintf(os.Stdout, "Check its size: xuangene daemon disk-usage --workspaces-root \"%s\"\n", oldRoot)
	fmt.Fprintln(os.Stdout, "Confirm there are no running tasks (xuangene daemon status), then delete it manually; nothing does that for you.")
}

// kfProbeWritable proves the directory accepts writes. MkdirAll succeeding is
// not enough: an existing read-only directory (or one blocked by macOS TCC)
// passes MkdirAll and only fails later, inside the daemon — and the daemon
// treats a bad root as non-fatal, so every run would fail instead.
func kfProbeWritable(dir string) error {
	f, err := os.CreateTemp(dir, ".xuangene-workdir-probe-*")
	if err != nil {
		return err
	}
	name := f.Name()
	// Close before Remove: Windows cannot delete a file with an open handle, and
	// a close failure means the write never landed (disk full, scanner).
	if err := f.Close(); err != nil {
		_ = os.Remove(name) // best effort: a failed probe must not leave litter
		return err
	}
	// Remove failures are ignored on purpose: an ACL can allow creation but deny
	// deletion, and an antivirus scanner may hold the handle briefly — neither
	// means the daemon cannot write here.
	_ = os.Remove(name)
	return nil
}
