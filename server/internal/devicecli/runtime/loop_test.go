package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/stores"
)

type sentIM struct {
	To         string
	ObjectName string
	Content    string
}

type fakeLoopTransport struct {
	mu       sync.Mutex
	selfID   string
	sent     []sentIM
	messages chan InboundIMMessage
	sendCh   chan sentIM
}

func newFakeLoopTransport(selfID string) *fakeLoopTransport {
	return &fakeLoopTransport{
		selfID: selfID, sendCh: make(chan sentIM, 32), messages: make(chan InboundIMMessage, 8),
	}
}

func (f *fakeLoopTransport) Messages() <-chan InboundIMMessage { return f.messages }
func (f *fakeLoopTransport) SelfUserID() string                { return f.selfID }

func (f *fakeLoopTransport) SendMessage(_ context.Context, to, objectName, content string) error {
	item := sentIM{To: to, ObjectName: objectName, Content: content}
	f.mu.Lock()
	f.sent = append(f.sent, item)
	f.mu.Unlock()
	f.sendCh <- item
	return nil
}

func (f *fakeLoopTransport) SendMessageTo(_ context.Context, _ int, _ string, _ string, _ string) error {
	return nil
}

func (f *fakeLoopTransport) waitSent(t *testing.T) sentIM {
	t.Helper()
	select {
	case item := <-f.sendCh:
		return item
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for sent IM")
	}
	return sentIM{}
}

type fakeLoopDispatcher struct {
	mu       sync.Mutex
	handled  []string
	recovery []string
	errors   map[string]error
	gates    map[string]chan struct{}
	started  chan string
}

func newFakeLoopDispatcher() *fakeLoopDispatcher {
	return &fakeLoopDispatcher{
		errors: map[string]error{}, gates: map[string]chan struct{}{}, started: make(chan string, 32),
	}
}

func (f *fakeLoopDispatcher) waitStarted(t *testing.T) string {
	t.Helper()
	select {
	case uid := <-f.started:
		return uid
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for dispatch start")
	}
	return ""
}

func (f *fakeLoopDispatcher) Handle(ctx context.Context, msg InboundIMMessage) error {
	f.mu.Lock()
	f.handled = append(f.handled, msg.Content)
	gate := f.gates[msg.MessageUID]
	err := f.errors[msg.MessageUID]
	f.mu.Unlock()
	f.started <- msg.MessageUID
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return err
}

func (f *fakeLoopDispatcher) HandleRuntimeRecovery(_ context.Context, msg InboundIMMessage, req *RuntimeRecoveryRequest) error {
	f.mu.Lock()
	f.recovery = append(f.recovery, req.RequestID)
	f.mu.Unlock()
	f.started <- msg.MessageUID
	return nil
}

func (f *fakeLoopDispatcher) handledContents() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.handled...)
}

func newTestLoop(t *testing.T, transport *fakeLoopTransport, dispatcher *fakeLoopDispatcher, path string) *Loop {
	t.Helper()
	return NewLoop(LoopOptions{
		Transport: transport, Dispatcher: dispatcher, ProcessedUIDsPath: path,
		Logf: func(string, ...interface{}) {},
	})
}

func textMessage(uid, content string) InboundIMMessage {
	return InboundIMMessage{
		ObjectName: "RC:TxtMsg", FromUserID: "user_1", TargetID: "user_1",
		ConversationType: 1, Content: content, MessageUID: uid,
	}
}

func TestLoopOwnMessageAndReplayGuards(t *testing.T) {
	transport := newFakeLoopTransport("rc_self")
	dispatcher := newFakeLoopDispatcher()
	loop := newTestLoop(t, transport, dispatcher, "")
	ctx := context.Background()

	own := textMessage("uid-own", "hi")
	own.FromUserID = "rc_self"
	loop.HandleMessage(ctx, own)
	loop.Idle()

	msg := textMessage("uid-1", "hello")
	loop.HandleMessage(ctx, msg)
	dispatcher.waitStarted(t)
	loop.Idle()
	if !loop.Dedupe().IsDuplicate("uid-1") {
		t.Fatal("successful dispatch should be recorded")
	}
	loop.HandleMessage(ctx, msg) // replay
	loop.Idle()
	handled := dispatcher.handledContents()
	if len(handled) != 1 || handled[0] != "hello" {
		t.Fatalf("handled = %v", handled)
	}
	if len(transport.sent) != 0 {
		t.Fatalf("unexpected sent IM: %+v", transport.sent)
	}
}

func TestLoopFailedDispatchNotRecordedAndReplayRuns(t *testing.T) {
	transport := newFakeLoopTransport("rc_self")
	dispatcher := newFakeLoopDispatcher()
	dispatcher.errors["uid-fail"] = errors.New("boom")
	loop := newTestLoop(t, transport, dispatcher, "")
	ctx := context.Background()
	msg := textMessage("uid-fail", "first")
	loop.HandleMessage(ctx, msg)
	dispatcher.waitStarted(t)
	loop.Idle()
	if loop.Dedupe().IsDuplicate("uid-fail") {
		t.Fatal("failed dispatch must not be recorded")
	}
	delete(dispatcher.errors, "uid-fail")
	loop.HandleMessage(ctx, msg)
	dispatcher.waitStarted(t)
	loop.Idle()
	if len(dispatcher.handledContents()) != 2 || !loop.Dedupe().IsDuplicate("uid-fail") {
		t.Fatalf("replay should run and record: handled=%v", dispatcher.handledContents())
	}
}

func TestLoopFastPathsBypassQueue(t *testing.T) {
	transport := newFakeLoopTransport("rc_self")
	dispatcher := newFakeLoopDispatcher()
	loop := newTestLoop(t, transport, dispatcher, "")
	ctx := context.Background()

	gate := make(chan struct{})
	dispatcher.gates["uid-slow"] = gate
	loop.HandleMessage(ctx, textMessage("uid-slow", "long task"))
	if uid := dispatcher.waitStarted(t); uid != "uid-slow" {
		t.Fatalf("started = %q", uid)
	}
	// Queue slot 1 is full with uid-slow running, but fast paths still answer.
	catalog := textMessage("uid-cat", "{\"msg_type\":\"discussion_model_catalog_request\",\"protocolVersion\":2,\"requestId\":\"r1\"}")
	catalog.ObjectName = "command"
	loop.HandleMessage(ctx, catalog)
	dispatcher.waitStarted(t)

	recovery := textMessage("uid-rec", "{\"msg_type\":\"claw_runtime_recovery_request\",\"protocolVersion\":1,\"requestId\":\"rec-1\",\"timestamp\":1,\"action\":\"probe\"}")
	recovery.ObjectName = "command"
	loop.HandleMessage(ctx, recovery)
	dispatcher.waitStarted(t)

	recommend := textMessage("uid-role", "{\"request_id\":\"req-r\",\"service\":\"discussion\",\"action\":\"recommend_roles\",\"params\":{}}")
	recommend.ObjectName = "command"
	loop.HandleMessage(ctx, recommend)
	dispatcher.waitStarted(t)
	loop.asyncWG.Wait()

	if !loop.Dedupe().IsDuplicate("uid-cat") || !loop.Dedupe().IsDuplicate("uid-rec") || !loop.Dedupe().IsDuplicate("uid-role") {
		t.Fatal("fast-path dispatches should be recorded")
	}
	if len(dispatcher.recovery) != 1 || dispatcher.recovery[0] != "rec-1" {
		t.Fatalf("recovery calls = %v", dispatcher.recovery)
	}
	if loop.Dedupe().IsDuplicate("uid-slow") {
		t.Fatal("still-running slow task should not be recorded yet")
	}
	close(gate)
	loop.Idle()
	if !loop.Dedupe().IsDuplicate("uid-slow") {
		t.Fatal("completed slow task should be recorded")
	}
}

func TestLoopBusyDropSendsFailedFrameAndDoesNotRecord(t *testing.T) {
	transport := newFakeLoopTransport("rc_self")
	dispatcher := newFakeLoopDispatcher()
	loop := newTestLoop(t, transport, dispatcher, "")
	ctx := context.Background()
	gate := make(chan struct{})
	dispatcher.gates["uid-1"] = gate

	loop.HandleMessage(ctx, textMessage("uid-1", "first"))
	dispatcher.waitStarted(t)
	loop.HandleMessage(ctx, textMessage("uid-2", "second"))
	loop.HandleMessage(ctx, textMessage("uid-3", "third"))
	frame := transport.waitSent(t)
	if frame.To != "user_1" || frame.ObjectName != "chat_stream" {
		t.Fatalf("busy frame target = %+v", frame)
	}
	var parsed map[string]interface{}
	if err := json.Unmarshal([]byte(frame.Content), &parsed); err != nil {
		t.Fatal(err)
	}
	if parsed["status"] != "failed" || parsed["error_code"] != "agent_busy" ||
		parsed["stream_id"] != "stream-uid-3-busy" || parsed["node_id"] != "rc_self" {
		t.Fatalf("busy frame = %v", parsed)
	}
	if loop.Dedupe().IsDuplicate("uid-3") {
		t.Fatal("busy-dropped message must not be recorded")
	}
	close(gate)
	dispatcher.waitStarted(t)
	loop.Idle()
	if !loop.Dedupe().IsDuplicate("uid-1") || !loop.Dedupe().IsDuplicate("uid-2") {
		t.Fatal("dispatched messages should be recorded")
	}
	if loop.Dedupe().IsDuplicate("uid-3") {
		t.Fatal("busy-dropped message must remain unrecorded")
	}
}

func TestUnifiedAccountDropsSharedAccountOutputFrames(t *testing.T) {
	transport := newFakeLoopTransport("shared-user")
	dispatcher := newFakeLoopDispatcher()
	loop := NewLoop(LoopOptions{
		Transport: transport, Dispatcher: dispatcher,
		UnifiedAccount: true, MachineID: "m1", AgentName: "qwen",
		Logf: func(string, ...interface{}) {},
	})
	ctx := context.Background()
	for i := 0; i < 6; i++ {
		loop.HandleMessage(ctx, InboundIMMessage{
			ObjectName: "chat_stream", FromUserID: "shared-user", TargetID: "shared-user",
			ConversationType: 1, MessageUID: fmt.Sprintf("frame-%d", i),
			Content: `{"msg_type":"chat_stream","machineId":"m1","agent":"qwen"}`,
		})
	}
	loop.HandleMessage(ctx, InboundIMMessage{
		ObjectName: "RC:SRSMsg", FromUserID: "shared-user", TargetID: "shared-user",
		ConversationType: 1, MessageUID: "srs-1", Content: `{}`,
	})
	loop.Idle()
	if got := dispatcher.handledContents(); len(got) != 0 {
		t.Fatalf("output frames were dispatched: %v", got)
	}
	select {
	case sent := <-transport.sendCh:
		t.Fatalf("output frames triggered a notice: %+v", sent)
	default:
	}
}

func TestLoopChatStopDropsQueuedAndSendsCancelled(t *testing.T) {
	transport := newFakeLoopTransport("rc_self")
	dispatcher := newFakeLoopDispatcher()
	loop := newTestLoop(t, transport, dispatcher, "")
	ctx := context.Background()
	gate := make(chan struct{})
	dispatcher.gates["uid-occupy"] = gate

	loop.HandleMessage(ctx, textMessage("uid-occupy", "first"))
	dispatcher.waitStarted(t)
	loop.HandleMessage(ctx, textMessage("uid-victim", "second"))
	stop := textMessage("uid-stop", "{\"msg_type\":\"chat_stop\",\"stream_id\":\"s1\"}")
	stop.ObjectName = "chat_stop"
	loop.HandleMessage(ctx, stop)
	frame := transport.waitSent(t)
	var parsed map[string]interface{}
	_ = json.Unmarshal([]byte(frame.Content), &parsed)
	if parsed["status"] != "cancelled" || parsed["stream_id"] != "stream-uid-victim-stopped" {
		t.Fatalf("stop frame = %v", parsed)
	}
	close(gate)
	loop.Idle()
	handled := strings.Join(dispatcher.handledContents(), "|")
	if strings.Contains(handled, "second") {
		t.Fatalf("queued victim should not run: %s", handled)
	}
	if loop.Dedupe().IsDuplicate("uid-victim") {
		t.Fatal("dropped victim must not be recorded")
	}
	if !loop.Dedupe().IsDuplicate("uid-stop") || !loop.Dedupe().IsDuplicate("uid-occupy") {
		t.Fatal("stop and active turn should be recorded after completion")
	}
}

func TestLoopRunFlushesAndPersistsProcessedUIDs(t *testing.T) {
	path := filepath.Join(t.TempDir(), "processed-uids.json")
	transport := newFakeLoopTransport("rc_self")
	dispatcher := newFakeLoopDispatcher()
	loop := newTestLoop(t, transport, dispatcher, path)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- loop.Run(ctx) }()
	transport.messages <- textMessage("uid-persist", "hello")
	dispatcher.waitStarted(t)
	loop.Idle()
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("Run did not exit")
	}
	reloaded := stores.NewInboundReplayDedupe(stores.InboundReplayDedupeOpts{Path: path})
	if !reloaded.IsDuplicate("uid-persist") {
		t.Fatal("processed UID was not persisted on Run exit")
	}
}
