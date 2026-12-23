package agentrun

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/activity"
)

// opencode serve client (1.x session HTTP + SSE). Mirrors opencode-server.ts.

const (
	openCodeMaxEventLine = 1_000_000
	openCodePendingMax   = 80
	openCodePendingMaxMs = 2000
	openCodeIdleGrace    = 800 * time.Millisecond
	openCodeSettleMin    = 120 * time.Millisecond
)

type ServePartKind string

const (
	PartText      ServePartKind = "text"
	PartReasoning ServePartKind = "reasoning"
	PartTool      ServePartKind = "tool"
	PartOther     ServePartKind = "other"
)

type ServeEventSink struct {
	OnText      func(delta string)
	OnReasoning func(delta string)
	OnActivity  func(steps []activity.Step)
}

type serveEventPending struct {
	chunks  []string
	firstAt int64
}

type ServeEventState struct {
	SessionID         string
	PartTypes         map[string]ServePartKind
	Pending           map[string]*serveEventPending
	Text              string
	Reasoning         string
	SawDelta          bool
	DeltaCount        int
	Idle              bool
	Error             string
	LastToolID        string
	TextAfterLastTool bool
	Activity          *activity.Tracker
	ToolSeq           int
}

func CreateServeEventState(sessionID string, withActivity bool) *ServeEventState {
	state := &ServeEventState{
		SessionID: sessionID, PartTypes: map[string]ServePartKind{},
		Pending: map[string]*serveEventPending{},
	}
	if withActivity {
		state.Activity = activity.NewTracker()
	}
	return state
}

func serveAsRecord(value interface{}) map[string]interface{} {
	if m, ok := value.(map[string]interface{}); ok {
		return m
	}
	return nil
}

func serveAsString(value interface{}) string {
	if s, ok := value.(string); ok {
		return s
	}
	return ""
}

func partKindOf(partType string) ServePartKind {
	switch partType {
	case "text":
		return PartText
	case "reasoning":
		return PartReasoning
	case "tool":
		return PartTool
	default:
		return PartOther
	}
}

func serveEmitDelta(state *ServeEventState, sink ServeEventSink, kind ServePartKind, delta string) {
	if delta == "" {
		return
	}
	state.SawDelta = true
	state.DeltaCount++
	if kind == PartReasoning {
		state.Reasoning += delta
		if sink.OnReasoning != nil {
			sink.OnReasoning(delta)
		}
		return
	}
	if kind != PartText {
		return
	}
	state.Text += delta
	state.TextAfterLastTool = true
	if sink.OnText != nil {
		sink.OnText(delta)
	}
}

func serveFlushPending(state *ServeEventState, sink ServeEventSink, partID string) {
	bucket := state.Pending[partID]
	if bucket == nil {
		return
	}
	delete(state.Pending, partID)
	kind, ok := state.PartTypes[partID]
	if !ok {
		kind = PartText
	}
	for _, chunk := range bucket.chunks {
		serveEmitDelta(state, sink, kind, chunk)
	}
}

func serveFlushStalePending(state *ServeEventState, sink ServeEventSink, now int64) {
	if len(state.Pending) == 0 {
		return
	}
	for partID, bucket := range state.Pending {
		if len(bucket.chunks) < openCodePendingMax && now-bucket.firstAt < openCodePendingMaxMs {
			continue
		}
		if _, ok := state.PartTypes[partID]; !ok {
			state.PartTypes[partID] = PartText
		}
		serveFlushPending(state, sink, partID)
	}
}

// ApplyServeEvent consumes one SSE event into state and invokes sink.
func ApplyServeEvent(state *ServeEventState, eventType string, payload interface{}, sink ServeEventSink, now int64) {
	root := serveAsRecord(payload)
	if root == nil {
		return
	}
	props := root
	if nestedProps := serveAsRecord(root["properties"]); nestedProps != nil {
		props = nestedProps
	}
	if sid, ok := props["sessionID"].(string); ok && sid != "" && state.SessionID != "" && sid != state.SessionID {
		return
	}
	serveFlushStalePending(state, sink, now)

	if eventType == "message.part.delta" {
		partID := serveAsString(props["partID"])
		delta := serveAsString(props["delta"])
		if partID == "" || delta == "" {
			return
		}
		if kind, ok := state.PartTypes[partID]; ok {
			serveEmitDelta(state, sink, kind, delta)
			return
		}
		bucket := state.Pending[partID]
		if bucket == nil {
			bucket = &serveEventPending{firstAt: now}
			state.Pending[partID] = bucket
		}
		bucket.chunks = append(bucket.chunks, delta)
		return
	}

	if eventType == "message.part.updated" {
		part := serveAsRecord(props["part"])
		if part == nil {
			return
		}
		partID := serveAsString(part["id"])
		partType := serveAsString(part["type"])
		kind := partKindOf(partType)
		if partID != "" && partType != "" {
			state.PartTypes[partID] = kind
			serveFlushPending(state, sink, partID)
		}
		if kind == PartTool && state.Activity != nil {
			state.ToolSeq++
			callID := serveAsString(part["callID"])
			if callID == "" {
				toolName := "tool"
				if rawTool, ok := part["tool"].(string); ok {
					toolName = rawTool
				}
				callID = fmt.Sprintf("%s-%d", toolName, state.ToolSeq)
			}
			partCopy := make(map[string]interface{}, len(part)+2)
			for key, value := range part {
				partCopy[key] = value
			}
			partCopy["callID"] = callID
			partCopy["id"] = callID
			line, _ := json.Marshal(map[string]interface{}{"type": "tool_use", "part": partCopy})
			if state.Activity.Push(string(line)) {
				steps := state.Activity.Snapshot()
				if sink.OnActivity != nil {
					sink.OnActivity(steps)
				}
				if len(steps) > 0 {
					newest := steps[len(steps)-1]
					if newest.ID != state.LastToolID {
						state.LastToolID = newest.ID
						state.TextAfterLastTool = false
					}
				}
			}
		}
		return
	}

	if eventType == "session.idle" {
		state.Idle = true
		return
	}

	if eventType == "session.error" {
		if errRecord := serveAsRecord(props["error"]); errRecord != nil {
			if message, ok := errRecord["message"].(string); ok {
				state.Error = message
				return
			}
		}
		if message, ok := props["message"].(string); ok {
			state.Error = message
			return
		}
		state.Error = "opencode session error"
	}
}

type ServeModelRef struct {
	ProviderID string `json:"providerID"`
	ModelID    string `json:"modelID"`
}

// ToRequestModel converts provider/model into the 1.x request model field.
func ToRequestModel(route string) (ServeModelRef, bool) {
	if route == "" {
		return ServeModelRef{}, false
	}
	slash := strings.IndexByte(route, '/')
	if slash <= 0 || slash == len(route)-1 {
		return ServeModelRef{}, false
	}
	providerID := route[:slash]
	modelID := route[slash+1:]
	if !regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`).MatchString(providerID) {
		return ServeModelRef{}, false
	}
	if !regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]*$`).MatchString(modelID) {
		return ServeModelRef{}, false
	}
	return ServeModelRef{ProviderID: providerID, ModelID: modelID}, true
}

type TurnUsage struct {
	InputTokens     int64 `json:"inputTokens"`
	OutputTokens    int64 `json:"outputTokens"`
	ReasoningTokens int64 `json:"reasoningTokens"`
}

func ExtractUsage(body interface{}) *TurnUsage {
	root := serveAsRecord(body)
	if root == nil {
		return nil
	}
	info := serveAsRecord(root["info"])
	if info == nil {
		return nil
	}
	tokens := serveAsRecord(info["tokens"])
	if tokens == nil {
		return nil
	}
	num := func(value interface{}) int64 {
		switch number := value.(type) {
		case float64:
			if math.IsNaN(number) || math.IsInf(number, 0) {
				return 0
			}
			return int64(number)
		case int:
			return int64(number)
		case int64:
			return number
		default:
			return 0
		}
	}
	return &TurnUsage{
		InputTokens: num(tokens["input"]), OutputTokens: num(tokens["output"]),
		ReasoningTokens: num(tokens["reasoning"]),
	}
}

func ExtractReplyText(body interface{}) (string, bool) {
	root := serveAsRecord(body)
	if root == nil {
		return "", false
	}
	parts, ok := root["parts"].([]interface{})
	if !ok {
		return "", false
	}
	var b strings.Builder
	for _, item := range parts {
		part := serveAsRecord(item)
		if part == nil || part["type"] != "text" {
			continue
		}
		if text, ok := part["text"].(string); ok && text != "" {
			b.WriteString(text)
		}
	}
	joined := strings.TrimSpace(b.String())
	if joined == "" {
		return "", false
	}
	return joined, true
}

type OpenCodeServerError struct {
	Message   string
	Truncated bool
}

func (e *OpenCodeServerError) Error() string { return e.Message }

type RunServerSessionOptions struct {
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

type RunServerSessionResult struct {
	SessionID         string
	Text              string
	SawDelta          bool
	DeltaCount        int
	ReasoningChars    int
	IdleSeen          bool
	EndedOnFailedTool bool
	FailedStep        *activity.Step
	Usage             *TurnUsage
}

func openCodeHTTPClient() *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConnsPerHost = 8
	return &http.Client{Transport: transport}
}

func openCodeClipChars(text string, maximum int) string {
	runes := []rune(text)
	if len(runes) <= maximum {
		return text
	}
	return string(runes[:maximum])
}

func opencodeJSONRequest(ctx context.Context, client *http.Client, method, rawURL string, body interface{}, headers map[string]string) (int, string, error) {
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return 0, "", err
		}
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, rawURL, reader)
	if err != nil {
		return 0, "", err
	}
	req.Header.Set("accept", "application/json")
	if body != nil {
		req.Header.Set("content-type", "application/json")
	}
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, openCodeMaxEventLine))
	if err != nil {
		return resp.StatusCode, "", err
	}
	return resp.StatusCode, string(data), nil
}

func openCodeURLEscape(segment string) string { return url.PathEscape(segment) }

func scanSSE(r io.Reader, onEvent func(eventType, data string)) error {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), openCodeMaxEventLine+4096)
	eventType := ""
	dataLines := make([]string, 0)
	flush := func() {
		if len(dataLines) == 0 {
			eventType = ""
			return
		}
		data := strings.Join(dataLines, "\n")
		et := eventType
		dataLines = dataLines[:0]
		eventType = ""
		onEvent(et, data)
	}
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			flush()
			continue
		}
		if strings.HasPrefix(line, "event:") {
			eventType = strings.TrimSpace(line[6:])
		} else if strings.HasPrefix(line, "data:") {
			dataLines = append(dataLines, strings.TrimSpace(line[5:]))
		}
	}
	return scanner.Err()
}

func RunServerSession(ctx context.Context, opts RunServerSessionOptions) (RunServerSessionResult, error) {
	if opts.Password != "" {
		v2, err := RunV2Session(ctx, RunV2SessionOptions{
			BaseURL: opts.BaseURL, Password: opts.Password, Prompt: opts.Prompt, Model: opts.Model,
			Timeout: opts.Timeout, OnText: opts.OnText, OnReasoning: opts.OnReasoning,
			OnActivity: opts.OnActivity, OnSessionID: opts.OnSessionID,
			ResumeSessionID: opts.ResumeSessionID, StrictResume: opts.StrictResume,
			MaxTextChars: opts.MaxTextChars,
		})
		if err != nil {
			return RunServerSessionResult{}, err
		}
		return RunServerSessionResult{
			SessionID: v2.SessionID, Text: v2.Text, SawDelta: v2.SawDelta, DeltaCount: v2.DeltaCount,
			ReasoningChars: v2.ReasoningChars, IdleSeen: true,
			EndedOnFailedTool: v2.EndedOnFailedTool, FailedStep: v2.FailedStep,
		}, nil
	}
	return runServerSession1x(ctx, opts)
}

func runServerSession1x(parent context.Context, opts RunServerSessionOptions) (result RunServerSessionResult, err error) {
	if parent.Err() != nil {
		return result, errors.New("agent turn aborted")
	}
	client := openCodeHTTPClient()
	defer client.CloseIdleConnections()
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	var timedOut atomic.Bool
	var overflow atomic.Bool
	var timer *time.Timer
	state := CreateServeEventState("", opts.OnActivity != nil)
	var stateMu sync.Mutex
	sink := ServeEventSink{OnText: opts.OnText, OnReasoning: opts.OnReasoning, OnActivity: opts.OnActivity}
	sessionID := ""
	var sseBody io.ReadCloser
	var sseDone chan struct{}

	defer func() {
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
		if timedOut.Load() || overflow.Load() || parent.Err() != nil {
			if sessionID != "" {
				go AbortServerSession(opts.BaseURL, sessionID)
			}
		}
		if err != nil {
			if overflow.Load() && opts.MaxTextChars > 0 {
				err = &OpenCodeServerError{Message: fmt.Sprintf("opencode reply exceeded %d chars", opts.MaxTextChars), Truncated: true}
				return
			}
			if timedOut.Load() {
				err = fmt.Errorf("agent turn timeout after %dms", opts.Timeout.Milliseconds())
				return
			}
			if parent.Err() != nil {
				err = errors.New("agent turn aborted")
			}
		}
	}()

	baseURL := strings.TrimRight(opts.BaseURL, "/")
	if resumeID := strings.TrimSpace(opts.ResumeSessionID); resumeID != "" {
		status, body, reqErr := opencodeJSONRequest(ctx, client, http.MethodGet, baseURL+"/session/"+openCodeURLEscape(resumeID), nil, nil)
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
			return result, &OpenCodeServerError{Message: fmt.Sprintf("GET /session/%s -> HTTP %d: %s", resumeID, status, openCodeClipChars(body, 200))}
		}
	}
	if sessionID == "" {
		status, body, reqErr := opencodeJSONRequest(ctx, client, http.MethodPost, baseURL+"/session", map[string]interface{}{"title": "agentsbb"}, nil)
		if reqErr != nil {
			return result, reqErr
		}
		if status != 200 {
			return result, &OpenCodeServerError{Message: fmt.Sprintf("POST /session -> HTTP %d: %s", status, openCodeClipChars(body, 200))}
		}
		var created interface{}
		if json.Unmarshal([]byte(body), &created) == nil {
			if record := serveAsRecord(created); record != nil {
				if raw := record["id"]; raw != nil {
					sessionID = fmt.Sprintf("%v", raw)
				}
			}
		}
		if sessionID == "" {
			return result, &OpenCodeServerError{Message: "POST /session returned no id"}
		}
	}
	if opts.OnSessionID != nil {
		opts.OnSessionID(sessionID)
	}
	stateMu.Lock()
	state.SessionID = sessionID
	stateMu.Unlock()

	sseReq, reqErr := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/event", nil)
	if reqErr != nil {
		return result, reqErr
	}
	sseReq.Header.Set("accept", "text/event-stream")
	sseResp, reqErr := client.Do(sseReq)
	if reqErr != nil {
		return result, reqErr
	}
	if sseResp.StatusCode != 200 {
		_ = sseResp.Body.Close()
		return result, &OpenCodeServerError{Message: fmt.Sprintf("GET /event -> HTTP %d", sseResp.StatusCode)}
	}
	sseBody = sseResp.Body
	sseDone = make(chan struct{})
	go func() {
		defer close(sseDone)
		_ = scanSSE(sseResp.Body, func(eventType, data string) {
			var payload interface{}
			if json.Unmarshal([]byte(data), &payload) != nil {
				return
			}
			typeText := eventType
			if typeText == "" {
				if record := serveAsRecord(payload); record != nil {
					if value, ok := record["type"].(string); ok {
						typeText = value
					}
				}
			}
			stateMu.Lock()
			ApplyServeEvent(state, typeText, payload, sink, time.Now().UnixMilli())
			over := opts.MaxTextChars > 0 && jsLen(state.Text) > opts.MaxTextChars
			stateMu.Unlock()
			if over {
				overflow.Store(true)
				cancel()
			}
		})
	}()

	if opts.Timeout > 0 {
		timer = time.AfterFunc(opts.Timeout, func() {
			timedOut.Store(true)
			cancel()
		})
	}

	requestBody := map[string]interface{}{
		"parts": []interface{}{map[string]interface{}{"type": "text", "text": opts.Prompt}},
	}
	if modelRef, ok := ToRequestModel(opts.Model); ok {
		requestBody["model"] = modelRef
	}
	status, body, reqErr := opencodeJSONRequest(ctx, client, http.MethodPost,
		baseURL+"/session/"+openCodeURLEscape(sessionID)+"/message", requestBody, nil)
	if overflow.Load() && opts.MaxTextChars > 0 {
		return result, &OpenCodeServerError{Message: fmt.Sprintf("opencode reply exceeded %d chars", opts.MaxTextChars), Truncated: true}
	}
	if reqErr != nil {
		return result, reqErr
	}
	if status != 200 {
		return result, &OpenCodeServerError{Message: fmt.Sprintf("POST /session/%s/message -> HTTP %d: %s", sessionID, status, openCodeClipChars(body, 400))}
	}
	stateMu.Lock()
	stateError := state.Error
	stateMu.Unlock()
	if stateError != "" {
		return result, &OpenCodeServerError{Message: "opencode session error: " + stateError}
	}

	settleStart := time.Now()
	graceDeadline := settleStart.Add(openCodeIdleGrace)
	for {
		stateMu.Lock()
		idle := state.Idle
		stateMu.Unlock()
		if time.Since(settleStart) >= openCodeSettleMin && (idle || !time.Now().Before(graceDeadline)) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if overflow.Load() && opts.MaxTextChars > 0 {
		return result, &OpenCodeServerError{Message: fmt.Sprintf("opencode reply exceeded %d chars", opts.MaxTextChars), Truncated: true}
	}

	cancel()
	if sseBody != nil {
		_ = sseBody.Close()
	}
	if sseDone != nil {
		<-sseDone
	}

	var authoritative *string
	var usage *TurnUsage
	var parsed interface{}
	if json.Unmarshal([]byte(body), &parsed) == nil {
		if text, ok := ExtractReplyText(parsed); ok {
			copy := text
			authoritative = &copy
		}
		usage = ExtractUsage(parsed)
	}
	stateMu.Lock()
	stateText := state.Text
	sawDelta := state.SawDelta
	deltaCount := state.DeltaCount
	reasoningLen := jsLen(state.Reasoning)
	idleSeen := state.Idle
	textAfterLastTool := state.TextAfterLastTool
	var steps []activity.Step
	if state.Activity != nil {
		steps = state.Activity.Snapshot()
	}
	stateMu.Unlock()
	finalText := ""
	if authoritative != nil {
		finalText = *authoritative
	} else if strings.TrimSpace(stateText) != "" {
		finalText = stateText
	}
	var failedStep *activity.Step
	if len(steps) > 0 {
		last := steps[len(steps)-1]
		if last.Status == activity.StatusFailed && !textAfterLastTool {
			copy := last
			failedStep = &copy
		}
	}
	return RunServerSessionResult{
		SessionID: sessionID, Text: finalText, SawDelta: sawDelta, DeltaCount: deltaCount,
		ReasoningChars: reasoningLen, IdleSeen: idleSeen,
		EndedOnFailedTool: failedStep != nil, FailedStep: failedStep, Usage: usage,
	}, nil
}

func AbortServerSession(baseURL, sessionID string) {
	if sessionID == "" {
		return
	}
	client := &http.Client{Timeout: 5 * time.Second}
	defer client.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, _, _ = opencodeJSONRequest(ctx, client, http.MethodPost,
		strings.TrimRight(baseURL, "/")+"/session/"+openCodeURLEscape(sessionID)+"/abort", nil, nil)
}

var openCodeServeStartupPattern = regexp.MustCompile(`opencode serve (?:did not report its listening URL|exited with code)|ECONNREFUSED|GET /event -> HTTP|POST /session -> HTTP (?:404|405)|(?:POST /api/session|GET /api/event) -> HTTP 401`)

func IsServeStartupFailure(err error) bool {
	if err == nil {
		return false
	}
	message := err.Error()
	if openCodeServeStartupPattern.MatchString(message) {
		return true
	}
	lower := strings.ToLower(message)
	return strings.Contains(lower, "connection refused") ||
		strings.Contains(lower, "actively refused") ||
		strings.Contains(lower, "connectex") ||
		strings.Contains(lower, "no connection could be made")
}
