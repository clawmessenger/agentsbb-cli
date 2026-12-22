package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/rchub"
)

// fakeBridgeSource implements the sidecar JSON-lines protocol for tests.
const fakeBridgeSource = `package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"time"
)

type req struct {
	Type   string                 ` + "`json:\"type\"`" + `
	ID     string                 ` + "`json:\"id\"`" + `
	Method string                 ` + "`json:\"method\"`" + `
	Params map[string]interface{} ` + "`json:\"params\"`" + `
}

func emit(v map[string]interface{}) {
	b, _ := json.Marshal(v)
	fmt.Println(string(b))
}

func respond(id string, result interface{}) {
	emit(map[string]interface{}{"type": "response", "id": id, "ok": true, "result": result})
}

func respondErr(id, msg string) {
	emit(map[string]interface{}{"type": "response", "id": id, "ok": false, "error": map[string]interface{}{"code": "bridge_error", "message": msg}})
}

func appendFile(path, line string) {
	if path == "" {
		return
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.WriteString(line + "\n")
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "child" {
		time.Sleep(2 * time.Minute)
		return
	}
	if pf := os.Getenv("FAKE_BRIDGE_PID_FILE"); pf != "" {
		_ = os.WriteFile(pf, []byte(fmt.Sprintf("%d", os.Getpid())), 0o600)
	}
	if sf := os.Getenv("FAKE_BRIDGE_STARTS_FILE"); sf != "" {
		appendFile(sf, fmt.Sprintf("%d", os.Getpid()))
	}
	if ef := os.Getenv("FAKE_BRIDGE_ENV_FILE"); ef != "" {
		_ = os.WriteFile(ef, []byte(os.Getenv("AGENTSBB_BRIDGE_MANAGED")), 0o600)
	}
	if cf := os.Getenv("FAKE_BRIDGE_CHILD_PID_FILE"); cf != "" {
		cmd := exec.Command(os.Args[0], "child")
		if err := cmd.Start(); err == nil {
			_ = os.WriteFile(cf, []byte(fmt.Sprintf("%d", cmd.Process.Pid)), 0o600)
		}
	}
	emit(map[string]interface{}{"type": "event", "event": "ready", "data": map[string]interface{}{"version": "test"}})
	sc := bufio.NewScanner(os.Stdin)
	sc.Buffer(make([]byte, 1024*1024), 4*1024*1024)
	connected := false
	for sc.Scan() {
		var r req
		if json.Unmarshal(sc.Bytes(), &r) != nil {
			continue
		}
		switch r.Method {
		case "ping":
			respond(r.ID, map[string]interface{}{"ok": true})
		case "connect":
			token, _ := r.Params["token"].(string)
			cts, _ := r.Params["customTypes"].([]interface{})
			hasTeam := false
			for _, ct := range cts {
				if arr, ok := ct.([]interface{}); ok && len(arr) == 3 && arr[0] == "xuangene_team" && arr[1] == true && arr[2] == true {
					hasTeam = true
				}
			}
			if len(cts) != 10 || !hasTeam {
				respondErr(r.ID, "missing customTypes")
				continue
			}
			switch token {
			case "hang":
				time.Sleep(10 * time.Second)
				respond(r.ID, map[string]interface{}{"selfUserId": "u_hang"})
			case "bad-token":
				respondErr(r.ID, "imlib connect failed: 20005 token invalid")
			case "unknown-code":
				respondErr(r.ID, "imlib connect failed: 99999 token invalid")
			case "text-auth":
				respondErr(r.ID, "token expired")
			case "crash-token":
				respond(r.ID, map[string]interface{}{"selfUserId": "u_fake"})
				emit(map[string]interface{}{"type": "event", "event": "connection", "data": map[string]interface{}{"state": "connected", "selfUserId": "u_fake"}})
				crashFile := os.Getenv("FAKE_BRIDGE_CRASH_ONCE_FILE")
				if crashFile != "" {
					if _, err := os.Stat(crashFile); os.IsNotExist(err) {
						_ = os.WriteFile(crashFile, []byte("1"), 0o600)
						time.Sleep(150 * time.Millisecond)
						os.Exit(1)
					}
				}
				connected = true
			default:
				respond(r.ID, map[string]interface{}{"selfUserId": "u_fake"})
				emit(map[string]interface{}{"type": "event", "event": "connection", "data": map[string]interface{}{"state": "connected", "selfUserId": "u_fake"}})
				connected = true
			}
		case "sendMessage":
			respond(r.ID, map[string]interface{}{"ok": true})
			emit(map[string]interface{}{"type": "event", "event": "message", "data": map[string]interface{}{
				"objectName": "RC:TxtMsg", "fromUserId": "u_peer", "toUserId": "u_fake", "targetId": "u_peer",
				"conversationType": 1, "content": "{\"content\":\"hi\"}", "messageUId": "m1",
			}})
		case "sendMessageTo":
			respond(r.ID, map[string]interface{}{"ok": true})
		case "disconnect":
			respond(r.ID, map[string]interface{}{"ok": true})
			if connected {
				connected = false
				emit(map[string]interface{}{"type": "event", "event": "connection", "data": map[string]interface{}{"state": "disconnected"}})
			}
		default:
			respondErr(r.ID, "unsupported method")
		}
	}
}
`

func buildFakeBridge(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module fakebridge\n\ngo 1.20\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte(fakeBridgeSource), 0o600); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "fake-bridge")
	if runtime.GOOS == "windows" {
		out += ".exe"
	}
	cmd := exec.Command("go", "build", "-o", out, ".")
	cmd.Dir = dir
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build fake bridge: %v\n%s", err, b)
	}
	return out
}

func readEvent(t *testing.T, ch <-chan rchub.BridgeEvent, wantState string) rchub.BridgeEvent {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case ev := <-ch:
			if ev.State == wantState {
				return ev
			}
		case <-deadline:
			t.Fatalf("timeout waiting for bridge event state=%q", wantState)
		}
	}
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for %s", what)
}

func TestClassifyConnectError(t *testing.T) {
	cases := []struct {
		msg       string
		wantState string
		wantCode  int
		hasCode   bool
	}{
		{"bridge_error: imlib connect failed: 20005 token invalid", rchub.StateAuthFailed, 20005, true},
		{"bridge_error: imlib connect failed: 31003 expired", rchub.StateAuthFailed, 31003, true},
		{"bridge_error: imlib reconnect failed: 30003 x", rchub.StateAuthFailed, 30003, true},
		{"bridge_error: imlib connect failed: 99999 token invalid", rchub.StateDisconnected, 99999, true},
		{"bridge_error: imlib connect failed: 500 network down", rchub.StateDisconnected, 500, true},
		{"bridge_error: token expired", rchub.StateAuthFailed, 0, false},
		{"bridge_error: network down", rchub.StateDisconnected, 0, false},
		{"bridge_error: content secret token invalid", rchub.StateAuthFailed, 0, false},
	}
	for _, tc := range cases {
		ev := classifyConnectError(errors.New(tc.msg))
		if ev.State != tc.wantState || ev.Code != tc.wantCode || ev.HasCode != tc.hasCode {
			t.Fatalf("%q -> %+v, want state=%s code=%d hasCode=%v", tc.msg, ev, tc.wantState, tc.wantCode, tc.hasCode)
		}
		if ev.Reason == "" {
			t.Fatalf("%q missing reason", tc.msg)
		}
	}
}

func TestBackoffDelayBoundaries(t *testing.T) {
	sup := newBridgeSupervisor(context.Background(), "", t.Logf, nil)
	sup.jitter = func() float64 { return 1.0 }
	want := map[int]time.Duration{
		1: 500 * time.Millisecond,
		2: time.Second,
		3: 2 * time.Second,
		4: 4 * time.Second,
		5: 60 * time.Second,
		6: 2 * time.Minute,
		7: 2 * time.Minute,
	}
	for attempt, w := range want {
		if got := sup.backoffDelay(attempt); got != w {
			t.Fatalf("attempt %d delay=%s, want %s", attempt, got, w)
		}
	}
	sup.jitter = func() float64 { return 0.8 }
	if got := sup.backoffDelay(1); got != 400*time.Millisecond {
		t.Fatalf("jitter low attempt 1 = %s", got)
	}
	sup.jitter = func() float64 { return 1.2 }
	if got := sup.backoffDelay(6); got != 2*time.Minute {
		t.Fatalf("jitter high attempt 6 = %s, want capped 2m", got)
	}
	if got := sup.backoffDelay(1); got != 600*time.Millisecond {
		t.Fatalf("jitter high attempt 1 = %s", got)
	}
}

func TestBridgeSupervisorConnectSendEventsAndAuth(t *testing.T) {
	bridge := buildFakeBridge(t)
	envFile := filepath.Join(t.TempDir(), "env.txt")
	t.Setenv("FAKE_BRIDGE_ENV_FILE", envFile)
	var restarts atomic.Int32
	sup := newBridgeSupervisor(context.Background(), bridge, t.Logf, func() { restarts.Add(1) })
	defer sup.Close()

	creds := rchub.Credentials{AppKey: "appkey", UserID: "u_fake", Token: "good-token"}
	if err := sup.Connect(context.Background(), creds); err != nil {
		t.Fatalf("connect: %v", err)
	}
	ev := readEvent(t, sup.Events(), rchub.StateConnected)
	if ev.SelfUserID != "u_fake" {
		t.Fatalf("connected selfUserId=%q", ev.SelfUserID)
	}
	raw, err := os.ReadFile(envFile)
	if err != nil || string(raw) != "1" {
		t.Fatalf("managed env=%q err=%v, want 1", string(raw), err)
	}
	if restarts.Load() != 0 {
		t.Fatalf("first start counted as restart: %d", restarts.Load())
	}
	if err := sup.SendPrivate(context.Background(), "u_peer", "RC:TxtMsg", `{"content":"hi"}`); err != nil {
		t.Fatalf("sendPrivate: %v", err)
	}
	select {
	case m := <-sup.Messages():
		if m.ObjectName != "RC:TxtMsg" || m.FromUserID != "u_peer" || m.MessageUID != "m1" || m.ConversationType != 1 {
			t.Fatalf("mapped message: %+v", m)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("no message event forwarded")
	}
	if err := sup.SendMessageTo(context.Background(), 3, "g1", "card_message", `{}`); err != nil {
		t.Fatalf("sendMessageTo: %v", err)
	}

	// Structured auth code -> auth_failed with code.
	if err := sup.Connect(context.Background(), rchub.Credentials{AppKey: "appkey", UserID: "u_fake", Token: "bad-token"}); err == nil {
		t.Fatalf("bad-token connect returned nil error")
	}
	ev = readEvent(t, sup.Events(), rchub.StateAuthFailed)
	if ev.Reason != rchub.ReasonAuthFailed || !ev.HasCode || ev.Code != 20005 {
		t.Fatalf("auth event: %+v", ev)
	}
	// Unknown structured code stays disconnected even if text mentions invalid token.
	if err := sup.Connect(context.Background(), rchub.Credentials{AppKey: "appkey", UserID: "u_fake", Token: "unknown-code"}); err == nil {
		t.Fatalf("unknown-code connect returned nil error")
	}
	ev = readEvent(t, sup.Events(), rchub.StateDisconnected)
	if !ev.HasCode || ev.Code != 99999 || ev.Reason != rchub.ReasonReconnect {
		t.Fatalf("unknown code event: %+v", ev)
	}
	// Text-only fallback -> auth_failed.
	if err := sup.Connect(context.Background(), rchub.Credentials{AppKey: "appkey", UserID: "u_fake", Token: "text-auth"}); err == nil {
		t.Fatalf("text-auth connect returned nil error")
	}
	ev = readEvent(t, sup.Events(), rchub.StateAuthFailed)
	if ev.HasCode {
		t.Fatalf("text fallback should not have code: %+v", ev)
	}
	// Recover with a good token after auth failure.
	if err := sup.Connect(context.Background(), creds); err != nil {
		t.Fatalf("reconnect good: %v", err)
	}
	ev = readEvent(t, sup.Events(), rchub.StateConnected)
	if ev.SelfUserID != "u_fake" {
		t.Fatalf("recovered selfUserId=%q", ev.SelfUserID)
	}
}

func TestBridgeSupervisorConnectTimeout(t *testing.T) {
	bridge := buildFakeBridge(t)
	sup := newBridgeSupervisor(context.Background(), bridge, t.Logf, nil)
	sup.connectTimeout = 200 * time.Millisecond
	defer sup.Close()
	start := time.Now()
	err := sup.Connect(context.Background(), rchub.Credentials{AppKey: "appkey", UserID: "u_hang", Token: "hang"})
	if err == nil {
		t.Fatalf("hang connect returned nil")
	}
	if el := time.Since(start); el > 3*time.Second {
		t.Fatalf("connect took %s, want bounded by connectTimeout", el)
	}
	readEvent(t, sup.Events(), rchub.StateDisconnected)
	if errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, rchub.ErrBridgeTimeout) {
		t.Fatalf("timeout error not normalized: %v", err)
	}
}

func TestBridgeSupervisorCrashRestartAndSupersede(t *testing.T) {
	bridge := buildFakeBridge(t)
	crashOnce := filepath.Join(t.TempDir(), "crashed")
	t.Setenv("FAKE_BRIDGE_CRASH_ONCE_FILE", crashOnce)
	startsFile := filepath.Join(t.TempDir(), "starts")
	t.Setenv("FAKE_BRIDGE_STARTS_FILE", startsFile)
	var restarts atomic.Int32
	sup := newBridgeSupervisor(context.Background(), bridge, t.Logf, func() { restarts.Add(1) })
	defer sup.Close()

	if err := sup.Connect(context.Background(), rchub.Credentials{AppKey: "appkey", UserID: "u_fake", Token: "crash-token"}); err != nil {
		t.Fatalf("connect: %v", err)
	}
	readEvent(t, sup.Events(), rchub.StateConnected)
	ev := readEvent(t, sup.Events(), rchub.StateDisconnected)
	if ev.Reason != rchub.ReasonBridgeExit {
		t.Fatalf("crash event reason=%q, want bridge_exit", ev.Reason)
	}
	ev = readEvent(t, sup.Events(), rchub.StateConnecting)
	if ev.Reason != rchub.ReasonReconnect {
		t.Fatalf("connecting reason=%q, want reconnect", ev.Reason)
	}
	readEvent(t, sup.Events(), rchub.StateConnected)
	waitFor(t, "restart counted", func() bool { return restarts.Load() == 1 })
	time.Sleep(150 * time.Millisecond)
	if n := restarts.Load(); n != 1 {
		t.Fatalf("restarts=%d, want exactly 1 (single reconnect loop)", n)
	}
	lines, _ := os.ReadFile(startsFile)
	if got := len(strings.Split(strings.TrimSpace(string(lines)), "\n")); got != 2 {
		t.Fatalf("bridge process starts=%d, want 2: %q", got, string(lines))
	}

	// A hub-initiated Connect supersedes a pending reconnect loop.
	crashOnce2 := crashOnce
	_ = os.Remove(crashOnce2)
	// Second process did not crash; trigger a crash-token connect that crashes once more.
	if err := sup.Connect(context.Background(), rchub.Credentials{AppKey: "appkey", UserID: "u_fake", Token: "crash-token"}); err != nil {
		t.Fatalf("second crash connect: %v", err)
	}
	readEvent(t, sup.Events(), rchub.StateDisconnected)
	// Immediately supersede with a healthy token before the backoff expires.
	if err := sup.Connect(context.Background(), rchub.Credentials{AppKey: "appkey", UserID: "u_fake", Token: "good-token"}); err != nil {
		t.Fatalf("supersede connect: %v", err)
	}
	readEvent(t, sup.Events(), rchub.StateConnected)
	// Drain events for a moment: no extra reconnect loop should fire.
	deadline := time.After(900 * time.Millisecond)
	for {
		select {
		case ev := <-sup.Events():
			if ev.State == rchub.StateConnecting {
				t.Fatalf("superseded reconnect loop still running: %+v", ev)
			}
		case <-deadline:
			goto done
		}
	}
done:
	if n := restarts.Load(); n != 2 {
		t.Fatalf("restarts=%d, want 2", n)
	}
}

func TestBridgeSupervisorProcessTreeReclaimed(t *testing.T) {
	if runtime.GOOS == "windows" {
		// Job Object kill is verified manually on Windows per evidence matrix.
	}
	bridge := buildFakeBridge(t)
	childFile := filepath.Join(t.TempDir(), "child.pid")
	t.Setenv("FAKE_BRIDGE_CHILD_PID_FILE", childFile)
	sup := newBridgeSupervisor(context.Background(), bridge, t.Logf, nil)
	if err := sup.Connect(context.Background(), rchub.Credentials{AppKey: "appkey", UserID: "u_fake", Token: "good-token"}); err != nil {
		t.Fatalf("connect: %v", err)
	}
	readEvent(t, sup.Events(), rchub.StateConnected)
	waitFor(t, "child pid file", func() bool {
		_, err := os.Stat(childFile)
		return err == nil
	})
	raw, err := os.ReadFile(childFile)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || pid <= 0 {
		t.Fatalf("child pid=%q err=%v", string(raw), err)
	}
	if !processAlive(pid) {
		t.Fatalf("child pid %d not alive before close", pid)
	}
	sup.Close()
	waitFor(t, "child process killed", func() bool { return !processAlive(pid) })
}
