package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/xuangene/xuangene/server/internal/cli"
)

func kfWorkdirTestCmd(t *testing.T) *cobra.Command {
	t.Helper()
	cmd := &cobra.Command{Use: "set"}
	cmd.Flags().String("profile", "", "")
	cmd.Flags().Bool("reset", false, "")
	return cmd
}

// kfWorkdirDefaultRoot returns the default workspaces root for the test home.
func kfWorkdirDefaultRoot(t *testing.T) string {
	t.Helper()
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatalf("UserHomeDir: %v", err)
	}
	return filepath.Join(home, "xuangene_workspaces")
}

func TestKfWorkdirShowReportsDefaultSource(t *testing.T) {
	setTestHome(t)
	t.Setenv("XUANGENE_WORKSPACES_ROOT", "")

	out, err := captureStdout(t, func() error {
		return runKfShow(kfWorkdirTestCmd(t), []string{"workdir"})
	})
	if err != nil {
		t.Fatalf("show workdir: %v", err)
	}
	if want := kfWorkdirDefaultRoot(t); !strings.Contains(out, want) {
		t.Fatalf("show output missing default root %q:\n%s", want, out)
	}
	if !strings.Contains(out, "default") {
		t.Fatalf("show output missing default source label:\n%s", out)
	}
	if !strings.Contains(out, "next daemon start") {
		t.Fatalf("show output must say the value applies on the next daemon start:\n%s", out)
	}
}

func TestKfWorkdirShowReportsConfigSource(t *testing.T) {
	setTestHome(t)
	t.Setenv("XUANGENE_WORKSPACES_ROOT", "")
	custom := filepath.Join(t.TempDir(), "custom-root")
	if err := cli.SaveCLIConfig(cli.CLIConfig{WorkspacesRoot: custom}); err != nil {
		t.Fatalf("SaveCLIConfig: %v", err)
	}

	out, err := captureStdout(t, func() error {
		return runKfShow(kfWorkdirTestCmd(t), []string{"workdir"})
	})
	if err != nil {
		t.Fatalf("show workdir: %v", err)
	}
	if !strings.Contains(out, custom) || !strings.Contains(out, "config.json") {
		t.Fatalf("show output = %q, want config root %q with config.json source", out, custom)
	}
	if strings.Contains(out, "does not take effect") {
		t.Fatalf("show warned about an override while none exists:\n%s", out)
	}
}

func TestKfWorkdirShowWarnsWhenEnvOverridesConfig(t *testing.T) {
	setTestHome(t)
	fromConfig := filepath.Join(t.TempDir(), "from-config")
	fromEnv := filepath.Join(t.TempDir(), "from-env")
	if err := cli.SaveCLIConfig(cli.CLIConfig{WorkspacesRoot: fromConfig}); err != nil {
		t.Fatalf("SaveCLIConfig: %v", err)
	}
	t.Setenv("XUANGENE_WORKSPACES_ROOT", fromEnv)

	out, err := captureStdout(t, func() error {
		return runKfShow(kfWorkdirTestCmd(t), []string{"workdir"})
	})
	if err != nil {
		t.Fatalf("show workdir: %v", err)
	}
	if !strings.Contains(out, fromEnv) {
		t.Fatalf("show output missing env root %q:\n%s", fromEnv, out)
	}
	if !strings.Contains(out, "Source: env XUANGENE_WORKSPACES_ROOT") {
		t.Fatalf("show output must label the env source:\n%s", out)
	}
	if !strings.Contains(out, fromConfig) || !strings.Contains(out, "does not take effect") {
		t.Fatalf("show output must warn that config %q is overridden:\n%s", fromConfig, out)
	}
}

// 验收 24: env and config pointing at the same directory is not an override.
func TestKfWorkdirShowDoesNotWarnWhenEnvMatchesConfig(t *testing.T) {
	setTestHome(t)
	same := filepath.Join(t.TempDir(), "same-root")
	if err := cli.SaveCLIConfig(cli.CLIConfig{WorkspacesRoot: same}); err != nil {
		t.Fatalf("SaveCLIConfig: %v", err)
	}
	t.Setenv("XUANGENE_WORKSPACES_ROOT", same)

	out, err := captureStdout(t, func() error {
		return runKfShow(kfWorkdirTestCmd(t), []string{"workdir"})
	})
	if err != nil {
		t.Fatalf("show workdir: %v", err)
	}
	if strings.Contains(out, "does not take effect") {
		t.Fatalf("show warned although env and config agree:\n%s", out)
	}
}

// A hand-edited `~/x` in config.json is resolved like every other entry point,
// so it must not be reported as shadowed by an override.
func TestKfWorkdirShowExpandsTildeInConfigBeforeComparing(t *testing.T) {
	setTestHome(t)
	if err := cli.SaveCLIConfig(cli.CLIConfig{WorkspacesRoot: "~/hand-edited"}); err != nil {
		t.Fatalf("SaveCLIConfig: %v", err)
	}
	t.Setenv("XUANGENE_WORKSPACES_ROOT", "")

	out, err := captureStdout(t, func() error {
		return runKfShow(kfWorkdirTestCmd(t), []string{"workdir"})
	})
	if err != nil {
		t.Fatalf("show workdir: %v", err)
	}
	if strings.Contains(out, "does not take effect") {
		t.Fatalf("show treated a hand-edited ~/ path as an override:\n%s", out)
	}
	if !strings.Contains(out, "Source: config.json") {
		t.Fatalf("show should still report the config source:\n%s", out)
	}
}

func TestKfWorkdirShowProfileDefaultHasSuffix(t *testing.T) {
	setTestHome(t)
	t.Setenv("XUANGENE_WORKSPACES_ROOT", "")
	cmd := kfWorkdirTestCmd(t)
	if err := cmd.Flags().Set("profile", "dev"); err != nil {
		t.Fatalf("set profile: %v", err)
	}

	out, err := captureStdout(t, func() error {
		return runKfShow(cmd, []string{"workdir"})
	})
	if err != nil {
		t.Fatalf("show workdir: %v", err)
	}
	if !strings.Contains(out, "xuangene_workspaces_dev") {
		t.Fatalf("show output missing profile-suffixed default:\n%s", out)
	}
}

func TestKfWorkdirSetCreatesDirAndPersists(t *testing.T) {
	setTestHome(t)
	t.Setenv("XUANGENE_WORKSPACES_ROOT", "")
	target := filepath.Join(t.TempDir(), "a", "b", "wd")

	out, err := captureStdout(t, func() error {
		return runKfSet(kfWorkdirTestCmd(t), []string{"workdir", target})
	})
	if err != nil {
		t.Fatalf("set workdir: %v", err)
	}
	if info, statErr := os.Stat(target); statErr != nil || !info.IsDir() {
		t.Fatalf("target dir not created: %v", statErr)
	}
	cfg, err := cli.LoadCLIConfig()
	if err != nil {
		t.Fatalf("LoadCLIConfig: %v", err)
	}
	if cfg.WorkspacesRoot != target {
		t.Fatalf("persisted workspaces_root = %q, want %q", cfg.WorkspacesRoot, target)
	}
	if !strings.Contains(out, "daemon restart") {
		t.Fatalf("set output must tell the user how to apply it:\n%s", out)
	}
	if strings.Contains(out, "previous workdir") {
		t.Fatalf("set output reminded to clean a root that never existed:\n%s", out)
	}
}

func TestKfWorkdirSetRejectsUncreatablePathAndKeepsConfig(t *testing.T) {
	setTestHome(t)
	t.Setenv("XUANGENE_WORKSPACES_ROOT", "")
	blocker := filepath.Join(t.TempDir(), "blocker")
	if err := os.WriteFile(blocker, []byte("not a directory"), 0o644); err != nil {
		t.Fatalf("write blocker: %v", err)
	}
	target := filepath.Join(blocker, "wd")

	_, err := captureStdout(t, func() error {
		return runKfSet(kfWorkdirTestCmd(t), []string{"workdir", target})
	})
	if err == nil {
		t.Fatal("set workdir succeeded on an uncreatable path, want error")
	}
	cfg, loadErr := cli.LoadCLIConfig()
	if loadErr != nil {
		t.Fatalf("LoadCLIConfig: %v", loadErr)
	}
	if cfg.WorkspacesRoot != "" {
		t.Fatalf("failed set still persisted workspaces_root = %q", cfg.WorkspacesRoot)
	}
}

// 验收 16 / X2: "~" must be expanded before filepath.Abs, so no directory
// literally named "~" appears under the cwd.
func TestKfWorkdirSetExpandsTildeBeforeAbs(t *testing.T) {
	setTestHome(t)
	t.Setenv("XUANGENE_WORKSPACES_ROOT", "")
	cwd := t.TempDir()
	t.Chdir(cwd)

	if _, err := captureStdout(t, func() error {
		return runKfSet(kfWorkdirTestCmd(t), []string{"workdir", "~/kf-wd-verify"})
	}); err != nil {
		t.Fatalf("set workdir ~/kf-wd-verify: %v", err)
	}

	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatalf("UserHomeDir: %v", err)
	}
	want := filepath.Join(home, "kf-wd-verify")
	cfg, err := cli.LoadCLIConfig()
	if err != nil {
		t.Fatalf("LoadCLIConfig: %v", err)
	}
	if cfg.WorkspacesRoot != want {
		t.Fatalf("persisted workspaces_root = %q, want expanded %q", cfg.WorkspacesRoot, want)
	}
	if _, statErr := os.Stat(filepath.Join(cwd, "~")); !os.IsNotExist(statErr) {
		t.Fatalf("cwd contains a literal \"~\" entry (stat err = %v)", statErr)
	}
}

func TestKfWorkdirSetResetClearsConfig(t *testing.T) {
	setTestHome(t)
	t.Setenv("XUANGENE_WORKSPACES_ROOT", "")
	custom := filepath.Join(t.TempDir(), "custom-root")
	if err := cli.SaveCLIConfig(cli.CLIConfig{WorkspacesRoot: custom}); err != nil {
		t.Fatalf("SaveCLIConfig: %v", err)
	}
	cmd := kfWorkdirTestCmd(t)
	if err := cmd.Flags().Set("reset", "true"); err != nil {
		t.Fatalf("set reset: %v", err)
	}

	out, err := captureStdout(t, func() error {
		return runKfSet(cmd, []string{"workdir"})
	})
	if err != nil {
		t.Fatalf("set workdir --reset: %v", err)
	}
	cfg, err := cli.LoadCLIConfig()
	if err != nil {
		t.Fatalf("LoadCLIConfig: %v", err)
	}
	if cfg.WorkspacesRoot != "" {
		t.Fatalf("reset left workspaces_root = %q", cfg.WorkspacesRoot)
	}
	if want := kfWorkdirDefaultRoot(t); !strings.Contains(out, want) {
		t.Fatalf("reset output missing the default root %q:\n%s", want, out)
	}
}

// 验收 6 (rewritten): with the env var set, --reset falls back to the env
// value, not to the default — and says so instead of pretending it reset.
func TestKfWorkdirResetWithEnvReportsEnvStillEffective(t *testing.T) {
	setTestHome(t)
	fromEnv := filepath.Join(t.TempDir(), "from-env")
	if err := os.MkdirAll(fromEnv, 0o755); err != nil {
		t.Fatalf("mkdir env root: %v", err)
	}
	t.Setenv("XUANGENE_WORKSPACES_ROOT", fromEnv)
	custom := filepath.Join(t.TempDir(), "custom-root")
	if err := cli.SaveCLIConfig(cli.CLIConfig{WorkspacesRoot: custom}); err != nil {
		t.Fatalf("SaveCLIConfig: %v", err)
	}
	cmd := kfWorkdirTestCmd(t)
	if err := cmd.Flags().Set("reset", "true"); err != nil {
		t.Fatalf("set reset: %v", err)
	}

	out, err := captureStdout(t, func() error {
		return runKfSet(cmd, []string{"workdir"})
	})
	if err != nil {
		t.Fatalf("set workdir --reset: %v", err)
	}
	if !strings.Contains(out, fromEnv) {
		t.Fatalf("reset output missing the env root %q:\n%s", fromEnv, out)
	}
	if !strings.Contains(out, "XUANGENE_WORKSPACES_ROOT is still set") {
		t.Fatalf("reset output must say the env var still wins:\n%s", out)
	}
}

// 验收 20 / T1: the reminder must name the root captured *before* the update.
func TestKfWorkdirSetRemindsCleanupOfPreviousRoot(t *testing.T) {
	setTestHome(t)
	t.Setenv("XUANGENE_WORKSPACES_ROOT", "")
	oldRoot := kfWorkdirDefaultRoot(t)
	if err := os.MkdirAll(oldRoot, 0o755); err != nil {
		t.Fatalf("mkdir old root: %v", err)
	}
	target := filepath.Join(t.TempDir(), "new-root")

	out, err := captureStdout(t, func() error {
		return runKfSet(kfWorkdirTestCmd(t), []string{"workdir", target})
	})
	if err != nil {
		t.Fatalf("set workdir: %v", err)
	}
	if !strings.Contains(out, "previous workdir") || !strings.Contains(out, oldRoot) {
		t.Fatalf("reminder must name the previous root %q:\n%s", oldRoot, out)
	}
	if !strings.Contains(out, "no longer reclaimed automatically") {
		t.Fatalf("reminder must say GC stops covering the old root:\n%s", out)
	}
	if !strings.Contains(out, "xuangene daemon status") {
		t.Fatalf("reminder must give the command to check running tasks:\n%s", out)
	}
	if !strings.Contains(out, `--workspaces-root "`+oldRoot+`"`) {
		t.Fatalf("reminder must quote the old root in the disk-usage command:\n%s", out)
	}
	if !strings.Contains(out, "delete it manually") {
		t.Fatalf("reminder must say the user deletes it manually:\n%s", out)
	}
}

// 验收 23 / T2 counter-example: env already points at the target, so nothing
// changes and no cleanup advice may appear (it would point at a live root).
func TestKfWorkdirSetDoesNotWarnWhenEnvAlreadyMatchesTarget(t *testing.T) {
	setTestHome(t)
	target := filepath.Join(t.TempDir(), "same-root")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatalf("mkdir target: %v", err)
	}
	t.Setenv("XUANGENE_WORKSPACES_ROOT", target)

	out, err := captureStdout(t, func() error {
		return runKfSet(kfWorkdirTestCmd(t), []string{"workdir", target})
	})
	if err != nil {
		t.Fatalf("set workdir: %v", err)
	}
	if strings.Contains(out, "previous workdir") {
		t.Fatalf("cleanup advice appeared although the effective root did not change:\n%s", out)
	}
	if strings.Contains(out, "still uses") {
		t.Fatalf("false override warning: the env value IS the requested target:\n%s", out)
	}
	if !strings.Contains(out, target) {
		t.Fatalf("output must still echo the target path:\n%s", out)
	}
}

// Suppression path: the configured value is shadowed, so the effective root
// stays the old one. Must not advise cleaning it up.
func TestKfWorkdirSetSuppressesCleanupWhenConfigIsShadowed(t *testing.T) {
	setTestHome(t)
	liveRoot := filepath.Join(t.TempDir(), "live-root")
	if err := os.MkdirAll(liveRoot, 0o755); err != nil {
		t.Fatalf("mkdir live root: %v", err)
	}
	t.Setenv("XUANGENE_WORKSPACES_ROOT", liveRoot)
	target := filepath.Join(t.TempDir(), "shadowed-root")

	out, err := captureStdout(t, func() error {
		return runKfSet(kfWorkdirTestCmd(t), []string{"workdir", target})
	})
	if err != nil {
		t.Fatalf("set workdir: %v", err)
	}
	if !strings.Contains(out, "still uses") || !strings.Contains(out, liveRoot) {
		t.Fatalf("output must say the effective root is unchanged (%q):\n%s", liveRoot, out)
	}
	if strings.Contains(out, "previous workdir") {
		t.Fatalf("cleanup advice appeared while the old root is still in use:\n%s", out)
	}
}

func TestKfWorkdirResetFromCustomRootRemindsCleanup(t *testing.T) {
	setTestHome(t)
	t.Setenv("XUANGENE_WORKSPACES_ROOT", "")
	custom := filepath.Join(t.TempDir(), "custom-root")
	if err := os.MkdirAll(custom, 0o755); err != nil {
		t.Fatalf("mkdir custom root: %v", err)
	}
	if err := cli.SaveCLIConfig(cli.CLIConfig{WorkspacesRoot: custom}); err != nil {
		t.Fatalf("SaveCLIConfig: %v", err)
	}
	cmd := kfWorkdirTestCmd(t)
	if err := cmd.Flags().Set("reset", "true"); err != nil {
		t.Fatalf("set reset: %v", err)
	}

	out, err := captureStdout(t, func() error {
		return runKfSet(cmd, []string{"workdir"})
	})
	if err != nil {
		t.Fatalf("set workdir --reset: %v", err)
	}
	if !strings.Contains(out, "previous workdir") || !strings.Contains(out, custom) {
		t.Fatalf("reset from %q must still remind about that directory:\n%s", custom, out)
	}
}

// 验收 13 / N2: the write probe must not leave temp files behind (Windows
// refuses to delete an open handle, so Close must precede Remove).
func TestKfWorkdirSetLeavesNoTempFiles(t *testing.T) {
	setTestHome(t)
	t.Setenv("XUANGENE_WORKSPACES_ROOT", "")
	target := filepath.Join(t.TempDir(), "wd")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatalf("mkdir target: %v", err)
	}
	before, err := os.ReadDir(target)
	if err != nil {
		t.Fatalf("ReadDir before: %v", err)
	}
	if _, err := captureStdout(t, func() error {
		return runKfSet(kfWorkdirTestCmd(t), []string{"workdir", target})
	}); err != nil {
		t.Fatalf("set workdir: %v", err)
	}
	after, err := os.ReadDir(target)
	if err != nil {
		t.Fatalf("ReadDir after: %v", err)
	}
	// Compare the entry names, not just the count: a probe that deletes a real
	// file and leaves its own would keep the count identical.
	names := func(entries []os.DirEntry) string {
		list := make([]string, 0, len(entries))
		for _, e := range entries {
			list = append(list, e.Name())
		}
		return strings.Join(list, ",")
	}
	if names(before) != names(after) {
		t.Fatalf("probe changed %s: %q -> %q", target, names(before), names(after))
	}
}

// N3: a directory that exists but denies writes must be rejected. Skipped on
// Windows (chmod does not affect directory ACLs) and as root (bypasses mode
// bits). Skips are based on environment facts only, never on the probe result.
func TestKfWorkdirProbeRejectsReadOnlyDir(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("chmod does not restrict Windows directory ACLs")
	}
	if os.Geteuid() == 0 {
		t.Skip("root bypasses permission bits")
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	if err := kfProbeWritable(dir); err == nil {
		t.Fatal("kfProbeWritable accepted a read-only directory")
	}
}

// 验收 22: `config set workspaces_root` keeps its old contract — pure config
// write, no directory creation, no cleanup advice.
func TestConfigSetWorkspacesRootStillCreatesNoDir(t *testing.T) {
	setTestHome(t)
	t.Setenv("XUANGENE_WORKSPACES_ROOT", "")
	target := filepath.Join(t.TempDir(), "not-created")

	stderr := captureStderr(t)
	defer stderr.restore()
	out, err := captureStdout(t, func() error {
		return runConfigSet(newConfigTestCmd(), []string{"workspaces_root", target})
	})
	if err != nil {
		t.Fatalf("config set workspaces_root: %v", err)
	}
	if _, statErr := os.Stat(target); !os.IsNotExist(statErr) {
		t.Fatalf("config set created the directory (stat err = %v)", statErr)
	}
	if strings.Contains(out, "previous workdir") || strings.Contains(out, "daemon restart") {
		t.Fatalf("config set printed workdir advice:\n%s", out)
	}
	if !strings.Contains(stderr.read(), "Set workspaces_root") {
		t.Fatal("config set stopped reporting what it wrote")
	}
	cfg, loadErr := cli.LoadCLIConfig()
	if loadErr != nil {
		t.Fatalf("LoadCLIConfig: %v", loadErr)
	}
	if cfg.WorkspacesRoot != target {
		t.Fatalf("persisted workspaces_root = %q, want %q", cfg.WorkspacesRoot, target)
	}
}

// `config set workspaces_root ~/x` must behave like `set workdir ~/x`: the
// stored value is the expanded absolute path, never "<cwd>/~". Pure string
// handling only — config set still creates no directory.
func TestKfConfigSetWorkspacesRootExpandsTilde(t *testing.T) {
	setTestHome(t)
	t.Setenv("XUANGENE_WORKSPACES_ROOT", "")
	cwd := t.TempDir()
	t.Chdir(cwd)

	stderr := captureStderr(t)
	defer stderr.restore()
	if _, err := captureStdout(t, func() error {
		return runConfigSet(newConfigTestCmd(), []string{"workspaces_root", "~/from-config-set"})
	}); err != nil {
		t.Fatalf("config set workspaces_root ~/from-config-set: %v", err)
	}
	_ = stderr.read()

	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatalf("UserHomeDir: %v", err)
	}
	want := filepath.Join(home, "from-config-set")
	cfg, err := cli.LoadCLIConfig()
	if err != nil {
		t.Fatalf("LoadCLIConfig: %v", err)
	}
	if cfg.WorkspacesRoot != want {
		t.Fatalf("persisted workspaces_root = %q, want expanded %q", cfg.WorkspacesRoot, want)
	}
	if _, statErr := os.Stat(filepath.Join(cwd, "~")); !os.IsNotExist(statErr) {
		t.Fatalf("cwd contains a literal \"~\" entry (stat err = %v)", statErr)
	}
}

func TestKfSetRejectsUnknownKey(t *testing.T) {
	setTestHome(t)
	_, err := captureStdout(t, func() error {
		return runKfSet(kfWorkdirTestCmd(t), []string{"theme", "dark"})
	})
	if err == nil {
		t.Fatal("set theme accepted an unknown key")
	}
	if !strings.Contains(err.Error(), "config set") {
		t.Fatalf("error = %v, want it to point at `config set`", err)
	}
}

func TestKfSetRejectsEmptyValue(t *testing.T) {
	setTestHome(t)
	_, err := captureStdout(t, func() error {
		return runKfSet(kfWorkdirTestCmd(t), []string{"workdir", ""})
	})
	if err == nil {
		t.Fatal("set workdir \"\" was accepted, want an error pointing at --reset")
	}
	if !strings.Contains(err.Error(), "--reset") {
		t.Fatalf("error = %v, want it to point at --reset", err)
	}
}

func TestKfSetRejectsResetWithValue(t *testing.T) {
	setTestHome(t)
	cmd := kfWorkdirTestCmd(t)
	if err := cmd.Flags().Set("reset", "true"); err != nil {
		t.Fatalf("set reset: %v", err)
	}
	_, err := captureStdout(t, func() error {
		return runKfSet(cmd, []string{"workdir", filepath.Join(t.TempDir(), "wd")})
	})
	if err == nil {
		t.Fatal("--reset with a directory argument was accepted")
	}
}

func TestKfSetRejectsMissingValue(t *testing.T) {
	setTestHome(t)
	_, err := captureStdout(t, func() error {
		return runKfSet(kfWorkdirTestCmd(t), []string{"workdir"})
	})
	if err == nil {
		t.Fatal("set workdir without a directory was accepted")
	}
	if !strings.Contains(err.Error(), "--reset") {
		t.Fatalf("error = %v, want it to mention --reset", err)
	}
}

func TestKfSetRejectsUserHomeSyntax(t *testing.T) {
	setTestHome(t)
	t.Setenv("XUANGENE_WORKSPACES_ROOT", "")
	_, err := captureStdout(t, func() error {
		return runKfSet(kfWorkdirTestCmd(t), []string{"workdir", "~other/x"})
	})
	if err == nil {
		t.Fatal("~user syntax was accepted")
	}
	if !strings.Contains(err.Error(), "~user") {
		t.Fatalf("error = %v, want it to explain the ~user restriction", err)
	}
}

func TestKfShowRejectsUnknownKey(t *testing.T) {
	setTestHome(t)
	_, err := captureStdout(t, func() error {
		return runKfShow(kfWorkdirTestCmd(t), []string{"theme"})
	})
	if err == nil {
		t.Fatal("show theme accepted an unknown key")
	}
}

// §七: every user-visible string must be pure ASCII. PowerShell 5.1 decodes a
// native program's stdout with the OEM code page, so a single non-ASCII rune
// (even an emoji-style warning sign) renders as mojibake on Windows.
func TestKfWorkdirOutputIsPureASCII(t *testing.T) {
	setTestHome(t)
	t.Setenv("XUANGENE_WORKSPACES_ROOT", "")
	assertASCII := func(label, out string) {
		t.Helper()
		for _, r := range out {
			if r > 127 {
				t.Fatalf("%s output contains non-ASCII %q:\n%s", label, r, out)
			}
		}
	}

	out, err := captureStdout(t, func() error {
		return runKfShow(kfWorkdirTestCmd(t), []string{"workdir"})
	})
	if err != nil {
		t.Fatalf("show workdir: %v", err)
	}
	assertASCII("show (default)", out)

	out, err = captureStdout(t, func() error {
		return runKfSet(kfWorkdirTestCmd(t), []string{"workdir", filepath.Join(t.TempDir(), "ascii-root")})
	})
	if err != nil {
		t.Fatalf("set workdir: %v", err)
	}
	assertASCII("set", out)

	// Same commands with the env override in play: the warning paths.
	liveRoot := filepath.Join(t.TempDir(), "live-root")
	if err := os.MkdirAll(liveRoot, 0o755); err != nil {
		t.Fatalf("mkdir live root: %v", err)
	}
	t.Setenv("XUANGENE_WORKSPACES_ROOT", liveRoot)
	out, err = captureStdout(t, func() error {
		return runKfShow(kfWorkdirTestCmd(t), []string{"workdir"})
	})
	if err != nil {
		t.Fatalf("show workdir with env: %v", err)
	}
	assertASCII("show (override)", out)

	out, err = captureStdout(t, func() error {
		return runKfSet(kfWorkdirTestCmd(t), []string{"workdir", filepath.Join(t.TempDir(), "shadowed-root")})
	})
	if err != nil {
		t.Fatalf("set workdir with env: %v", err)
	}
	assertASCII("set (override)", out)

	cmd := kfWorkdirTestCmd(t)
	if err := cmd.Flags().Set("reset", "true"); err != nil {
		t.Fatalf("set reset: %v", err)
	}
	out, err = captureStdout(t, func() error {
		return runKfSet(cmd, []string{"workdir"})
	})
	if err != nil {
		t.Fatalf("set workdir --reset: %v", err)
	}
	assertASCII("reset (override)", out)
}
