package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// withFakeAutostartRunner replaces kfAutostartRunner for the duration of the
// test and records every call's args (joined by spaces) when calls != nil.
// Shared by the windows and unix logic tests.
func withFakeAutostartRunner(t *testing.T, calls *[]string, run func(args []string) (string, error)) {
	t.Helper()
	orig := kfAutostartRunner
	kfAutostartRunner = func(_ string, args ...string) (string, error) {
		if calls != nil {
			*calls = append(*calls, strings.Join(args, " "))
		}
		return run(args)
	}
	t.Cleanup(func() { kfAutostartRunner = orig })
}

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func readTestFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(data)
}

// ---- ownership markers (bug fix 1: never overwrite user files) ----

func TestKfLaunchAgentPlistCarriesOwnershipMarker(t *testing.T) {
	plist := kfLaunchAgentPlist("/opt/xuangene")
	if !kfPlistManaged(plist) {
		t.Error("launchd plist template does not carry the ManagedBy ownership marker")
	}
}

func TestKfSystemdUnitCarriesOwnershipMarker(t *testing.T) {
	unit := kfSystemdUnit("/opt/xuangene", "/usr/bin")
	if !kfAutostartCommentMarked(unit) {
		t.Error("systemd unit template does not carry the managed-by comment")
	}
}

func TestKfAutostartCommentMarked(t *testing.T) {
	if !kfAutostartCommentMarked("# Managed by Xuangene (xuangene daemon autostart); remove with 'xuangene daemon autostart disable'\nfoo\n") {
		t.Error("marked content not recognized")
	}
	if kfAutostartCommentMarked("# my own unit\nExecStart=xuangene daemon start\n") {
		t.Error("unmarked content recognized as ours")
	}
}

func TestKfPlistManaged(t *testing.T) {
	if !kfPlistManaged(kfLaunchAgentPlist("/x")) {
		t.Error("our plist not recognized")
	}
	userPlist := `<?xml version="1.0"?><plist><dict><key>Label</key><string>mine</string></dict></plist>`
	if kfPlistManaged(userPlist) {
		t.Error("a hand-written plist recognized as ours")
	}
}

func TestKfEnableAutostartLaunchdAtRefusesUnmanaged(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, "Library", "LaunchAgents", "com.xuangene.daemon.plist")
	userPlist := `<?xml version="1.0"?><plist><dict><key>Label</key><string>mine</string></dict></plist>`
	writeTestFile(t, path, userPlist)

	var calls []string
	withFakeAutostartRunner(t, &calls, func([]string) (string, error) { return "", nil })

	warn, _ := kfEnableAutostartLaunchdAt(home, "/new/exe")
	if warn == "" {
		t.Fatal("enable over an unmanaged plist did not refuse")
	}
	if got := readTestFile(t, path); got != userPlist {
		t.Fatalf("unmanaged plist was overwritten:\n%s", got)
	}
	if len(calls) != 0 {
		t.Fatalf("launchctl calls = %v, want none on refusal", calls)
	}
}

func TestKfDisableAutostartLaunchdAtRefusesUnmanaged(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, "Library", "LaunchAgents", "com.xuangene.daemon.plist")
	userPlist := `<?xml version="1.0"?><plist><dict><key>Label</key><string>mine</string></dict></plist>`
	writeTestFile(t, path, userPlist)

	warn, removed := kfDisableAutostartLaunchdAt(home)
	if warn == "" {
		t.Fatal("disable of an unmanaged plist did not refuse")
	}
	if removed {
		t.Error("disable reported removed for an unmanaged plist")
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("unmanaged plist was deleted: %v", err)
	}
}

// ---- idempotent write (bug fix 3) ----

func TestKfEnableAutostartLaunchdAtIdempotent(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, "Library", "LaunchAgents", "com.xuangene.daemon.plist")

	var calls []string
	withFakeAutostartRunner(t, &calls, func([]string) (string, error) { return "", nil })

	if warn, changed := kfEnableAutostartLaunchdAt(home, "/exe"); warn != "" || !changed {
		t.Fatalf("first enable = (%q, %v), want no warning and changed", warn, changed)
	}
	if warn, changed := kfEnableAutostartLaunchdAt(home, "/exe"); warn != "" || changed {
		t.Fatalf("second enable = (%q, %v), want a read-only no-op", warn, changed)
	}
	if len(calls) != 1 {
		t.Fatalf("launchctl calls = %v, want bootstrap only on the first write", calls)
	}
	if got := readTestFile(t, path); !kfPlistManaged(got) {
		t.Error("written plist lost the ownership marker")
	}
}

// ---- disable must not kill the running daemon (bug fix 2) ----

func TestKfDisableAutostartLaunchdAtRemovesPlistWithoutKilling(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, "Library", "LaunchAgents", "com.xuangene.daemon.plist")
	writeTestFile(t, path, kfLaunchAgentPlist("/exe"))

	var calls []string
	withFakeAutostartRunner(t, &calls, func([]string) (string, error) { return "", nil })

	warn, removed := kfDisableAutostartLaunchdAt(home)
	if warn != "" || !removed {
		t.Fatalf("disable = (%q, %v), want removed with no warning", warn, removed)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("plist still present after disable: %v", err)
	}
	for _, call := range calls {
		if strings.Contains(call, "bootout") || strings.Contains(call, "unload") {
			t.Fatalf("disable killed the running agent: launchctl call %q", call)
		}
	}
}

func TestKfDisableAutostartLaunchdAtNotEnabled(t *testing.T) {
	home := t.TempDir()
	warn, removed := kfDisableAutostartLaunchdAt(home)
	if warn != "" || removed {
		t.Fatalf("disable with no plist = (%q, %v), want nothing to remove", warn, removed)
	}
}

// ---- XDG fallback (bug fix 4) ----

func TestKfXdgAutostartContent(t *testing.T) {
	content := kfXdgAutostartContent("/opt/x with space/xuangene")
	if !kfAutostartCommentMarked(content) {
		t.Error("xdg content does not carry the managed-by comment")
	}
	if !strings.Contains(content, `Exec="/opt/x with space/xuangene" daemon start --autostart`) {
		t.Errorf("Exec line not quoted correctly:\n%s", content)
	}
	if !strings.Contains(content, "NoDisplay=true") {
		t.Error("xdg content should be hidden from app menus")
	}
}

func TestKfDesktopExecArg(t *testing.T) {
	cases := []struct{ in, want string }{
		{"plain", "plain"},
		{`/a b/x`, `"/a b/x"`},
		{`a"b`, `"a\"b"`},
		{"100%", "100%%"},
	}
	for _, c := range cases {
		if got := kfDesktopExecArg(c.in); got != c.want {
			t.Errorf("desktopExecArg(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestKfEnableAutostartXdgAtWritesDesktopEntry(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, ".config", "autostart", "xuangene-daemon.desktop")

	warn, changed := kfEnableAutostartXdgAt(home, "/exe")
	if warn != "" || !changed {
		t.Fatalf("xdg enable = (%q, %v), want written", warn, changed)
	}
	if got := readTestFile(t, path); !kfAutostartCommentMarked(got) {
		t.Errorf("xdg entry lost the ownership marker:\n%s", got)
	}
}

func TestKfEnableAutostartXdgAtRefusesUnmanaged(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, ".config", "autostart", "xuangene-daemon.desktop")
	writeTestFile(t, path, "[Desktop Entry]\nType=Application\nExec=mine\n")

	warn, _ := kfEnableAutostartXdgAt(home, "/exe")
	if warn == "" {
		t.Fatal("xdg enable over an unmanaged file did not refuse")
	}
}

func TestKfEnableAutostartXdgAtIdempotent(t *testing.T) {
	home := t.TempDir()
	if warn, _ := kfEnableAutostartXdgAt(home, "/exe"); warn != "" {
		t.Fatalf("first enable: %q", warn)
	}
	if warn, changed := kfEnableAutostartXdgAt(home, "/exe"); warn != "" || changed {
		t.Fatalf("second enable = (%q, %v), want a no-op", warn, changed)
	}
}

// ---- systemd path: unit write, stale XDG cleanup, disable semantics ----

func TestKfEnableAutostartSystemdAtWritesUnitAndCleansStaleXdg(t *testing.T) {
	home := t.TempDir()
	staleXdg := filepath.Join(home, ".config", "autostart", "xuangene-daemon.desktop")
	writeTestFile(t, staleXdg, kfXdgAutostartContent("/old/exe"))

	var calls []string
	withFakeAutostartRunner(t, &calls, func([]string) (string, error) { return "", nil })

	warn, changed := kfEnableAutostartSystemdAt(home, "/exe", "/usr/bin:/bin")
	if warn != "" || !changed {
		t.Fatalf("systemd enable = (%q, %v), want written", warn, changed)
	}
	unit := readTestFile(t, filepath.Join(home, ".config", "systemd", "user", "xuangene-daemon.service"))
	if !kfAutostartCommentMarked(unit) {
		t.Error("unit lost the ownership marker")
	}
	if _, err := os.Stat(staleXdg); !os.IsNotExist(err) {
		t.Errorf("stale XDG entry still present: %v", err)
	}
	joined := strings.Join(calls, "; ")
	if !strings.Contains(joined, "enable xuangene-daemon.service") {
		t.Fatalf("systemctl calls = [%s], want an enable", joined)
	}
}

func TestKfEnableAutostartSystemdAtRefusesUnmanaged(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, ".config", "systemd", "user", "xuangene-daemon.service")
	writeTestFile(t, path, "[Unit]\nDescription=mine\n")

	warn, _ := kfEnableAutostartSystemdAt(home, "/exe", "/usr/bin")
	if warn == "" {
		t.Fatal("systemd enable over an unmanaged unit did not refuse")
	}
}

func TestKfDisableAutostartSystemdAtRemovesUnitAndXdg(t *testing.T) {
	home := t.TempDir()
	unitPath := filepath.Join(home, ".config", "systemd", "user", "xuangene-daemon.service")
	writeTestFile(t, unitPath, kfSystemdUnit("/exe", "/usr/bin"))
	xdgPath := filepath.Join(home, ".config", "autostart", "xuangene-daemon.desktop")
	writeTestFile(t, xdgPath, kfXdgAutostartContent("/exe"))

	var calls []string
	withFakeAutostartRunner(t, &calls, func([]string) (string, error) { return "", nil })

	warn, removed := kfDisableAutostartSystemdAt(home)
	if warn != "" || !removed {
		t.Fatalf("systemd disable = (%q, %v), want removed", warn, removed)
	}
	if _, err := os.Stat(unitPath); !os.IsNotExist(err) {
		t.Errorf("unit still present: %v", err)
	}
	if _, err := os.Stat(xdgPath); !os.IsNotExist(err) {
		t.Errorf("xdg entry still present: %v", err)
	}
	for _, call := range calls {
		if strings.Contains(call, "stop") || strings.Contains(call, "reset-failed") {
			t.Fatalf("disable touched the running service: systemctl call %q", call)
		}
	}
}

func TestKfDisableAutostartSystemdAtNotEnabled(t *testing.T) {
	home := t.TempDir()
	warn, removed := kfDisableAutostartSystemdAt(home)
	if warn != "" || removed {
		t.Fatalf("disable with nothing registered = (%q, %v), want nothing to remove", warn, removed)
	}
}

// ---- XDG removal only ever deletes our own file ----

func TestKfRemoveXdgAutostartFileOnlyDeletesMarked(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, ".config", "autostart", "xuangene-daemon.desktop")
	writeTestFile(t, path, "[Desktop Entry]\nType=Application\nExec=mine\n")

	if kfRemoveXdgAutostartFile(home) {
		t.Fatal("removed an unmanaged .desktop")
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("unmanaged .desktop was deleted: %v", err)
	}
}

// exitErrStub stands in for a failed command without pulling os/exec into
// every test build.
type exitErrStub struct{}

func (*exitErrStub) Error() string { return "command failed" }
