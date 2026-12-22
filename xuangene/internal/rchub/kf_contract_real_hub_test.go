package rchub

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

// TestRcHubContractRealHub runs the production thin client against the real
// agentsbb-rc-hub process (S2b minimal serve) over the real IPC transport.
// It is opt-in because the hub binary lives in the agentsbb module and is built
// separately (e.g. from PR #10 commit 4a0ca93); set RC_HUB_REAL_BIN to the hub
// executable and RC_HUB_FAKE_BRIDGE to the fake bridge executable.
func TestRcHubContractRealHub(t *testing.T) {
	hubBin := os.Getenv("RC_HUB_REAL_BIN")
	bridgeBin := os.Getenv("RC_HUB_FAKE_BRIDGE")
	if hubBin == "" || bridgeBin == "" {
		t.Skip("real hub test: set RC_HUB_REAL_BIN and RC_HUB_FAKE_BRIDGE")
	}

	root := t.TempDir()
	accountKey := "9faddc07c7df4573" // AccountKey("test-appkey", "u_1001")
	accountDir := filepath.Join(root, accountKey)
	if err := os.MkdirAll(accountDir, 0o700); err != nil {
		t.Fatal(err)
	}
	_ = os.Chmod(accountDir, 0o700)

	logPath := filepath.Join(t.TempDir(), "hub.out")
	logFile, err := os.Create(logPath)
	if err != nil {
		t.Fatal(err)
	}
	defer logFile.Close()

	hubCmd := exec.Command(hubBin, "serve", "--dir", accountDir, "--bridge-path", bridgeBin, "--idle-timeout", "60s")
	hubCmd.Env = append(os.Environ(), "KF_FAKE_BRIDGE_REJECT_TOKEN=rc-token-A")
	hubCmd.Stdout = logFile
	hubCmd.Stderr = logFile
	if err := hubCmd.Start(); err != nil {
		t.Fatalf("start real hub: %v", err)
	}
	exited := make(chan error, 1)
	go func() { exited <- hubCmd.Wait() }()
	t.Cleanup(func() {
		select {
		case <-exited:
		default:
			_ = exec.Command(hubBin, "stop", "--dir", accountDir).Run()
			time.Sleep(200 * time.Millisecond)
			_ = hubCmd.Process.Kill()
			select {
			case <-exited:
			case <-time.After(2 * time.Second):
			}
		}
	})

	// Wait for the real hub to publish hub.json (written after listen).
	hubJSON := filepath.Join(accountDir, "hub.json")
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(hubJSON); err == nil {
			break
		}
		if time.Now().After(deadline) {
			logs, _ := os.ReadFile(logPath)
			t.Fatalf("hub.json did not appear; log:\n%s", logs)
		}
		time.Sleep(20 * time.Millisecond)
	}

	var credCalls atomic.Int32
	msgs := make(chan MessageData, 8)
	m := NewManager(ManagerConfig{
		RootDir:       root,
		ClientVersion: "2.0.0",
		ClientPID:     23456,
		Credentials: func(ctx context.Context) (Credentials, error) {
			n := credCalls.Add(1)
			tok := "rc-token-A"
			if n > 1 {
				tok = "rc-token-B"
			}
			return Credentials{AppKey: "test-appkey", UserID: "u_1001", Token: tok}, nil
		},
		OnMessage: func(msg MessageData) { msgs <- msg },
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go m.Run(ctx)

	// auth_failed on token A -> thin client refreshes once to token B ->
	// hub updateToken -> bridge connects -> connected.
	st := waitStatus(t, m, func(s RcHubStatus) bool {
		return s.Attached && s.ConnectionState == StateConnected
	})
	if !st.Enabled || st.PID != hubCmd.Process.Pid || st.HubVersion != "2.0.0" ||
		st.ProtocolVersion != ProtocolVersion || st.DegradeReason != "" {
		t.Fatalf("attached status = %+v, want pid=%d version=2.0.0 connected", st, hubCmd.Process.Pid)
	}
	if credCalls.Load() < 2 {
		t.Fatalf("credentials calls = %d, want >= 2 (auth_failed refresh)", credCalls.Load())
	}
	t.Logf("PASS status: enabled=%v attached=%v pid=%d hubVersion=%q protocolVersion=%d connectionState=%q degradeReason=%q credCalls=%d",
		st.Enabled, st.Attached, st.PID, st.HubVersion, st.ProtocolVersion, st.ConnectionState, st.DegradeReason, credCalls.Load())

	// Subscription filter: only xuangene_team is delivered; RC:TxtMsg is dropped.
	select {
	case got := <-msgs:
		if got.ObjectName != ObjectNameTeam || !bytes.Contains([]byte(got.Content), []byte(`"kind":"team"`)) {
			t.Fatalf("delivered message = %+v, want xuangene_team envelope", got)
		}
		t.Logf("PASS subscription: delivered objectName=%q messageUId=%q content=%s", got.ObjectName, got.MessageUID, got.Content)
	case <-time.After(3 * time.Second):
		logs, _ := os.ReadFile(logPath)
		t.Fatalf("xuangene_team not delivered; hub log:\n%s", logs)
	}
	select {
	case got := <-msgs:
		t.Fatalf("unsubscribed message leaked to xuangene client: %+v", got)
	case <-time.After(250 * time.Millisecond):
	}
	t.Logf("PASS subscription filter: RC:TxtMsg dropped (not delivered to xuangene client)")

	// updateToken is rejected while connected (frozen state gate).
	hubToken, err := readHubToken(accountDir)
	if err != nil {
		t.Fatalf("read hub.token: %v", err)
	}
	endpoint, err := readEndpoint(accountDir)
	if err != nil {
		t.Fatalf("read endpoint: %v", err)
	}
	rawCtx, rawCancel := context.WithTimeout(context.Background(), HandshakeTimeout)
	defer rawCancel()
	conn, err := dialEndpoint(rawCtx, endpoint)
	if err != nil {
		t.Fatalf("dial real hub: %v", err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(HandshakeTimeout))
	br := bufio.NewReader(conn)
	hello := map[string]any{
		"id": 1, "method": MethodHello,
		"params": map[string]any{
			"protocolVersion": ProtocolVersion,
			"client":          map[string]any{"name": "xuangene", "version": "2.0.0", "pid": 4321},
			"appKey":          "test-appkey", "userId": "u_1001", "token": "rc-token-B",
			"auth": hubToken, "subscribe": []string{ObjectNameTeam},
		},
	}
	if err := WriteFrame(conn, hello); err != nil {
		t.Fatalf("write hello: %v", err)
	}
	line, err := ReadFrame(br)
	if err != nil {
		t.Fatalf("read hello response: %v", err)
	}
	frame, err := DecodeFrame(line)
	if err != nil || frame.Response == nil || frame.Response.Error != nil {
		t.Fatalf("hello response = %+v (%v)", frame, err)
	}
	if _, err := ReadFrame(br); err != nil {
		t.Fatalf("read connection snapshot: %v", err)
	}
	ping := map[string]any{"id": 3, "method": MethodPing, "params": map[string]any{}}
	if err := WriteFrame(conn, ping); err != nil {
		t.Fatalf("write ping: %v", err)
	}
	line, err = ReadFrame(br)
	if err != nil {
		t.Fatalf("read ping response: %v", err)
	}
	frame, err = DecodeFrame(line)
	if err != nil || frame.Response == nil || frame.Response.Error != nil {
		t.Fatalf("ping response = %+v (%v)", frame, err)
	}
	var pingOK OKResult
	if err := json.Unmarshal(frame.Response.Result, &pingOK); err != nil || !pingOK.OK {
		t.Fatalf("ping result = %s (%v)", frame.Response.Result, err)
	}
	t.Logf("PASS real hub hello/snapshot/ping accepted (hubVersion=%s protocolVersion=%d)", st.HubVersion, st.ProtocolVersion)
	update := map[string]any{
		"id": 4, "method": MethodUpdateToken,
		"params": map[string]any{"appKey": "test-appkey", "userId": "u_1001", "token": "bogus-token"},
	}
	if err := WriteFrame(conn, update); err != nil {
		t.Fatalf("write updateToken: %v", err)
	}
	line, err = ReadFrame(br)
	if err != nil {
		t.Fatalf("read updateToken response: %v", err)
	}
	frame, err = DecodeFrame(line)
	if err != nil || frame.Response == nil || frame.Response.Error == nil ||
		frame.Response.Error.Code != ErrCodeInvalidParams {
		t.Fatalf("updateToken while connected = %+v (%v), want invalid_params", frame, err)
	}
	t.Logf("PASS updateToken: auth_failed -> refresh -> updateToken(rc-token-B) -> connected; updateToken while connected rejected code=%q", frame.Response.Error.Code)

	// stop --all is idempotent (exit 0 on both calls) and shuts the hub down.
	for i := 0; i < 2; i++ {
		stopCmd := exec.Command(hubBin, "stop", "--all", "--hub-dir", root)
		out, err := stopCmd.CombinedOutput()
		if err != nil {
			t.Fatalf("stop --all attempt %d: %v (%s)", i+1, err, out)
		}
		t.Logf("PASS stop --all attempt %d: exit 0 output=%q", i+1, string(bytes.TrimSpace(out)))
	}
	select {
	case err := <-exited:
		if err != nil {
			logs, _ := os.ReadFile(logPath)
			t.Fatalf("hub exit after stop --all: %v; log:\n%s", err, logs)
		}
	case <-time.After(5 * time.Second):
		logs, _ := os.ReadFile(logPath)
		t.Fatalf("hub did not exit after stop --all; log:\n%s", logs)
	}
	if _, err := os.Stat(hubJSON); !os.IsNotExist(err) {
		t.Fatalf("hub.json still present after stop: err=%v", err)
	}
}

func readEndpoint(accountDir string) (string, error) {
	raw, err := os.ReadFile(filepath.Join(accountDir, "hub.json"))
	if err != nil {
		return "", err
	}
	var info struct {
		Endpoint string `json:"endpoint"`
	}
	if err := json.Unmarshal(raw, &info); err != nil {
		return "", err
	}
	return info.Endpoint, nil
}
