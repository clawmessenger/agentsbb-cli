package agentrun

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/activity"
)

func TestACPPureHelpers(t *testing.T) {
	if got := AcpTurnModelID("kiro/foo", "kiro"); got != "foo" {
		t.Fatalf("model id = %q", got)
	}
	if got := AcpTurnModelID("kiro/foo", "other"); got != "kiro/foo" {
		t.Fatalf("unmatched model id = %q", got)
	}
	if got := AcpTurnModelCandidates("kiro/foo", "kiro"); len(got) != 2 || got[0] != "foo" || got[1] != "kiro/foo" {
		t.Fatalf("candidates = %v", got)
	}
	if got := AcpTurnModelCandidates("foo", "kiro"); len(got) != 1 || got[0] != "foo" {
		t.Fatalf("single candidate = %v", got)
	}

	updates := []struct {
		update map[string]interface{}
		want   AcpUpdateType
	}{
		{map[string]interface{}{"sessionUpdate": "agent_message_chunk"}, AcpUpdateAgentMessageChunk},
		{map[string]interface{}{"sessionUpdate": "agent-thought-chunk"}, AcpUpdateAgentThoughtChunk},
		{map[string]interface{}{"type": "TOOL_CALL"}, AcpUpdateToolCall},
		{map[string]interface{}{"sessionUpdate": "tool_call_update"}, AcpUpdateToolCallUpdate},
		{map[string]interface{}{"sessionUpdate": "usage_update"}, AcpUpdateUsage},
		{map[string]interface{}{"sessionUpdate": "turn_end"}, AcpUpdateTurnEnd},
		{map[string]interface{}{"sessionUpdate": "something_else"}, AcpUpdateUnknown},
	}
	for _, tc := range updates {
		if got := NormalizeACPUpdateType(tc.update); got != tc.want {
			t.Fatalf("normalize %+v = %q, want %q", tc.update, got, tc.want)
		}
	}

	if got := ACPChunkText(map[string]interface{}{"content": "raw"}); got != "raw" {
		t.Fatalf("string chunk = %q", got)
	}
	if got := ACPChunkText(map[string]interface{}{"content": map[string]interface{}{"text": "one"}}); got != "one" {
		t.Fatalf("object chunk = %q", got)
	}
	if got := ACPChunkText(map[string]interface{}{"content": []interface{}{
		map[string]interface{}{"text": "a"}, map[string]interface{}{"text": ""}, map[string]interface{}{"text": "b"}, "skip",
	}}); got != "ab" {
		t.Fatalf("array chunk = %q", got)
	}
	if got := ACPChunkText(map[string]interface{}{}); got != "" {
		t.Fatalf("missing chunk = %q", got)
	}

	permissionParams := func(options ...map[string]interface{}) map[string]interface{} {
		list := make([]interface{}, len(options))
		for i, option := range options {
			list[i] = option
		}
		return map[string]interface{}{"options": list}
	}
	opt := func(id, kind string) map[string]interface{} {
		return map[string]interface{}{"optionId": id, "kind": kind}
	}
	if got := SelectACPPermissionOption(permissionParams(
		opt("allow_once", "allow_once"), opt("allow_always", "allow_always"), opt("reject_once", "reject_once"),
	), false); got == nil || got.OptionID != "allow_always" || !got.Grant {
		t.Fatalf("always should win: %+v", got)
	}
	if got := SelectACPPermissionOption(permissionParams(
		opt("approve_for_session", "allow_once"), opt("allow_once", "allow_once"),
	), false); got == nil || got.OptionID != "approve_for_session" || !got.Grant {
		t.Fatalf("session-scoped option should win: %+v", got)
	}
	if got := SelectACPPermissionOption(permissionParams(
		opt("allow_once", "allow_once"), opt("reject_once", "reject_once"),
	), false); got == nil || got.OptionID != "allow_once" || !got.Grant {
		t.Fatalf("allow_once should be picked: %+v", got)
	}
	if got := SelectACPPermissionOption(permissionParams(
		opt("allow_once", "allow_once"), opt("reject_once", "reject_once"),
	), true); got == nil || got.OptionID != "reject_once" || got.Grant {
		t.Fatalf("fsRestricted should pick reject_once: %+v", got)
	}
	if got := SelectACPPermissionOption(permissionParams(opt("other", "other")), false); got != nil {
		t.Fatalf("no selectable option = %+v", got)
	}
	if got := SelectACPPermissionOption(permissionParams(opt("allow_once", "allow_once")), true); got != nil {
		t.Fatalf("fsRestricted without reject option = %+v", got)
	}

	authMethods := ACPAuthMethods(map[string]interface{}{"authMethods": []interface{}{
		map[string]interface{}{"id": "xai.api_key"}, map[string]interface{}{"id": " cached_token "}, map[string]interface{}{}, "skip",
	}})
	if len(authMethods) != 2 || authMethods[0] != "xai.api_key" || authMethods[1] != "cached_token" {
		t.Fatalf("auth methods = %v", authMethods)
	}
	if got, ok := SelectGrokAuthMethod([]string{"xai.api_key", "cached_token"}, true); !ok || got != "xai.api_key" {
		t.Fatalf("grok auth = %q %v", got, ok)
	}
	if got, ok := SelectGrokAuthMethod([]string{"xai.api_key", "cached_token"}, false); !ok || got != "cached_token" {
		t.Fatalf("grok cached auth = %q %v", got, ok)
	}
	if _, ok := SelectGrokAuthMethod([]string{"xai.api_key"}, false); ok {
		t.Fatal("grok api key without key env should not select")
	}

	var tracker acpDeliverableTracker
	tracker.pushText("旁白")
	tracker.markToolCall()
	tracker.pushText("答案")
	answer, full := tracker.result()
	if answer != "答案" || full != "旁白答案" {
		t.Fatalf("deliverable = %q / %q", answer, full)
	}
	tracker.markToolCall()
	tracker.pushText("   ")
	answer, _ = tracker.result()
	if answer != "答案" {
		t.Fatalf("deliverable fallback = %q", answer)
	}
}

func TestACPTurnProviderSpecs(t *testing.T) {
	for name, want := range map[string]struct {
		resume string
		label  string
		args   []string
	}{
		"kiro-cli":   {"load", "Kiro CLI", []string{"acp"}},
		"qodercli":   {"resume", "Qoder CLI", []string{"--yolo", "--acp"}},
		"qoderclicn": {"resume", "Qoder CN CLI", []string{"--yolo", "--acp"}},
		"traecli":    {"load", "TRAE CLI", []string{"acp", "serve", "--yolo"}},
		"dim":        {"load", "Dim Code", []string{"acp"}},
		"reasonix":   {"resume", "Reasonix", reasonixACPArgs},
	} {
		spec, ok := AcpTurnSpecFor(name)
		if !ok || spec.Resume != want.resume || spec.Label != want.label || strings.Join(spec.Args, " ") != strings.Join(want.args, " ") {
			t.Fatalf("spec %s = %+v ok=%v", name, spec, ok)
		}
	}
	if dim, _ := AcpTurnSpecFor("dim"); len(dim.SetConfig) != 2 || dim.SetConfig[0].ID != "permission" || dim.SetConfig[1].ID != "mode" {
		t.Fatalf("dim setConfig = %+v", dim.SetConfig)
	}
	if _, ok := AcpTurnSpecFor("claude"); ok {
		t.Fatal("claude should not use ACP turn")
	}
}

func acpTestSpec(t *testing.T, mode string) (AcpTurnSpec, string) {
	t.Helper()
	record := t.TempDir() + string(os.PathSeparator) + "acp-record.txt"
	spec := AcpTurnSpec{
		Args:             []string{"-test.run=^TestACPHelperProcess$"},
		Env:              map[string]string{"AGENTSBB_ACP_HELPER": mode, "AGENTSBB_ACP_RECORD": record},
		ProviderFallback: "test", Resume: "load", Label: "Test Agent",
	}
	return spec, record
}

func acpTestExecutable(t *testing.T) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return exe
}

func readACPRecord(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read record: %v", err)
	}
	return string(data)
}

func TestRunAcpTurnHappyPathActivityAndSession(t *testing.T) {
	spec, record := acpTestSpec(t, "happy")
	var chunks, reasoning []string
	var activitySteps []activity.Step
	var sessionIDs []string
	out, err := RunAcpTurn(context.Background(), AcpTurnOptions{
		ExecPath: acpTestExecutable(t), Spec: spec, Prompt: "hi", Timeout: 5 * time.Second,
		OnChunk:          func(chunk string) { chunks = append(chunks, chunk) },
		OnReasoningChunk: func(chunk string) { reasoning = append(reasoning, chunk) },
		OnActivity:       func(steps []activity.Step) { activitySteps = append([]activity.Step(nil), steps...) },
		OnSessionID:      func(id string) { sessionIDs = append(sessionIDs, id) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if out != "最终答案" {
		t.Fatalf("output = %q", out)
	}
	if strings.Join(chunks, "") != "旁白最终答案" {
		t.Fatalf("chunks = %v", chunks)
	}
	if strings.Join(reasoning, "") != "思考" {
		t.Fatalf("reasoning = %v", reasoning)
	}
	if len(sessionIDs) != 1 || sessionIDs[0] != "sess-1" {
		t.Fatalf("session IDs = %v", sessionIDs)
	}
	var toolStep *activity.Step
	for i := range activitySteps {
		if activitySteps[i].ID == "call-1" {
			toolStep = &activitySteps[i]
		}
	}
	if toolStep == nil || toolStep.Status != activity.StatusDone || toolStep.OutputDetail != "ok" {
		t.Fatalf("activity = %+v", activitySteps)
	}
	recordText := readACPRecord(t, record)
	if !strings.Contains(recordText, "prompt:hi") || !strings.Contains(recordText, "close") {
		t.Fatalf("record = %q", recordText)
	}
}

func TestRunAcpTurnQuietWindowAndModelFallback(t *testing.T) {
	spec, _ := acpTestSpec(t, "quiet")
	var chunks []string
	out, err := RunAcpTurn(context.Background(), AcpTurnOptions{
		ExecPath: acpTestExecutable(t), Spec: spec, Prompt: "hi", Timeout: 5 * time.Second,
		OnChunk: func(chunk string) { chunks = append(chunks, chunk) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if out != "firstlate" || strings.Join(chunks, "") != "firstlate" {
		t.Fatalf("quiet output=%q chunks=%v", out, chunks)
	}

	fallbackSpec, record := acpTestSpec(t, "model_fallback")
	fallbackSpec.ProviderFallback = "kiro"
	out, err = RunAcpTurn(context.Background(), AcpTurnOptions{
		ExecPath: acpTestExecutable(t), Spec: fallbackSpec, Prompt: "hi", Model: "kiro/small", Timeout: 5 * time.Second,
	})
	if err != nil || out != "模型成功" {
		t.Fatalf("fallback output=%q err=%v", out, err)
	}
	recordText := readACPRecord(t, record)
	if !strings.Contains(recordText, "model:small") || !strings.Contains(recordText, "model:kiro/small") {
		t.Fatalf("model attempts record = %q", recordText)
	}

	failSpec, failRecord := acpTestSpec(t, "model_fail")
	failSpec.ProviderFallback = "kiro"
	_, err = RunAcpTurn(context.Background(), AcpTurnOptions{
		ExecPath: acpTestExecutable(t), Spec: failSpec, Prompt: "hi", Model: "kiro/small", Timeout: 5 * time.Second,
	})
	if err == nil || !strings.Contains(err.Error(), "无法切换到模型 kiro/small") ||
		!strings.Contains(err.Error(), "could not switch to model kiro/small") {
		t.Fatalf("model fail err = %v", err)
	}
	var startup *AcpStartupError
	if errors.As(err, &startup) {
		t.Fatalf("model failure must not be a startup error: %v", err)
	}
	if !strings.Contains(readACPRecord(t, failRecord), "model:small") {
		t.Fatal("first candidate not attempted")
	}
}

func TestRunAcpTurnSetConfigAndResume(t *testing.T) {
	spec, record := acpTestSpec(t, "happy")
	dim, _ := AcpTurnSpecFor("dim")
	dim.Args = spec.Args
	dim.Env = spec.Env
	var sessionID string
	if _, err := RunAcpTurn(context.Background(), AcpTurnOptions{
		ExecPath: acpTestExecutable(t), Spec: dim, Prompt: "hi", Timeout: 5 * time.Second,
		OnSessionID: func(id string) { sessionID = id },
	}); err != nil {
		t.Fatal(err)
	}
	if sessionID != "sess-1" {
		t.Fatalf("session = %q", sessionID)
	}
	recordText := readACPRecord(t, record)
	if !strings.Contains(recordText, "config:permission=full-access") || !strings.Contains(recordText, "config:mode=agent") {
		t.Fatalf("config record = %q", recordText)
	}

	resumeSpec, resumeRecord := acpTestSpec(t, "resume_ok")
	resumeSpec.Resume = "load"
	var resumedID string
	if _, err := RunAcpTurn(context.Background(), AcpTurnOptions{
		ExecPath: acpTestExecutable(t), Spec: resumeSpec, Prompt: "hi", ResumeSessionID: "old-session", Timeout: 5 * time.Second,
		OnSessionID: func(id string) { resumedID = id },
	}); err != nil {
		t.Fatal(err)
	}
	if resumedID != "resumed-session" || !strings.Contains(readACPRecord(t, resumeRecord), "resume:old-session") {
		t.Fatalf("resume id=%q record=%q", resumedID, readACPRecord(t, resumeRecord))
	}

	hardFailSpec, hardFailRecord := acpTestSpec(t, "resume_hard_fail")
	var fallbackID string
	if _, err := RunAcpTurn(context.Background(), AcpTurnOptions{
		ExecPath: acpTestExecutable(t), Spec: hardFailSpec, Prompt: "hi", ResumeSessionID: "old-session", Timeout: 5 * time.Second,
		OnSessionID: func(id string) { fallbackID = id },
	}); err != nil {
		t.Fatal(err)
	}
	recordText = readACPRecord(t, hardFailRecord)
	if fallbackID != "new-after-fail" || !strings.Contains(recordText, "resume:old-session") || !strings.Contains(recordText, "new") {
		t.Fatalf("resume fallback id=%q record=%q", fallbackID, recordText)
	}
}

func TestRunAcpTurnPermissionFlows(t *testing.T) {
	spec, _ := acpTestSpec(t, "permission")
	var seen AcpPermissionRequest
	var grantedOption string
	out, err := RunAcpTurn(context.Background(), AcpTurnOptions{
		ExecPath: acpTestExecutable(t), Spec: spec, Prompt: "hi", Timeout: 5 * time.Second,
		OnPermissionRequest: func(req AcpPermissionRequest) {
			seen = req
			req.ReplyOptionID("allow_once")
			grantedOption = "allow_once"
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if out != "已允许" || seen.ID != "100" || seen.Permission != "删除文件" || len(seen.Choices) != 2 ||
		seen.Choices[0].Label != "允许一次" || seen.Choices[1].Label != "拒绝" {
		t.Fatalf("permission request = %+v out=%q", seen, out)
	}
	if grantedOption != "allow_once" {
		t.Fatal("reply not sent")
	}

	userReject, err := RunAcpTurn(context.Background(), AcpTurnOptions{
		ExecPath: acpTestExecutable(t), Spec: spec, Prompt: "hi", Timeout: 5 * time.Second,
		OnPermissionRequest: func(req AcpPermissionRequest) { req.Reject() },
	})
	if err != nil || !strings.Contains(userReject, "permission request rejected by user") {
		t.Fatalf("user reject out=%q err=%v", userReject, err)
	}

	callbackCalled := false
	restricted, err := RunAcpTurn(context.Background(), AcpTurnOptions{
		ExecPath: acpTestExecutable(t), Spec: spec, Prompt: "hi", Timeout: 5 * time.Second, FsRestricted: true,
		OnPermissionRequest: func(req AcpPermissionRequest) { callbackCalled = true },
	})
	if err != nil || restricted != "已拒绝" || callbackCalled {
		t.Fatalf("fsRestricted callback=%v out=%q err=%v", callbackCalled, restricted, err)
	}

	auto, err := RunAcpTurn(context.Background(), AcpTurnOptions{
		ExecPath: acpTestExecutable(t), Spec: spec, Prompt: "hi", Timeout: 5 * time.Second,
	})
	if err != nil || auto != "已允许" {
		t.Fatalf("auto approve out=%q err=%v", auto, err)
	}
	autoRestricted, err := RunAcpTurn(context.Background(), AcpTurnOptions{
		ExecPath: acpTestExecutable(t), Spec: spec, Prompt: "hi", Timeout: 5 * time.Second, FsRestricted: true,
	})
	if err != nil || autoRestricted != "已拒绝" {
		t.Fatalf("auto restricted out=%q err=%v", autoRestricted, err)
	}
}

func TestRunAcpTurnFailureClassification(t *testing.T) {
	assertStartup := func(t *testing.T, mode, want string) {
		t.Helper()
		spec, _ := acpTestSpec(t, mode)
		if mode == "config_fail" {
			spec.SetConfig = []AcpConfigOption{{ID: "permission", Value: "full-access"}}
		}
		_, err := RunAcpTurn(context.Background(), AcpTurnOptions{
			ExecPath: acpTestExecutable(t), Spec: spec, Prompt: "hi", Timeout: 5 * time.Second,
		})
		var startup *AcpStartupError
		if !errors.As(err, &startup) || !strings.Contains(err.Error(), want) {
			t.Fatalf("mode %s err=%v want=%q", mode, err, want)
		}
	}
	assertStartup(t, "init_error", "initialize failed (-32603): boot failed (data: detail-x)")
	assertStartup(t, "exit_before_init", "process exited with code 3: early")
	assertStartup(t, "no_session_id", "the ACP session was created without a sessionId")
	assertStartup(t, "config_fail", "session/set_config_option failed (-32603): config rejected")

	failCases := []struct {
		mode string
		want string
	}{
		{"prompt_cancel", "prompt cancelled"},
		{"exit_after_prompt", "process exited with code 2: boom"},
	}
	for _, tc := range failCases {
		spec, _ := acpTestSpec(t, tc.mode)
		_, err := RunAcpTurn(context.Background(), AcpTurnOptions{
			ExecPath: acpTestExecutable(t), Spec: spec, Prompt: "hi", Timeout: 5 * time.Second,
		})
		var startup *AcpStartupError
		if err == nil || errors.As(err, &startup) || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("mode %s err=%v want=%q", tc.mode, err, tc.want)
		}
	}
}

func TestRunAcpTurnTimeoutAndCancellation(t *testing.T) {
	spec, _ := acpTestSpec(t, "hang")
	_, err := RunAcpTurn(context.Background(), AcpTurnOptions{
		ExecPath: acpTestExecutable(t), Spec: spec, Prompt: "hi", Timeout: 100 * time.Millisecond,
	})
	if err == nil || !strings.Contains(err.Error(), "agent turn timeout after 100ms") {
		t.Fatalf("timeout err = %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	resultCh := make(chan error, 1)
	go func() {
		_, runErr := RunAcpTurn(ctx, AcpTurnOptions{
			ExecPath: acpTestExecutable(t), Spec: spec, Prompt: "hi", Timeout: 5 * time.Second,
		})
		resultCh <- runErr
	}()
	time.Sleep(80 * time.Millisecond)
	cancel()
	if err := <-resultCh; err == nil || !strings.Contains(err.Error(), "agent turn aborted") {
		t.Fatalf("cancel err = %v", err)
	}
}

func TestRunAgentTurnACPBehaviorPromptAndFallback(t *testing.T) {
	original, had := acpTurnProviders["kiro-cli"]
	defer func() {
		if had {
			acpTurnProviders["kiro-cli"] = original
		} else {
			delete(acpTurnProviders, "kiro-cli")
		}
	}()
	spec, record := acpTestSpec(t, "happy")
	spec.Label = "Kiro CLI"
	acpTurnProviders["kiro-cli"] = spec
	out, err := runAgentTurn(context.Background(), TurnOptions{
		ExecPath: acpTestExecutable(t), AgentName: "kiro-cli", Prompt: "用户问题", BehaviorPrompt: "用户规则", Timeout: 5 * time.Second,
	}, func(context.Context, TurnOptions) (string, error) {
		t.Fatal("headless fallback should not run on ACP success")
		return "", nil
	})
	if err != nil || out != "最终答案" {
		t.Fatalf("acp run out=%q err=%v", out, err)
	}
	if !strings.Contains(readACPRecord(t, record), "prompt:用户规则\n\n---\n\n用户问题") {
		t.Fatalf("prompt prefix record = %q", readACPRecord(t, record))
	}

	failSpec, _ := acpTestSpec(t, "init_error")
	failSpec.Label = "Kiro CLI"
	acpTurnProviders["kiro-cli"] = failSpec
	var fallbackOpts TurnOptions
	out, err = runAgentTurn(context.Background(), TurnOptions{
		ExecPath: acpTestExecutable(t), AgentName: "kiro-cli", Prompt: "用户问题", BehaviorPrompt: "用户规则",
	}, func(_ context.Context, opts TurnOptions) (string, error) {
		fallbackOpts = opts
		return "headless ok", nil
	})
	if err != nil || out != "headless ok" || fallbackOpts.Prompt != "用户问题" || fallbackOpts.BehaviorPrompt != "用户规则" {
		t.Fatalf("fallback out=%q err=%v opts=%+v", out, err, fallbackOpts)
	}
}

// TestACPHelperProcess is re-executed as a fake ACP server process.
func TestACPHelperProcess(t *testing.T) {
	mode := os.Getenv("AGENTSBB_ACP_HELPER")
	if mode == "" {
		return
	}
	os.Exit(acpHelperMain(mode))
}

func acpHelperMain(mode string) int {
	var writeMu sync.Mutex
	record := func(line string) {
		path := os.Getenv("AGENTSBB_ACP_RECORD")
		if path == "" {
			return
		}
		file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
		if err != nil {
			return
		}
		_, _ = file.WriteString(line + "\n")
		_ = file.Close()
	}
	write := func(payload map[string]interface{}) {
		data, _ := json.Marshal(payload)
		writeMu.Lock()
		_, _ = os.Stdout.Write(append(data, '\n'))
		writeMu.Unlock()
	}
	respond := func(id interface{}, result interface{}) {
		write(map[string]interface{}{"jsonrpc": "2.0", "id": id, "result": result})
	}
	respondError := func(id interface{}, code int, message string, data interface{}) {
		errObj := map[string]interface{}{"code": code, "message": message}
		if data != nil {
			errObj["data"] = data
		}
		write(map[string]interface{}{"jsonrpc": "2.0", "id": id, "error": errObj})
	}
	notify := func(update map[string]interface{}) {
		write(map[string]interface{}{
			"jsonrpc": "2.0", "method": "session/update",
			"params": map[string]interface{}{"sessionId": "sess-1", "update": update},
		})
	}
	record("started")
	if mode == "exit_before_init" {
		_, _ = fmt.Fprintln(os.Stderr, "early")
		return 3
	}
	scanner := bufio.NewScanner(os.Stdin)
	var pendingPromptID interface{}
	pendingPermission := false
	resumeAttempted := false
	authenticated := false
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var msg map[string]interface{}
		if json.Unmarshal([]byte(line), &msg) != nil {
			continue
		}
		method, _ := msg["method"].(string)
		id := msg["id"]
		params, _ := msg["params"].(map[string]interface{})
		if method == "" {
			if pendingPermission && fmt.Sprint(id) == "100" {
				pendingPermission = false
				text := ""
				if errObj, ok := msg["error"].(map[string]interface{}); ok {
					message, _ := errObj["message"].(string)
					text = "错误:" + message
				} else if result, ok := msg["result"].(map[string]interface{}); ok {
					if outcome, ok := result["outcome"].(map[string]interface{}); ok {
						optionID, _ := outcome["optionId"].(string)
						switch optionID {
						case "allow_once":
							text = "已允许"
						case "reject_once":
							text = "已拒绝"
						default:
							text = "其他:" + optionID
						}
					}
				}
				notify(map[string]interface{}{"sessionUpdate": "agent_message_chunk", "content": map[string]interface{}{"type": "text", "text": text}})
				if pendingPromptID != nil {
					respond(pendingPromptID, map[string]interface{}{"stopReason": "end_turn"})
					pendingPromptID = nil
				}
			}
			continue
		}
		switch method {
		case "initialize":
			if mode == "hang" {
				continue
			}
			if mode == "init_error" {
				respondError(id, -32603, "boot failed", map[string]interface{}{"details": "detail-x"})
				continue
			}
			respond(id, map[string]interface{}{"protocolVersion": 1, "authMethods": []interface{}{}})
		case "authenticate":
			authenticated = true
			methodID, _ := params["methodId"].(string)
			record("auth:" + methodID)
			respond(id, map[string]interface{}{})
		case "session/load", "session/resume":
			resumeAttempted = true
			sessionID, _ := params["sessionId"].(string)
			record("resume:" + sessionID)
			if mode == "resume_hard_fail" {
				respondError(id, -32603, "session not found", nil)
				continue
			}
			respond(id, map[string]interface{}{"sessionId": "resumed-session"})
		case "session/new":
			_ = resumeAttempted
			_ = authenticated
			record("new")
			if mode == "no_session_id" {
				respond(id, map[string]interface{}{})
				continue
			}
			if mode == "resume_hard_fail" {
				respond(id, map[string]interface{}{"sessionId": "new-after-fail"})
				continue
			}
			respond(id, map[string]interface{}{"sessionId": "sess-1"})
		case "session/set_config_option":
			configID, _ := params["configId"].(string)
			value, _ := params["value"].(string)
			record("config:" + configID + "=" + value)
			if mode == "config_fail" {
				respondError(id, -32603, "config rejected", nil)
				continue
			}
			respond(id, map[string]interface{}{})
		case "session/set_model":
			modelID, _ := params["modelId"].(string)
			record("model:" + modelID)
			if mode == "model_fail" || (mode == "model_fallback" && modelID != "kiro/small") {
				respondError(id, -32603, "model not found", nil)
				continue
			}
			respond(id, map[string]interface{}{})
		case "session/close":
			record("close")
			respond(id, map[string]interface{}{})
		case "session/prompt":
			if mode == "exit_after_prompt" {
				_, _ = fmt.Fprintln(os.Stderr, "boom")
				return 2
			}
			if mode == "model_fallback" || mode == "model_fail" {
				notify(map[string]interface{}{"sessionUpdate": "agent_message_chunk", "content": "模型成功"})
				respond(id, map[string]interface{}{"stopReason": "end_turn"})
				continue
			}
			switch mode {
			case "quiet":
				notify(map[string]interface{}{"sessionUpdate": "agent_message_chunk", "content": "first"})
				respond(id, map[string]interface{}{"stopReason": "end_turn"})
				go func() {
					time.Sleep(30 * time.Millisecond)
					notify(map[string]interface{}{"sessionUpdate": "agent_message_chunk", "content": "late"})
				}()
			case "permission":
				pendingPromptID = id
				pendingPermission = true
				write(map[string]interface{}{
					"jsonrpc": "2.0", "id": 100, "method": "session/request_permission",
					"params": map[string]interface{}{
						"sessionId": "sess-1",
						"toolCall":  map[string]interface{}{"title": "删除文件"},
						"options": []interface{}{
							map[string]interface{}{"optionId": "allow_once", "kind": "allow_once"},
							map[string]interface{}{"optionId": "reject_once", "kind": "reject_once"},
						},
					},
				})
			case "prompt_cancel":
				respond(id, map[string]interface{}{"stopReason": "cancelled"})
			default:
				record("prompt:" + acpFirstPromptText(params))
				notify(map[string]interface{}{"sessionUpdate": "agent_thought_chunk", "content": map[string]interface{}{"type": "text", "text": "思考"}})
				notify(map[string]interface{}{"sessionUpdate": "agent_message_chunk", "content": []interface{}{
					map[string]interface{}{"type": "text", "text": "旁白"},
				}})
				notify(map[string]interface{}{
					"sessionUpdate": "tool_call", "toolCallId": "call-1", "kind": "execute",
					"rawInput": map[string]interface{}{"command": "ls"},
				})
				notify(map[string]interface{}{
					"sessionUpdate": "tool_call_update", "toolCallId": "call-1", "status": "completed", "rawOutput": "ok",
				})
				notify(map[string]interface{}{"sessionUpdate": "agent_message_chunk", "content": "最终答案"})
				respond(id, map[string]interface{}{"stopReason": "end_turn"})
			}
		default:
			respondError(id, -32601, "unknown method", nil)
		}
	}
	return 0
}

func acpFirstPromptText(params map[string]interface{}) string {
	if params == nil {
		return ""
	}
	prompt, _ := params["prompt"].([]interface{})
	if len(prompt) == 0 {
		return ""
	}
	first, _ := prompt[0].(map[string]interface{})
	text, _ := first["text"].(string)
	return text
}
