package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/agentrun"
	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/envelope"
	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/permissions"
)

func newUnifiedHarness(t *testing.T) *dispatcherHarness {
	t.Helper()
	h := newDispatcherHarness(t)
	// Reconfigure the dispatcher with unified-account flags. The harness
	// builder keeps the same fakes but swaps the deps.
	deps := h.dispatch.deps
	deps.UnifiedAccount = true
	deps.MachineID = "machine-1"
	deps.AgentName = "codex"
	deps.AgentIdentity = "codex"
	deps.PermissionNodeID = "node-target"
	deps.SelfUserID = "shared-user"
	h.dispatch = NewDispatcher(deps)
	return h
}

func unifiedUserMessage(t *testing.T, machineID, agent, sessionID, content string) InboundIMMessage {
	t.Helper()
	raw, err := envelope.UserMessage(machineID, agent, sessionID, "shared-user", content)
	if err != nil {
		t.Fatal(err)
	}
	return InboundIMMessage{
		ObjectName: "RC:TxtMsg", FromUserID: "shared-user", TargetID: "shared-user",
		ConversationType: 1, Content: raw, MessageUID: "uid-unified",
	}
}

func TestUnifiedAccountOnlyAddressedAgentRuns(t *testing.T) {
	h := newUnifiedHarness(t)
	if err := h.dispatch.Handle(context.Background(), unifiedUserMessage(t, "machine-2", "codex", "", "不是给我的")); err != nil {
		t.Fatal(err)
	}
	if h.runner.callCount() != 0 {
		t.Fatalf("wrong machine still ran the turn: %d calls", h.runner.callCount())
	}
	if err := h.dispatch.Handle(context.Background(), unifiedUserMessage(t, "machine-1", "claude", "", "也不是给我的")); err != nil {
		t.Fatal(err)
	}
	if h.runner.callCount() != 0 {
		t.Fatalf("wrong agent still ran the turn: %d calls", h.runner.callCount())
	}
	if err := h.dispatch.Handle(context.Background(), unifiedUserMessage(t, "machine-1", "codex", "", "给我的")); err != nil {
		t.Fatal(err)
	}
	if h.runner.callCount() != 1 {
		t.Fatalf("addressed agent did not run: %d calls", h.runner.callCount())
	}
}

func TestUnifiedAccountAgentReplyIsLoopGuard(t *testing.T) {
	h := newUnifiedHarness(t)
	raw, err := envelope.AgentMessage("machine-1", "codex", "s1", "shared-user", "别的 agent 的回复")
	if err != nil {
		t.Fatal(err)
	}
	msg := InboundIMMessage{
		ObjectName: "RC:TxtMsg", FromUserID: "shared-user", TargetID: "shared-user",
		ConversationType: 1, Content: raw, MessageUID: "uid-reply",
	}
	if err := h.dispatch.Handle(context.Background(), msg); err != nil {
		t.Fatal(err)
	}
	if h.runner.callCount() != 0 {
		t.Fatalf("agent reply triggered a new turn: %d calls", h.runner.callCount())
	}
}

func TestUnifiedAccountSessionIDUsedForResume(t *testing.T) {
	h := newUnifiedHarness(t)
	var gotResume string
	h.runner.fn = func(_ context.Context, opts agentrun.TurnOptions) (string, error) {
		gotResume = opts.ResumeSessionID
		return "ok", nil
	}
	if err := h.dispatch.Handle(context.Background(), unifiedUserMessage(t, "machine-1", "codex", "session-from-envelope", "继续")); err != nil {
		t.Fatal(err)
	}
	if gotResume != "session-from-envelope" {
		t.Fatalf("resume session = %q, want envelope sessionId", gotResume)
	}
}

func TestUnifiedAccountReplyCarriesRoutingEnvelope(t *testing.T) {
	h := newUnifiedHarness(t)
	h.dispatch.deps.SendStream = nil // force the text reply path
	if err := h.dispatch.Handle(context.Background(), unifiedUserMessage(t, "machine-1", "codex", "sess-1", "你好")); err != nil {
		t.Fatal(err)
	}
	last := h.lastSent(t)
	var env envelope.Envelope
	if err := json.Unmarshal([]byte(last.Content), &env); err != nil {
		t.Fatal(err)
	}
	if env.Kind != envelope.KindAgent || env.MachineID != "machine-1" || env.Agent != "codex" || env.SessionID != "sess-1" {
		t.Fatalf("reply envelope = %+v", env)
	}
	if env.TargetID != "shared-user" {
		t.Fatalf("reply targetId = %q, want shared-user", env.TargetID)
	}
}

func TestUnifiedAccountStreamFramesCarryRoutingEnvelope(t *testing.T) {
	h := newUnifiedHarness(t) // SendStream enabled by default harness
	if err := h.dispatch.Handle(context.Background(), unifiedUserMessage(t, "machine-1", "codex", "", "流式")); err != nil {
		t.Fatal(err)
	}
	frames := h.streamFrames(t)
	if len(frames) == 0 {
		t.Fatal("no stream frames emitted")
	}
	for _, frame := range frames {
		if frame["machineId"] != "machine-1" || frame["agent"] != "codex" {
			t.Fatalf("frame missing routing fields: %+v", frame)
		}
	}
}

func TestUnifiedAccountExplicitSessionIsStrict(t *testing.T) {
	h := newUnifiedHarness(t)
	var resumes []string
	h.runner.fn = func(_ context.Context, opts agentrun.TurnOptions) (string, error) {
		resumes = append(resumes, opts.ResumeSessionID)
		return "", errors.New("session missing-session not found")
	}
	if err := h.dispatch.Handle(context.Background(), unifiedUserMessage(t, "machine-1", "codex", "missing-session", "继续")); err != nil {
		t.Fatal(err)
	}
	if h.runner.callCount() != 1 {
		t.Fatalf("runner calls = %d, want 1 (must not fall back to a fresh session)", h.runner.callCount())
	}
	if len(resumes) != 1 || resumes[0] != "missing-session" {
		t.Fatalf("resume IDs = %v, want [missing-session]", resumes)
	}
	frames := h.streamFrames(t)
	if len(frames) == 0 || frames[len(frames)-1]["status"] != "failed" {
		t.Fatalf("terminal frame = %+v, want failed", frames)
	}
}

func TestUnifiedAccountFramesAndReplyCarryActualSessionID(t *testing.T) {
	h := newUnifiedHarness(t)
	h.runner.fn = func(_ context.Context, opts agentrun.TurnOptions) (string, error) {
		if opts.OnSessionID != nil {
			opts.OnSessionID("session-actual-42")
		}
		return "完成", nil
	}
	if err := h.dispatch.Handle(context.Background(), unifiedUserMessage(t, "machine-1", "codex", "", "开始")); err != nil {
		t.Fatal(err)
	}
	frames := h.streamFrames(t)
	if len(frames) == 0 {
		t.Fatal("no stream frames emitted")
	}
	last := frames[len(frames)-1]
	if last["sessionId"] != "session-actual-42" {
		t.Fatalf("terminal frame sessionId = %v, want session-actual-42", last["sessionId"])
	}
	var env envelope.Envelope
	if err := json.Unmarshal([]byte(h.lastSent(t).Content), &env); err != nil {
		t.Fatal(err)
	}
	if env.SessionID != "session-actual-42" {
		t.Fatalf("fallback reply sessionId = %q, want session-actual-42", env.SessionID)
	}
}

func TestUnifiedAccountExplicitSessionMismatchFails(t *testing.T) {
	h := newUnifiedHarness(t)
	h.runner.fn = func(_ context.Context, opts agentrun.TurnOptions) (string, error) {
		if opts.OnSessionID != nil {
			opts.OnSessionID("different-session")
		}
		return "走错会话的回答", nil
	}
	if err := h.dispatch.Handle(context.Background(), unifiedUserMessage(t, "machine-1", "codex", "pinned-session", "继续")); err != nil {
		t.Fatal(err)
	}
	frames := h.streamFrames(t)
	if len(frames) == 0 || frames[len(frames)-1]["status"] != "failed" {
		t.Fatalf("terminal frame = %+v, want failed on session mismatch", frames)
	}
	if items := h.sent(); len(items) != 0 {
		t.Fatalf("fallback reply should not be sent on mismatch: %+v", items)
	}
}

func signedAgentRequest(t *testing.T, machineID, agent, fromMachine, fromAgent, sessionID, replySessionID, content, secret string) InboundIMMessage {
	t.Helper()
	expiresAt := time.Now().Add(5 * time.Minute).Unix()
	req := envelope.Envelope{
		Kind: envelope.KindAgentRequest, RequestID: "req-agent-1", MachineID: machineID, Agent: agent,
		SessionID: sessionID, ReplySessionID: replySessionID,
		FromMachineID: fromMachine, FromAgent: fromAgent, FromTargetID: "opencode_3300776275",
		FromNodeID: "node-source", FromTransportID: "source-transport",
		Auth:              envelope.SignPeerAuth(secret, "node-source", "node-target", "source-transport", expiresAt),
		PeerAuthExpiresAt: expiresAt,
		TargetID:          "shared-user", Content: content,
	}
	raw, err := envelope.Encode(req)
	if err != nil {
		t.Fatal(err)
	}
	return InboundIMMessage{
		ObjectName: "RC:TxtMsg", FromUserID: "source-transport", TargetID: "shared-user",
		ConversationType: 1, Content: raw, MessageUID: "uid-agent-req",
	}
}

func TestUnifiedAccountAgentRequestExecutesAndRepliesWithSignedEnvelope(t *testing.T) {
	h := newUnifiedHarness(t)
	const secret = "target-device-secret"
	closed := false
	deps := h.dispatch.deps
	deps.AuthSecret = secret
	deps.PermissionSnapshot = func() *permissions.Snapshot {
		return &permissions.Snapshot{
			OwnerUserID: "owner-2",
			Agents: []permissions.AgentPermissionEntry{{
				Agent: "codex", NodeID: "node-2", AllowPrivate: &closed,
			}},
		}
	}
	h.dispatch = NewDispatcher(deps)
	var seenResume string
	h.runner.fn = func(_ context.Context, opts agentrun.TurnOptions) (string, error) {
		seenResume = opts.ResumeSessionID
		if opts.OnSessionID != nil {
			opts.OnSessionID("codex-session-1")
		}
		return "pong from codex", nil
	}
	msg := signedAgentRequest(t, "machine-1", "codex", "machine-2", "opencode", "codex-session-1", "opencode-session-9", "ping", secret)
	if err := h.dispatch.Handle(context.Background(), msg); err != nil {
		t.Fatal(err)
	}
	if h.runner.callCount() != 1 {
		t.Fatalf("runner calls = %d, want 1 (agent_request must bypass allowPrivate=false gate)", h.runner.callCount())
	}
	if seenResume != "codex-session-1" {
		t.Fatalf("resume session = %q, want codex-session-1", seenResume)
	}
	item := h.lastSent(t)
	if item.To != "source-transport" || item.ObjectName != "RC:TxtMsg" {
		t.Fatalf("reply transport = %+v, want direct RC:TxtMsg to source-transport", item)
	}
	reply, err := envelope.Decode(item.Content)
	if err != nil || reply == nil {
		t.Fatalf("decode reply: %v, %v", reply, err)
	}
	if reply.Kind != envelope.KindAgentReply || reply.RequestID != "req-agent-1" || reply.SessionID != "codex-session-1" || reply.ReplySessionID != "opencode-session-9" {
		t.Fatalf("reply envelope = %+v", reply)
	}
	if reply.MachineID != "machine-2" || reply.Agent != "opencode" || reply.FromMachineID != "machine-1" || reply.FromAgent != "codex" {
		t.Fatalf("reply addressing = %+v", reply)
	}
	if reply.Content != "pong from codex" || reply.Error != "" {
		t.Fatalf("reply content/error = %q/%q", reply.Content, reply.Error)
	}
	if !envelope.VerifySignature(reply, secret) {
		t.Fatal("agent_reply signature must verify with the target device secret")
	}
}

func TestUnifiedAccountAgentRequestRejectsBadSignature(t *testing.T) {
	h := newUnifiedHarness(t)
	deps := h.dispatch.deps
	deps.AuthSecret = "expected-secret"
	h.dispatch = NewDispatcher(deps)
	msg := signedAgentRequest(t, "machine-1", "codex", "machine-2", "opencode", "", "", "ping", "wrong-secret")
	if err := h.dispatch.Handle(context.Background(), msg); err != nil {
		t.Fatal(err)
	}
	if h.runner.callCount() != 0 || len(h.sent()) != 0 {
		t.Fatalf("bad signature must be dropped silently: calls=%d sent=%d", h.runner.callCount(), len(h.sent()))
	}
}

func TestUnifiedAccountAgentRequestFailureRepliesError(t *testing.T) {
	h := newUnifiedHarness(t)
	const secret = "target-device-secret"
	deps := h.dispatch.deps
	deps.AuthSecret = secret
	h.dispatch = NewDispatcher(deps)
	h.runner.fn = func(_ context.Context, _ agentrun.TurnOptions) (string, error) {
		return "", errors.New("session missing-1 not found")
	}
	msg := signedAgentRequest(t, "machine-1", "codex", "machine-2", "opencode", "missing-1", "opencode-session-9", "ping", secret)
	if err := h.dispatch.Handle(context.Background(), msg); err != nil {
		t.Fatal(err)
	}
	item := h.lastSent(t)
	reply, err := envelope.Decode(item.Content)
	if err != nil || reply == nil {
		t.Fatalf("decode reply: %v, %v", reply, err)
	}
	if reply.Kind != envelope.KindAgentReply || reply.Error == "" || reply.ReplySessionID != "opencode-session-9" {
		t.Fatalf("failure reply envelope = %+v", reply)
	}
}
