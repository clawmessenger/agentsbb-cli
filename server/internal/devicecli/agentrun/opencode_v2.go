package agentrun

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/activity"
)

// opencode 2.x /api/* session protocol. Mirrors opencode-v2.ts.

const openCodeV2SettleGrace = 300 * time.Millisecond

type V2ModelRef struct {
	ProviderID string `json:"providerID"`
	ID         string `json:"id"`
	Variant    string `json:"variant,omitempty"`
}

func V2AuthHeader(password string) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte("opencode:"+password))
}

func ToV2ModelRef(route string) (V2ModelRef, bool) {
	if route == "" {
		return V2ModelRef{}, false
	}
	hash := strings.IndexByte(route, '#')
	base := route
	variant := ""
	if hash >= 0 {
		base = route[:hash]
		variant = route[hash+1:]
	}
	slash := strings.IndexByte(base, '/')
	if slash <= 0 || slash == len(base)-1 {
		return V2ModelRef{}, false
	}
	return V2ModelRef{ProviderID: base[:slash], ID: base[slash+1:], Variant: variant}, true
}

type OpenCodeV2Error struct {
	Message   string
	Truncated bool
}

func (e *OpenCodeV2Error) Error() string { return e.Message }

type RunV2SessionOptions struct {
	BaseURL         string
	Password        string
	Prompt          string
	Model           string
	Timeout         time.Duration
	OnText          func(delta string)
	OnReasoning     func(delta string)
	OnActivity      func(steps []activity.Step)
	OnSessionID     func(sessionID string)
	ResumeSessionID string
	StrictResume    bool
	MaxTextChars    int
}

type RunV2SessionResult struct {
	SessionID         string
	Text              string
	SawDelta          bool
	DeltaCount        int
	ReasoningChars    int
	EndedOnFailedTool bool
	FailedStep        *activity.Step
}

func v2Nested(value interface{}, path ...string) interface{} {
	cursor := value
	for _, key := range path {
		record := serveAsRecord(cursor)
		if record == nil {
			return nil
		}
		cursor = record[key]
	}
	return cursor
}

func v2ErrorMessage(payload interface{}) string {
	if message, ok := v2Nested(payload, "data", "error", "message").(string); ok {
		if trimmed := strings.TrimSpace(message); trimmed != "" {
			return trimmed
		}
	}
	if fallback, ok := v2Nested(payload, "data", "message").(string); ok {
		return strings.TrimSpace(fallback)
	}
	return ""
}

func v2IsTurnTerminalEvent(eventType string) bool {
	return strings.HasPrefix(eventType, "session.execution.") ||
		eventType == "session.error" || eventType == "session.step.failed"
}

func v2ToolOutputText(content interface{}) (string, bool) {
	items, ok := content.([]interface{})
	if !ok {
		return "", false
	}
	parts := make([]string, 0, len(items))
	for _, item := range items {
		record := serveAsRecord(item)
		if record == nil {
			continue
		}
		if text, ok := record["text"].(string); ok && text != "" {
			parts = append(parts, text)
		}
	}
	joined := strings.TrimSpace(strings.Join(parts, "\n"))
	if joined == "" {
		return "", false
	}
	return joined, true
}

type v2Effects struct {
	text      string
	reasoning string
	steps     []activity.Step
	hasSteps  bool
	overflow  bool
}

type v2State struct {
	mu                 sync.Mutex
	text               string
	partText           string
	failure            string
	stepFailure        string
	reasoningChars     int
	deltaCount         int
	sawDelta           bool
	done               bool
	streamClosed       bool
	streamClosedReason string
	toolSeq            int
	lastFailedSeq      int
	lastFailedCallID   string
	textAfterLastTool  bool
	activity           *activity.Tracker
	toolNames          map[string]string
	toolSeqs           map[string]int
	failedStepFallback *activity.Step
}

func newV2State(withActivity bool) *v2State {
	state := &v2State{toolNames: map[string]string{}, toolSeqs: map[string]int{}}
	if withActivity {
		state.activity = activity.NewTracker()
	}
	return state
}

func (s *v2State) noteToolLocked(callID string) int {
	if seen, ok := s.toolSeqs[callID]; ok {
		return seen
	}
	s.toolSeq++
	s.toolSeqs[callID] = s.toolSeq
	s.textAfterLastTool = false
	return s.toolSeq
}

func (s *v2State) pushToolLocked(callID, tool string, state map[string]interface{}) ([]activity.Step, bool) {
	if s.activity == nil || callID == "" {
		return nil, false
	}
	line, _ := json.Marshal(map[string]interface{}{
		"type": "tool_use",
		"part": map[string]interface{}{"type": "tool", "tool": tool, "callID": callID, "state": state},
	})
	if s.activity.Push(string(line)) {
		return s.activity.Snapshot(), true
	}
	return nil, false
}

func (s *v2State) finishActivityLocked() ([]activity.Step, bool) {
	if s.activity == nil || !s.activity.Finish() {
		return nil, false
	}
	return s.activity.Snapshot(), true
}

func (s *v2State) applyEvent(eventType string, payload interface{}, data map[string]interface{}, maxTextChars int) v2Effects {
	s.mu.Lock()
	defer s.mu.Unlock()
	var effects v2Effects
	switch eventType {
	case "session.text.delta":
		delta, _ := data["delta"].(string)
		if delta == "" {
			return effects
		}
		s.sawDelta = true
		s.deltaCount++
		s.text += delta
		if s.toolSeq > 0 {
			s.textAfterLastTool = true
		}
		effects.text = delta
		if maxTextChars > 0 && jsLen(s.text) > maxTextChars {
			effects.overflow = true
		}
	case "session.reasoning.delta":
		delta, _ := data["delta"].(string)
		if delta == "" {
			return effects
		}
		s.reasoningChars += jsLen(delta)
		effects.reasoning = delta
	case "session.tool.input.started":
		callID, _ := data["id"].(string)
		name, _ := data["name"].(string)
		if name == "" {
			name = "tool"
		}
		if callID == "" {
			return effects
		}
		s.toolNames[callID] = name
		s.noteToolLocked(callID)
		if steps, ok := s.pushToolLocked(callID, name, map[string]interface{}{"status": "running"}); ok {
			effects.steps, effects.hasSteps = steps, true
		}
	case "session.tool.input.ended", "session.tool.called":
		callID, _ := data["id"].(string)
		if callID == "" {
			return effects
		}
		var input interface{}
		if value, exists := data["input"]; exists {
			input = value
		} else if text, ok := data["text"].(string); ok {
			var parsed interface{}
			if json.Unmarshal([]byte(text), &parsed) == nil {
				input = parsed
			} else {
				input = text
			}
		}
		s.noteToolLocked(callID)
		toolName := s.toolNames[callID]
		if toolName == "" {
			toolName = "tool"
		}
		toolState := map[string]interface{}{"status": "running"}
		if input != nil {
			toolState["input"] = input
		}
		if steps, ok := s.pushToolLocked(callID, toolName, toolState); ok {
			effects.steps, effects.hasSteps = steps, true
		}
	case "session.tool.progress":
		if callID, _ := data["id"].(string); callID != "" {
			s.noteToolLocked(callID)
		}
	case "session.tool.success":
		callID, _ := data["id"].(string)
		if callID == "" {
			return effects
		}
		seq := s.noteToolLocked(callID)
		if seq == s.lastFailedSeq {
			s.lastFailedSeq = 0
		}
		toolName := s.toolNames[callID]
		if toolName == "" {
			toolName = "tool"
		}
		toolState := map[string]interface{}{"status": "completed"}
		if output, ok := v2ToolOutputText(data["content"]); ok {
			toolState["output"] = output
		}
		if steps, ok := s.pushToolLocked(callID, toolName, toolState); ok {
			effects.steps, effects.hasSteps = steps, true
		}
	case "session.tool.failed":
		callID, _ := data["id"].(string)
		if callID == "" {
			return effects
		}
		toolName := s.toolNames[callID]
		if toolName == "" {
			toolName = "tool"
		}
		reason := v2ErrorMessage(payload)
		if reason == "" {
			reason = "tool failed"
		}
		s.lastFailedSeq = s.noteToolLocked(callID)
		s.lastFailedCallID = callID
		if steps, ok := s.pushToolLocked(callID, toolName, map[string]interface{}{"status": "error", "output": reason}); ok {
			effects.steps, effects.hasSteps = steps, true
		}
		kind, label := activity.ClassifyTool(toolName)
		s.failedStepFallback = &activity.Step{
			ID: callID, Kind: kind, Label: label, Status: activity.StatusFailed,
			OutputDetail: openCodeClipChars(reason, 200), EndedAt: time.Now().UnixMilli(),
		}
	case "session.step.failed":
		reason := v2ErrorMessage(payload)
		if reason == "" {
			reason = "opencode session.step.failed"
		}
		s.stepFailure = reason
		if steps, ok := s.finishActivityLocked(); ok {
			effects.steps, effects.hasSteps = steps, true
		}
	case "message.part.updated":
		part := serveAsRecord(data["part"])
		if part != nil && part["type"] == "text" {
			if text, ok := part["text"].(string); ok {
				s.partText = text
			}
		}
	case "session.execution.succeeded", "session.execution.interrupted":
		if steps, ok := s.finishActivityLocked(); ok {
			effects.steps, effects.hasSteps = steps, true
		}
		s.done = true
	case "session.execution.failed", "session.error":
		reason := v2ErrorMessage(payload)
		if reason == "" {
			reason = "opencode " + eventType
		}
		s.failure = reason
		if steps, ok := s.finishActivityLocked(); ok {
			effects.steps, effects.hasSteps = steps, true
		}
		s.done = true
	}
	return effects
}

type v2Snapshot struct {
	text               string
	partText           string
	failure            string
	stepFailure        string
	reasoningChars     int
	deltaCount         int
	sawDelta           bool
	done               bool
	streamClosed       bool
	streamClosedReason string
	toolSeq            int
	lastFailedSeq      int
	lastFailedCallID   string
	textAfterLastTool  bool
	steps              []activity.Step
	failedStepFallback *activity.Step
}

func (s *v2State) snapshot() v2Snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := v2Snapshot{
		text: s.text, partText: s.partText, failure: s.failure, stepFailure: s.stepFailure,
		reasoningChars: s.reasoningChars, deltaCount: s.deltaCount, sawDelta: s.sawDelta,
		done: s.done, streamClosed: s.streamClosed, streamClosedReason: s.streamClosedReason,
		toolSeq: s.toolSeq, lastFailedSeq: s.lastFailedSeq, lastFailedCallID: s.lastFailedCallID,
		textAfterLastTool: s.textAfterLastTool,
	}
	if s.activity != nil {
		out.steps = s.activity.Snapshot()
	}
	if s.failedStepFallback != nil {
		copy := *s.failedStepFallback
		out.failedStepFallback = &copy
	}
	return out
}

func (s *v2State) flags() (done, streamClosed bool, reason string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.done, s.streamClosed, s.streamClosedReason
}

func (s *v2State) markStreamClosed(reason string, onlyIfOpen bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.done || (onlyIfOpen && s.streamClosed) {
		return
	}
	s.streamClosed = true
	s.streamClosedReason = reason
}

func RunV2Session(parent context.Context, opts RunV2SessionOptions) (result RunV2SessionResult, err error) {
	if parent.Err() != nil {
		return result, errors.New("agent turn aborted")
	}
	client := openCodeHTTPClient()
	defer client.CloseIdleConnections()
	ctx, cancel := context.WithCancel(parent)
	var timer *time.Timer
	var timedOut atomic.Bool
	var overflow atomic.Bool
	var closing atomic.Bool
	state := newV2State(opts.OnActivity != nil)
	sessionID := ""
	var sseBody io.ReadCloser
	var sseDone chan struct{}
	startedAt := time.Now()

	defer func() {
		closing.Store(true)
		cancel()
		if timer != nil {
			timer.Stop()
		}
		if sseBody != nil {
			_ = sseBody.Close()
		}
		if sseDone != nil {
			<-sseDone
		}
		if err != nil {
			if overflow.Load() && opts.MaxTextChars > 0 {
				err = &OpenCodeV2Error{Message: fmt.Sprintf("opencode reply exceeded %d chars", opts.MaxTextChars), Truncated: true}
			} else if timedOut.Load() {
				err = fmt.Errorf("agent turn timeout after %dms", opts.Timeout.Milliseconds())
			} else if parent.Err() != nil {
				err = errors.New("agent turn aborted")
			} else {
				snap := state.snapshot()
				if snap.streamClosed && !snap.done {
					reason := snap.streamClosedReason
					if reason == "" {
						reason = "serve exited or was killed"
					}
					err = &OpenCodeV2Error{Message: "opencode event stream closed unexpectedly before the turn finished (" + reason + ")"}
				}
			}
		}
		if !state.snapshot().done && sessionID != "" {
			go InterruptV2Session(opts.BaseURL, sessionID, opts.Password)
		}
	}()

	baseURL := strings.TrimRight(opts.BaseURL, "/")
	authHeaders := map[string]string{"authorization": V2AuthHeader(opts.Password)}
	if opts.Timeout > 0 {
		timer = time.AfterFunc(opts.Timeout, func() {
			timedOut.Store(true)
			cancel()
		})
	}
	if resumeID := strings.TrimSpace(opts.ResumeSessionID); resumeID != "" {
		status, body, reqErr := opencodeJSONRequest(ctx, client, http.MethodGet,
			baseURL+"/api/session/"+openCodeURLEscape(resumeID), nil, authHeaders)
		if reqErr != nil {
			return result, reqErr
		}
		if status == 200 {
			sessionID = resumeID
		} else if status == 404 {
			if opts.StrictResume {
				return result, fmt.Errorf("session %s not found", resumeID)
			}
		} else {
			return result, &OpenCodeV2Error{Message: fmt.Sprintf("GET /api/session/%s -> HTTP %d: %s", resumeID, status, openCodeClipChars(body, 200))}
		}
	}
	if sessionID == "" {
		createBody := map[string]interface{}{"title": "agentsbb"}
		if modelRef, ok := ToV2ModelRef(opts.Model); ok {
			createBody["model"] = modelRef
		}
		status, body, reqErr := opencodeJSONRequest(ctx, client, http.MethodPost, baseURL+"/api/session", createBody, authHeaders)
		if reqErr != nil {
			return result, reqErr
		}
		if status != 200 {
			return result, &OpenCodeV2Error{Message: fmt.Sprintf("POST /api/session -> HTTP %d: %s", status, openCodeClipChars(body, 200))}
		}
		var created interface{}
		if json.Unmarshal([]byte(body), &created) == nil {
			if raw := v2Nested(created, "data", "id"); raw != nil {
				sessionID = fmt.Sprintf("%v", raw)
			}
		}
		if sessionID == "" {
			return result, &OpenCodeV2Error{Message: "POST /api/session returned no id"}
		}
	}
	if opts.OnSessionID != nil {
		opts.OnSessionID(sessionID)
	}

	sseReq, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/api/event", nil)
	if err != nil {
		return result, err
	}
	sseReq.Header.Set("accept", "text/event-stream")
	sseReq.Header.Set("authorization", authHeaders["authorization"])
	sseResp, reqErr := client.Do(sseReq)
	if reqErr != nil {
		return result, reqErr
	}
	if sseResp.StatusCode != 200 {
		_ = sseResp.Body.Close()
		return result, &OpenCodeV2Error{Message: fmt.Sprintf("GET /api/event -> HTTP %d", sseResp.StatusCode)}
	}
	sseBody = sseResp.Body
	sseDone = make(chan struct{})
	go func() {
		defer close(sseDone)
		readErr := scanSSE(sseResp.Body, func(_ string, dataText string) {
			var parsed interface{}
			if json.Unmarshal([]byte(dataText), &parsed) != nil {
				return
			}
			payload := serveAsRecord(parsed)
			if payload == nil {
				return
			}
			eventType := serveAsString(payload["type"])
			data := serveAsRecord(payload["data"])
			eventSession := serveAsString(data["sessionID"])
			if eventSession != "" && eventSession != sessionID {
				return
			}
			if eventSession == "" && v2IsTurnTerminalEvent(eventType) {
				return
			}
			effects := state.applyEvent(eventType, payload, data, opts.MaxTextChars)
			if effects.text != "" && opts.OnText != nil {
				opts.OnText(effects.text)
			}
			if effects.reasoning != "" && opts.OnReasoning != nil {
				opts.OnReasoning(effects.reasoning)
			}
			if effects.hasSteps && opts.OnActivity != nil {
				opts.OnActivity(effects.steps)
			}
			if effects.overflow {
				overflow.Store(true)
				closing.Store(true)
				cancel()
			}
		})
		if !closing.Load() {
			reason := "connection closed"
			if readErr != nil {
				reason = readErr.Error()
			}
			state.markStreamClosed(reason, true)
		}
	}()

	status, body, reqErr := opencodeJSONRequest(ctx, client, http.MethodPost,
		baseURL+"/api/session/"+openCodeURLEscape(sessionID)+"/prompt",
		map[string]interface{}{"text": opts.Prompt},
		authHeaders)
	if overflow.Load() && opts.MaxTextChars > 0 {
		return result, &OpenCodeV2Error{Message: fmt.Sprintf("opencode reply exceeded %d chars", opts.MaxTextChars), Truncated: true}
	}
	if reqErr != nil {
		return result, reqErr
	}
	if status != 200 {
		return result, &OpenCodeV2Error{Message: fmt.Sprintf("POST /api/session/%s/prompt -> HTTP %d: %s", sessionID, status, openCodeClipChars(body, 400))}
	}

	deadline := time.Time{}
	if opts.Timeout > 0 {
		deadline = startedAt.Add(opts.Timeout)
	}
	for {
		done, streamClosed, _ := state.flags()
		if done || ctx.Err() != nil || streamClosed {
			break
		}
		if !deadline.IsZero() && time.Now().After(deadline) {
			timedOut.Store(true)
			cancel()
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if done, _, _ := state.flags(); done && !overflow.Load() {
		time.Sleep(openCodeV2SettleGrace)
	}
	if overflow.Load() && opts.MaxTextChars > 0 {
		return result, &OpenCodeV2Error{Message: fmt.Sprintf("opencode reply exceeded %d chars", opts.MaxTextChars), Truncated: true}
	}

	closing.Store(true)
	cancel()
	if sseBody != nil {
		_ = sseBody.Close()
	}
	if sseDone != nil {
		<-sseDone
	}
	snap := state.snapshot()
	if !snap.done && timedOut.Load() {
		return result, fmt.Errorf("agent turn timeout after %dms", opts.Timeout.Milliseconds())
	}
	if !snap.done && parent.Err() != nil {
		return result, errors.New("agent turn aborted")
	}
	if snap.streamClosed && !snap.done {
		reason := snap.streamClosedReason
		if reason == "" {
			reason = "serve exited or was killed"
		}
		return result, &OpenCodeV2Error{Message: "opencode event stream closed unexpectedly before the turn finished (" + reason + ")"}
	}
	if snap.failure != "" {
		return result, &OpenCodeV2Error{Message: "opencode session failed: " + snap.failure}
	}
	finalText := snap.partText
	if strings.TrimSpace(snap.text) != "" {
		finalText = snap.text
	}
	if strings.TrimSpace(finalText) == "" && snap.stepFailure != "" {
		return result, &OpenCodeV2Error{Message: "opencode produced no text: " + snap.stepFailure}
	}
	endedOnFailedTool := snap.lastFailedSeq > 0 && snap.lastFailedSeq == snap.toolSeq && !snap.textAfterLastTool
	var failedStep *activity.Step
	if endedOnFailedTool {
		for _, step := range snap.steps {
			if step.ID == snap.lastFailedCallID {
				copy := step
				failedStep = &copy
				break
			}
		}
		if failedStep == nil && snap.failedStepFallback != nil {
			failedStep = snap.failedStepFallback
		}
	}
	return RunV2SessionResult{
		SessionID: sessionID, Text: finalText, SawDelta: snap.sawDelta, DeltaCount: snap.deltaCount,
		ReasoningChars: snap.reasoningChars, EndedOnFailedTool: endedOnFailedTool, FailedStep: failedStep,
	}, nil
}

func InterruptV2Session(baseURL, sessionID, password string) {
	if sessionID == "" {
		return
	}
	client := &http.Client{Timeout: 3 * time.Second}
	defer client.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_, _, _ = opencodeJSONRequest(ctx, client, http.MethodPost,
		strings.TrimRight(baseURL, "/")+"/api/session/"+openCodeURLEscape(sessionID)+"/interrupt", nil,
		map[string]string{"authorization": V2AuthHeader(password)})
}
