package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/activity"
	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/agentrun"
	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/permissions"
	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/protocol"
	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/stores"
)

type sentItem struct {
	To         string
	ObjectName string
	Content    string
	ConvType   int
	ConvID     string
}

type fakeTurnExecutor struct {
	mu    sync.Mutex
	calls []agentrun.TurnOptions
	fn    func(context.Context, agentrun.TurnOptions) (string, error)
}

func (f *fakeTurnExecutor) Run(ctx context.Context, opts agentrun.TurnOptions) (string, error) {
	f.mu.Lock()
	f.calls = append(f.calls, opts)
	fn := f.fn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, opts)
	}
	return "ok", nil
}

func (f *fakeTurnExecutor) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func (f *fakeTurnExecutor) call(index int) agentrun.TurnOptions {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[index]
}

type dispatcherHarness struct {
	mu       sync.Mutex
	messages []sentItem
	streams  []sentItem

	dispatch    *Dispatcher
	runner      *fakeTurnExecutor
	sessions    *stores.MemoryAgentSessionStore
	answered    *stores.AnsweredTurnStore
	userModels  *stores.MemoryUserModelStore
	deviceModel *stores.MemoryAgentDefaultModelStore
}

func newDispatcherHarness(t *testing.T) *dispatcherHarness {
	t.Helper()
	h := &dispatcherHarness{
		runner:      &fakeTurnExecutor{},
		sessions:    stores.NewMemoryAgentSessionStore(nil),
		answered:    stores.NewAnsweredTurnStore(stores.AnsweredTurnStoreOpts{}),
		userModels:  stores.NewMemoryUserModelStore(nil),
		deviceModel: stores.NewMemoryAgentDefaultModelStore(""),
	}
	h.dispatch = NewDispatcher(DispatcherDeps{
		Send: func(_ context.Context, to, objectName, content string) error {
			h.mu.Lock()
			h.messages = append(h.messages, sentItem{To: to, ObjectName: objectName, Content: content})
			h.mu.Unlock()
			return nil
		},
		SendStream: func(_ context.Context, convType int, convID, objectName, content string) error {
			h.mu.Lock()
			h.streams = append(h.streams, sentItem{ObjectName: objectName, Content: content, ConvType: convType, ConvID: convID})
			h.mu.Unlock()
			return nil
		},
		SelfUserID: "self-1", NodeID: "node-1", AgentName: "claude",
		ExecPath:   "/bin/echo",
		UserModels: h.userModels, AgentSessions: h.sessions,
		AgentDefaultModel: h.deviceModel, AnsweredTurns: h.answered,
		Runner: h.runner,
		Logf:   func(string, ...interface{}) {},
	})
	return h
}

func (h *dispatcherHarness) sent() []sentItem {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]sentItem(nil), h.messages...)
}

func (h *dispatcherHarness) lastSent(t *testing.T) sentItem {
	t.Helper()
	items := h.sent()
	if len(items) == 0 {
		t.Fatal("no sent messages")
	}
	return items[len(items)-1]
}

func (h *dispatcherHarness) streamFrames(t *testing.T) []map[string]interface{} {
	t.Helper()
	h.mu.Lock()
	items := append([]sentItem(nil), h.streams...)
	h.mu.Unlock()
	var frames []map[string]interface{}
	for _, item := range items {
		if item.ObjectName != "chat_stream" {
			continue
		}
		var frame map[string]interface{}
		if err := json.Unmarshal([]byte(item.Content), &frame); err != nil {
			t.Fatalf("decode stream frame: %v", err)
		}
		frames = append(frames, frame)
	}
	return frames
}

func privateTextMessage(uid, text, opsAgent string) InboundIMMessage {
	payload := map[string]string{"content": text}
	if opsAgent != "" {
		payload["opsAgent"] = opsAgent
	}
	data, _ := json.Marshal(payload)
	return InboundIMMessage{
		ObjectName: "RC:TxtMsg", FromUserID: "user-1", TargetID: "user-1",
		ConversationType: 1, Content: string(data), MessageUID: uid,
	}
}

func TestDispatcherPrivateTextStreamsAndRemembersSession(t *testing.T) {
	h := newDispatcherHarness(t)
	h.runner.fn = func(_ context.Context, opts agentrun.TurnOptions) (string, error) {
		opts.OnReasoningChunk("想")
		opts.OnChunk("答")
		opts.OnChunk("案")
		opts.OnActivity([]activity.Step{{
			ID: "t1", Kind: activity.KindCommand, Label: "执行命令", Detail: "ls", Status: activity.StatusDone,
		}})
		opts.OnSessionID("session_abc_123")
		return "答案", nil
	}
	if err := h.dispatch.Handle(context.Background(), privateTextMessage("uid-1", "你好", "")); err != nil {
		t.Fatal(err)
	}
	if h.runner.callCount() != 1 {
		t.Fatalf("runner calls = %d", h.runner.callCount())
	}
	call := h.runner.call(0)
	if call.Prompt != "你好" || call.SessionKey != "cm-private-user-1" {
		t.Fatalf("runner opts = %+v", call)
	}
	frames := h.streamFrames(t)
	if len(frames) != 2 || frames[0]["status"] != "processing" || frames[1]["status"] != "completed" {
		t.Fatalf("frames = %+v", frames)
	}
	final := frames[1]
	if final["text"] != "答案" || final["reasoning"] != "想" || final["node_id"] != "node-1" {
		t.Fatalf("final frame = %+v", final)
	}
	if activityList, ok := final["activity"].([]interface{}); !ok || len(activityList) != 1 {
		t.Fatalf("activity = %+v", final["activity"])
	}
	last := h.lastSent(t)
	if last.ObjectName != "RC:TxtMsg" {
		t.Fatalf("fallback object = %q", last.ObjectName)
	}
	var textEnvelope map[string]string
	_ = json.Unmarshal([]byte(last.Content), &textEnvelope)
	if textEnvelope["content"] != "答案" {
		t.Fatalf("fallback content = %v", textEnvelope)
	}
	if got, ok := h.sessions.Get("cm-private-user-1"); !ok || got != "session_abc_123" {
		t.Fatalf("session = %q %v", got, ok)
	}
	if prior, ok := h.answered.Get("uid-1"); !ok || prior.Text != "答案" || prior.Seq != 1 {
		t.Fatalf("answered turn = %+v %v", prior, ok)
	}
}

func TestDispatcherUseModelAndNewSessionCommands(t *testing.T) {
	h := newDispatcherHarness(t)
	h.deviceModel.Set("device/model")
	h.runner.fn = func(_ context.Context, _ agentrun.TurnOptions) (string, error) { return "回答", nil }

	if err := h.dispatch.Handle(context.Background(), privateTextMessage("uid-model", "/use-model quukk/glm-5.2", "")); err != nil {
		t.Fatal(err)
	}
	if h.runner.callCount() != 0 {
		t.Fatal("use-model command reached agent")
	}
	if got, ok := h.userModels.Get("user-1"); !ok || got != "quukk/glm-5.2" {
		t.Fatalf("user model = %q %v", got, ok)
	}
	var ack map[string]string
	_ = json.Unmarshal([]byte(h.lastSent(t).Content), &ack)
	if !strings.Contains(ack["content"], "已切换模型：quukk/glm-5.2") {
		t.Fatalf("ack = %q", ack["content"])
	}

	if err := h.dispatch.Handle(context.Background(), privateTextMessage("uid-query", "/use-model", "")); err != nil {
		t.Fatal(err)
	}
	_ = json.Unmarshal([]byte(h.lastSent(t).Content), &ack)
	if !strings.Contains(ack["content"], "当前模型：quukk/glm-5.2") {
		t.Fatalf("query ack = %q", ack["content"])
	}

	h.sessions.Set("cm-private-user-1", "session_old_123")
	if err := h.dispatch.Handle(context.Background(), privateTextMessage("uid-reset", "新开会话", "")); err != nil {
		t.Fatal(err)
	}
	if _, ok := h.sessions.Get("cm-private-user-1"); ok {
		t.Fatal("new-session command did not clear session")
	}
	_ = json.Unmarshal([]byte(h.lastSent(t).Content), &ack)
	if !strings.Contains(ack["content"], "开启新会话") {
		t.Fatalf("new session ack = %q", ack["content"])
	}

	if err := h.dispatch.Handle(context.Background(), privateTextMessage("uid-turn", "hello", "")); err != nil {
		t.Fatal(err)
	}
	call := h.runner.call(0)
	if call.Model != "quukk/glm-5.2" {
		t.Fatalf("effective model = %q, want per-user route", call.Model)
	}
}

func TestDispatcherChatStopCancelsActiveAndRejectsMissing(t *testing.T) {
	h := newDispatcherHarness(t)
	started := make(chan struct{})
	done := make(chan error, 1)
	h.runner.fn = func(ctx context.Context, _ agentrun.TurnOptions) (string, error) {
		close(started)
		<-ctx.Done()
		return "", ctx.Err()
	}
	go func() {
		done <- h.dispatch.Handle(context.Background(), privateTextMessage("uid-slow", "slow", ""))
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("runner did not start")
	}
	stopPayload, _ := json.Marshal(map[string]string{
		"msg_type": "chat_stop", "stream_id": "stream-unknown",
		"request_id": "r-stop", "request_message_id": "uid-slow",
	})
	stopMsg := InboundIMMessage{
		ObjectName: "chat_stop", FromUserID: "user-1", TargetID: "user-1",
		ConversationType: 1, Content: string(stopPayload), MessageUID: "stop-uid",
	}
	if err := h.dispatch.Handle(context.Background(), stopMsg); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("slow handle err = %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("slow turn did not exit after stop")
	}
	var stopResult map[string]interface{}
	foundResult := false
	for _, item := range h.sent() {
		if item.ObjectName == "chat_stop_result" {
			_ = json.Unmarshal([]byte(item.Content), &stopResult)
			foundResult = true
		}
	}
	if !foundResult || stopResult["status"] != "accepted" || stopResult["code"] != "stop_requested" {
		t.Fatalf("stop result = %+v", stopResult)
	}
	frames := h.streamFrames(t)
	if frames[len(frames)-1]["status"] != "cancelled" {
		t.Fatalf("last frame = %+v", frames[len(frames)-1])
	}

	rejectedPayload, _ := json.Marshal(map[string]string{
		"msg_type": "chat_stop", "stream_id": "stream-none", "request_id": "r-none",
	})
	if err := h.dispatch.Handle(context.Background(), InboundIMMessage{
		ObjectName: "chat_stop", FromUserID: "user-1", TargetID: "user-1",
		ConversationType: 1, Content: string(rejectedPayload), MessageUID: "stop-2",
	}); err != nil {
		t.Fatal(err)
	}
	_ = json.Unmarshal([]byte(h.lastSent(t).Content), &stopResult)
	if stopResult["status"] != "rejected" || stopResult["code"] != "no_active_task" {
		t.Fatalf("rejected stop = %+v", stopResult)
	}
}

func TestDispatcherYourTurnAndAnsweredReplay(t *testing.T) {
	h := newDispatcherHarness(t)
	h.runner.fn = func(_ context.Context, _ agentrun.TurnOptions) (string, error) { return "角色回答", nil }
	content, _ := protocol.EncodeCommand("req-1", "discussion", "your_turn", map[string]interface{}{
		"chatroom_id": "room-1", "conversation_type": 4,
		"role_prompt": "[group chat] 用户刚在群里发言：你好", "requester_id": "user-1",
	})
	msg := InboundIMMessage{
		ObjectName: "command", FromUserID: "sys-host", TargetID: "node",
		ConversationType: 1, Content: content, MessageUID: "cmd-uid-1",
	}
	if err := h.dispatch.Handle(context.Background(), msg); err != nil {
		t.Fatal(err)
	}
	if h.runner.callCount() != 1 {
		t.Fatalf("runner calls = %d", h.runner.callCount())
	}
	call := h.runner.call(0)
	if call.Prompt != "[group chat] 用户刚在群里发言：你好" || call.SessionKey != "cm-chatroom-room-1" {
		t.Fatalf("turn opts = %+v", call)
	}
	frames := h.streamFrames(t)
	lastFrame := frames[len(frames)-1]
	if lastFrame["status"] != "completed" || lastFrame["conversation_type"].(float64) != 4 ||
		lastFrame["conversation_id"] != "room-1" || lastFrame["text"] != "角色回答" {
		t.Fatalf("turn frame = %+v", lastFrame)
	}
	last := h.lastSent(t)
	if last.To != "room-1" || last.ObjectName != "command" {
		t.Fatalf("command_result target = %+v", last)
	}
	if prior, ok := h.answered.Get("req-1"); !ok || prior.Text != "角色回答" || prior.ConversationType != 4 {
		t.Fatalf("answered turn = %+v %v", prior, ok)
	}
	msg.MessageUID = "cmd-uid-2"
	if err := h.dispatch.Handle(context.Background(), msg); err != nil {
		t.Fatal(err)
	}
	if h.runner.callCount() != 1 {
		t.Fatal("answered turn re-ran agent")
	}
}

func TestDispatcherClearsStaleGroupSessionAndRetriesFresh(t *testing.T) {
	h := newDispatcherHarness(t)
	sessionKey := TurnSessionKey(VenueGroup, "881541")
	h.sessions.Set(sessionKey, "stale-thread-1234")
	var resumes []string
	h.runner.fn = func(_ context.Context, opts agentrun.TurnOptions) (string, error) {
		resumes = append(resumes, opts.ResumeSessionID)
		if len(resumes) == 1 {
			return "", errors.New("agent exited with code 1: Error: thread/resume: thread/resume failed: paginated_threads is not supported yet (code -32601)")
		}
		if opts.OnSessionID != nil {
			opts.OnSessionID("fresh-thread-5678")
		}
		return "恢复后的回答", nil
	}
	content, _ := protocol.EncodeCommand("req-codex-stale", "discussion", "your_turn", map[string]interface{}{
		"chatroom_id": "881541", "conversation_type": 3,
		"role_prompt": "你是群成员", "requester_id": "user-1",
	})
	msg := InboundIMMessage{
		ObjectName: "command", FromUserID: "sys-host", TargetID: "node",
		ConversationType: 1, Content: content, MessageUID: "cmd-uid-stale",
	}
	if err := h.dispatch.Handle(context.Background(), msg); err != nil {
		t.Fatal(err)
	}
	if h.runner.callCount() != 2 {
		t.Fatalf("runner calls = %d, want 2 (stale resume followed by fresh retry)", h.runner.callCount())
	}
	if len(resumes) != 2 || resumes[0] != "stale-thread-1234" || resumes[1] != "" {
		t.Fatalf("resume IDs = %v, want [stale-thread-1234 \"\"]", resumes)
	}
	if got, ok := h.sessions.Get(sessionKey); !ok || got != "fresh-thread-5678" {
		t.Fatalf("session after retry = %q %v, want fresh-thread-5678", got, ok)
	}
	frames := h.streamFrames(t)
	if len(frames) == 0 || frames[len(frames)-1]["status"] != "completed" || frames[len(frames)-1]["text"] != "恢复后的回答" {
		t.Fatalf("terminal frame = %+v, want completed with retried reply", frames)
	}
}

func TestDispatcherFastCommandsAndRecovery(t *testing.T) {
	h := newDispatcherHarness(t)
	h.dispatch.deps.LoadModelCatalog = func(context.Context, bool) (interface{}, []interface{}, error) {
		return "default/model", []interface{}{map[string]interface{}{"id": "quukk"}}, nil
	}
	h.dispatch.deps.ProbeRuntime = func(string) (string, string) { return "ready", "runtime binary present" }

	catalogPayload, _ := json.Marshal(map[string]interface{}{
		"msg_type": "discussion_model_catalog_request", "protocolVersion": 2, "requestId": "cat-1",
	})
	if err := h.dispatch.Handle(context.Background(), InboundIMMessage{
		ObjectName: "command", FromUserID: "user-1", Content: string(catalogPayload),
	}); err != nil {
		t.Fatal(err)
	}
	var catalogResponse map[string]interface{}
	_ = json.Unmarshal([]byte(h.lastSent(t).Content), &catalogResponse)
	if catalogResponse["msg_type"] != "discussion_model_catalog_response" ||
		catalogResponse["defaultModel"] != "default/model" || len(catalogResponse["providers"].([]interface{})) != 1 {
		t.Fatalf("catalog response = %+v", catalogResponse)
	}

	defaultPayload, _ := json.Marshal(map[string]interface{}{
		"msg_type": "discussion_agent_default_model_request", "protocolVersion": 2,
		"requestId": "def-1", "model": "quukk/glm-5.2",
	})
	if err := h.dispatch.Handle(context.Background(), InboundIMMessage{
		ObjectName: "command", FromUserID: "user-1", Content: string(defaultPayload),
	}); err != nil {
		t.Fatal(err)
	}
	var defaultResponse map[string]interface{}
	_ = json.Unmarshal([]byte(h.lastSent(t).Content), &defaultResponse)
	if defaultResponse["ok"] != true || defaultResponse["model"] != "quukk/glm-5.2" {
		t.Fatalf("default model response = %+v", defaultResponse)
	}
	if got, ok := h.deviceModel.Get(); !ok || got != "quukk/glm-5.2" {
		t.Fatalf("device default = %q %v", got, ok)
	}

	recoveryPayload, _ := json.Marshal(map[string]interface{}{
		"msg_type": "claw_runtime_recovery_request", "protocolVersion": 1,
		"requestId": "rec-1", "timestamp": 1, "action": "probe",
	})
	if err := h.dispatch.Handle(context.Background(), InboundIMMessage{
		ObjectName: "command", FromUserID: "user-1", Content: string(recoveryPayload),
	}); err != nil {
		t.Fatal(err)
	}
	var recoveryResponse map[string]interface{}
	_ = json.Unmarshal([]byte(h.lastSent(t).Content), &recoveryResponse)
	if recoveryResponse["msg_type"] != "claw_runtime_recovery_response" ||
		recoveryResponse["code"] != "ready" || recoveryResponse["requestId"] != "rec-1" {
		t.Fatalf("recovery response = %+v", recoveryResponse)
	}
}

func TestDispatcherYourTurnTerseOnlyOutsidePrivate(t *testing.T) {
	h := newDispatcherHarness(t)
	h.runner.fn = func(_ context.Context, _ agentrun.TurnOptions) (string, error) { return "ok", nil }
	discussion, _ := protocol.EncodeCommand("req-discussion-terse", "discussion", "your_turn", map[string]interface{}{
		"conversation_type": float64(3), "chatroom_id": "room-1", "role_prompt": "你是群成员",
	})
	if err := h.dispatch.Handle(context.Background(), InboundIMMessage{
		ObjectName: "command", FromUserID: "node-1", Content: discussion,
	}); err != nil {
		t.Fatal(err)
	}
	if call := h.runner.call(0); !call.Terse {
		t.Fatalf("group turn should be terse: %+v", call)
	}
	private, _ := protocol.EncodeCommand("req-private-terse", "discussion", "your_turn", map[string]interface{}{
		"conversation_type": float64(1), "chatroom_id": "user-1",
	})
	if err := h.dispatch.Handle(context.Background(), InboundIMMessage{
		ObjectName: "command", FromUserID: "node-1", Content: private,
	}); err != nil {
		t.Fatal(err)
	}
	if call := h.runner.call(1); call.Terse {
		t.Fatalf("private turn should not be terse: %+v", call)
	}
}

func TestDispatcherAutoContinuation(t *testing.T) {
	h := newDispatcherHarness(t)
	calls := 0
	h.runner.fn = func(_ context.Context, opts agentrun.TurnOptions) (string, error) {
		calls++
		if calls == 1 {
			return "", &agentrun.TurnIncompleteError{
				Code: agentrun.TurnAgentIncompleteCode, PartialText: "半句",
				Message:    "turn ended on a failed 执行命令",
				FailedStep: &agentrun.TurnFailedStep{Label: "执行命令", Command: "bad", Output: "not found"},
			}
		}
		if !strings.Contains(opts.Prompt, "设备上线") || !strings.Contains(opts.Prompt, "失败命令：bad") {
			t.Errorf("continuation prompt = %q", opts.Prompt)
		}
		return "续完", nil
	}
	if err := h.dispatch.Handle(context.Background(), privateTextMessage("uid-cont", "设备上线", "")); err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatalf("runner calls = %d", calls)
	}
	frames := h.streamFrames(t)
	for _, frame := range frames {
		if frame["status"] == "failed" {
			t.Fatalf("unexpected failed frame: %+v", frame)
		}
	}
	if frames[len(frames)-1]["status"] != "completed" || frames[len(frames)-1]["text"] != "续完" {
		t.Fatalf("final frame = %+v", frames[len(frames)-1])
	}
}

func TestDispatcherPrivateGateAndFsRestriction(t *testing.T) {
	h := newDispatcherHarness(t)
	h.runner.fn = func(_ context.Context, _ agentrun.TurnOptions) (string, error) { return "OK", nil }
	allowPrivate := false
	allowFs := false
	snapshot := &permissions.Snapshot{
		OwnerUserID: "owner-1", OwnerUserIDPresent: true,
		Agents: []permissions.AgentPermissionEntry{{
			Agent: "claude", NodeID: "node-1", AllowPrivate: &allowPrivate,
			AllowFs: &allowFs, BehaviorPrompt: " 行为规则 ", Version: 1,
		}},
	}
	h.dispatch.deps.PermissionNodeID = "node-1"
	h.dispatch.deps.AgentIdentity = "claude"
	h.dispatch.deps.PermissionSnapshot = func() *permissions.Snapshot { return snapshot }

	stranger := privateTextMessage("uid-stranger", "你好", "")
	stranger.FromUserID = "stranger-1"
	stranger.TargetID = "stranger-1"
	if err := h.dispatch.Handle(context.Background(), stranger); err != nil {
		t.Fatal(err)
	}
	if h.runner.callCount() != 0 {
		t.Fatal("stranger reached agent")
	}
	first := h.lastSent(t)
	var notice map[string]string
	_ = json.Unmarshal([]byte(first.Content), &notice)
	if first.ObjectName != "RC:TxtMsg" || !strings.Contains(notice["content"], "管理员未开放该节点的私聊权限") {
		t.Fatalf("gate notice = %+v", notice)
	}
	sentBefore := len(h.sent())
	stranger.MessageUID = "uid-stranger-2"
	if err := h.dispatch.Handle(context.Background(), stranger); err != nil {
		t.Fatal(err)
	}
	if len(h.sent()) != sentBefore {
		t.Fatal("gate notice was not throttled")
	}

	owner := privateTextMessage("uid-owner", "你好", "")
	owner.FromUserID = "owner-1"
	owner.TargetID = "owner-1"
	if err := h.dispatch.Handle(context.Background(), owner); err != nil {
		t.Fatal(err)
	}
	if h.runner.callCount() != 1 {
		t.Fatalf("owner runner calls = %d", h.runner.callCount())
	}
	call := h.runner.call(0)
	if !call.FsRestricted || !strings.HasPrefix(call.BehaviorPrompt, "行为规则") ||
		!strings.Contains(call.BehaviorPrompt, "[interaction:permission]") ||
		!strings.Contains(call.BehaviorPrompt, "[interaction:question]") {
		t.Fatalf("permission fields not passed: %+v", call)
	}

	sentBefore = len(h.sent())
	peer := privateTextMessage("uid-peer", "你好", "")
	peer.FromUserID = "codex_3300776275"
	peer.TargetID = "codex_3300776275"
	if err := h.dispatch.Handle(context.Background(), peer); err != nil {
		t.Fatal(err)
	}
	if h.runner.callCount() != 1 || len(h.sent()) != sentBefore {
		t.Fatalf("peer agent should be dropped silently: calls=%d sent=%d", h.runner.callCount(), len(h.sent())-sentBefore)
	}
}

func TestDispatcherFsRestrictionIsPerAgent(t *testing.T) {
	h := newDispatcherHarness(t)
	h.runner.fn = func(_ context.Context, _ agentrun.TurnOptions) (string, error) { return "OK", nil }
	allowFsOff := false
	allowFsOn := true
	snapshot := &permissions.Snapshot{
		OwnerUserID: "owner-1", OwnerUserIDPresent: true,
		Agents: []permissions.AgentPermissionEntry{
			{Agent: "codex", NodeID: "node-codex", AllowFs: &allowFsOff},
			{Agent: "opencode", NodeID: "node-opencode", AllowFs: &allowFsOn},
		},
	}
	h.dispatch.deps.PermissionSnapshot = func() *permissions.Snapshot { return snapshot }

	// codex is restricted by its own allowFs=false.
	h.dispatch.deps.PermissionNodeID = "node-codex"
	h.dispatch.deps.AgentName = "codex"
	h.dispatch.deps.AgentIdentity = "codex"
	if err := h.dispatch.Handle(context.Background(), privateTextMessage("uid-codex", "写文件", "")); err != nil {
		t.Fatal(err)
	}
	if !h.runner.call(0).FsRestricted {
		t.Fatal("codex should be restricted by its own allowFs=false")
	}

	// opencode keeps its own allowFs=true and must not be dragged down by codex.
	h.dispatch.deps.PermissionNodeID = "node-opencode"
	h.dispatch.deps.AgentName = "opencode"
	h.dispatch.deps.AgentIdentity = "opencode"
	if err := h.dispatch.Handle(context.Background(), privateTextMessage("uid-opencode", "写文件", "")); err != nil {
		t.Fatal(err)
	}
	if h.runner.call(1).FsRestricted {
		t.Fatal("opencode should not be restricted by codex's allowFs=false")
	}
}

func TestDispatcherHtmlCardAndReviseAction(t *testing.T) {
	h := newDispatcherHarness(t)
	fence := strings.Repeat(string(byte(96)), 3)
	h.depsForTest().ReviseSourceDir = t.TempDir()
	h.runner.fn = func(_ context.Context, _ agentrun.TurnOptions) (string, error) {
		return "说明文字\n" + fence + "html\n<h1>Hi</h1>\n" + fence, nil
	}
	if err := h.dispatch.Handle(context.Background(), privateTextMessage("uid-card", "生成页面", "")); err != nil {
		t.Fatal(err)
	}
	first := h.lastSent(t)
	if first.ObjectName != "card_message" {
		t.Fatalf("card fallback object = %q", first.ObjectName)
	}
	var cardPayload map[string]interface{}
	if err := json.Unmarshal([]byte(first.Content), &cardPayload); err != nil {
		t.Fatal(err)
	}
	if cardPayload["msg_type"] != "card_message" {
		t.Fatalf("card payload = %+v", cardPayload)
	}
	card := cardPayload["card"].(map[string]interface{})
	cardID := card["id"].(string)
	sections := card["sections"].([]interface{})
	if sections[1].(map[string]interface{})["content"] != "<h1>Hi</h1>" {
		t.Fatalf("card html = %+v", sections)
	}

	h.runner.fn = func(_ context.Context, opts agentrun.TurnOptions) (string, error) {
		if !strings.Contains(opts.Prompt, "<h1>Hi</h1>") || !strings.Contains(opts.Prompt, "换蓝色") {
			t.Errorf("revise prompt = %q", opts.Prompt)
		}
		return fence + "html\n<h1>Blue</h1>\n" + fence, nil
	}
	actionContent, _ := json.Marshal(map[string]interface{}{
		"cardId": cardID,
		"action": map[string]interface{}{
			"type": "custom", "kind": "html_revise", "payload": map[string]interface{}{"inputValue": "换蓝色"},
		},
	})
	actionMsg := InboundIMMessage{
		ObjectName: "card_action", FromUserID: "user-1", TargetID: "user-1",
		ConversationType: 1, Content: string(actionContent), MessageUID: "action-1",
	}
	if err := h.dispatch.Handle(context.Background(), actionMsg); err != nil {
		t.Fatal(err)
	}
	updated := h.lastSent(t)
	if updated.ObjectName != "card_update" {
		t.Fatalf("card update object = %q", updated.ObjectName)
	}
	var updatePayload map[string]interface{}
	_ = json.Unmarshal([]byte(updated.Content), &updatePayload)
	if updatePayload["cardId"] != cardID || updatePayload["mode"] != "replace" || updatePayload["msg_type"] != "card_update" {
		t.Fatalf("update payload = %+v", updatePayload)
	}
	updatedSections := updatePayload["card"].(map[string]interface{})["sections"].([]interface{})
	if updatedSections[1].(map[string]interface{})["content"] != "<h1>Blue</h1>" {
		t.Fatalf("updated card = %+v", updatePayload)
	}

	// Another user cannot revise a card they do not own.
	actionMsg.FromUserID = "stranger"
	actionMsg.TargetID = "stranger"
	beforeCalls := h.runner.callCount()
	if err := h.dispatch.Handle(context.Background(), actionMsg); err != nil {
		t.Fatal(err)
	}
	var notice map[string]string
	_ = json.Unmarshal([]byte(h.lastSent(t).Content), &notice)
	if h.runner.callCount() != beforeCalls || !strings.Contains(notice["content"], "未找到对应的 HTML 卡片") {
		t.Fatalf("unauthorized revise: calls=%d notice=%v", h.runner.callCount()-beforeCalls, notice)
	}
}

func (h *dispatcherHarness) depsForTest() *DispatcherDeps {
	return &h.dispatch.deps
}
