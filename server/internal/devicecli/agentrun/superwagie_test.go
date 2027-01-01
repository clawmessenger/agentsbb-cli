package agentrun

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestRunSuperWagieTurnCreatesSessionStreamsSSEAndTrims(t *testing.T) {
	dir := t.TempDir()
	promptReady := make(chan struct{}, 1)
	var mu sync.Mutex
	var createBody map[string]interface{}
	var promptBody map[string]interface{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer test-token" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		switch {
		case r.URL.Path == "/health":
			w.WriteHeader(http.StatusOK)
		case r.URL.Path == "/api/session" && r.Method == http.MethodPost:
			_ = json.NewDecoder(r.Body).Decode(&createBody)
			_, _ = w.Write([]byte(`{"data":{"id":"sess-1"}}`))
		case r.URL.Path == "/api/event" && r.Method == http.MethodGet:
			if r.Header.Get("Accept") != "text/event-stream" {
				http.Error(w, "bad accept", http.StatusBadRequest)
				return
			}
			if r.URL.Query().Get("directory") != dir {
				http.Error(w, "bad directory", http.StatusBadRequest)
				return
			}
			flusher, ok := w.(http.Flusher)
			if !ok {
				http.Error(w, "no flusher", http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			flusher.Flush()
			select {
			case <-promptReady:
			case <-time.After(2 * time.Second):
				return
			}
			fmt.Fprint(w, "data: {\"type\":\"session.text.delta\",\"data\":{\"sessionID\":\"other\",\"delta\":\"WRONG\"}}\n\n")
			fmt.Fprint(w, "data: {\"type\":\"session.text.delta\",\"data\":{\"sessionID\":\"sess-1\",\"delta\":\"你好\"}}\n\n")
			flusher.Flush()
			fmt.Fprint(w, "data: {\"type\":\"session.text.ended\",\"data\":{\"sessionID\":\"sess-1\",\"text\":\"你好，世界\"}}\n\n")
			fmt.Fprint(w, "data: {\"type\":\"session.execution.succeeded\",\"data\":{\"sessionID\":\"sess-1\"}}\n\n")
			flusher.Flush()
		case r.URL.Path == "/api/session/sess-1/prompt" && r.Method == http.MethodPost:
			_ = json.NewDecoder(r.Body).Decode(&promptBody)
			_ = r.Body.Close()
			promptReady <- struct{}{}
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	parsed, _ := url.Parse(server.URL)
	t.Setenv("AGENTSBB_HOME", dir)
	t.Setenv("USERPROFILE", dir)
	t.Setenv("SUPERWAGIE_PORT", parsed.Port())
	t.Setenv("SUPERWAGIE_TOKEN", "test-token")
	t.Setenv("SUPERWAGIE_DIR", dir)
	t.Setenv("SUPERWAGIE_EXE", "")
	chunks := make([]string, 0, 4)
	out, err := RunSuperWagieTurn(context.Background(), "问题", "", func(delta string) { chunks = append(chunks, delta) })
	if err != nil {
		t.Fatalf("RunSuperWagieTurn: %v", err)
	}
	if out != "你好，世界" {
		t.Fatalf("out = %q", out)
	}
	if strings.Join(chunks, "|") != "你好" {
		t.Fatalf("chunks = %v", chunks)
	}
	mu.Lock()
	defer mu.Unlock()
	location, _ := createBody["location"].(map[string]interface{})
	if location["directory"] != dir {
		t.Fatalf("create body = %+v", createBody)
	}
	if id, _ := promptBody["id"].(string); !strings.HasPrefix(id, "msg_") {
		t.Fatalf("prompt id = %q", id)
	}
	if promptBody["text"] != "问题" {
		t.Fatalf("prompt text = %v", promptBody["text"])
	}
	if _, ok := promptBody["files"].([]interface{}); !ok {
		t.Fatalf("prompt files = %#v", promptBody["files"])
	}
}

func TestRunSuperWagieTurnUnreachableWithoutExe(t *testing.T) {
	closed := httptest.NewServer(http.NotFoundHandler())
	parsed, _ := url.Parse(closed.URL)
	closed.Close()
	dir := t.TempDir()
	t.Setenv("AGENTSBB_HOME", dir)
	t.Setenv("USERPROFILE", dir)
	t.Setenv("SUPERWAGIE_PORT", parsed.Port())
	t.Setenv("SUPERWAGIE_EXE", "")
	_, err := RunSuperWagieTurn(context.Background(), "hi", dir, nil)
	if err == nil || !strings.Contains(err.Error(), "superwagie server unreachable") || !strings.Contains(err.Error(), "SUPERWAGIE_EXE") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestCollectSuperWagieStreamLegacyPropertiesEvents(t *testing.T) {
	body := strings.NewReader(strings.Join([]string{
		`data: {"type":"session.text.delta","properties":{"sessionID":"sess-legacy","delta":"旧"}}`,
		`data: {"type":"session.text.delta","properties":{"sessionID":"sess-legacy","delta":"协议"}}`,
		`data: {"type":"session.text.ended","properties":{"sessionID":"sess-legacy","text":"旧协议"}}`,
		`data: {"type":"session.idle","properties":{"sessionID":"sess-legacy"}}`,
	}, "\n\n") + "\n\n")
	text, err := collectSuperWagieStream(context.Background(), body, "sess-legacy", nil)
	if err != nil {
		t.Fatalf("collect legacy stream: %v", err)
	}
	if text != "旧协议" {
		t.Fatalf("text = %q, want 旧协议", text)
	}
}

func TestCollectSuperWagieStreamV2ExecutionFailure(t *testing.T) {
	body := strings.NewReader(`data: {"type":"session.execution.failed","data":{"sessionID":"sess-v2","error":{"type":"provider.invalid-output","message":"bad stream"}}}` + "\n\n")
	_, err := collectSuperWagieStream(context.Background(), body, "sess-v2", nil)
	if err == nil || !strings.Contains(err.Error(), "provider.invalid-output: bad stream") {
		t.Fatalf("err = %v, want v2 execution failure detail", err)
	}
}

func TestRunAgentTurnRoutesSuperWagie(t *testing.T) {
	// AgentName routing happens before any spawn: with no server configured
	// the failure must be the superwagie HTTP error, not an exec error.
	closed := httptest.NewServer(http.NotFoundHandler())
	parsed, _ := url.Parse(closed.URL)
	closed.Close()
	dir := t.TempDir()
	t.Setenv("AGENTSBB_HOME", dir)
	t.Setenv("USERPROFILE", dir)
	t.Setenv("SUPERWAGIE_PORT", parsed.Port())
	t.Setenv("SUPERWAGIE_EXE", "")
	_, err := RunAgentTurn(context.Background(), TurnOptions{
		ExecPath: "/definitely/missing/superwagie", AgentName: "superwagie", Prompt: "hi", Cwd: dir,
	})
	if err == nil || !strings.Contains(err.Error(), "superwagie server unreachable") {
		t.Fatalf("unexpected error: %v", err)
	}
}
