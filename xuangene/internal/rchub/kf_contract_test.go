package rchub

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

type rcHubFixtureFile struct {
	Protocol        string `json:"protocol"`
	ProtocolVersion int    `json:"protocolVersion"`
	HubTokenFixture string `json:"hubTokenFixture"`
	Hello           []struct {
		Name   string          `json:"name"`
		Frame  json.RawMessage `json:"frame"`
		Expect struct {
			OK    bool   `json:"ok"`
			Error string `json:"error"`
			Close bool   `json:"close"`
		} `json:"expect"`
	} `json:"hello"`
	Errors []struct {
		Name string `json:"name"`
	} `json:"errors"`
}

func loadRcHubFixtures(t *testing.T) rcHubFixtureFile {
	t.Helper()
	path := filepath.Join("..", "..", "..", "docs", "engineering", "testdata", "rc-hub", "fixtures.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Skipf("S1 fixtures not available at %s: %v", path, err)
	}
	var f rcHubFixtureFile
	if err := json.Unmarshal(data, &f); err != nil {
		t.Fatalf("parse fixtures: %v", err)
	}
	if f.Protocol != "rc-hub-fixtures" || f.ProtocolVersion != ProtocolVersion {
		t.Fatalf("fixtures header = %q v%d, want rc-hub-fixtures v%d", f.Protocol, f.ProtocolVersion, ProtocolVersion)
	}
	if len(f.Hello) == 0 || len(f.Errors) != len(ErrorCodes) {
		t.Fatalf("fixtures hello=%d errors=%d (ErrorCodes=%d)", len(f.Hello), len(f.Errors), len(ErrorCodes))
	}
	return f
}

// startFakeHubIPC serves the in-memory fake hub over the real IPC transport
// (Unix socket or Windows named pipe) with a validated account directory, so
// the production thin client path is exercised end-to-end. S2b can replace
// this server with the real agentsbb-rc-hub serve process without changing
// the client-side assertions.
func startFakeHubIPC(t *testing.T, cfg fakeHubConfig) (root, endpoint string, hub *fakeHub) {
	t.Helper()
	root = t.TempDir()
	accountDir := filepath.Join(root, cfg.accountKey)
	if err := os.MkdirAll(accountDir, 0o700); err != nil {
		t.Fatal(err)
	}
	_ = os.Chmod(accountDir, 0o700)
	if err := os.WriteFile(filepath.Join(accountDir, "hub.token"), []byte(cfg.hubToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Chmod(filepath.Join(accountDir, "hub.token"), 0o600)
	meta, _ := json.Marshal(HubMeta{
		ProtocolVersion: ProtocolVersion, HubVersion: cfg.hubVersion, PID: 4242,
		Endpoint: "contract-test", StartedAt: "2026-12-22T12:00:00Z", AccountKey: cfg.accountKey,
	})
	if err := os.WriteFile(filepath.Join(accountDir, "hub.json"), meta, 0o600); err != nil {
		t.Fatal(err)
	}
	endpoint, err := endpointFor(accountDir, cfg.accountKey)
	if err != nil {
		t.Fatal(err)
	}
	hub = newFakeHub(t, cfg)
	ln := listenTestEndpoint(t, accountDir, endpoint)
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go hub.serve(conn)
		}
	}()
	return root, endpoint, hub
}

func TestRcHubContractFakeHubFixtureHelloAndPing(t *testing.T) {
	fixtures := loadRcHubFixtures(t)
	cfg := connectedFakeHubConfig()
	cfg.hubToken = fixtures.HubTokenFixture
	root, endpoint, _ := startFakeHubIPC(t, cfg)

	// Drive the fixture hello frame and ping over the production IPC path.
	ctx, cancel := context.WithTimeout(context.Background(), AttachTimeout)
	defer cancel()
	if err := validateEndpoint(endpoint); err != nil {
		t.Fatalf("validateEndpoint: %v", err)
	}
	conn, err := dialEndpoint(ctx, endpoint)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(AttachTimeout))
	br := bufio.NewReader(conn)
	if err := WriteFrame(conn, json.RawMessage(fixtures.Hello[0].Frame)); err != nil {
		t.Fatalf("write fixture hello: %v", err)
	}
	line, err := ReadFrame(br)
	if err != nil {
		t.Fatalf("read hello response: %v", err)
	}
	frame, err := DecodeFrame(line)
	if err != nil || frame.Kind != FrameResponse || frame.Response.Error != nil {
		t.Fatalf("fixture hello response = %+v (%v)", frame, err)
	}
	var hello HelloResult
	if err := json.Unmarshal(frame.Response.Result, &hello); err != nil || hello.ConnectionState != StateConnected {
		t.Fatalf("fixture hello result = %+v (%v)", hello, err)
	}
	line, err = ReadFrame(br)
	if err != nil {
		t.Fatalf("read snapshot: %v", err)
	}
	frame, err = DecodeFrame(line)
	if err != nil || frame.Kind != FrameEvent || frame.Event.Event != EventConnection {
		t.Fatalf("expected connection snapshot, got %+v (%v)", frame, err)
	}
	if err := WriteFrame(conn, map[string]any{"id": 99, "method": MethodPing, "params": map[string]any{}}); err != nil {
		t.Fatalf("write ping: %v", err)
	}
	line, err = ReadFrame(br)
	if err != nil {
		t.Fatalf("read ping: %v", err)
	}
	frame, err = DecodeFrame(line)
	if err != nil || frame.Kind != FrameResponse || frame.Response.Error != nil {
		t.Fatalf("ping response = %+v (%v)", frame, err)
	}
	var ok OKResult
	if err := json.Unmarshal(frame.Response.Result, &ok); err != nil || !ok.OK {
		t.Fatalf("ping result = %s (%v)", frame.Response.Result, err)
	}
	_ = root
}

func TestRcHubContractFakeHubThinClientFlow(t *testing.T) {
	cfg := connectedFakeHubConfig()
	root, _, hub := startFakeHubIPC(t, cfg)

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

	st := waitStatus(t, m, func(s RcHubStatus) bool {
		return s.Attached && s.ConnectionState == StateConnected
	})
	if !st.Enabled || st.PID != 4242 || st.HubVersion != "2.0.0" || st.ProtocolVersion != 1 || st.DegradeReason != "" {
		t.Fatalf("attached status = %+v", st)
	}

	// xuangene_team delivered; other object types are never sent to this client.
	content := `{"kind":"team","v":1,"targetDaemonId":"d","workspaceId":"w","runId":"r","targetAgentId":"a","messageId":"m","sentAt":"2026-12-22T12:00:00Z"}`
	hub.emitMessage(ObjectNameTeam, MessageData{
		FromUserID: "u_2002", TargetID: "u_1001", ConversationType: 1,
		Content: content, MessageUID: "MU-1", ReceivedAt: "2026-12-22T12:00:01Z",
	})
	hub.emitMessage(ObjectNameText, MessageData{
		FromUserID: "u_2002", TargetID: "u_1001", ConversationType: 1,
		Content: `{"text":"secret"}`, MessageUID: "MU-2", ReceivedAt: "2026-12-22T12:00:02Z",
	})
	select {
	case got := <-msgs:
		if got.ObjectName != ObjectNameTeam || got.Content != content {
			t.Fatalf("message = %+v", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("xuangene_team message not delivered")
	}
	select {
	case got := <-msgs:
		t.Fatalf("xuangene client received unsubscribed message: %+v", got)
	case <-time.After(150 * time.Millisecond):
	}
	if hub.droppedCount(ObjectNameText) != 1 {
		t.Fatalf("unsubscribed drop count = %d, want 1", hub.droppedCount(ObjectNameText))
	}

	// auth_failed -> single-flight refresh -> updateToken -> connected.
	hub.setConnectionState(StateAuthFailed, ReasonAuthFailed, 20005)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && hub.tokenSnapshot() != "rc-token-B" {
		time.Sleep(10 * time.Millisecond)
	}
	if hub.tokenSnapshot() != "rc-token-B" || credCalls.Load() < 2 {
		t.Fatalf("token refresh failed: token=%q calls=%d", hub.tokenSnapshot(), credCalls.Load())
	}
	hub.setConnectionState(StateConnected, ReasonTokenRefresh, 0)
	waitStatus(t, m, func(s RcHubStatus) bool {
		return s.Attached && s.ConnectionState == StateConnected
	})

	// Hub disconnects all clients: thin client reconnects (hello accepted,
	// connected/connecting state gating keeps hub's current token).
	hub.mu.Lock()
	clients := make([]*fakeHubClient, 0, len(hub.clients))
	for c := range hub.clients {
		clients = append(clients, c)
	}
	hub.mu.Unlock()
	for _, c := range clients {
		c.close()
	}
	st = waitStatus(t, m, func(s RcHubStatus) bool {
		return s.Attached && s.ConnectionState == StateConnected && credCalls.Load() >= 3
	})
	if st.DegradeReason != "" || st.ConnectionState != StateConnected {
		t.Fatalf("reconnected status = %+v", st)
	}
}
