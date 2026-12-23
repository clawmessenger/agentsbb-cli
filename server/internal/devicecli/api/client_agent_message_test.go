package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestSendAndGetAgentMessage(t *testing.T) {
	var sendBody map[string]interface{}
	var statusBody map[string]interface{}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/claw/agent-messages", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Fatalf("method = %s", r.Method)
		}
		_ = json.NewDecoder(r.Body).Decode(&sendBody)
		_, _ = w.Write([]byte(`{"code":200,"data":{"requestId":"amsg_1","status":"pending"}}`))
	})
	mux.HandleFunc("/api/claw/agent-messages/status", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&statusBody)
		_, _ = w.Write([]byte(`{"code":200,"data":{"requestId":"amsg_1","status":"completed","reply":"pong","replySessionId":"opencode-s1","responderSessionId":"codex-s2"}}`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	client := New(srv.URL)

	started, err := client.SendAgentMessage(context.Background(), AgentMessageSendParams{
		NodeID: "node-opencode", CredentialID: "cred-1", Secret: "sec-1",
		To: "codex_123456", SessionID: "codex-s1", ReplySessionID: "opencode-s1",
		Content: "ping", TimeoutSeconds: 90,
	})
	if err != nil || started.RequestID != "amsg_1" || started.Status != "pending" {
		t.Fatalf("SendAgentMessage = %+v, %v", started, err)
	}
	for key, want := range map[string]string{
		"nodeId": "node-opencode", "credentialId": "cred-1", "secret": "sec-1",
		"to": "codex_123456", "sessionId": "codex-s1", "replySessionId": "opencode-s1",
		"content": "ping",
	} {
		if got, _ := sendBody[key].(string); got != want {
			t.Errorf("send body %s = %q, want %q", key, got, want)
		}
	}
	if got, _ := sendBody["timeoutSeconds"].(float64); got != 90 {
		t.Errorf("timeoutSeconds = %v, want 90", sendBody["timeoutSeconds"])
	}

	status, err := client.GetAgentMessage(context.Background(), "node-opencode", "cred-1", "sec-1", "amsg_1")
	if err != nil {
		t.Fatal(err)
	}
	if status.Status != "completed" || status.Reply != "pong" || status.ReplySessionID != "opencode-s1" || status.ResponderSessionID != "codex-s2" {
		t.Fatalf("status = %+v", status)
	}
	if statusBody["requestId"] != "amsg_1" || statusBody["nodeId"] != "node-opencode" {
		t.Fatalf("status body = %+v", statusBody)
	}
}
