package agentrun

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/activity"
)

func TestServeParsersAndPureHelpers(t *testing.T) {
	if got := ParseServeListeningURL("\x1b[32mopencode server listening on http://127.0.0.1:49882\x1b[0m"); got != "http://127.0.0.1:49882" {
		t.Fatalf("listening url = %q", got)
	}
	if got := ParseServeListeningURL("prefix listening on https://localhost:1234),.; tail"); got != "https://localhost:1234" {
		t.Fatalf("trailing punctuation url = %q", got)
	}
	if got := ParseServeListeningURL("no url here"); got != "" {
		t.Fatalf("missing url = %q", got)
	}
	passwordText := "\x1b]0;opencode serve\x07\x1b[?25lserver password r5iAZPoENlJxmCQUx86Qa5ylLNxrn3eJcK4Rl1tCYQ4\x1b[K\n"
	if got := ParseServePassword(passwordText); got != "r5iAZPoENlJxmCQUx86Qa5ylLNxrn3eJcK4Rl1tCYQ4" {
		t.Fatalf("password = %q", got)
	}
	if got := ParseServePassword("\x1b]0;title\x1b\\server password abc_DEF-123+x/y=\n"); got != "abc_DEF-123+x/y=" {
		t.Fatalf("OSC-ST password = %q", got)
	}
	if got := ParseServePassword("server password\n"); got != "" {
		t.Fatalf("empty password = %q", got)
	}

	if ref, ok := ToRequestModel("quukk/glm-5.2"); !ok || ref.ProviderID != "quukk" || ref.ModelID != "glm-5.2" {
		t.Fatalf("request model = %+v %v", ref, ok)
	}
	for _, invalid := range []string{"", "glm", "/glm", "quukk/", "has space/model", "quukk/bad model"} {
		if _, ok := ToRequestModel(invalid); ok {
			t.Fatalf("model %q should be rejected", invalid)
		}
	}

	if header := V2AuthHeader("secret"); header != "Basic "+base64.StdEncoding.EncodeToString([]byte("opencode:secret")) {
		t.Fatalf("v2 auth header = %q", header)
	}
	if ref, ok := ToV2ModelRef("quukk/glm-5.2#high"); !ok || ref.ProviderID != "quukk" || ref.ID != "glm-5.2" || ref.Variant != "high" {
		t.Fatalf("v2 model ref = %+v %v", ref, ok)
	}
	if ref, ok := ToV2ModelRef("quukk/glm-5.2"); !ok || ref.Variant != "" {
		t.Fatalf("v2 model ref no variant = %+v %v", ref, ok)
	}
	if _, ok := ToV2ModelRef("missing-slash"); ok {
		t.Fatal("v2 model without slash should be rejected")
	}

	body := map[string]interface{}{
		"info": map[string]interface{}{"tokens": map[string]interface{}{"input": 3, "output": 4, "reasoning": 2}},
		"parts": []interface{}{
			map[string]interface{}{"type": "text", "text": "你"},
			map[string]interface{}{"type": "tool", "text": "ignored"},
			map[string]interface{}{"type": "text", "text": "好"},
		},
	}
	if text, ok := ExtractReplyText(body); !ok || text != "你好" {
		t.Fatalf("reply text = %q %v", text, ok)
	}
	if _, ok := ExtractReplyText(map[string]interface{}{"parts": []interface{}{map[string]interface{}{"type": "text", "text": "   "}}}); ok {
		t.Fatal("blank reply text should be rejected")
	}
	usage := ExtractUsage(body)
	if usage == nil || usage.InputTokens != 3 || usage.OutputTokens != 4 || usage.ReasoningTokens != 2 {
		t.Fatalf("usage = %+v", usage)
	}
	if usage := ExtractUsage(map[string]interface{}{"info": map[string]interface{}{}}); usage != nil {
		t.Fatalf("missing tokens usage = %+v", usage)
	}
}

func TestApplyServeEventStateAndPending(t *testing.T) {
	state := CreateServeEventState("sess-1", true)
	var chunks, reasoning []string
	var lastSteps []activity.Step
	sink := ServeEventSink{
		OnText:      func(delta string) { chunks = append(chunks, delta) },
		OnReasoning: func(delta string) { reasoning = append(reasoning, delta) },
		OnActivity:  func(steps []activity.Step) { lastSteps = steps },
	}
	// Delta before part.updated is buffered until the part type is known.
	ApplyServeEvent(state, "message.part.delta", map[string]interface{}{"properties": map[string]interface{}{
		"sessionID": "sess-1", "partID": "p1", "delta": "A",
	}}, sink, 1000)
	if len(chunks) != 0 || state.Text != "" {
		t.Fatalf("pending delta prematurely emitted: chunks=%v text=%q", chunks, state.Text)
	}
	ApplyServeEvent(state, "message.part.delta", map[string]interface{}{"properties": map[string]interface{}{
		"sessionID": "other", "partID": "p9", "delta": "ignored",
	}}, sink, 1000)
	ApplyServeEvent(state, "message.part.updated", map[string]interface{}{"properties": map[string]interface{}{
		"sessionID": "sess-1", "part": map[string]interface{}{"id": "p1", "type": "text"},
	}}, sink, 1001)
	if state.Text != "A" || strings.Join(chunks, "") != "A" {
		t.Fatalf("pending flush text=%q chunks=%v", state.Text, chunks)
	}
	ApplyServeEvent(state, "message.part.delta", map[string]interface{}{"properties": map[string]interface{}{
		"sessionID": "sess-1", "partID": "p1", "delta": "B",
	}}, sink, 1002)
	ApplyServeEvent(state, "message.part.updated", map[string]interface{}{"properties": map[string]interface{}{
		"sessionID": "sess-1", "part": map[string]interface{}{"id": "p2", "type": "reasoning"},
	}}, sink, 1003)
	ApplyServeEvent(state, "message.part.delta", map[string]interface{}{"properties": map[string]interface{}{
		"sessionID": "sess-1", "partID": "p2", "delta": "想",
	}}, sink, 1004)
	if state.Text != "AB" || state.Reasoning != "想" || strings.Join(reasoning, "") != "想" {
		t.Fatalf("text=%q reasoning=%q cb=%v", state.Text, state.Reasoning, reasoning)
	}
	ApplyServeEvent(state, "message.part.updated", map[string]interface{}{"properties": map[string]interface{}{
		"sessionID": "sess-1",
		"part": map[string]interface{}{
			"id": "p3", "type": "tool", "tool": "bash", "callID": "call-1",
			"state": map[string]interface{}{"status": "error", "input": map[string]interface{}{"command": "ls"}, "output": "boom"},
		},
	}}, sink, 1005)
	if len(lastSteps) != 1 || lastSteps[0].ID != "call-1" || lastSteps[0].Status != activity.StatusFailed || lastSteps[0].OutputDetail != "boom" {
		t.Fatalf("tool steps = %+v", lastSteps)
	}
	if state.LastToolID != "call-1" || state.TextAfterLastTool {
		t.Fatalf("lastTool=%q after=%v", state.LastToolID, state.TextAfterLastTool)
	}
	ApplyServeEvent(state, "message.part.delta", map[string]interface{}{"properties": map[string]interface{}{
		"sessionID": "sess-1", "partID": "p1", "delta": "C",
	}}, sink, 1006)
	if !state.TextAfterLastTool || state.Text != "ABC" || state.DeltaCount != 4 {
		t.Fatalf("after tool text=%q after=%v deltas=%d", state.Text, state.TextAfterLastTool, state.DeltaCount)
	}
	ApplyServeEvent(state, "session.idle", map[string]interface{}{"properties": map[string]interface{}{"sessionID": "sess-1"}}, sink, 1007)
	if !state.Idle {
		t.Fatal("idle not set")
	}
	ApplyServeEvent(state, "session.error", map[string]interface{}{"properties": map[string]interface{}{"sessionID": "sess-1", "error": map[string]interface{}{"message": "boom"}}}, sink, 1008)
	if state.Error != "boom" {
		t.Fatalf("state error = %q", state.Error)
	}
	ApplyServeEvent(state, "session.error", map[string]interface{}{"properties": map[string]interface{}{"sessionID": "sess-1"}}, sink, 1009)
	if state.Error != "opencode session error" {
		t.Fatalf("default error = %q", state.Error)
	}

	// Stale pending flush: time/size bounded fallback releases as text.
	stale := CreateServeEventState("", false)
	var staleChunks []string
	staleSink := ServeEventSink{OnText: func(delta string) { staleChunks = append(staleChunks, delta) }}
	ApplyServeEvent(stale, "message.part.delta", map[string]interface{}{"properties": map[string]interface{}{"partID": "p", "delta": "X"}}, staleSink, 100)
	ApplyServeEvent(stale, "session.idle", map[string]interface{}{"properties": map[string]interface{}{}}, staleSink, 2201)
	if strings.Join(staleChunks, "") != "X" || stale.PartTypes["p"] != PartText {
		t.Fatalf("stale flush = %v types=%v", staleChunks, stale.PartTypes)
	}
	ApplyServeEvent(stale, "message.part.updated", map[string]interface{}{"properties": map[string]interface{}{
		"part": map[string]interface{}{"id": "p4", "type": "tool", "tool": "bash"},
	}}, staleSink, 2300)
	if stale.Activity != nil {
		t.Fatal("activity should be nil without withActivity")
	}
}

type serveSSEHub struct {
	mu    sync.Mutex
	w     http.ResponseWriter
	f     http.Flusher
	ready chan struct{}
}

func newServeSSEHub() *serveSSEHub {
	return &serveSSEHub{ready: make(chan struct{}, 1)}
}

func (h *serveSSEHub) handler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	flusher, _ := w.(http.Flusher)
	h.mu.Lock()
	h.w = w
	h.f = flusher
	h.mu.Unlock()
	if flusher != nil {
		flusher.Flush()
	}
	select {
	case h.ready <- struct{}{}:
	default:
	}
	<-r.Context().Done()
	h.mu.Lock()
	if h.w == w {
		h.w = nil
		h.f = nil
	}
	h.mu.Unlock()
}

func (h *serveSSEHub) waitReady() bool {
	select {
	case <-h.ready:
		return true
	case <-time.After(time.Second):
		return false
	}
}

func (h *serveSSEHub) send(eventType, data string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.w == nil {
		return
	}
	if eventType != "" {
		_, _ = fmt.Fprintf(h.w, "event: %s\n", eventType)
	}
	_, _ = fmt.Fprintf(h.w, "data: %s\n\n", data)
	if h.f != nil {
		h.f.Flush()
	}
}

func TestRunServerSession1xHTTP(t *testing.T) {
	hub := newServeSSEHub()
	var mu sync.Mutex
	var calls []string
	var messageBody map[string]interface{}
	mux := http.NewServeMux()
	mux.HandleFunc("/session", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls = append(calls, r.Method+" /session")
		mu.Unlock()
		_, _ = io.WriteString(w, `{"id":"sess-1"}`)
	})
	mux.HandleFunc("/event", hub.handler)
	mux.HandleFunc("/session/sess-1/message", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls = append(calls, r.Method+" /message")
		_ = json.NewDecoder(r.Body).Decode(&messageBody)
		mu.Unlock()
		if !hub.waitReady() {
			w.WriteHeader(500)
			return
		}
		hub.send("message.part.delta", `{"properties":{"sessionID":"sess-1","partID":"p1","delta":"你"}}`)
		hub.send("message.part.updated", `{"properties":{"sessionID":"sess-1","part":{"id":"p1","type":"text"}}}`)
		hub.send("message.part.delta", `{"properties":{"sessionID":"sess-1","partID":"p1","delta":"好"}}`)
		hub.send("message.part.updated", `{"properties":{"sessionID":"sess-1","part":{"id":"t1","type":"tool","tool":"bash","callID":"call-1","state":{"status":"running"}}}}`)
		hub.send("message.part.updated", `{"properties":{"sessionID":"sess-1","part":{"id":"t1","type":"tool","tool":"bash","callID":"call-1","state":{"status":"completed","output":"ok"}}}}`)
		hub.send("session.idle", `{"properties":{"sessionID":"sess-1"}}`)
		_, _ = io.WriteString(w, `{"info":{"tokens":{"input":3,"output":4,"reasoning":2}},"parts":[{"type":"text","text":"权威答案"}]}`)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	var chunks, reasoning []string
	var steps []activity.Step
	result, err := RunServerSession(context.Background(), RunServerSessionOptions{
		BaseURL: srv.URL, Prompt: "你好", Model: "quukk/glm-5.2", MaxTextChars: 100,
		OnText:      func(delta string) { chunks = append(chunks, delta) },
		OnReasoning: func(delta string) { reasoning = append(reasoning, delta) },
		OnActivity:  func(list []activity.Step) { steps = append([]activity.Step(nil), list...) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Text != "权威答案" || strings.Join(chunks, "") != "你好" || result.DeltaCount != 2 ||
		result.ReasoningChars != 0 || !result.IdleSeen || result.EndedOnFailedTool ||
		result.Usage == nil || result.Usage.InputTokens != 3 {
		t.Fatalf("result = %+v chunks=%v reasoning=%v", result, chunks, reasoning)
	}
	if len(steps) == 0 || steps[len(steps)-1].ID != "call-1" || steps[len(steps)-1].Status != activity.StatusDone {
		t.Fatalf("steps = %+v", steps)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(calls) != 2 || calls[0] != "POST /session" || calls[1] != "POST /message" {
		t.Fatalf("calls = %v", calls)
	}
	parts := messageBody["parts"].([]interface{})
	if parts[0].(map[string]interface{})["text"] != "你好" {
		t.Fatalf("message body = %+v", messageBody)
	}
	model := messageBody["model"].(map[string]interface{})
	if model["providerID"] != "quukk" || model["modelID"] != "glm-5.2" {
		t.Fatalf("message model = %+v", model)
	}
}

func TestRunServerSession1xErrorsAndOverflow(t *testing.T) {
	// session.error surfaces as an error before settle.
	{
		hub := newServeSSEHub()
		mux := http.NewServeMux()
		mux.HandleFunc("/session", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, `{"id":"s1"}`) })
		mux.HandleFunc("/event", hub.handler)
		mux.HandleFunc("/session/s1/message", func(w http.ResponseWriter, _ *http.Request) {
			if !hub.waitReady() {
				w.WriteHeader(500)
				return
			}
			hub.send("session.error", `{"properties":{"sessionID":"s1","error":{"message":"模型炸了"}}}`)
			_, _ = io.WriteString(w, `{}`)
		})
		srv := httptest.NewServer(mux)
		defer srv.Close()
		_, err := RunServerSession(context.Background(), RunServerSessionOptions{BaseURL: srv.URL, Prompt: "x", MaxTextChars: 100})
		if err == nil || !strings.Contains(err.Error(), "opencode session error: 模型炸了") {
			t.Fatalf("session.error err = %v", err)
		}
	}
	// Overflow aborts and reports truncated error.
	{
		hub := newServeSSEHub()
		mux := http.NewServeMux()
		mux.HandleFunc("/session", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, `{"id":"s2"}`) })
		mux.HandleFunc("/event", hub.handler)
		mux.HandleFunc("/session/s2/abort", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, `{}`) })
		mux.HandleFunc("/session/s2/message", func(w http.ResponseWriter, r *http.Request) {
			if !hub.waitReady() {
				w.WriteHeader(500)
				return
			}
			hub.send("message.part.updated", `{"properties":{"sessionID":"s2","part":{"id":"p","type":"text"}}}`)
			hub.send("message.part.delta", `{"properties":{"sessionID":"s2","partID":"p","delta":"123456"}}`)
			select {
			case <-r.Context().Done():
			case <-time.After(time.Second):
			}
		})
		srv := httptest.NewServer(mux)
		defer srv.Close()
		_, err := RunServerSession(context.Background(), RunServerSessionOptions{BaseURL: srv.URL, Prompt: "x", MaxTextChars: 3})
		var serverErr *OpenCodeServerError
		if !errors.As(err, &serverErr) || !serverErr.Truncated || !strings.Contains(err.Error(), "opencode reply exceeded 3 chars") {
			t.Fatalf("overflow err = %v", err)
		}
	}
	// Failed tool is surfaced for endedOnFailedTool; no body parts -> text empty.
	{
		hub := newServeSSEHub()
		mux := http.NewServeMux()
		mux.HandleFunc("/session", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, `{"id":"s3"}`) })
		mux.HandleFunc("/event", hub.handler)
		mux.HandleFunc("/session/s3/message", func(w http.ResponseWriter, _ *http.Request) {
			if !hub.waitReady() {
				w.WriteHeader(500)
				return
			}
			hub.send("message.part.updated", `{"properties":{"sessionID":"s3","part":{"id":"t","type":"tool","tool":"bash","callID":"call-x","state":{"status":"error","output":"boom"}}}}`)
			hub.send("session.idle", `{"properties":{"sessionID":"s3"}}`)
			_, _ = io.WriteString(w, `{"parts":[]}`)
		})
		srv := httptest.NewServer(mux)
		defer srv.Close()
		result, err := RunServerSession(context.Background(), RunServerSessionOptions{
			BaseURL: srv.URL, Prompt: "x", MaxTextChars: 100,
			OnActivity: func([]activity.Step) {},
		})
		if err != nil {
			t.Fatal(err)
		}
		if !result.EndedOnFailedTool || result.FailedStep == nil || result.FailedStep.ID != "call-x" || result.FailedStep.OutputDetail != "boom" {
			t.Fatalf("failed tool result = %+v step=%+v", result, result.FailedStep)
		}
	}
	// Startup-facing HTTP errors keep their exact status text.
	{
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusMethodNotAllowed) }))
		defer srv.Close()
		_, err := RunServerSession(context.Background(), RunServerSessionOptions{BaseURL: srv.URL, Prompt: "x"})
		if err == nil || err.Error() != "POST /session -> HTTP 405: " {
			t.Fatalf("405 err = %v", err)
		}
		if !IsServeStartupFailure(err) {
			t.Fatalf("405 should be startup failure: %v", err)
		}
	}
}

func TestRunV2SessionHTTP(t *testing.T) {
	runMode := func(t *testing.T, mode string) (RunV2SessionResult, error) {
		t.Helper()
		hub := newServeSSEHub()
		mux := http.NewServeMux()
		auth := func(w http.ResponseWriter, r *http.Request) bool {
			if r.Header.Get("authorization") != V2AuthHeader("pw") {
				w.WriteHeader(http.StatusUnauthorized)
				return false
			}
			return true
		}
		mux.HandleFunc("/api/session", func(w http.ResponseWriter, r *http.Request) {
			if !auth(w, r) {
				return
			}
			if mode == "http-error" {
				w.WriteHeader(500)
				_, _ = io.WriteString(w, "oops")
				return
			}
			_, _ = io.WriteString(w, `{"data":{"id":"sess-v2"}}`)
		})
		mux.HandleFunc("/api/event", func(w http.ResponseWriter, r *http.Request) {
			if !auth(w, r) {
				return
			}
			hub.handler(w, r)
		})
		mux.HandleFunc("/api/session/sess-v2/prompt", func(w http.ResponseWriter, r *http.Request) {
			if !auth(w, r) {
				return
			}
			var promptBody map[string]interface{}
			_ = json.NewDecoder(r.Body).Decode(&promptBody)
			if !hub.waitReady() {
				w.WriteHeader(500)
				return
			}
			send := func(payload string) { hub.send("", payload) }
			switch mode {
			case "normal":
				send(`{"type":"session.reasoning.delta","data":{"sessionID":"sess-v2","delta":"想"}}`)
				send(`{"type":"session.tool.input.started","data":{"id":"c1","name":"bash"}}`)
				send(`{"type":"session.tool.input.ended","data":{"id":"c1","text":"{\"command\":\"ls\"}"}}`)
				send(`{"type":"session.tool.success","data":{"id":"c1","content":[{"type":"text","text":"ok"}]}}`)
				send(`{"type":"session.text.delta","data":{"sessionID":"sess-v2","delta":"结果"}}`)
				send(`{"type":"session.execution.succeeded","data":{"sessionID":"sess-v2"}}`)
			case "part-fallback":
				send(`{"type":"message.part.updated","data":{"sessionID":"sess-v2","part":{"type":"text","text":"兜底"}}}`)
				send(`{"type":"session.execution.succeeded","data":{"sessionID":"sess-v2"}}`)
			case "failed":
				send(`{"type":"session.execution.failed","data":{"sessionID":"sess-v2","error":{"message":"bad"}}}`)
			case "step-failed":
				send(`{"type":"session.step.failed","data":{"sessionID":"sess-v2","error":{"message":"model down"}}}`)
				send(`{"type":"session.execution.succeeded","data":{"sessionID":"sess-v2"}}`)
			case "stream-close":
				// no terminal event: closing the prompt returns and then client loop waits for SSE;
				// close SSE right after response by writing nothing.
			case "overflow":
				send(`{"type":"session.text.delta","data":{"sessionID":"sess-v2","delta":"123456"}}`)
			}
			if mode != "stream-close" {
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"data":{}}`)
			}
		})
		mux.HandleFunc("/api/session/sess-v2/interrupt", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, `{}`) })
		srv := httptest.NewServer(mux)
		defer srv.Close()
		var chunks, reasoning []string
		var steps []activity.Step
		opts := RunV2SessionOptions{
			BaseURL: srv.URL, Password: "pw", Prompt: "你好", Model: "quukk/glm-5.2#high", MaxTextChars: 100,
			OnText:      func(delta string) { chunks = append(chunks, delta) },
			OnReasoning: func(delta string) { reasoning = append(reasoning, delta) },
			OnActivity:  func(list []activity.Step) { steps = append([]activity.Step(nil), list...) },
		}
		if mode == "overflow" {
			opts.MaxTextChars = 3
		}
		if mode == "stream-close" {
			opts.Timeout = 500 * time.Millisecond
		}
		result, err := RunV2Session(context.Background(), opts)
		if mode == "normal" && err == nil {
			if strings.Join(chunks, "") != "结果" || strings.Join(reasoning, "") != "想" ||
				len(steps) == 0 || steps[len(steps)-1].ID != "c1" || steps[len(steps)-1].Status != activity.StatusDone {
				t.Fatalf("v2 callbacks chunks=%v reasoning=%v steps=%+v", chunks, reasoning, steps)
			}
		}
		return result, err
	}

	result, err := runMode(t, "normal")
	if err != nil {
		t.Fatal(err)
	}
	if result.Text != "结果" || result.ReasoningChars != 1 || !result.SawDelta || result.DeltaCount != 1 || result.EndedOnFailedTool {
		t.Fatalf("v2 result = %+v", result)
	}
	result, err = runMode(t, "part-fallback")
	if err != nil || result.Text != "兜底" || result.SawDelta {
		t.Fatalf("part fallback = %+v err=%v", result, err)
	}
	if _, err := runMode(t, "failed"); err == nil || !strings.Contains(err.Error(), "opencode session failed: bad") {
		t.Fatalf("failed err = %v", err)
	}
	if _, err := runMode(t, "step-failed"); err == nil || !strings.Contains(err.Error(), "opencode produced no text: model down") {
		t.Fatalf("step failed err = %v", err)
	}
	if _, err := runMode(t, "overflow"); err == nil || !strings.Contains(err.Error(), "opencode reply exceeded 3 chars") {
		t.Fatalf("overflow err = %v", err)
	}
	if _, err := runMode(t, "http-error"); err == nil || !strings.Contains(err.Error(), "POST /api/session -> HTTP 500") {
		t.Fatalf("http error = %v", err)
	}
}

func TestRunV2SessionResumeHTTP(t *testing.T) {
	runCase := func(t *testing.T, resumeID string, strict bool) (RunV2SessionResult, error, int, string, string) {
		t.Helper()
		hub := newServeSSEHub()
		mux := http.NewServeMux()
		auth := func(w http.ResponseWriter, r *http.Request) bool {
			if r.Header.Get("authorization") != V2AuthHeader("pw") {
				w.WriteHeader(http.StatusUnauthorized)
				return false
			}
			return true
		}
		created := 0
		prompted := ""
		seenSession := ""
		mux.HandleFunc("/api/session/sess-old", func(w http.ResponseWriter, r *http.Request) {
			if !auth(w, r) {
				return
			}
			_, _ = io.WriteString(w, `{"data":{"id":"sess-old"}}`)
		})
		mux.HandleFunc("/api/session", func(w http.ResponseWriter, r *http.Request) {
			if !auth(w, r) {
				return
			}
			created++
			_, _ = io.WriteString(w, `{"data":{"id":"sess-new"}}`)
		})
		promptHandler := func(sessionID string) http.HandlerFunc {
			return func(w http.ResponseWriter, r *http.Request) {
				if !auth(w, r) {
					return
				}
				prompted = sessionID
				if !hub.waitReady() {
					w.WriteHeader(500)
					return
				}
				hub.send("", `{"type":"session.text.delta","data":{"sessionID":"`+sessionID+`","delta":"记得"}}`)
				hub.send("", `{"type":"session.execution.succeeded","data":{"sessionID":"`+sessionID+`"}}`)
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"data":{}}`)
			}
		}
		mux.HandleFunc("/api/session/sess-old/prompt", promptHandler("sess-old"))
		mux.HandleFunc("/api/session/sess-new/prompt", promptHandler("sess-new"))
		mux.HandleFunc("/api/event", func(w http.ResponseWriter, r *http.Request) {
			if !auth(w, r) {
				return
			}
			hub.handler(w, r)
		})
		srv := httptest.NewServer(mux)
		defer srv.Close()
		result, err := RunV2Session(context.Background(), RunV2SessionOptions{
			BaseURL: srv.URL, Password: "pw", Prompt: "还记得吗", ResumeSessionID: resumeID,
			StrictResume: strict, OnSessionID: func(id string) { seenSession = id },
		})
		return result, err, created, prompted, seenSession
	}

	result, err, created, prompted, seenSession := runCase(t, "sess-old", true)
	if err != nil {
		t.Fatal(err)
	}
	if result.SessionID != "sess-old" || result.Text != "记得" || created != 0 || prompted != "sess-old" || seenSession != "sess-old" {
		t.Fatalf("resume result=%+v created=%d prompted=%q seen=%q", result, created, prompted, seenSession)
	}

	if _, err, created, _, _ := runCase(t, "sess-missing", true); err == nil || !strings.Contains(err.Error(), "session sess-missing not found") || created != 0 {
		t.Fatalf("strict missing err=%v created=%d", err, created)
	}

	result, err, created, prompted, seenSession = runCase(t, "sess-missing", false)
	if err != nil || result.SessionID != "sess-new" || created != 1 || prompted != "sess-new" || seenSession != "sess-new" {
		t.Fatalf("non-strict missing result=%+v err=%v created=%d prompted=%q seen=%q", result, err, created, prompted, seenSession)
	}
}

func TestOpencodeV2ProbeAndStartupFailureMatcher(t *testing.T) {
	srv401 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(401) }))
	defer srv401.Close()
	if !IsOpencodeV2API(context.Background(), srv401.URL) {
		t.Fatal("401 should identify v2")
	}
	srv404 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(404) }))
	defer srv404.Close()
	if IsOpencodeV2API(context.Background(), srv404.URL) {
		t.Fatal("404 should not identify v2")
	}
	for _, message := range []string{
		"opencode serve did not report its listening URL within 25000ms: x",
		"opencode serve exited with code 1: x",
		"dial tcp: connection refused",
		"GET /event -> HTTP 404",
		"POST /session -> HTTP 405: ",
		"GET /api/event -> HTTP 401",
		"POST /api/session -> HTTP 401: ",
	} {
		if !IsServeStartupFailure(errors.New(message)) {
			t.Fatalf("should classify startup failure: %s", message)
		}
	}
	if IsServeStartupFailure(errors.New("agent turn timeout after 100ms")) {
		t.Fatal("timeout must not fall back")
	}
	if IsServeStartupFailure(errors.New("opencode session failed: provider 401")) {
		t.Fatal("provider error must not fall back")
	}
}
