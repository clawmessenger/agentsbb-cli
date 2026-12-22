package main

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/rchub"
)

func captureOutput(t *testing.T, fn func() int) (int, string) {
	t.Helper()
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	done := make(chan string, 1)
	go func() {
		b, _ := io.ReadAll(r)
		done <- string(b)
	}()
	code := fn()
	os.Stdout = old
	_ = w.Close()
	out := <-done
	_ = r.Close()
	return code, out
}

func waitForCond(t *testing.T, what string, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for %s", what)
}

func TestRunVersionAndUsage(t *testing.T) {
	code, out := captureOutput(t, func() int { return run([]string{"--version"}) })
	if code != 0 || strings.TrimSpace(out) != version {
		t.Fatalf("--version code=%d out=%q", code, out)
	}
	if code := run([]string{"bogus"}); code != 2 {
		t.Fatalf("bogus command exit=%d, want 2", code)
	}
	if code := run(nil); code != 2 {
		t.Fatalf("empty args exit=%d, want 2", code)
	}
}

func TestServeLifecycleStatusStopAndLock(t *testing.T) {
	bridge := buildFakeBridge(t)
	root := t.TempDir()
	accountKey := "0123456789abcdef"
	dir := filepath.Join(root, accountKey)
	done := make(chan int, 1)
	go func() {
		done <- run([]string{"serve", "--dir", dir, "--bridge-path", bridge, "--idle-timeout", "0"})
	}()
	waitForCond(t, "hub.json", 8*time.Second, func() bool {
		_, err := rchub.ReadHubInfo(dir)
		return err == nil
	})
	info, err := rchub.ReadHubInfo(dir)
	if err != nil {
		t.Fatalf("read hub.json: %v", err)
	}
	if info.ProtocolVersion != rchub.ProtocolVersion || info.AccountKey != accountKey || info.PID <= 0 || info.Endpoint == "" || info.StartedAt == "" || info.HubVersion != version {
		t.Fatalf("hub.json fields: %+v", info)
	}
	token, err := rchub.ReadHubToken(dir)
	if err != nil || len(token) != 64 {
		t.Fatalf("hub.token len=%d err=%v", len(token), err)
	}
	if runtime.GOOS != "windows" {
		if err := rchub.ValidatePrivateDir(dir); err != nil {
			t.Fatalf("account dir not 0700: %v", err)
		}
		if err := rchub.ValidatePrivateFile(filepath.Join(dir, rchub.HubTokenName)); err != nil {
			t.Fatalf("hub.token not 0600: %v", err)
		}
	}
	// Second hub on the same account dir must exit 3 (hub_busy).
	if code := run([]string{"serve", "--dir", dir, "--bridge-path", bridge, "--idle-timeout", "0"}); code != 3 {
		t.Fatalf("second serve exit=%d, want 3", code)
	}
	// status returns running:true and never leaks the token.
	code, out := captureOutput(t, func() int {
		return run([]string{"status", "--dir", dir, "--output", "json"})
	})
	if code != 0 {
		t.Fatalf("status exit=%d out=%q", code, out)
	}
	if strings.Contains(out, token) {
		t.Fatalf("status output leaked hub.token")
	}
	var st map[string]any
	if err := json.Unmarshal([]byte(out), &st); err != nil {
		t.Fatalf("status json: %v (%q)", err, out)
	}
	if st["running"] != true || st["pid"] == nil || st["endpoint"] != info.Endpoint {
		t.Fatalf("status payload: %v", st)
	}
	// stop sends control shutdown; serve returns 0 and cleans up.
	if code := run([]string{"stop", "--dir", dir}); code != 0 {
		t.Fatalf("stop exit=%d", code)
	}
	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("serve exit=%d after stop", code)
		}
	case <-time.After(8 * time.Second):
		t.Fatalf("serve did not exit after stop")
	}
	if _, err := os.Stat(filepath.Join(dir, rchub.HubJSONName)); !os.IsNotExist(err) {
		t.Fatalf("hub.json not removed after stop")
	}
	if rchub.HubLockHeld(dir) {
		t.Fatalf("hub.lock still held after stop")
	}
	if runtime.GOOS != "windows" {
		if _, err := os.Lstat(info.Endpoint); !os.IsNotExist(err) {
			t.Fatalf("socket not removed after stop: %v", err)
		}
	}
	// Status of a stopped hub: running:false, exit 0.
	code, out = captureOutput(t, func() int {
		return run([]string{"status", "--dir", dir, "--output", "json"})
	})
	if code != 0 || !strings.Contains(out, `"running":false`) {
		t.Fatalf("stopped status code=%d out=%q", code, out)
	}
	// Log has lifecycle lines and no token.
	logRaw, err := os.ReadFile(filepath.Join(dir, rchub.HubLogName))
	if err != nil {
		t.Fatalf("read hub.log: %v", err)
	}
	logText := string(logRaw)
	if !strings.Contains(logText, "hub started") || !strings.Contains(logText, "hub stopped") {
		t.Fatalf("hub.log missing lifecycle lines: %s", logText)
	}
	if strings.Contains(logText, token) {
		t.Fatalf("hub.log leaked token")
	}
	if runtime.GOOS != "windows" {
		fi, _ := os.Stat(filepath.Join(dir, rchub.HubLogName))
		if fi.Mode().Perm() != 0o600 {
			t.Fatalf("hub.log mode=%04o, want 0600", fi.Mode().Perm())
		}
	}
	// Stop is idempotent on a stopped hub.
	if code := run([]string{"stop", "--dir", dir}); code != 0 {
		t.Fatalf("idempotent stop exit=%d", code)
	}
}

func TestStopAllStopsEveryAccountHub(t *testing.T) {
	bridge := buildFakeBridge(t)
	root := t.TempDir()
	keys := []string{"0123456789abcdef", "fedcba9876543210"}
	done := make([]chan int, len(keys))
	for i, key := range keys {
		dir := filepath.Join(root, key)
		ch := make(chan int, 1)
		done[i] = ch
		go func(d string, out chan int) {
			out <- run([]string{"serve", "--dir", d, "--bridge-path", bridge, "--idle-timeout", "0"})
		}(dir, ch)
		waitForCond(t, "hub.json "+key, 8*time.Second, func() bool {
			_, err := rchub.ReadHubInfo(dir)
			return err == nil
		})
	}
	if code := run([]string{"stop", "--all", "--hub-dir", root}); code != 0 {
		t.Fatalf("stop --all exit=%d", code)
	}
	for i, key := range keys {
		select {
		case code := <-done[i]:
			if code != 0 {
				t.Fatalf("serve %s exit=%d", key, code)
			}
		case <-time.After(8 * time.Second):
			t.Fatalf("serve %s did not exit", key)
		}
		if _, err := rchub.ReadHubInfo(filepath.Join(root, key)); err == nil {
			t.Fatalf("hub.json %s still present", key)
		}
	}
	// Empty root is a no-op success.
	if code := run([]string{"stop", "--all", "--hub-dir", filepath.Join(root, "missing")}); code != 0 {
		t.Fatalf("stop --all missing root exit=%d", code)
	}
}

func TestServeIdleTimeoutExitsAndCleansUp(t *testing.T) {
	bridge := buildFakeBridge(t)
	dir := filepath.Join(t.TempDir(), "0123456789abcdef")
	done := make(chan int, 1)
	go func() {
		done <- run([]string{"serve", "--dir", dir, "--bridge-path", bridge, "--idle-timeout", "500ms"})
	}()
	waitForCond(t, "hub.json", 8*time.Second, func() bool {
		_, err := rchub.ReadHubInfo(dir)
		return err == nil
	})
	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("serve idle exit=%d", code)
		}
	case <-time.After(8 * time.Second):
		t.Fatalf("serve did not exit on idle timeout")
	}
	if _, err := os.Stat(filepath.Join(dir, rchub.HubJSONName)); !os.IsNotExist(err) {
		t.Fatalf("hub.json not removed after idle exit")
	}
	if rchub.HubLockHeld(dir) {
		t.Fatalf("lock held after idle exit")
	}
}

func TestCLIArgumentErrorsExit2(t *testing.T) {
	bridge := buildFakeBridge(t)
	dir := filepath.Join(t.TempDir(), "not-hex-account")
	cases := [][]string{
		{"serve"},
		{"serve", "--dir", dir, "--bridge-path", bridge},
		{"serve", "--dir", filepath.Join(t.TempDir(), "0123456789abcdef"), "--bridge-path", filepath.Join(t.TempDir(), "missing-bridge")},
		{"serve", "--dir", filepath.Join(t.TempDir(), "0123456789abcdef"), "--bridge-path", bridge, "--idle-timeout", "-1s"},
		{"serve", "--dir", filepath.Join(t.TempDir(), "0123456789abcdef"), "--bridge-path", bridge, "--hub-dir", t.TempDir()},
		{"status", "--dir", dir},
		{"status", "--dir", filepath.Join(t.TempDir(), "0123456789abcdef"), "--output", "yaml"},
		{"stop"},
		{"stop", "--dir", filepath.Join(t.TempDir(), "0123456789abcdef"), "--all"},
		{"stop", "--dir", dir},
	}
	for _, args := range cases {
		if code := run(args); code != 2 {
			t.Fatalf("run(%v) exit=%d, want 2", args, code)
		}
	}
}

func TestWaitAcceptLoopIsBounded(t *testing.T) {
	blocked := make(chan struct{})
	start := time.Now()
	if waitAcceptLoop(blocked, 20*time.Millisecond) {
		t.Fatal("waitAcceptLoop returned for a blocked accept loop")
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("waitAcceptLoop blocked for %v", d)
	}
	done := make(chan struct{})
	close(done)
	if !waitAcceptLoop(done, time.Second) {
		t.Fatal("waitAcceptLoop did not observe a finished accept loop")
	}
}
