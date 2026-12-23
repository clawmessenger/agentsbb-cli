package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/chatstream"
	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/envelope"
	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/protocol"
	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/stores"
)

type InboundIMMessage struct {
	ObjectName       string
	FromUserID       string
	ToUserID         string
	TargetID         string
	ConversationType int
	Content          string
	MessageUID       string
}

type LoopTransport interface {
	Messages() <-chan InboundIMMessage
	SelfUserID() string
	SendMessage(ctx context.Context, toUserID, objectName, content string) error
	SendMessageTo(ctx context.Context, conversationType int, targetID, objectName, content string) error
}

type LoopDispatcher interface {
	Handle(ctx context.Context, msg InboundIMMessage) error
	HandleRuntimeRecovery(ctx context.Context, msg InboundIMMessage, req *RuntimeRecoveryRequest) error
}

type LoopOptions struct {
	Transport         LoopTransport
	Dispatcher        LoopDispatcher
	ProcessedUIDsPath string
	Dedupe            *stores.InboundReplayDedupe
	Logf              func(format string, args ...interface{})
	Now               func() time.Time
	// UnifiedAccount enables envelope-based routing. Loop drops agent replies
	// and user instructions addressed to a different machine/agent before
	// they reach the per-conversation queue.
	UnifiedAccount bool
	MachineID      string
	AgentName      string
	AgentTargetID  string
}

// Loop consumes inbound RongCloud messages, applies loop/replay guards,
// fast-path routing and per-conversation queueing, and accounts dispatched
// UIDs only after successful handling.
type Loop struct {
	opts   LoopOptions
	dedupe *stores.InboundReplayDedupe
	queue  *SessionQueue

	logMu   sync.Mutex
	asyncWG sync.WaitGroup
}

func NewLoop(opts LoopOptions) *Loop {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	dedupe := opts.Dedupe
	if dedupe == nil {
		dedupe = stores.NewInboundReplayDedupe(stores.InboundReplayDedupeOpts{Path: opts.ProcessedUIDsPath})
	}
	l := &Loop{opts: opts, dedupe: dedupe}
	l.queue = NewSessionQueue(SessionQueueOpts{
		ConcurrencyPerConversation: 1,
		QueueDepth:                 1,
		OnError: func(err interface{}) {
			l.logf("queued task failed: %v", err)
		},
	})
	return l
}

func (l *Loop) logf(format string, args ...interface{}) {
	if l.opts.Logf == nil {
		return
	}
	l.logMu.Lock()
	defer l.logMu.Unlock()
	l.opts.Logf(format, args...)
}

func (l *Loop) selfUserID() string {
	if l.opts.Transport == nil {
		return ""
	}
	return l.opts.Transport.SelfUserID()
}

func (l *Loop) Run(ctx context.Context) error {
	if l.opts.Transport == nil || l.opts.Dispatcher == nil {
		return errors.New("runtime: Transport and Dispatcher are required")
	}
	defer l.dedupe.Flush()
	inbound := l.opts.Transport.Messages()
	for {
		select {
		case <-ctx.Done():
			return nil
		case msg, ok := <-inbound:
			if !ok {
				return nil
			}
			l.HandleMessage(ctx, msg)
		}
	}
}

func (l *Loop) HandleMessage(ctx context.Context, msg InboundIMMessage) {
	l.logf("im in: type=%s from=%s conv=%d", msg.ObjectName, msg.FromUserID, msg.ConversationType)
	if l.opts.UnifiedAccount {
		env, _ := envelope.Decode(msg.Content)
		if env != nil {
			if env.Kind == envelope.KindAgent {
				l.logf("im in: dropping agent reply (unified loop guard) agent=%s", env.Agent)
				return
			}
			// Direct agent_reply envelopes are matched against this runtime's
			// pending peer requests by the dispatcher; only their recipient
			// routing is filtered here.
			if env.Kind == envelope.KindAgentReply && (env.MachineID != "" || env.Agent != "") &&
				!envelope.AddressedToTarget(env, l.opts.MachineID, l.opts.AgentName) {
				l.logf("im in: dropping agent reply addressed to machine=%s agent=%s", env.MachineID, env.Agent)
				return
			}
			if (env.Kind == envelope.KindUser || env.Kind == envelope.KindAgentRequest) &&
				(env.MachineID != "" || env.Agent != "") &&
				!envelope.AddressedToTarget(env, l.opts.MachineID, l.opts.AgentName) {
				l.logf("im in: dropping message addressed to machine=%s agent=%s", env.MachineID, env.Agent)
				return
			}
		}
	} else if self := l.selfUserID(); self != "" && msg.FromUserID == self {
		l.logf("im in: dropping own message (loop guard)")
		return
	}
	if l.opts.UnifiedAccount {
		switch msg.ObjectName {
		case "RC:TxtMsg":
			// Already envelope-filtered above.
		case "command", "chat_stop", "card_action":
			if !routeFieldsMatch(msg.Content, l.opts.MachineID, l.opts.AgentName) {
				l.logf("im in: dropping %s for another machine/agent", msg.ObjectName)
				return
			}
		default:
			// Under the shared account RongCloud echoes every agent's outbound
			// frames (chat_stream / chat_stop_result / card_* / RC:SRSMsg ...)
			// to every process. They are protocol output, never instructions:
			// drop them before the session queue. Enqueueing them made a newly
			// bound agent's history replay overflow the queue and emit a burst
			// of agent_busy failure frames.
			return
		}
	}
	if l.dedupe.IsDuplicate(msg.MessageUID) {
		l.logf("im in: dropping replayed message uid=%s", msg.MessageUID)
		return
	}
	key := ConversationKeyOf(msg.ConversationType, msg.TargetID)
	if msg.ObjectName == "command" {
		if ParseModelCatalogRequest(msg.Content) != nil {
			l.dispatchFast(ctx, msg, "dispatch failed", false, nil)
			return
		}
		if ParseAgentDefaultModelRequest(msg.Content) != nil {
			l.dispatchFast(ctx, msg, "dispatch failed", false, nil)
			return
		}
		if req := ParseRuntimeRecoveryRequest(msg.Content); req != nil {
			l.dispatchFast(ctx, msg, "runtime recovery failed", true, req)
			return
		}
		if cmd := protocol.DecodeCommandContent(msg.Content); cmd != nil &&
			cmd.Service == "discussion" && cmd.Action == RoleRecommendAction {
			l.dispatchFast(ctx, msg, "role recommend failed", false, nil)
			return
		}
	}
	if msg.ObjectName == "chat_stop" {
		dropped := l.queue.DropWaiting(key)
		if dropped > 0 {
			l.logf("chat_stop: dropped %d queued message(s) for %s", dropped, key)
		}
		l.dispatchFast(ctx, msg, "dispatch failed", false, nil)
		return
	}
	accepted := l.queue.Enqueue(key, func() {
		if err := l.opts.Dispatcher.Handle(ctx, msg); err != nil {
			l.logf("dispatch failed: %v", err)
			return
		}
		l.dedupe.MarkProcessed(msg.MessageUID)
	}, func() {
		l.sendDropNotice(ctx, msg, chatstream.StatusCancelled, "")
	})
	if !accepted {
		l.sendDropNotice(ctx, msg, chatstream.StatusFailed, "agent_busy")
	}
}

func (l *Loop) dispatchFast(ctx context.Context, msg InboundIMMessage, errorLabel string, recovery bool, req *RuntimeRecoveryRequest) {
	l.asyncWG.Add(1)
	go func() {
		defer l.asyncWG.Done()
		var err error
		if recovery {
			err = l.opts.Dispatcher.HandleRuntimeRecovery(ctx, msg, req)
		} else {
			err = l.opts.Dispatcher.Handle(ctx, msg)
		}
		if err != nil {
			l.logf("%s: %v", errorLabel, err)
			return
		}
		l.dedupe.MarkProcessed(msg.MessageUID)
	}()
}

func (l *Loop) sendDropNotice(ctx context.Context, msg InboundIMMessage, status chatstream.Status, errorCode string) {
	if msg.ConversationType != 1 {
		return
	}
	self := l.selfUserID()
	if self == "" {
		return
	}
	requestMessageID := msg.MessageUID
	if requestMessageID == "" {
		requestMessageID = fmt.Sprintf("req-%d", l.opts.Now().UnixMilli())
	}
	suffix := "stopped"
	if status == chatstream.StatusFailed {
		suffix = "busy"
	}
	frame, err := chatstream.BuildFrame(chatstream.FrameInput{
		StreamID:         "stream-" + requestMessageID + "-" + suffix,
		RequestMessageID: requestMessageID,
		RequesterID:      msg.FromUserID,
		NodeID:           self,
		ConversationType: 1,
		ConversationID:   msg.FromUserID,
		Seq:              0,
		Status:           status,
		Text:             "",
		ErrorCode:        errorCode,
		MachineID:        l.unifiedMachineID(),
		Agent:            l.unifiedAgent(),
		AgentTargetID:    l.unifiedAgentTargetID(),
	})
	if err != nil {
		return
	}
	l.asyncWG.Add(1)
	go func() {
		defer l.asyncWG.Done()
		_ = l.opts.Transport.SendMessage(ctx, msg.FromUserID, "chat_stream", frame)
	}()
}

// routeFieldsMatch mirrors Dispatcher.commandRouteMatches for the pre-queue
// fast path. Non-text protocol traffic on the shared account must carry the
// target machineId+agent; unaddressed messages are dropped rather than letting
// every agent on the machine execute or reject the request.
func routeFieldsMatch(raw, machineID, agent string) bool {
	var meta struct {
		MachineID string `json:"machineId"`
		Agent     string `json:"agent"`
	}
	if json.Unmarshal([]byte(raw), &meta) != nil {
		return false
	}
	gotMachine := strings.TrimSpace(meta.MachineID)
	gotAgent := strings.TrimSpace(meta.Agent)
	if gotMachine == "" && gotAgent == "" {
		return false
	}
	if gotMachine != "" && !strings.EqualFold(gotMachine, machineID) {
		return false
	}
	if gotAgent != "" && !strings.EqualFold(gotAgent, agent) {
		return false
	}
	return true
}

func (l *Loop) unifiedMachineID() string {
	if !l.opts.UnifiedAccount {
		return ""
	}
	return l.opts.MachineID
}

func (l *Loop) unifiedAgent() string {
	if !l.opts.UnifiedAccount {
		return ""
	}
	return l.opts.AgentName
}

func (l *Loop) unifiedAgentTargetID() string {
	if !l.opts.UnifiedAccount {
		return ""
	}
	return l.opts.AgentTargetID
}

// Idle waits until queue work and fire-and-forget dispatches/notices finish.
func (l *Loop) Idle() {
	l.queue.Idle()
	l.asyncWG.Wait()
}

func (l *Loop) Flush() {
	l.dedupe.Flush()
}

func (l *Loop) Dedupe() *stores.InboundReplayDedupe {
	return l.dedupe
}
