package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestMessageSendCommandPollsReply(t *testing.T) {
	var polls atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/api/claw/agent-messages", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]interface{}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatalf("decode send body: %v", err)
		}
		if body["to"] != "codex_123" || body["sessionId"] != "codex-s1" || body["replySessionId"] != "opencode-s1" || body["content"] != "ping" {
			t.Fatalf("send body = %+v", body)
		}
		if body["nodeId"] != "node-opencode" || body["credentialId"] != "cred-1" || body["secret"] != "sec-1" {
			t.Fatalf("device credential fields = %+v", body)
		}
		_, _ = w.Write([]byte(`{"code":200,"data":{"requestId":"amsg_1","status":"pending"}}`))
	})
	mux.HandleFunc("/api/claw/agent-messages/status", func(w http.ResponseWriter, r *http.Request) {
		if polls.Add(1) == 1 {
			_, _ = w.Write([]byte(`{"code":200,"data":{"requestId":"amsg_1","status":"pending"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"code":200,"data":{"requestId":"amsg_1","status":"completed","reply":"pong from codex","replySessionId":"opencode-s1","responderSessionId":"codex-s2"}}`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	creds := `{"nodeId":"node-opencode","credentialId":"cred-1","deviceSecret":"sec-1","serverUrl":"` + srv.URL + `"}`
	t.Setenv("AGENTSBB_AGENT_CREDS", creds)

	cmd := newMessageCommand()
	cmd.SetContext(context.Background())
	cmd.SetArgs([]string{"send", "--to", "codex_123", "--session-id", "codex-s1", "--reply-session-id", "opencode-s1", "--text", "ping", "--timeout", "5s"})
	var out, errOut bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&errOut)
	if err := cmd.Execute(); err != nil {
		t.Fatalf("message send: %v (stderr=%s)", err, errOut.String())
	}
	if got := strings.TrimSpace(out.String()); got != "pong from codex" {
		t.Fatalf("stdout = %q, want pong from codex", got)
	}
	if polls.Load() < 2 {
		t.Fatalf("status polls = %d, want at least 2", polls.Load())
	}
}
