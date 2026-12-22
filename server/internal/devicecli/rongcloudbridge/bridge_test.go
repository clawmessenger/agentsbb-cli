package rongcloudbridge

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"
)

// TestHelperBridgeProcess is not a real test: it runs as the fake sidecar
// when the test binary is re-executed with AGENTSBB_BRIDGE_HELPER=1.
func TestHelperBridgeProcess(t *testing.T) {
	if os.Getenv("AGENTSBB_BRIDGE_HELPER") != "1" {
		return
	}
	out := os.Stdout
	enc := json.NewEncoder(out)
	_ = enc.Encode(map[string]interface{}{"type": "event", "event": "ready", "data": map[string]interface{}{"version": "test"}})
	scanner := bufio.NewScanner(os.Stdin)
	for scanner.Scan() {
		var req struct {
			Type   string                 `json:"type"`
			ID     string                 `json:"id"`
			Method string                 `json:"method"`
			Params map[string]interface{} `json:"params"`
		}
		if json.Unmarshal(scanner.Bytes(), &req) != nil {
			continue
		}
		switch req.Method {
		case "connect":
			_ = enc.Encode(map[string]interface{}{"type": "response", "id": req.ID, "ok": true, "result": map[string]interface{}{"selfUserId": "bot-1"}})
			_ = enc.Encode(map[string]interface{}{"type": "event", "event": "message", "data": map[string]interface{}{
				"objectName": "RC:TxtMsg", "fromUserId": "user-1", "targetId": "bot-1",
				"conversationType": 1, "content": "{\"content\":\"hello\"}", "messageUId": "m-1",
			}})
		case "sendMessage":
			_ = enc.Encode(map[string]interface{}{"type": "response", "id": req.ID, "ok": true, "result": map[string]interface{}{"ok": true}})
		case "ping", "disconnect":
			_ = enc.Encode(map[string]interface{}{"type": "response", "id": req.ID, "ok": true, "result": map[string]interface{}{"ok": true}})
		default:
			_ = enc.Encode(map[string]interface{}{"type": "response", "id": req.ID, "ok": false, "error": map[string]interface{}{"code": "bridge_error", "message": "boom"}})
		}
	}
}

func TestBridgeRPCAndEvents(t *testing.T) {
	if os.Getenv("AGENTSBB_BRIDGE_HELPER") == "1" {
		return
	}
	t.Setenv("AGENTSBB_BRIDGE_HELPER", "1")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	b, err := Start(ctx, Options{BinaryPath: os.Args[0], Args: []string{"-test.run=^TestHelperBridgeProcess$"}})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	defer func() { _ = b.Close() }()
	if err := b.WaitReady(ctx); err != nil {
		t.Fatalf("wait ready: %v", err)
	}
	selfID, err := b.Connect(ctx, "app-key", "token-1")
	if err != nil || selfID != "bot-1" {
		t.Fatalf("connect = %q, %v", selfID, err)
	}
	if got := b.SelfUserID(); got != "bot-1" {
		t.Fatalf("SelfUserID = %q, want bot-1", got)
	}
	select {
	case msg := <-b.Messages():
		if msg.ObjectName != "RC:TxtMsg" || msg.FromUserID != "user-1" || msg.TargetID != "bot-1" || msg.ConversationType != 1 || msg.MessageUID != "m-1" {
			t.Fatalf("unexpected message: %+v", msg)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for inbound message event")
	}
	if err := b.SendPrivate(ctx, "user-1", "RC:TxtMsg", "{\"content\":\"hi\"}"); err != nil {
		t.Fatalf("send private: %v", err)
	}
	if err := b.Ping(ctx); err != nil {
		t.Fatalf("ping: %v", err)
	}
	if err := b.Call(ctx, "unknown_method", nil, nil); err == nil {
		t.Fatal("expected error for unknown method")
	}
}
