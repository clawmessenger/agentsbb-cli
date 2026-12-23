package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"

	devruntime "github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/runtime"
)

func TestMessageSendCommandUsesLocalRuntimeIPC(t *testing.T) {
	tempHome := t.TempDir()
	var gotAuth string
	var gotBody map[string]interface{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			t.Fatalf("decode body: %v", err)
		}
		_, _ = w.Write([]byte(`{"reply":"pong from codex","replySessionId":"opencode-s1","responderSessionId":"codex-s2"}`))
	}))
	defer srv.Close()
	parsed, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(parsed.Port())
	if err != nil {
		t.Fatal(err)
	}
	statePath := devruntime.PeerIPCStatePath(tempHome, "node-opencode")
	state, _ := json.Marshal(devruntime.PeerIPCState{Port: port, Token: "ipc-token", PID: os.Getpid()})
	if err := os.WriteFile(statePath, state, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGENTSBB_HOME", tempHome)
	t.Setenv("AGENTSBB_AGENT_CREDS", `{"nodeId":"node-opencode","serverUrl":"http://127.0.0.1:1"}`)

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
	if gotAuth != "Bearer ipc-token" {
		t.Fatalf("authorization = %q", gotAuth)
	}
	if gotBody["to"] != "codex_123" || gotBody["sessionId"] != "codex-s1" || gotBody["replySessionId"] != "opencode-s1" || gotBody["content"] != "ping" {
		t.Fatalf("local ipc body = %+v", gotBody)
	}
}

func TestMessageSendCommandFailsWhenRuntimeMissing(t *testing.T) {
	t.Setenv("AGENTSBB_HOME", t.TempDir())
	t.Setenv("AGENTSBB_AGENT_CREDS", `{"nodeId":"node-opencode","serverUrl":"http://127.0.0.1:1"}`)
	cmd := newMessageCommand()
	cmd.SetContext(context.Background())
	cmd.SetArgs([]string{"send", "--to", "codex_123", "--text", "ping"})
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetErr(&bytes.Buffer{})
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "agent runtime") {
		t.Fatalf("missing runtime error = %v", err)
	}
}
