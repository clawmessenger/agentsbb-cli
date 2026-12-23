package agentrun

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/activity"
	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/interaction"
)

// ACP turn channel. Mirrors packages/agentsbb-cli/src/acp-turn.ts.

type AcpUpdateType string

const (
	AcpUpdateAgentMessageChunk AcpUpdateType = "agent_message_chunk"
	AcpUpdateAgentThoughtChunk AcpUpdateType = "agent_thought_chunk"
	AcpUpdateToolCall          AcpUpdateType = "tool_call"
	AcpUpdateToolCallUpdate    AcpUpdateType = "tool_call_update"
	AcpUpdateUsage             AcpUpdateType = "usage_update"
	AcpUpdateTurnEnd           AcpUpdateType = "turn_end"
	AcpUpdateUnknown           AcpUpdateType = "unknown"
)

type AcpPermissionChoice struct {
	OptionID string
	Grant    bool
}

type AcpPermissionRequest struct {
	ID            string
	Permission    string
	Choices       []interaction.PermissionChoice
	ReplyOptionID func(optionID string)
	Reject        func()
}

type AcpTurnOptions struct {
	ExecPath            string
	Spec                AcpTurnSpec
	Prompt              string
	Model               string
	Cwd                 string
	Timeout             time.Duration
	ResumeSessionID     string
	StrictResume        bool
	FsRestricted        bool
	Env                 []string
	OnChunk             func(chunk string)
	OnReasoningChunk    func(chunk string)
	OnActivity          func(steps []activity.Step)
	OnSessionID         func(sessionID string)
	OnPermissionRequest func(req AcpPermissionRequest)
	Logger              func(message string)
}

// AcpStartupError marks failures before the prompt was sent; only these may
// fall back to the headless invocation.
type AcpStartupError struct {
	Message string
}

func (e *AcpStartupError) Error() string { return e.Message }

const (
	acpMaxLineBytes        = 8 * 1024 * 1024
	acpPostPromptQuietMs   = 250 * time.Millisecond
	acpPostPromptMaxWait   = 2000 * time.Millisecond
	acpGracefulExitTimeout = 1500 * time.Millisecond
	acpResumeAttempts      = 4
	acpResumeRetryDelay    = 2000 * time.Millisecond
	acpCloseSessionTimeout = 400 * time.Millisecond
)

var acpResumeRetryPattern = regexp.MustCompile("(?i)in use|is held|held by|is locked|lock(ed)? by|another .*process|busy")

var acpSessionScopedOptionIDs = []string{"allow_session", "approve_for_session"}

const (
	acpKindAllowOnce   = "allow_once"
	acpKindAllowAlways = "allow_always"
	acpKindRejectOnce  = "reject_once"
	acpGrokAuthAPIKey  = "xai.api_key"
	acpGrokAuthCached  = "cached_token"
)

func acpAsRecord(value interface{}) map[string]interface{} {
	if m, ok := value.(map[string]interface{}); ok {
		return m
	}
	return nil
}

func acpAsString(value interface{}) string {
	if s, ok := value.(string); ok {
		return s
	}
	return ""
}

func acpDescribeErrorData(data interface{}) string {
	if data == nil {
		return ""
	}
	if record := acpAsRecord(data); record != nil {
		if details := acpAsString(record["details"]); details != "" {
			return " (data: " + details + ")"
		}
	}
	if text, ok := data.(string); ok {
		if trimmed := strings.TrimSpace(text); trimmed != "" {
			return " (data: " + trimmed + ")"
		}
		return ""
	}
	if encoded, err := json.Marshal(data); err == nil {
		text := string(encoded)
		if text != "" && text != "{}" {
			runes := []rune(text)
			if len(runes) > 300 {
				text = string(runes[:300])
			}
			return " (data: " + text + ")"
		}
	}
	return ""
}

// AcpTurnModelID strips the virtual provider prefix when it matches.
func AcpTurnModelID(route, providerFallback string) string {
	prefix := providerFallback + "/"
	if strings.HasPrefix(route, prefix) && len(route) > len(prefix) {
		return route[len(prefix):]
	}
	return route
}

// AcpTurnModelCandidates is the ordered set_model candidate list.
func AcpTurnModelCandidates(model, providerFallback string) []string {
	primary := AcpTurnModelID(model, providerFallback)
	if primary == model {
		return []string{model}
	}
	return []string{primary, model}
}

// NormalizeACPUpdateType maps both schema generations to one vocabulary.
func NormalizeACPUpdateType(update map[string]interface{}) AcpUpdateType {
	raw := acpAsString(update["sessionUpdate"])
	if raw == "" {
		raw = acpAsString(update["type"])
	}
	var b strings.Builder
	for _, r := range strings.ToLower(raw) {
		if r == '_' || r == '-' || unicode.IsSpace(r) {
			continue
		}
		b.WriteRune(r)
	}
	switch b.String() {
	case "agentmessagechunk":
		return AcpUpdateAgentMessageChunk
	case "agentthoughtchunk":
		return AcpUpdateAgentThoughtChunk
	case "toolcall":
		return AcpUpdateToolCall
	case "toolcallupdate":
		return AcpUpdateToolCallUpdate
	case "usageupdate":
		return AcpUpdateUsage
	case "turnend":
		return AcpUpdateTurnEnd
	default:
		return AcpUpdateUnknown
	}
}

// ACPChunkText extracts text from string, single object, or array content.
func ACPChunkText(update map[string]interface{}) string {
	content, exists := update["content"]
	if !exists || content == nil {
		return ""
	}
	if text, ok := content.(string); ok {
		return text
	}
	if single := acpAsRecord(content); single != nil {
		return acpAsString(single["text"])
	}
	if items, ok := content.([]interface{}); ok {
		var b strings.Builder
		for _, item := range items {
			if record := acpAsRecord(item); record != nil {
				b.WriteString(acpAsString(record["text"]))
			}
		}
		return b.String()
	}
	return ""
}

type acpPermissionOption struct {
	OptionID string
	Kind     string
}

func acpPermissionOptions(params interface{}) []acpPermissionOption {
	record := acpAsRecord(params)
	if record == nil {
		return nil
	}
	rawOptions, ok := record["options"].([]interface{})
	if !ok {
		return nil
	}
	options := make([]acpPermissionOption, 0, len(rawOptions))
	for _, item := range rawOptions {
		option := acpAsRecord(item)
		if option == nil {
			continue
		}
		optionID := acpAsString(option["optionId"])
		if optionID == "" {
			continue
		}
		options = append(options, acpPermissionOption{
			OptionID: optionID,
			Kind:     strings.ToLower(strings.TrimSpace(acpAsString(option["kind"]))),
		})
	}
	return options
}

// SelectACPPermissionOption picks an option the agent actually offered.
func SelectACPPermissionOption(params interface{}, fsRestricted bool) *AcpPermissionChoice {
	options := acpPermissionOptions(params)
	reject := func() *AcpPermissionChoice {
		for _, option := range options {
			if option.Kind == acpKindRejectOnce {
				return &AcpPermissionChoice{OptionID: option.OptionID, Grant: false}
			}
		}
		return nil
	}
	if fsRestricted {
		return reject()
	}
	for _, wanted := range acpSessionScopedOptionIDs {
		for _, option := range options {
			if option.OptionID == wanted && (option.Kind == acpKindAllowAlways || option.Kind == acpKindAllowOnce) {
				return &AcpPermissionChoice{OptionID: option.OptionID, Grant: true}
			}
		}
	}
	for _, option := range options {
		if option.Kind == acpKindAllowAlways {
			return &AcpPermissionChoice{OptionID: option.OptionID, Grant: true}
		}
	}
	for _, option := range options {
		if option.Kind == acpKindAllowOnce {
			return &AcpPermissionChoice{OptionID: option.OptionID, Grant: true}
		}
	}
	return reject()
}

// ACPAuthMethods lists trimmed auth method ids from initialize.result.
func ACPAuthMethods(initResult interface{}) []string {
	record := acpAsRecord(initResult)
	if record == nil {
		return nil
	}
	list, ok := record["authMethods"].([]interface{})
	if !ok {
		return nil
	}
	out := make([]string, 0, len(list))
	for _, item := range list {
		if record := acpAsRecord(item); record != nil {
			if id := strings.TrimSpace(acpAsString(record["id"])); id != "" {
				out = append(out, id)
			}
		}
	}
	return out
}

// SelectGrokAuthMethod chooses XAI API key when present, else cached login.
func SelectGrokAuthMethod(methods []string, haveAPIKey bool) (string, bool) {
	offered := map[string]bool{}
	for _, method := range methods {
		if trimmed := strings.TrimSpace(method); trimmed != "" {
			offered[trimmed] = true
		}
	}
	if haveAPIKey && offered[acpGrokAuthAPIKey] {
		return acpGrokAuthAPIKey, true
	}
	if offered[acpGrokAuthCached] {
		return acpGrokAuthCached, true
	}
	return "", false
}

var acpToolNameByKind = map[string]string{
	"read": "read", "edit": "edit", "delete": "edit", "move": "edit",
	"search": "grep", "execute": "bash", "fetch": "fetch", "other": "",
}

func acpCompactJSON(value interface{}) string {
	encoded, err := json.Marshal(value)
	if err != nil {
		return ""
	}
	return string(encoded)
}

func acpToolFrames(update map[string]interface{}, updateType AcpUpdateType) []string {
	id := acpAsString(update["toolCallId"])
	if id == "" {
		id = acpAsString(update["tool_call_id"])
	}
	if id == "" {
		return nil
	}
	var input map[string]interface{}
	if record := acpAsRecord(update["rawInput"]); record != nil {
		input = record
	} else if record := acpAsRecord(update["input"]); record != nil {
		input = record
	}
	if updateType == AcpUpdateToolCall {
		kind := strings.ToLower(acpAsString(update["kind"]))
		name := acpAsString(update["name"])
		if name == "" {
			name = acpToolNameByKind[kind]
		}
		if name == "" {
			name = acpAsString(update["title"])
		}
		if name == "" {
			name = "tool"
		}
		arguments := ""
		if input != nil {
			arguments = acpCompactJSON(input)
		}
		frame, _ := json.Marshal(map[string]interface{}{
			"v": 1, "type": "tool_call", "call_id": id, "name": name, "arguments": arguments,
		})
		return []string{string(frame)}
	}
	status := strings.ToLower(acpAsString(update["status"]))
	if status == "" {
		return nil
	}
	terminal := status == "completed" || status == "failed" || status == "cancelled"
	if !terminal {
		return nil
	}
	var output interface{} = ""
	if value, exists := update["rawOutput"]; exists && value != nil {
		output = value
	} else if value, exists := update["output"]; exists && value != nil {
		output = value
	} else if value, exists := update["content"]; exists && value != nil {
		output = value
	}
	outputText := ""
	if text, ok := output.(string); ok {
		outputText = text
	} else {
		outputText = acpCompactJSON(output)
	}
	frame, _ := json.Marshal(map[string]interface{}{
		"v": 1, "type": "tool_result", "call_id": id, "output": outputText, "is_error": status == "failed",
	})
	return []string{string(frame)}
}

func acpSessionID(result interface{}) string {
	record := acpAsRecord(result)
	if record == nil {
		return ""
	}
	if id := acpAsString(record["sessionId"]); id != "" {
		return id
	}
	return acpAsString(record["session_id"])
}

type acpDeliverableTracker struct {
	full          string
	deliverable   string
	lastTextBlock string
}

func (t *acpDeliverableTracker) pushText(text string) {
	t.full += text
	t.deliverable += text
}

func (t *acpDeliverableTracker) markToolCall() {
	if strings.TrimSpace(t.deliverable) != "" {
		t.lastTextBlock = t.deliverable
	}
	t.deliverable = ""
}

func (t *acpDeliverableTracker) result() (string, string) {
	deliverable := t.deliverable
	if strings.TrimSpace(deliverable) == "" {
		deliverable = t.lastTextBlock
	}
	return deliverable, t.full
}

type acpOutcome struct {
	text string
	err  error
}

type acpRunner struct {
	ctx               context.Context
	opts              AcpTurnOptions
	spec              AcpTurnSpec
	cmd               *exec.Cmd
	stdin             io.WriteCloser
	writeMu           sync.Mutex
	mu                sync.Mutex
	pending           map[int]chan map[string]interface{}
	nextID            int
	settled           bool
	promptSent        bool
	promptResolvedAt  time.Time
	promptResult      interface{}
	finishing         bool
	activeSessionID   string
	stderrTail        string
	permissionReplied map[string]bool
	deliverable       acpDeliverableTracker
	activity          *activity.Tracker
	quietTimer        *time.Timer
	quietGeneration   int
	timeoutTimer      *time.Timer
	doneCh            chan struct{}
	exitCh            chan struct{}
	resultCh          chan acpOutcome
}

func (r *acpRunner) logf(format string, args ...interface{}) {
	if r.opts.Logger != nil {
		r.opts.Logger(fmt.Sprintf(format, args...))
	}
}

func (r *acpRunner) isSettled() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.settled
}

// finish settles the turn once; killProcess controls process-tree cleanup.
func (r *acpRunner) finish(err error, text string, killProcess bool) bool {
	r.mu.Lock()
	if r.settled {
		r.mu.Unlock()
		return false
	}
	r.settled = true
	if r.timeoutTimer != nil {
		r.timeoutTimer.Stop()
	}
	if r.quietTimer != nil {
		r.quietTimer.Stop()
	}
	pending := r.pending
	r.pending = map[int]chan map[string]interface{}{}
	close(r.doneCh)
	r.mu.Unlock()
	for _, ch := range pending {
		select {
		case ch <- nil:
		default:
		}
	}
	if killProcess {
		killProcessTree(r.cmd)
	}
	r.resultCh <- acpOutcome{text: text, err: err}
	return true
}

func (r *acpRunner) failNormal(err error) {
	r.finish(err, "", true)
}

func (r *acpRunner) startupFail(message string) {
	r.finish(&AcpStartupError{Message: r.spec.Label + " ACP: " + message}, "", true)
}

func (r *acpRunner) failFromStartup(err error) {
	r.mu.Lock()
	settled := r.settled
	promptSent := r.promptSent
	r.mu.Unlock()
	if settled {
		return
	}
	if promptSent {
		r.failNormal(err)
		return
	}
	r.startupFail(err.Error())
}

func (r *acpRunner) write(payload map[string]interface{}) {
	data, err := json.Marshal(payload)
	if err != nil {
		r.logf("acp write failed: %v", err)
		return
	}
	data = append(data, '\n')
	r.writeMu.Lock()
	defer r.writeMu.Unlock()
	if r.stdin == nil {
		return
	}
	if _, err := r.stdin.Write(data); err != nil {
		r.logf("acp write failed: %v", err)
	}
}

func (r *acpRunner) request(method string, params map[string]interface{}) (interface{}, error) {
	r.mu.Lock()
	if r.settled {
		r.mu.Unlock()
		return nil, &AcpStartupError{Message: r.spec.Label + " ACP: process already closed"}
	}
	id := r.nextID
	r.nextID++
	ch := make(chan map[string]interface{}, 1)
	r.pending[id] = ch
	r.mu.Unlock()
	r.write(map[string]interface{}{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
	resp := <-ch
	if resp == nil {
		return nil, fmt.Errorf("%s failed: acp process closed", method)
	}
	if rawError, exists := resp["error"]; exists && rawError != nil {
		if errorMap := acpAsRecord(rawError); errorMap != nil {
			codeText := ""
			if code, ok := errorMap["code"].(float64); ok {
				codeText = fmt.Sprintf(" (%v)", code)
			}
			message := acpAsString(errorMap["message"])
			if message == "" {
				message = "unknown error"
			}
			return nil, fmt.Errorf("%s failed%s: %s%s", method, codeText, message, acpDescribeErrorData(errorMap["data"]))
		}
	}
	return resp["result"], nil
}

func (r *acpRunner) replyError(id interface{}, code int, message string) {
	r.write(map[string]interface{}{
		"jsonrpc": "2.0", "id": id, "error": map[string]interface{}{"code": code, "message": message},
	})
}

func acpIDString(id interface{}) string {
	if id == nil {
		return ""
	}
	return fmt.Sprintf("%v", id)
}

func (r *acpRunner) sendPermissionReply(id interface{}, optionID string, hasOption bool) {
	key := acpIDString(id)
	r.mu.Lock()
	if r.permissionReplied[key] {
		r.mu.Unlock()
		return
	}
	r.permissionReplied[key] = true
	r.mu.Unlock()
	if !hasOption {
		r.replyError(id, -32603, "permission request rejected by user")
		return
	}
	r.write(map[string]interface{}{
		"jsonrpc": "2.0", "id": id,
		"result": map[string]interface{}{"outcome": map[string]interface{}{"outcome": "selected", "optionId": optionID}},
	})
}

func (r *acpRunner) handleAgentRequest(msg map[string]interface{}) {
	method := acpAsString(msg["method"])
	id := msg["id"]
	if method == "session/request_permission" {
		if r.opts.OnPermissionRequest != nil {
			params := acpAsRecord(msg["params"])
			rawOptions := acpPermissionOptions(msg["params"])
			acpOptions := make([]interaction.ACPOption, 0, len(rawOptions))
			for _, option := range rawOptions {
				acpOptions = append(acpOptions, interaction.ACPOption{OptionID: option.OptionID, Kind: option.Kind})
			}
			choices := interaction.MapACPOptionsToChoices(acpOptions)
			if r.opts.FsRestricted || len(choices) == 0 {
				fallback := SelectACPPermissionOption(msg["params"], r.opts.FsRestricted)
				if fallback == nil {
					r.sendPermissionReply(id, "", false)
				} else {
					r.sendPermissionReply(id, fallback.OptionID, true)
				}
				return
			}
			var toolCall map[string]interface{}
			if params != nil {
				toolCall = acpAsRecord(params["toolCall"])
			}
			permission := ""
			if toolCall != nil {
				permission = acpAsString(toolCall["title"])
				if permission == "" {
					permission = acpAsString(toolCall["name"])
				}
			}
			if permission == "" && params != nil {
				permission = acpAsString(params["title"])
				if permission == "" {
					permission = acpAsString(params["description"])
				}
			}
			if permission == "" {
				permission = "执行一个操作"
			}
			r.opts.OnPermissionRequest(AcpPermissionRequest{
				ID: acpIDString(id), Permission: permission, Choices: choices,
				ReplyOptionID: func(optionID string) { r.sendPermissionReply(id, optionID, true) },
				Reject:        func() { r.sendPermissionReply(id, "", false) },
			})
			return
		}
		choice := SelectACPPermissionOption(msg["params"], r.opts.FsRestricted)
		if choice == nil {
			r.replyError(id, -32603, "no auto-selectable permission option offered")
			return
		}
		if !choice.Grant {
			r.logf("acp: denied %s permission request (%s)", r.opts.ExecPath, choice.OptionID)
		}
		r.write(map[string]interface{}{
			"jsonrpc": "2.0", "id": id,
			"result": map[string]interface{}{"outcome": map[string]interface{}{"outcome": "selected", "optionId": choice.OptionID}},
		})
		return
	}
	r.replyError(id, -32601, "method not supported by device client: "+method)
}

func (r *acpRunner) dispatch(line string) {
	var parsed interface{}
	if err := json.Unmarshal([]byte(line), &parsed); err != nil {
		return
	}
	msg := acpAsRecord(parsed)
	if msg == nil {
		return
	}
	if rawID, exists := msg["id"]; exists {
		if number, ok := rawID.(float64); ok {
			if _, hasMethod := msg["method"]; hasMethod {
				r.handleAgentRequest(msg)
				return
			}
			var handler chan map[string]interface{}
			if number == math.Trunc(number) {
				r.mu.Lock()
				handler = r.pending[int(number)]
				delete(r.pending, int(number))
				r.mu.Unlock()
			}
			if handler != nil {
				select {
				case handler <- msg:
				default:
				}
			}
			return
		}
	}
	method := acpAsString(msg["method"])
	if method != "session/update" && method != "session/notification" {
		return
	}
	params := acpAsRecord(msg["params"])
	if params == nil {
		return
	}
	update := acpAsRecord(params["update"])
	if update == nil {
		return
	}
	r.handleUpdate(update)
}

func (r *acpRunner) handleUpdate(update map[string]interface{}) {
	updateType := NormalizeACPUpdateType(update)
	switch updateType {
	case AcpUpdateAgentMessageChunk:
		text := ACPChunkText(update)
		if text == "" {
			return
		}
		r.mu.Lock()
		r.deliverable.pushText(text)
		r.mu.Unlock()
		if r.opts.OnChunk != nil {
			r.opts.OnChunk(text)
		}
		r.scheduleQuiet()
	case AcpUpdateAgentThoughtChunk:
		text := ACPChunkText(update)
		if text == "" {
			return
		}
		if r.opts.OnReasoningChunk != nil {
			r.opts.OnReasoningChunk(text)
		}
		r.scheduleQuiet()
	case AcpUpdateToolCall, AcpUpdateToolCallUpdate:
		if updateType == AcpUpdateToolCall {
			r.mu.Lock()
			r.deliverable.markToolCall()
			r.mu.Unlock()
		}
		if r.activity != nil && r.opts.OnActivity != nil {
			changed := false
			for _, frame := range acpToolFrames(update, updateType) {
				if r.activity.Push(frame) {
					changed = true
				}
			}
			if changed {
				r.opts.OnActivity(r.activity.Snapshot())
			}
		}
		r.scheduleQuiet()
	}
}

func (r *acpRunner) scheduleQuiet() {
	r.mu.Lock()
	if r.promptResolvedAt.IsZero() || r.settled {
		r.mu.Unlock()
		return
	}
	if r.quietTimer != nil {
		r.quietTimer.Stop()
	}
	r.quietGeneration++
	generation := r.quietGeneration
	elapsed := time.Since(r.promptResolvedAt)
	delay := acpPostPromptQuietMs
	if remaining := acpPostPromptMaxWait - elapsed; remaining < delay {
		delay = remaining
	}
	if delay < 0 {
		delay = 0
	}
	var timer *time.Timer
	timer = time.AfterFunc(delay, func() {
		r.mu.Lock()
		valid := !r.settled && r.quietGeneration == generation && r.quietTimer == timer
		r.mu.Unlock()
		if valid {
			r.tryFinishPrompt()
		}
	})
	r.quietTimer = timer
	r.mu.Unlock()
}

func (r *acpRunner) tryFinishPrompt() {
	r.mu.Lock()
	if r.promptResolvedAt.IsZero() || r.finishing || r.settled {
		r.mu.Unlock()
		return
	}
	r.finishing = true
	promptResult := r.promptResult
	activeSessionID := r.activeSessionID
	r.mu.Unlock()
	stopReason := ""
	if record := acpAsRecord(promptResult); record != nil {
		stopReason = acpAsString(record["stopReason"])
	}
	if stopReason == "cancelled" || stopReason == "refusal" {
		word := "cancelled"
		if stopReason == "refusal" {
			word = "refused"
		}
		r.failNormal(fmt.Errorf("%s ACP: prompt %s", r.spec.Label, word))
		return
	}
	r.mu.Lock()
	answer, full := r.deliverable.result()
	r.mu.Unlock()
	go r.closeThenResolve(activeSessionID, answer, full)
}

func (r *acpRunner) waitForExit() {
	r.mu.Lock()
	stdin := r.stdin
	exitCh := r.exitCh
	r.mu.Unlock()
	if stdin != nil {
		_ = stdin.Close()
	}
	select {
	case <-exitCh:
	case <-time.After(acpGracefulExitTimeout):
	}
}

func (r *acpRunner) closeThenResolve(activeSessionID, answer, full string) {
	if activeSessionID != "" {
		done := make(chan struct{})
		go func() {
			_, _ = r.request("session/close", map[string]interface{}{"sessionId": activeSessionID})
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(acpCloseSessionTimeout):
		}
	}
	r.waitForExit()
	killProcessTree(r.cmd)
	text := full
	if strings.TrimSpace(answer) != "" {
		text = answer
	}
	r.finish(nil, text, false)
}

func (r *acpRunner) handleProcessExit(waitErr error) {
	r.mu.Lock()
	if r.settled {
		r.mu.Unlock()
		return
	}
	promptResolved := !r.promptResolvedAt.IsZero()
	promptSent := r.promptSent
	tail := strings.TrimSpace(r.stderrTail)
	r.mu.Unlock()
	if promptResolved {
		r.tryFinishPrompt()
		return
	}
	codeText := "null"
	if waitErr == nil {
		codeText = "0"
	} else {
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) && exitErr.ExitCode() >= 0 {
			codeText = strconv.Itoa(exitErr.ExitCode())
		}
	}
	message := "process exited with code " + codeText
	if tail != "" {
		message += ": " + tail
	}
	if promptSent {
		r.failNormal(fmt.Errorf("%s ACP: %s", r.spec.Label, message))
		return
	}
	r.startupFail(message)
}

func (r *acpRunner) runStartup(cwd string) error {
	initResult, err := r.request("initialize", map[string]interface{}{
		"protocolVersion":    1,
		"clientInfo":         map[string]interface{}{"name": "agentsbb-device", "version": "1.0.0"},
		"clientCapabilities": map[string]interface{}{},
	})
	if err != nil {
		return err
	}
	if r.spec.Authenticate == "grok" {
		methodID, ok := SelectGrokAuthMethod(ACPAuthMethods(initResult), os.Getenv("XAI_API_KEY") != "")
		if !ok {
			r.startupFail("grok 未提供可用的认证方式；请设置 XAI_API_KEY，或先在本机跑一次 grok login\n" +
				"grok offered no usable auth method: set XAI_API_KEY, or run `grok login` once on this machine")
			return nil
		}
		if _, err := r.request("authenticate", map[string]interface{}{"methodId": methodID, "_meta": map[string]interface{}{"headless": true}}); err != nil {
			return err
		}
	}
	var session interface{}
	resumed := false
	if r.opts.ResumeSessionID != "" {
		var lastResumeErr string
		for attempt := 0; attempt < acpResumeAttempts; attempt++ {
			result, err := r.request("session/"+r.spec.Resume, map[string]interface{}{
				"cwd": cwd, "sessionId": r.opts.ResumeSessionID, "mcpServers": []interface{}{},
			})
			if err == nil {
				session = result
				resumed = true
				break
			}
			message := err.Error()
			lastResumeErr = message
			retryable := acpResumeRetryPattern.MatchString(message)
			if !retryable || attempt == acpResumeAttempts-1 {
				if r.opts.StrictResume {
					r.startupFail(fmt.Sprintf("指定的会话 %s 无法续接：%s", r.opts.ResumeSessionID, lastResumeErr))
					return nil
				}
				r.logf("acp: 续接会话 %s 失败，改为新会话（%s）", r.opts.ResumeSessionID, message)
				break
			}
			select {
			case <-time.After(acpResumeRetryDelay):
			case <-r.doneCh:
				return nil
			}
		}
	}
	if session == nil {
		result, err := r.request("session/new", map[string]interface{}{"cwd": cwd, "mcpServers": []interface{}{}})
		if err != nil {
			return err
		}
		session = result
	}
	sessionID := acpSessionID(session)
	if sessionID == "" && resumed {
		sessionID = r.opts.ResumeSessionID
	}
	if sessionID == "" {
		r.startupFail("会话建立后没有拿到 sessionId，无法继续本轮\n" +
			"the ACP session was created without a sessionId, so this turn cannot continue")
		return nil
	}
	r.mu.Lock()
	r.activeSessionID = sessionID
	r.mu.Unlock()
	if r.opts.OnSessionID != nil {
		r.opts.OnSessionID(sessionID)
	}
	for _, option := range r.spec.SetConfig {
		if _, err := r.request("session/set_config_option", map[string]interface{}{
			"sessionId": sessionID, "configId": option.ID, "value": option.Value,
		}); err != nil {
			return err
		}
	}
	if r.opts.Model != "" {
		candidates := AcpTurnModelCandidates(r.opts.Model, r.spec.ProviderFallback)
		var lastErr error
		applied := false
		for _, candidate := range candidates {
			if _, err := r.request("session/set_model", map[string]interface{}{"sessionId": sessionID, "modelId": candidate}); err == nil {
				applied = true
				break
			} else {
				lastErr = err
			}
		}
		if !applied {
			detail := "unknown error"
			if lastErr != nil {
				detail = lastErr.Error()
			}
			r.failNormal(fmt.Errorf("%s ACP: 无法切换到模型 %s：%s\n%s ACP: could not switch to model %s: %s",
				r.spec.Label, r.opts.Model, detail, r.spec.Label, r.opts.Model, detail))
			return nil
		}
	}
	r.mu.Lock()
	r.promptSent = true
	r.mu.Unlock()
	promptResult, err := r.request("session/prompt", map[string]interface{}{
		"sessionId": sessionID, "prompt": []interface{}{map[string]interface{}{"type": "text", "text": r.opts.Prompt}},
	})
	if err != nil {
		return err
	}
	r.mu.Lock()
	r.promptResult = promptResult
	r.promptResolvedAt = time.Now()
	r.mu.Unlock()
	r.scheduleQuiet()
	return nil
}

// RunAcpTurn runs one ACP server turn and returns the deliverable answer.
func RunAcpTurn(ctx context.Context, opts AcpTurnOptions) (string, error) {
	if ctx.Err() != nil {
		return "", ErrTurnAborted
	}
	invocation := BuildSpawnInvocation(opts.ExecPath, opts.Spec.Args)
	cwd := opts.Cwd
	if cwd == "" {
		if wd, err := os.Getwd(); err == nil {
			cwd = wd
		}
	} else if abs, err := filepath.Abs(cwd); err == nil {
		cwd = abs
	}
	if cwd == "" {
		cwd = "."
	}
	env := opts.Env
	if env == nil {
		env = os.Environ()
	} else {
		env = append([]string(nil), env...)
	}
	for key, value := range opts.Spec.Env {
		env = setEnvValue(env, key, value)
	}
	cmd := exec.Command(invocation.File, invocation.Args...)
	cmd.Dir = cwd
	cmd.Env = env
	if attr := hiddenWindowAttr(); attr != nil {
		cmd.SysProcAttr = attr
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return "", &AcpStartupError{Message: opts.Spec.Label + " ACP: spawn failed: " + err.Error()}
	}
	stdoutR, stdoutW, err := os.Pipe()
	if err != nil {
		return "", &AcpStartupError{Message: opts.Spec.Label + " ACP: spawn failed: " + err.Error()}
	}
	stderrR, stderrW, err := os.Pipe()
	if err != nil {
		stdoutR.Close()
		stdoutW.Close()
		return "", &AcpStartupError{Message: opts.Spec.Label + " ACP: spawn failed: " + err.Error()}
	}
	cmd.Stdout = stdoutW
	cmd.Stderr = stderrW
	if err := cmd.Start(); err != nil {
		stdin.Close()
		stdoutR.Close()
		stdoutW.Close()
		stderrR.Close()
		stderrW.Close()
		return "", &AcpStartupError{Message: opts.Spec.Label + " ACP: spawn failed: " + err.Error()}
	}
	_ = stdoutW.Close()
	_ = stderrW.Close()
	r := &acpRunner{
		ctx: ctx, opts: opts, spec: opts.Spec, cmd: cmd, stdin: stdin,
		pending: map[int]chan map[string]interface{}{}, nextID: 1,
		permissionReplied: map[string]bool{},
		doneCh:            make(chan struct{}), exitCh: make(chan struct{}),
		resultCh: make(chan acpOutcome, 1),
	}
	if opts.OnActivity != nil {
		r.activity = activity.NewTracker()
	}
	if opts.Timeout > 0 {
		r.timeoutTimer = time.AfterFunc(opts.Timeout, func() {
			r.failNormal(fmt.Errorf("agent turn timeout after %dms", opts.Timeout.Milliseconds()))
		})
	}
	go func() {
		select {
		case <-ctx.Done():
			r.failNormal(errors.New("agent turn aborted"))
		case <-r.doneCh:
		}
	}()
	stdoutDone := make(chan struct{})
	go func() {
		defer close(stdoutDone)
		defer stdoutR.Close()
		scanner := bufio.NewScanner(stdoutR)
		scanner.Buffer(make([]byte, 0, 64*1024), acpMaxLineBytes)
		for scanner.Scan() {
			if r.isSettled() {
				return
			}
			line := strings.TrimSpace(scanner.Text())
			if line != "" {
				r.dispatch(line)
			}
			if r.isSettled() {
				return
			}
		}
		if err := scanner.Err(); err != nil && !r.isSettled() {
			if strings.Contains(strings.ToLower(err.Error()), "token too long") {
				r.failNormal(fmt.Errorf("%s ACP: output exceeded %d bytes", r.spec.Label, acpMaxLineBytes))
			}
		}
	}()
	stderrDone := make(chan struct{})
	go func() {
		defer close(stderrDone)
		defer stderrR.Close()
		buf := make([]byte, 4096)
		for {
			n, readErr := stderrR.Read(buf)
			if n > 0 {
				r.mu.Lock()
				r.stderrTail += string(buf[:n])
				if len(r.stderrTail) > 2000 {
					r.stderrTail = r.stderrTail[len(r.stderrTail)-2000:]
				}
				r.mu.Unlock()
			}
			if readErr != nil {
				return
			}
		}
	}()
	go func() {
		waitErr := cmd.Wait()
		<-stdoutDone
		<-stderrDone
		close(r.exitCh)
		r.handleProcessExit(waitErr)
	}()
	go func() {
		if err := r.runStartup(cwd); err != nil {
			r.failFromStartup(err)
		}
	}()
	outcome := <-r.resultCh
	return outcome.text, outcome.err
}
