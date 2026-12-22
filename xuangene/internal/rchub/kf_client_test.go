package rchub

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func setupClientTestDir(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, "9faddc07c7df4573")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "hub.token"), []byte("hub-secret-fixture\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(dir, "hub.token"), 0o600); err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(map[string]any{
		"protocolVersion": 1, "hubVersion": "2.0.0", "pid": 4242,
		"endpoint": "test", "startedAt": "2026-12-22T12:00:00Z", "accountKey": "9faddc07c7df4573",
	})
	if err := os.WriteFile(filepath.Join(dir, "hub.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	return root
}

func waitStatus(t *testing.T, m *Manager, pred func(RcHubStatus) bool) RcHubStatus {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		st := m.Status()
		if pred(st) {
			return st
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("status timeout: %+v", m.Status())
	return RcHubStatus{}
}

func TestManagerAttachesReceivesMessageAndRefreshesToken(t *testing.T) {
	root := setupClientTestDir(t)
	cfg := connectedFakeHubConfig()
	hub := newFakeHub(t, cfg)

	var credCalls atomic.Int32
	msgs := make(chan MessageData, 4)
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
		dial: func(ctx context.Context, endpoint string) (net.Conn, error) {
			server, client := net.Pipe()
			go hub.serve(server)
			return client, nil
		},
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

	content := `{"kind":"team","v":1,"targetDaemonId":"d","workspaceId":"w","runId":"r","targetAgentId":"a","messageId":"m","sentAt":"2026-12-22T12:00:00Z"}`
	hub.emitMessage(ObjectNameTeam, MessageData{
		FromUserID: "u_2002", TargetID: "u_1001", ConversationType: 1,
		Content: content, MessageUID: "MU-1", ReceivedAt: "2026-12-22T12:00:01Z",
	})
	select {
	case got := <-msgs:
		if got.ObjectName != ObjectNameTeam || got.Content != content {
			t.Fatalf("message = %+v", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("message event not delivered")
	}

	// auth_failed triggers exactly one single-flight refresh + updateToken.
	hub.setConnectionState(StateAuthFailed, ReasonAuthFailed, 20005)
	waitStatus(t, m, func(s RcHubStatus) bool {
		return s.ConnectionState == StateAuthFailed || s.ConnectionState == StateConnecting
	})
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && hub.tokenSnapshot() != "rc-token-B" {
		time.Sleep(10 * time.Millisecond)
	}
	if hub.tokenSnapshot() != "rc-token-B" || credCalls.Load() < 2 {
		t.Fatalf("token refresh failed: token=%q calls=%d", hub.tokenSnapshot(), credCalls.Load())
	}
	// A second auth_failed after the refresh returns the same/new token attempt
	// already made -> degrade token_rejected and stop (no endless loop).
	hub.setConnectionState(StateAuthFailed, ReasonAuthFailed, 20005)
	st = waitStatus(t, m, func(s RcHubStatus) bool {
		return s.DegradeReason == DegradeTokenRejected && !s.Attached
	})
	if st.ConnectionState != "" || st.PID != 0 || st.HubVersion != "" || st.ProtocolVersion != 0 {
		t.Fatalf("degraded status retained stale fields: %+v", st)
	}
}
