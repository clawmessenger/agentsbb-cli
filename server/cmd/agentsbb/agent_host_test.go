package main

import (
	"context"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/rongcloudbridge"
	devruntime "github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/runtime"
	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/state"
)

type fakeSharedBridge struct {
	mu     sync.Mutex
	sent   []string
	msgs   chan rongcloudbridge.Message
	done   chan struct{}
	closed sync.Once
	selfID string
}

func newFakeSharedBridge(selfID string) *fakeSharedBridge {
	return &fakeSharedBridge{selfID: selfID, msgs: make(chan rongcloudbridge.Message, 16), done: make(chan struct{})}
}

func (f *fakeSharedBridge) Connect(context.Context, string, string) (string, error) {
	return f.selfID, nil
}
func (f *fakeSharedBridge) SelfUserID() string                       { return f.selfID }
func (f *fakeSharedBridge) Messages() <-chan rongcloudbridge.Message { return f.msgs }
func (f *fakeSharedBridge) Done() <-chan struct{}                    { return f.done }
func (f *fakeSharedBridge) Close() error {
	f.closed.Do(func() { close(f.done) })
	return nil
}
func (f *fakeSharedBridge) SendPrivate(_ context.Context, toUserID, objectName, content string) error {
	f.mu.Lock()
	f.sent = append(f.sent, "private:"+toUserID+":"+objectName+":"+content)
	f.mu.Unlock()
	return nil
}
func (f *fakeSharedBridge) SendMessageTo(_ context.Context, conversationType int, targetID, objectName, content string) error {
	f.mu.Lock()
	f.sent = append(f.sent, "to:"+targetID+":"+objectName+":"+content)
	f.mu.Unlock()
	return nil
}
func (f *fakeSharedBridge) sentCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.sent)
}

func newTestSharedHost(t *testing.T) (*sharedBridgeHost, *fakeSharedBridge, *sharedSubscription, *sharedSubscription) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	fb := newFakeSharedBridge("app_unihub")
	h := newSharedBridgeHost(ctx, "test", "", "", io.Discard, nil)
	h.open = func(context.Context, state.StoredCredentials) (loopBridge, string, error) {
		return fb, fb.selfID, nil
	}
	creds := state.StoredCredentials{MachineID: "m1", UnifiedAccount: true, RongCloudUser: "app_unihub"}
	codex, _, _, err := h.subscribe(creds, "codex")
	if err != nil {
		t.Fatal(err)
	}
	opencode, _, _, err := h.subscribe(creds, "opencode")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		codex.Close()
		opencode.Close()
		h.close()
	})
	return h, fb, codex, opencode
}

func waitInbound(t *testing.T, sub *sharedSubscription) devruntime.InboundIMMessage {
	t.Helper()
	select {
	case msg := <-sub.Messages():
		return msg
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for inbound message")
		return devruntime.InboundIMMessage{}
	}
}

func expectNoInbound(t *testing.T, sub *sharedSubscription) {
	t.Helper()
	select {
	case msg := <-sub.Messages():
		t.Fatalf("unexpected inbound message: %+v", msg)
	case <-time.After(80 * time.Millisecond):
	}
}

func TestSharedBridgeHostRoutesInboundByObjectAndTarget(t *testing.T) {
	_, fb, codex, opencode := newTestSharedHost(t)

	fb.msgs <- rongcloudbridge.Message{ObjectName: "RC:TxtMsg", FromUserID: "app_unihub", TargetID: "app_unihub", ConversationType: 1, Content: "hello"}
	expectNoWait := waitInbound(t, codex)
	if expectNoWait.Content != "hello" || waitInbound(t, opencode).Content != "hello" {
		t.Fatal("RC:TxtMsg must fan out to all local workers")
	}

	fb.msgs <- rongcloudbridge.Message{ObjectName: "command", Content: `{"machineId":"m1","agent":"codex","cmd":"x"}`}
	if got := waitInbound(t, codex); got.ObjectName != "command" || !strings.Contains(got.Content, "codex") {
		t.Fatalf("codex command = %+v", got)
	}
	expectNoInbound(t, opencode)

	// Unaddressed command responses and UI-only frames never reach workers.
	fb.msgs <- rongcloudbridge.Message{ObjectName: "command", Content: `{"action":"getList"}`}
	fb.msgs <- rongcloudbridge.Message{ObjectName: "chat_stream", Content: `{"msg_type":"chat_stream"}`}
	fb.msgs <- rongcloudbridge.Message{ObjectName: "RC:SRSMsg", Content: `{}`}
	expectNoInbound(t, codex)
	expectNoInbound(t, opencode)

	// A later command proves the dropped frames did not poison the fanout.
	fb.msgs <- rongcloudbridge.Message{ObjectName: "command", Content: `{"machineId":"m1","agent":"opencode","cmd":"y"}`}
	if got := waitInbound(t, opencode); got.ObjectName != "command" || !strings.Contains(got.Content, "opencode") {
		t.Fatalf("opencode command = %+v", got)
	}
	expectNoInbound(t, codex)
}

func TestSharedBridgeHostMirrorsLocalPeerSendWithoutSelfEcho(t *testing.T) {
	_, fb, codex, opencode := newTestSharedHost(t)
	ctx := context.Background()

	envelope := `{"kind":"agent_request","machineId":"m1","agent":"codex"}`
	if err := opencode.SendMessage(ctx, "app_unihub", "RC:TxtMsg", envelope); err != nil {
		t.Fatal(err)
	}
	if fb.sentCount() != 1 {
		t.Fatal("outbound RongCloud send was not performed")
	}
	if got := waitInbound(t, codex); got.ObjectName != "RC:TxtMsg" || got.FromUserID != "app_unihub" || got.Content != envelope {
		t.Fatalf("peer message = %+v", got)
	}
	expectNoInbound(t, opencode)

	// Cross-account private sends go only through RongCloud, not to local peers.
	if err := opencode.SendMessage(ctx, "someone_else", "RC:TxtMsg", envelope); err != nil {
		t.Fatal(err)
	}
	expectNoInbound(t, codex)

	// Non-text protocol frames are not mirrored locally.
	if err := opencode.SendMessage(ctx, "app_unihub", "chat_stream", envelope); err != nil {
		t.Fatal(err)
	}
	expectNoInbound(t, codex)
}

func TestMergeWorkerEnvOverrides(t *testing.T) {
	env := mergeWorkerEnv(map[string]string{"AGENTSBB_AGENT_CREDS": "x", "AGENTSBB_SUPERVISED": "1"})
	joined := strings.Join(env, "\n")
	if !strings.Contains(joined, "AGENTSBB_AGENT_CREDS=x") || !strings.Contains(joined, "AGENTSBB_SUPERVISED=1") {
		t.Fatal("worker env overrides missing")
	}
}
