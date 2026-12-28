package agentrun

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"sync"
	"time"
	"unicode/utf16"

	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/activity"
	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/agentstream"
	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/stores"
)

const (
	JavaScriptArgvMaxChars  = 8000
	defaultTurnBufferBytes  = 64 * 1024
	streamJSONBufferBytes   = 512 * 1024
	envelopeBufferBytes     = 2 * 1024 * 1024
	defaultTurnHardBytes    = 16 * 1024 * 1024
	streamJSONHardBytes     = int64(0) // unlimited
	TurnOutputTruncatedCode = "output_truncated"
	TurnAgentIncompleteCode = "agent_incomplete"
	TurnAgentFailedCode     = "agent_failed"
)

var ErrTurnAborted = errors.New("agent turn aborted")

type TurnOptions struct {
	ExecPath        string
	AgentName       string
	AgentIdentity   string
	Prompt          string
	Model           string
	SessionKey      string
	ResumeSessionID string
	// StrictResume means ResumeSessionID came from the caller and must be used:
	// a missing/stale session is an error rather than a fresh session.
	StrictResume   bool
	Cwd            string
	BehaviorPrompt string
	FsRestricted   bool
	Lean           bool
	Terse          bool
	Timeout        time.Duration
	// Env nil inherits the device environment; non-nil replaces it.
	Env                 []string
	MaxOutputBytes      int
	HardOutputBytes     int64
	OnChunk             func(delta string)
	OnReasoningChunk    func(chunk string)
	OnActivity          func(steps []activity.Step)
	OnSessionID         func(id string)
	OnPermissionRequest func(req AcpPermissionRequest)
	Logf                func(format string, args ...interface{})
}

func jsLen(text string) int {
	return len(utf16.Encode([]rune(text)))
}

func jsSlice(text string, start int) string {
	units := utf16.Encode([]rune(text))
	if start >= len(units) {
		return ""
	}
	if start < 0 {
		start = 0
	}
	return string(utf16.Decode(units[start:]))
}

func EmitsJSONEnvelope(agentName string) bool {
	return agentName == "openclaw" || agentName == "qwenpaw"
}

func splitUTF8Complete(pending []byte, chunk []byte) (string, []byte) {
	data := append(pending, chunk...)
	complete := agentstream.TrimIncompleteUTF8Tail(data)
	tailLen := len(data) - len(complete)
	tail := append([]byte(nil), data[len(complete):]...)
	if tailLen == 0 {
		return string(data), nil
	}
	return string(complete), tail
}

func trimRuneTail(text string, max int) string {
	runes := []rune(text)
	if len(runes) <= max {
		return text
	}
	return string(runes[len(runes)-max:])
}

func dshExecuteLine(opts TurnOptions, now time.Time) string {
	payload := map[string]interface{}{
		"v": 1, "type": "execute", "request_id": fmt.Sprintf("cm-%d", now.UnixMilli()),
		"cwd": opts.Cwd, "prompt": opts.Prompt, "mcp_servers": []interface{}{},
	}
	if opts.Model != "" {
		if route, ok := SplitModelRoute(opts.Model); ok {
			payload["model"] = map[string]string{"provider": route.Provider, "id": route.Model}
		}
	}
	data, _ := json.Marshal(payload)
	return string(data) + "\n"
}

// RunAgentTurn runs one headless agent turn, streaming text/reasoning deltas
// through callbacks, extracting the authoritative final text on success and
// preserving partial output on output truncation or runtime error frames.
func RunAgentTurn(ctx context.Context, opts TurnOptions) (string, error) {
	return runAgentTurn(ctx, opts, runHeadlessAgentTurn)
}

func runAgentTurn(ctx context.Context, opts TurnOptions, headless func(context.Context, TurnOptions) (string, error)) (string, error) {
	if ctx.Err() != nil {
		return "", ErrTurnAborted
	}
	// superwagie has no spawnable CLI: its turn talks to the local GUI app's
	// HTTP service (POST session + SSE), never the headless/ACP branches.
	if opts.AgentName == "superwagie" {
		return RunSuperWagieTurn(ctx, opts.Prompt, opts.Cwd, opts.OnChunk)
	}
	if spec, ok := AcpTurnSpecFor(opts.AgentName); ok {
		prompt := opts.Prompt
		if opts.BehaviorPrompt != "" {
			prompt = opts.BehaviorPrompt + "\n\n---\n\n" + opts.Prompt
		}
		out, err := RunAcpTurn(ctx, AcpTurnOptions{
			ExecPath: opts.ExecPath, Spec: spec, Prompt: prompt, Model: opts.Model,
			Cwd: opts.Cwd, Timeout: opts.Timeout, ResumeSessionID: opts.ResumeSessionID,
			StrictResume: opts.StrictResume,
			FsRestricted: opts.FsRestricted, Env: opts.Env, OnChunk: opts.OnChunk,
			OnReasoningChunk: opts.OnReasoningChunk, OnActivity: opts.OnActivity,
			OnSessionID: opts.OnSessionID, OnPermissionRequest: opts.OnPermissionRequest,
			Logger: func(message string) {
				if opts.Logf != nil {
					opts.Logf("%s", message)
				}
			},
		})
		if err == nil {
			return out, nil
		}
		var startupErr *AcpStartupError
		if errors.As(err, &startupErr) {
			if opts.Logf != nil {
				opts.Logf("%s ACP 不可用，回退 headless：%s\n%s ACP unavailable — falling back to headless: %s",
					spec.Label, err.Error(), spec.Label, err.Error())
			}
			return headless(ctx, opts)
		}
		return "", err
	}
	if opts.AgentName == "opencode" && OpencodeServerEnabled() &&
		len(BuildAgentArgs("opencode", opts.Prompt, opts.Model, opts.SessionKey, &ArgvContext{
			ResumeSessionID: opts.ResumeSessionID, CWD: opts.Cwd, FsRestricted: opts.FsRestricted,
		})) > 0 {
		out, err := runOpenCodeServerTurn(ctx, opts)
		if err == nil {
			return out, nil
		}
		if IsServeStartupFailure(err) {
			if opts.Logf != nil {
				opts.Logf("opencode serve 不可用，回退到 run --format json：%v", err)
			}
			return headless(ctx, opts)
		}
		return "", err
	}
	return headless(ctx, opts)
}

func runHeadlessAgentTurn(ctx context.Context, opts TurnOptions) (string, error) {
	if ctx.Err() != nil {
		return "", ErrTurnAborted
	}
	runCtx := ctx
	cancel := func() {}
	if opts.Timeout > 0 {
		runCtx, cancel = context.WithTimeout(ctx, opts.Timeout)
	}
	defer cancel()

	reasoningCapable := agentstream.AgentSupportsReasoning(opts.AgentName)
	streamJSONMode := opts.OnReasoningChunk != nil || reasoningCapable
	hardLimit := opts.HardOutputBytes
	if hardLimit == 0 {
		if streamJSONMode {
			hardLimit = streamJSONHardBytes
		} else {
			hardLimit = defaultTurnHardBytes
		}
	}
	bufferLimit := opts.MaxOutputBytes
	if bufferLimit <= 0 {
		switch {
		case streamJSONMode:
			bufferLimit = streamJSONBufferBytes
		case EmitsJSONEnvelope(opts.AgentName):
			bufferLimit = envelopeBufferBytes
		default:
			bufferLimit = defaultTurnBufferBytes
		}
	}
	logf := func(format string, args ...interface{}) {
		if opts.Logf != nil {
			opts.Logf(format, args...)
		}
	}

	agentPrompt := opts.Prompt
	if opts.AgentName == "codex" {
		agentPrompt = codexTurnPrompt(opts.Prompt, opts.BehaviorPrompt)
	}
	var strategyArgs []string
	if opts.AgentName != "" {
		strategyArgs = BuildAgentArgs(opts.AgentName, agentPrompt, opts.Model, opts.SessionKey, &ArgvContext{
			ResumeSessionID: opts.ResumeSessionID,
			CWD:             opts.Cwd,
			FsRestricted:    opts.FsRestricted,
		})
	}
	argvMode := len(strategyArgs) > 0
	agentArgs := strategyArgs
	if !argvMode {
		agentArgs = BuildModelArgs(opts.AgentName, opts.Model)
	}
	invocation := BuildSpawnInvocation(opts.ExecPath, agentArgs)
	cmd := exec.Command(invocation.File, invocation.Args...)
	if opts.Cwd != "" {
		cmd.Dir = opts.Cwd
	}
	if env := applyTurnInstructions(opts); env != nil {
		cmd.Env = env
	}
	if attr := hiddenWindowAttr(); attr != nil {
		cmd.SysProcAttr = attr
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return "", err
	}
	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		return "", err
	}
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		return "", err
	}
	if err := cmd.Start(); err != nil {
		return "", err
	}

	// Feed stdin per agent protocol.
	go func() {
		defer stdin.Close()
		if argvMode && opts.AgentName != "dsh" && opts.AgentName != "pi" && opts.AgentName != "omp" {
			return
		}
		if opts.AgentName == "dsh" {
			_, _ = io.WriteString(stdin, dshExecuteLine(opts, time.Now()))
			return
		}
		_, _ = io.WriteString(stdin, agentPrompt)
	}()

	stdoutCh := make(chan commandChunk, 32)
	stderrCh := make(chan commandChunk, 32)
	stopCh := make(chan struct{})
	var stopOnce sync.Once
	stopReading := func() { stopOnce.Do(func() { close(stopCh) }) }
	var readers sync.WaitGroup
	readers.Add(2)
	go func() { defer readers.Done(); readPipeChunks(stdoutPipe, stdoutCh, stopCh) }()
	go func() { defer readers.Done(); readPipeChunks(stderrPipe, stderrCh, stopCh) }()
	waitCh := make(chan error, 1)
	go func() {
		readers.Wait()
		waitCh <- cmd.Wait()
	}()

	reapAfterKill := func() {
		stopReading()
		killProcessTree(cmd)
		select {
		case <-waitCh:
		case <-time.After(2 * time.Second):
		}
	}
	turnAbortErr := func() error {
		if opts.Timeout > 0 && errors.Is(runCtx.Err(), context.DeadlineExceeded) {
			return fmt.Errorf("agent turn timeout after %dms", opts.Timeout.Milliseconds())
		}
		return ErrTurnAborted
	}

	var rawChunks [][]byte
	bufferedBytes := 0
	capped := false
	totalBytes := int64(0)
	stderr := ""
	streamedText := ""
	apiErrorText := ""
	lineBuf := ""
	pendingUTF8 := []byte{}
	partSent := map[string]int{}
	lastToolID := ""
	textAfterLastTool := false
	var tracker *activity.Tracker
	if opts.OnActivity != nil {
		tracker = activity.NewTracker()
	}
	emitActivity := func() {
		if tracker == nil || opts.OnActivity == nil {
			return
		}
		opts.OnActivity(tracker.Snapshot())
	}
	finishActivity := func() {
		if tracker != nil && tracker.Finish() {
			emitActivity()
		}
	}
	lastSessionID := ""
	if stores.IsSessionID(opts.ResumeSessionID) {
		lastSessionID = opts.ResumeSessionID
	}
	streamRawStdout := !EmitsJSONEnvelope(opts.AgentName)
	streamJSONReads := reasoningCapable && argvMode

	pushText := func(delta string) {
		if delta == "" {
			return
		}
		streamedText += delta
		textAfterLastTool = true
		if opts.OnChunk != nil {
			opts.OnChunk(delta)
		}
	}
	deliverReasoning := func(delta string) {
		if delta == "" {
			return
		}
		if opts.OnReasoningChunk != nil {
			opts.OnReasoningChunk(delta)
		}
	}
	emitPart := func(kind, partID, full string) {
		key := kind + ":" + partID
		prev := partSent[key]
		cur := jsLen(full)
		if cur <= prev {
			return
		}
		partSent[key] = cur
		suffix := jsSlice(full, prev)
		if kind == "reasoning" {
			deliverReasoning(suffix)
		} else {
			pushText(suffix)
		}
	}
	captureSessionID := func(line string) {
		if opts.OnSessionID == nil {
			return
		}
		if id, ok := agentstream.ExtractSessionID(line); ok && id != lastSessionID {
			lastSessionID = id
			opts.OnSessionID(id)
		}
	}
	emitStreamJSON := func(line string) {
		captureSessionID(line)
		if tracker != nil && tracker.Push(line) {
			emitActivity()
			snapshot := tracker.Snapshot()
			if len(snapshot) > 0 {
				newest := snapshot[len(snapshot)-1]
				if newest.ID != lastToolID {
					lastToolID = newest.ID
					textAfterLastTool = false
				}
			}
		}
		delta := agentstream.ParseStreamJSONLine(line)
		if delta == nil {
			return
		}
		if delta.ErrorText != "" {
			runes := []rune(delta.ErrorText)
			if len(runes) > 4000 {
				runes = runes[:4000]
			}
			apiErrorText = string(runes)
			return
		}
		if delta.Replace && delta.PartID != "" {
			if delta.Reasoning != "" {
				emitPart("reasoning", delta.PartID, delta.Reasoning)
			}
			if delta.Text != "" {
				emitPart("text", delta.PartID, delta.Text)
			}
			return
		}
		if delta.Text != "" && agentstream.IsTextSnapshotLine(line) {
			if delta.Text == streamedText {
				return
			}
			if streamedText != "" && strings.HasPrefix(delta.Text, streamedText) {
				pushText(jsSlice(delta.Text, jsLen(streamedText)))
				return
			}
			if streamedText != "" && strings.HasPrefix(streamedText, delta.Text) {
				return
			}
			pushText(delta.Text)
			return
		}
		if delta.Reasoning != "" {
			deliverReasoning(delta.Reasoning)
		}
		if delta.Text != "" {
			pushText(delta.Text)
		}
	}

	for stdoutCh != nil || stderrCh != nil {
		select {
		case <-runCtx.Done():
			reapAfterKill()
			return "", turnAbortErr()
		case chunk, ok := <-stdoutCh:
			if !ok {
				stdoutCh = nil
				continue
			}
			if chunk.err != nil || len(chunk.data) == 0 {
				continue
			}
			totalBytes += int64(len(chunk.data))
			if hardLimit > 0 && totalBytes > hardLimit {
				reapAfterKill()
				finishActivity()
				stdout := joinChunks(rawChunks)
				return "", &TurnIncompleteError{
					Code:        TurnOutputTruncatedCode,
					PartialText: agentstream.HardStopPartialText(streamedText, stdout, streamJSONReads),
					Message:     fmt.Sprintf("agent stdout exceeded %d bytes", hardLimit),
				}
			}
			if !capped {
				room := bufferLimit - bufferedBytes
				if len(chunk.data) <= room {
					copied := append([]byte(nil), chunk.data...)
					rawChunks = append(rawChunks, copied)
					bufferedBytes += len(copied)
				} else {
					if room > 0 {
						tail := agentstream.TrimIncompleteUTF8Tail(chunk.data[:room])
						if len(tail) > 0 {
							rawChunks = append(rawChunks, append([]byte(nil), tail...))
							bufferedBytes += len(tail)
						}
					}
					capped = true
					logf("agent stdout exceeded %d bytes; raw buffer capped (turn keeps parsing)", bufferLimit)
				}
			}
			delta, pending := splitUTF8Complete(pendingUTF8, chunk.data)
			pendingUTF8 = pending
			if streamJSONReads {
				lineBuf += delta
				for {
					nl := strings.IndexByte(lineBuf, '\n')
					if nl < 0 {
						break
					}
					line := lineBuf[:nl]
					lineBuf = lineBuf[nl+1:]
					emitStreamJSON(line)
				}
			} else if delta != "" && streamRawStdout {
				pushText(delta)
			}
		case chunk, ok := <-stderrCh:
			if !ok {
				stderrCh = nil
				continue
			}
			if chunk.err != nil || len(chunk.data) == 0 {
				continue
			}
			stderr = trimRuneTail(stderr+string(chunk.data), 2000)
		}
	}

	var waitErr error
	select {
	case waitErr = <-waitCh:
	case <-runCtx.Done():
		reapAfterKill()
		return "", turnAbortErr()
	}
	stdout := joinChunks(rawChunks)
	if waitErr != nil {
		finishActivity()
		code := -1
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) && exitErr.ProcessState != nil {
			code = exitErr.ProcessState.ExitCode()
		}
		tail := jsTail(stdout, 800)
		msg := fmt.Sprintf("agent exited with code %d: ", code)
		if apiErrorText != "" {
			msg += apiErrorText + "\n"
		}
		msg += stderr
		if tail != "" {
			msg += "\n[stdout tail]\n" + tail
		}
		return "", errors.New(msg)
	}
	if streamJSONReads {
		if pendingUTF8 != nil {
			lineBuf += string(pendingUTF8)
			pendingUTF8 = nil
		}
		emitStreamJSON(lineBuf)
		finishActivity()
		if apiErrorText != "" {
			return "", &TurnIncompleteError{
				Code:        ClassifyTurnError(apiErrorText),
				PartialText: strings.TrimSpace(streamedText),
				Message:     apiErrorText,
			}
		}
		steps := []activity.Step{}
		if tracker != nil {
			steps = tracker.Snapshot()
		}
		if len(steps) > 0 {
			lastStep := steps[len(steps)-1]
			if lastStep.Status == activity.StatusFailed && !textAfterLastTool {
				failedCmd := clipRunes(strings.Join(strings.Fields(lastStep.Detail), " "), 120)
				failedOut := clipRunes(strings.Join(strings.Fields(lastStep.OutputDetail), " "), 160)
				message := "turn ended on a failed " + lastStep.Label + " with no follow-up text"
				if failedCmd != "" {
					message += " [cmd: " + failedCmd + "]"
				}
				if failedOut != "" {
					message += " [output: " + failedOut + "]"
				}
				return "", &TurnIncompleteError{
					Code:        TurnAgentIncompleteCode,
					PartialText: streamedText,
					Message:     message,
					FailedStep: &TurnFailedStep{
						Label: lastStep.Label, Command: failedCmd, Output: failedOut,
					},
				}
			}
		}
		extracted, ok := agentstream.ExtractStreamJSONFinalText(stdout)
		if capped {
			return streamedText, nil
		}
		if ok {
			return extracted, nil
		}
		if agentstream.HardStopPartialText("", stdout, true) == "" {
			return "", nil
		}
		return stdout, nil
	}
	if EmitsJSONEnvelope(opts.AgentName) {
		if capped {
			finishActivity()
			return "", &TurnIncompleteError{
				Code:    TurnOutputTruncatedCode,
				Message: fmt.Sprintf("%s envelope exceeded %d bytes", opts.AgentName, bufferLimit),
			}
		}
		details := ExtractOpenclawEnvelopeDetails(stdout)
		if details.Reasoning != "" {
			deliverReasoning(details.Reasoning)
		}
		if len(details.Tools) > 0 && opts.OnActivity != nil {
			steps := make([]activity.Step, 0, len(details.Tools))
			for _, tool := range details.Tools {
				kind, label := activity.ClassifyTool(tool.Name)
				step := activity.Step{
					ID: "oc-" + tool.Name, Kind: kind, Label: label,
					Status: activity.StatusDone,
				}
				if tool.Calls > 1 {
					step.Detail = fmt.Sprintf("共 %d 次", tool.Calls)
				}
				if tool.Failures > 0 && tool.Failures >= tool.Calls {
					step.Status = activity.StatusFailed
				}
				steps = append(steps, step)
			}
			opts.OnActivity(steps)
		}
		health := OpenclawHealth(stdout)
		if health.Incomplete {
			finishActivity()
			detail := health.Detail
			if detail == "" {
				detail = "unknown"
			}
			return "", &TurnIncompleteError{
				Code:        TurnAgentIncompleteCode,
				PartialText: ExtractOpenclawReply(stdout),
				Message:     "openclaw turn did not finish: " + detail,
			}
		}
	}
	switch opts.AgentName {
	case "openclaw":
		return ExtractOpenclawReply(stdout), nil
	case "qwenpaw":
		return ExtractQwenpawReply(stdout), nil
	case "codearts":
		return NormalizeCodeartsOutput(stdout), nil
	default:
		return stdout, nil
	}
}

func clipRunes(text string, max int) string {
	runes := []rune(text)
	if len(runes) <= max {
		return text
	}
	return string(runes[:max])
}

func jsTail(text string, max int) string {
	units := utf16.Encode([]rune(text))
	if len(units) <= max {
		return text
	}
	return string(utf16.Decode(units[len(units)-max:]))
}
