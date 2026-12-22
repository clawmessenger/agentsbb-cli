//go:build windows

package main

import (
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"

	"golang.org/x/sys/windows/registry"
)

func TestKfAutostartCommandQuotesExeWithSpaces(t *testing.T) {
	got := kfAutostartCommand(`C:\Program Files\xuangene\xuangene.exe`)
	want := `"C:\Program Files\xuangene\xuangene.exe" daemon start --autostart`
	if got != want {
		t.Fatalf("command = %q, want %q", got, want)
	}
}

func TestKfAutostartCommandUsesBackgroundLauncher(t *testing.T) {
	got := kfAutostartCommand(`C:\Program Files\xuangene\xuangene.exe`)
	if strings.Contains(got, "--foreground") {
		t.Fatalf("Windows Run key must use the background launcher (no --foreground), got %q", got)
	}
	if !strings.HasSuffix(got, " daemon start --autostart") {
		t.Fatalf("unexpected Run value %q", got)
	}
}

func TestKfUserPathWithoutSegment(t *testing.T) {
	cases := []struct {
		cur  string
		seg  string
		want string
	}{
		{"a;b;c", "b", "a;c"},
		{`C:\foo\xuangene;x`, `C:\foo\xuangene`, "x"},
		{`x;C:\foo\xuangene`, `C:\foo\xuangene`, "x"},
		{"x", "missing", "x"},
		{"", "x", ""},
	}
	for _, c := range cases {
		if got := kfUserPathWithoutSegment(c.cur, c.seg); got != c.want {
			t.Errorf("without(%q,%q) = %q, want %q", c.cur, c.seg, got, c.want)
		}
	}
}

// withThrowawayRunKey points registration at a throwaway subkey for the
// duration of the test — the same seam upstream multica 0.8.0 uses — so the
// developer's real login entries are never touched.
func withThrowawayRunKey(t *testing.T) {
	t.Helper()
	const testKey = `Software\xuangene-autostart-test`
	origPath := kfRunKeyPath
	kfRunKeyPath = testKey
	t.Cleanup(func() {
		kfRunKeyPath = origPath
		_ = registry.DeleteKey(registry.CURRENT_USER, testKey)
	})
	// Start clean if a previous run left the key behind. DeleteKey removes
	// the key with its values; this test creates no subkeys.
	_ = registry.DeleteKey(registry.CURRENT_USER, testKey)
}

// withFakeSchtasksRunner records every kfAutostartRunner call (the legacy
// schtasks migration path) and answers with run.
func withFakeSchtasksRunner(t *testing.T, calls *[]string, run func(args []string) (string, error)) {
	t.Helper()
	withFakeAutostartRunner(t, calls, run)
}

// testExeCommand builds the Run value the test binary itself would register:
// kfEnableAutostart resolves os.Executable(), which inside `go test` is the
// test binary.
func testExeCommand(t *testing.T) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("resolve test executable: %v", err)
	}
	return `"` + exe + `" daemon start --autostart`
}

func fakeSchtasksNotFound(args []string) (string, error) {
	// A missing task is the common case: exit 1 with the localized
	// "file not found" message.
	return "ERROR: The system cannot find the file specified.\r\n", &exec.ExitError{}
}

// 1. enable with no value present writes the Run value.
func TestKfEnableAutostartWritesRunValue(t *testing.T) {
	withThrowawayRunKey(t)
	var calls []string
	withFakeSchtasksRunner(t, &calls, fakeSchtasksNotFound)

	if w := kfEnableAutostart(); w != "" {
		t.Fatalf("enable warning = %q, want none", w)
	}
	// The migration probe always Queries once; with no legacy task present
	// (Query reports not-found) it must not go on to Delete.
	for _, call := range calls {
		if strings.HasPrefix(call, "/Delete") {
			t.Fatalf("legacy cleanup calls = %v, want no Delete without a legacy task", calls)
		}
	}
	key, err := registry.OpenKey(registry.CURRENT_USER, `Software\xuangene-autostart-test`, registry.QUERY_VALUE)
	if err != nil {
		t.Fatalf("open test Run key: %v", err)
	}
	defer key.Close()
	val, _, err := key.GetStringValue(kfAutostartRunValueName)
	if err != nil {
		t.Fatalf("read Run value: %v", err)
	}
	if want := testExeCommand(t); val != want {
		t.Fatalf("Run value = %q, want %q", val, want)
	}
}

// 2. enable with an identical value already present is a no-op that still
// succeeds (the property that keeps repeated enables read-only).
func TestKfEnableAutostartIdempotentOnSameValue(t *testing.T) {
	withThrowawayRunKey(t)
	var calls []string
	withFakeSchtasksRunner(t, &calls, fakeSchtasksNotFound)

	if w := kfEnableAutostart(); w != "" {
		t.Fatalf("first enable warning = %q, want none", w)
	}
	if w := kfEnableAutostart(); w != "" {
		t.Fatalf("second enable warning = %q, want none", w)
	}
	key, err := registry.OpenKey(registry.CURRENT_USER, `Software\xuangene-autostart-test`, registry.QUERY_VALUE)
	if err != nil {
		t.Fatalf("open test Run key: %v", err)
	}
	defer key.Close()
	val, _, err := key.GetStringValue(kfAutostartRunValueName)
	if err != nil {
		t.Fatalf("read Run value: %v", err)
	}
	if want := testExeCommand(t); val != want {
		t.Fatalf("Run value after re-enable = %q, want %q", val, want)
	}
}

// 3. disable with no value present reports "not enabled" instead of a
// success message that would claim something was removed.
func TestKfDisableAutostartNotEnabled(t *testing.T) {
	withThrowawayRunKey(t)
	if w := kfDisableAutostart(); w != kfAutostartNotEnabled {
		t.Fatalf("disable output = %q, want %q", w, kfAutostartNotEnabled)
	}
}

// 4. disable with the value present removes it and reports success.
func TestKfDisableAutostartRemovesValue(t *testing.T) {
	withThrowawayRunKey(t)
	var calls []string
	withFakeSchtasksRunner(t, &calls, fakeSchtasksNotFound)
	if w := kfEnableAutostart(); w != "" {
		t.Fatalf("enable warning = %q, want none", w)
	}

	if w := kfDisableAutostart(); w != "" {
		t.Fatalf("disable output = %q, want empty (removed)", w)
	}
	key, err := registry.OpenKey(registry.CURRENT_USER, `Software\xuangene-autostart-test`, registry.QUERY_VALUE)
	if err != nil {
		t.Fatalf("open test Run key: %v", err)
	}
	defer key.Close()
	if _, _, err := key.GetStringValue(kfAutostartRunValueName); !errors.Is(err, registry.ErrNotExist) {
		t.Fatalf("value after disable: err = %v, want registry.ErrNotExist", err)
	}
}

// 5. status answers both states: unregistered, and enabled with mechanism,
// location and command.
func TestKfAutostartStatusStates(t *testing.T) {
	withThrowawayRunKey(t)
	var calls []string
	withFakeSchtasksRunner(t, &calls, fakeSchtasksNotFound)

	enabled, detail := kfAutostartStatus()
	if enabled || detail != "not registered" {
		t.Fatalf("status before enable = (%v, %q), want (false, \"not registered\")", enabled, detail)
	}

	if w := kfEnableAutostart(); w != "" {
		t.Fatalf("enable warning = %q, want none", w)
	}
	enabled, detail = kfAutostartStatus()
	if !enabled {
		t.Fatalf("status after enable: enabled=false, detail=%q", detail)
	}
	for _, want := range []string{"windows-run-key", `HKCU\`, kfAutostartRunValueName, "daemon start --autostart"} {
		if !strings.Contains(detail, want) {
			t.Fatalf("status detail %q missing %q", detail, want)
		}
	}
}

// 6. enable cleans up a legacy schtasks registration when the machine can
// still run schtasks (best-effort migration).
func TestKfEnableAutostartRemovesLegacySchtasksTask(t *testing.T) {
	withThrowawayRunKey(t)
	var calls []string
	withFakeSchtasksRunner(t, &calls, func(args []string) (string, error) {
		return "", nil // Query and Delete both succeed
	})

	if w := kfEnableAutostart(); w != "" {
		t.Fatalf("enable warning = %q, want none", w)
	}
	joined := strings.Join(calls, "; ")
	if !strings.Contains(joined, "/Query") || !strings.Contains(joined, "/Delete") {
		t.Fatalf("legacy cleanup calls = [%s], want a Query then a Delete", joined)
	}
	if strings.Index(joined, "/Delete") < strings.Index(joined, "/Query") {
		t.Fatalf("legacy cleanup calls = [%s], want Delete after Query", joined)
	}
}

// 7. setup must stay opt-in: no automatic registration, only a hint. Locked
// at the source level so the auto-register call cannot creep back in.
func TestSetupStaysOptIn(t *testing.T) {
	src, err := os.ReadFile("cmd_setup.go")
	if err != nil {
		t.Fatalf("read cmd_setup.go: %v", err)
	}
	if strings.Contains(string(src), "kfEnableAutostart") {
		t.Error("cmd_setup.go calls kfEnableAutostart; setup must not auto-register autostart (opt-in: hint only)")
	}
	if !strings.Contains(string(src), "daemon autostart enable") {
		t.Error("cmd_setup.go should hint at 'xuangene daemon autostart enable'")
	}
}
