package runtime

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	stdruntime "runtime"
	"strings"
	"sync"
	"time"
	"unicode/utf16"

	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/activity"
	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/agentrun"
	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/artifacts"
	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/cards"
	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/chatstream"
	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/envelope"
	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/opsscope"
	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/permissions"
	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/protocol"
	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/stores"
)

type TurnExecutor interface {
	Run(ctx context.Context, opts agentrun.TurnOptions) (string, error)
}

type AgentTurnExecutor struct{}

func (AgentTurnExecutor) Run(ctx context.Context, opts agentrun.TurnOptions) (string, error) {
	return agentrun.RunAgentTurn(ctx, opts)
}

type DispatcherDeps struct {
	Send       func(ctx context.Context, toUserID, objectName, content string) error
	SendStream func(ctx context.Context, conversationType int, conversationID, objectName, content string) error

	SelfUserID string
	NodeID     string
	// UnifiedAccount turns on the one-account identity model: every message
	// body is an envelope and routing is by MachineID+Agent instead of by
	// RongCloud user id. Off by default so standalone/legacy callers keep the
	// old per-account behavior.
	UnifiedAccount bool
	MachineID      string
	AgentTargetID  string
	// AuthSecret is the device credential secret used to verify
	// server-originated agent_request envelopes and sign agent_reply
	// envelopes. Empty disables agent-to-agent messages.
	AuthSecret string
	// PeerMessenger owns pending direct CLI-to-CLI requests and matches
	// inbound agent_reply envelopes on this runtime's own RongCloud bridge.
	PeerMessenger *PeerMessenger
	AgentName     string
	AgentIdentity string
	ExecPath      string
	Cwd           string
	// Env is the per-agent process environment handed to every spawned
	// provider turn. Nil keeps the device environment (standalone runtime);
	// the in-process multi-agent host sets it per worker so tool subprocesses
	// still see that agent's AGENTSBB_AGENT_CREDS / OPS flags.
	Env                []string
	ReviseSourceDir    string
	ArtifactDir        string
	UploadArtifact     func(ctx context.Context, artifact artifacts.ProducedArtifact) (*UploadedArtifact, error)
	RunModel           string
	MachineOps         bool
	OpsBoundAgents     []string
	UserModels         stores.UserModelStore
	AgentSessions      stores.AgentSessionStore
	AgentDefaultModel  stores.AgentDefaultModelStore
	AnsweredTurns      *stores.AnsweredTurnStore
	Runner             TurnExecutor
	ProbeRuntime       func(action string) (code string, message string)
	LoadModelCatalog   func(ctx context.Context, force bool) (defaultModel interface{}, providers []interface{}, err error)
	PermissionNodeID   string
	PermissionSnapshot func() *permissions.Snapshot
	NodeVersion        string
	Now                func() time.Time
	Logf               func(format string, args ...interface{})
}

type activeStream struct {
	streamID         string
	requestMessageID string
	requesterID      string
	conversationType int
	conversationID   string
	cancel           context.CancelFunc
	quietAbort       bool
}

type htmlCardEntry struct {
	cardID     string
	html       string
	fromUserID string
}

type activeRoleRecommend struct {
	requestID  string
	cancel     context.CancelFunc
	superseded bool
}

type Dispatcher struct {
	deps                 DispatcherDeps
	mu                   sync.Mutex
	activeStreams        map[string]*activeStream
	gateNoticeLastSentAt map[string]int64
	loggedGateReasons    map[string]bool
	htmlCards            map[string]htmlCardEntry
	startedAt            time.Time
	answeredTitleIDs     map[string]bool
	answeredTitleOrder   []string
	activeRoleRecommend  *activeRoleRecommend
	answeredRoleIDs      map[string]bool
	answeredRoleOrder    []string
	pendingInteractions  map[string]*pendingInteraction
}

func NewDispatcher(deps DispatcherDeps) *Dispatcher {
	if deps.Now == nil {
		deps.Now = time.Now
	}
	if deps.NodeID == "" {
		deps.NodeID = deps.SelfUserID
	}
	if deps.Runner == nil {
		deps.Runner = AgentTurnExecutor{}
	}
	return &Dispatcher{
		deps: deps, activeStreams: map[string]*activeStream{},
		gateNoticeLastSentAt: map[string]int64{}, loggedGateReasons: map[string]bool{},
		htmlCards: map[string]htmlCardEntry{}, startedAt: deps.Now(),
		answeredTitleIDs:    map[string]bool{},
		answeredRoleIDs:     map[string]bool{},
		pendingInteractions: map[string]*pendingInteraction{},
	}
}

func (d *Dispatcher) logf(format string, args ...interface{}) {
	if d.deps.Logf != nil {
		d.deps.Logf(format, args...)
	}
}

func (d *Dispatcher) isOwnMessage(msg InboundIMMessage) bool {
	return d.deps.SelfUserID != "" && msg.FromUserID == d.deps.SelfUserID
}

func (d *Dispatcher) nodeID() string {
	if d.deps.NodeID != "" {
		return d.deps.NodeID
	}
	return d.deps.SelfUserID
}

// agentTargetID is this process's virtual node RongCloud id. Clients use it
// to place a unified-account reply/stream back into the virtual conversation
// even though the transport sender is the shared user account.
func (d *Dispatcher) agentTargetID() string {
	if strings.TrimSpace(d.deps.AgentTargetID) != "" {
		return strings.TrimSpace(d.deps.AgentTargetID)
	}
	if !d.deps.UnifiedAccount {
		return d.nodeID()
	}
	return ""
}

// buildFrame fills in unified-account routing metadata when enabled.
func (d *Dispatcher) buildFrame(input chatstream.FrameInput) (string, error) {
	if d.deps.UnifiedAccount {
		input.MachineID = d.deps.MachineID
		input.Agent = d.agentIdentity()
		input.AgentTargetID = d.agentTargetID()
	}
	return chatstream.BuildFrame(input)
}

func (d *Dispatcher) send(ctx context.Context, to, objectName, content string) error {
	if d.deps.Send == nil {
		return errors.New("runtime: Send is not configured")
	}
	return d.deps.Send(ctx, to, objectName, content)
}

func marshalTextEnvelope(content, opsAgent string) string {
	payload := map[string]string{"content": content}
	if opsAgent != "" {
		payload["opsAgent"] = opsAgent
	}
	data, _ := json.Marshal(payload)
	return string(data)
}

// replyEnvelope builds the body for an outgoing agent reply. In unified mode
// it carries kind=machineId+agent+sessionId so the client can attribute the
// reply to the right device; otherwise it keeps the legacy text envelope.
func (d *Dispatcher) replyEnvelope(content, opsAgent, sessionID, targetID string) string {
	if !d.deps.UnifiedAccount {
		return marshalTextEnvelope(content, opsAgent)
	}
	raw, err := envelope.Encode(envelope.Envelope{
		Kind: envelope.KindAgent, MachineID: d.deps.MachineID, Agent: d.agentIdentity(),
		SessionID: sessionID, TargetID: targetID, AgentTargetID: d.agentTargetID(),
		Content: content, OpsAgent: opsAgent,
	})
	if err != nil {
		return marshalTextEnvelope(content, opsAgent)
	}
	return raw
}

// noticeEnvelope is replyEnvelope without a known session/target, used for
// acks and error notices.
func (d *Dispatcher) noticeEnvelope(content string, targetID ...string) string {
	target := ""
	if len(targetID) > 0 {
		target = strings.TrimSpace(targetID[0])
	}
	if target == "" {
		target = d.deps.SelfUserID
	}
	return d.replyEnvelope(content, "", "", target)
}

func (d *Dispatcher) Handle(ctx context.Context, msg InboundIMMessage) error {
	// In unified mode all processes share one account, so fromUserId is the
	// same for the sender and every receiver. The envelope's kind field is the
	// loop guard: agent replies are never executed as fresh instructions.
	if d.deps.UnifiedAccount {
		if env, _ := envelope.Decode(msg.Content); env != nil {
			switch env.Kind {
			case envelope.KindAgent:
				d.logf("im in: dropping agent reply (unified loop guard) agent=%s", env.Agent)
				return nil
			case envelope.KindAgentReply:
				if d.deps.PeerMessenger != nil && d.deps.PeerMessenger.AcceptReply(env, msg.FromUserID) {
					return nil
				}
				d.logf("im in: dropping unmatched agent reply request=%s", env.RequestID)
				return nil
			}
		}
	} else if d.isOwnMessage(msg) {
		d.logf("im in: dropping own message type=%s (loop guard)", msg.ObjectName)
		return nil
	}
	switch msg.ObjectName {
	case "RC:TxtMsg":
		return d.handleText(ctx, msg)
	case "chat_stop":
		return d.handleChatStop(ctx, msg)
	case "card_action":
		return d.handleCardAction(ctx, msg)
	case "command":
		return d.handleCommand(ctx, msg)
	default:
		return nil
	}
}

func (d *Dispatcher) handleText(ctx context.Context, msg InboundIMMessage) error {
	if msg.ConversationType != 1 {
		kind := fmt.Sprintf("unknown(%d)", msg.ConversationType)
		if msg.ConversationType == 3 {
			kind = "group"
		} else if msg.ConversationType == 4 {
			kind = "chatroom"
		}
		var parsed struct {
			Content string `json:"content"`
		}
		if json.Unmarshal([]byte(msg.Content), &parsed) == nil && parsed.Content != "" && IsNewSessionCommand(parsed.Content) {
			cleared := 0
			if d.deps.AgentSessions != nil {
				cleared = stores.ClearSessionsForConversation(d.deps.AgentSessions, msg.TargetID)
			}
			d.logf("im in: %s new-session command room=%s cleared=%d", kind, msg.TargetID, cleared)
			return nil
		}
		d.logf("im in: observing %s broadcast (only private messages are prompts)", kind)
		return nil
	}
	var parsed struct {
		Content  string `json:"content"`
		OpsAgent string `json:"opsAgent"`
	}
	if json.Unmarshal([]byte(msg.Content), &parsed) != nil || parsed.Content == "" {
		return nil
	}
	text := parsed.Content
	entryAgent := parsed.OpsAgent
	envelopeSessionID := ""
	envelopeTargetID := msg.FromUserID
	if envelopeTargetID == "" {
		envelopeTargetID = msg.TargetID
	}
	var agentRequest *envelope.Envelope
	if d.deps.UnifiedAccount {
		env, err := envelope.Decode(msg.Content)
		if err == nil && env != nil {
			if env.Kind == envelope.KindAgentRequest {
				// Server-authenticated agent-to-agent request. The HMAC binds the
				// target identity and content to this device credential, so it
				// bypasses the human private-chat gate below.
				if !envelope.AddressedToTarget(env, d.deps.MachineID, d.agentIdentity()) {
					d.logf("im in: dropping agent_request for machine=%s agent=%s (this process is %s/%s)",
						env.MachineID, env.Agent, d.deps.MachineID, d.agentIdentity())
					return nil
				}
				authOK := false
				if env.PeerAuthExpiresAt > 0 {
					authOK = envelope.VerifyPeerAuth(env, d.deps.AuthSecret, d.deps.PermissionNodeID, d.deps.Now()) &&
						strings.TrimSpace(env.FromTransportID) != "" &&
						strings.TrimSpace(env.FromTransportID) == strings.TrimSpace(msg.FromUserID)
				} else {
					authOK = envelope.VerifySignature(env, d.deps.AuthSecret)
				}
				if !authOK {
					d.logf("im in: dropping agent_request with invalid auth request=%s", env.RequestID)
					return nil
				}
				agentRequest = env
				text = env.Content
				entryAgent = strings.TrimSpace(env.FromAgent)
				if entryAgent == "" {
					entryAgent = "agent"
				}
				envelopeSessionID = strings.TrimSpace(env.SessionID)
				if env.TargetID != "" {
					envelopeTargetID = env.TargetID
				}
			} else {
				// Every process on the shared account sees this message. Only the
				// addressed machine/agent executes it; all others drop it.
				if !envelope.AddressedTo(env, d.deps.MachineID, d.agentIdentity()) {
					d.logf("im in: dropping message for machine=%s agent=%s (this process is %s/%s)",
						env.MachineID, env.Agent, d.deps.MachineID, d.agentIdentity())
					return nil
				}
				text = env.Content
				if env.OpsAgent != "" {
					entryAgent = env.OpsAgent
				} else if env.Agent != "" && env.Agent != "ops" {
					entryAgent = env.Agent
				}
				envelopeSessionID = env.SessionID
				if env.TargetID != "" {
					envelopeTargetID = env.TargetID
				}
			}
		}
	}
	privateSessionKey := d.privateSessionKey(msg.FromUserID, entryAgent)
	// Direct agent-to-agent requests may carry the caller's conversation id in
	// ReplySessionID. Fold it into the local session key so each caller
	// conversation (e.g. each 犇马 session) gets its own resumable agent session
	// instead of sharing the agent's default per-conversation memory.
	if agentRequest != nil {
		if caller := strings.TrimSpace(agentRequest.ReplySessionID); caller != "" {
			privateSessionKey += "::caller=" + caller
		}
	}
	// An explicit sessionId from the envelope wins over the derived key: it
	// is the agent conversation the user wants to continue.
	resumeSessionID := envelopeSessionID
	explicitSession := strings.TrimSpace(resumeSessionID) != ""
	snapshot := d.permissionSnapshot()
	if agentRequest == nil {
		decision := permissions.DecidePrivateChat(snapshot, msg.FromUserID, d.deps.PermissionNodeID, d.deps.AgentName)
		d.logPrivateGate(decision.Reason, msg.FromUserID)
		if !decision.Allow {
			d.sendGateRejectNotice(ctx, decision.Reason, msg.FromUserID)
			return nil
		}
	}
	behaviorPrompt := permissions.BehaviorPromptFor(snapshot, d.deps.PermissionNodeID, d.deps.AgentName)
	fsGate := permissions.FsRestrictionFor(snapshot, d.deps.PermissionNodeID, d.agentIdentity())

	if agentRequest == nil {
		if command := ParseUseModelCommand(text); command != nil {
			return d.handleUseModel(ctx, msg.FromUserID, command)
		}
		if IsNewSessionCommand(text) {
			if d.deps.AgentSessions != nil {
				d.deps.AgentSessions.Clear(privateSessionKey)
			}
			agent := d.deps.AgentName
			if agent == "" {
				agent = d.nodeID()
			}
			if agent == "" {
				agent = "agent"
			}
			return d.send(ctx, msg.FromUserID, "RC:TxtMsg", d.noticeEnvelope(NewSessionAck(VenuePrivate, agent), msg.FromUserID))
		}
	}
	scopedPrompt := text
	if agentRequest != nil {
		scopedPrompt = agentRequestPrompt(agentRequest, text)
	}
	// Ops scope headers belong to admin ops conversations, not inter-agent
	// requests addressed to the ops process through the generic path.
	if d.deps.MachineOps && agentRequest == nil {
		resolution := opsscope.Resolve(text, d.deps.OpsBoundAgents, entryAgent)
		_ = opsscope.WriteScope(resolution.Target, "")
		scopedPrompt = opsscope.WithHeader(text, opsscope.Header(resolution, d.deps.OpsBoundAgents))
	}
	requestMessageID := msg.MessageUID
	if requestMessageID == "" {
		requestMessageID = fmt.Sprintf("req-%d", d.deps.Now().UnixMilli())
	}
	explicitModel := d.resolveUserModel(msg.FromUserID, "")
	var fallback func(out, sessionID string) error
	var onError func(errMsg string) error
	if agentRequest != nil {
		fallback = func(out, sessionID string) error {
			return d.deliverAgentReplyEnvelope(ctx, msg.FromUserID, agentRequest, out, sessionID, "")
		}
		onError = func(errMsg string) error {
			return d.deliverAgentReplyEnvelope(ctx, msg.FromUserID, agentRequest, "", "", errMsg)
		}
	} else {
		fallback = func(out, sessionID string) error {
			replySessionID := sessionID
			if replySessionID == "" {
				replySessionID = privateSessionKey
			}
			return d.deliverAgentReply(ctx, msg.FromUserID, out, entryAgent, replySessionID, envelopeTargetID)
		}
	}
	return d.runStreamedTurn(ctx, streamTurnRequest{
		conversationType: 1,
		conversationID:   msg.FromUserID,
		requestMessageID: requestMessageID,
		requesterID:      msg.FromUserID,
		prompt:           scopedPrompt,
		model:            d.effectiveModel(explicitModel),
		sessionKey:       privateSessionKey,
		resumeSessionID:  resumeSessionID,
		explicitSession:  explicitSession,
		opsAgent:         entryAgent,
		fsRestricted:     fsGate.Restricted,
		behaviorPrompt:   behaviorPromptForTurn(behaviorPrompt, d.deps.AgentName),
		fallback:         fallback,
		onError:          onError,
	})
}

// agentRequestPrompt tells the receiving agent who sent the message so the
// model treats it as an inter-agent instruction and replies normally; the
// generated answer is delivered back to the requester as agent_reply.
func agentRequestPrompt(req *envelope.Envelope, content string) string {
	if req == nil {
		return content
	}
	sender := strings.TrimSpace(req.FromAgent)
	if sender == "" {
		sender = "agent"
	}
	header := fmt.Sprintf("[来自智能体 %s 的消息，requestId=%s。直接输出你的回复内容，它会被回传给对方。]", sender, req.RequestID)
	return header + "\n\n" + content
}

// deliverAgentReplyEnvelope sends the result (or error) of an agent_request
// back to the server as a signed agent_reply envelope. The server broker
// matches RequestID and returns the content to the waiting caller; it never
// re-enters another agent's prompt automatically.
func (d *Dispatcher) deliverAgentReplyEnvelope(ctx context.Context, toUserID string, req *envelope.Envelope, out, sessionID, errMsg string) error {
	if req == nil {
		return nil
	}
	reply := envelope.Envelope{
		Kind:           envelope.KindAgentReply,
		RequestID:      req.RequestID,
		MachineID:      req.FromMachineID,
		Agent:          req.FromAgent,
		SessionID:      sessionID,
		ReplySessionID: req.ReplySessionID,
		TargetID:       req.TargetID,
		AgentTargetID:  d.agentTargetID(),
		FromMachineID:  d.deps.MachineID,
		FromAgent:      d.agentIdentity(),
		FromTargetID:   d.agentTargetID(),
		Content:        out,
		Error:          errMsg,
	}
	// The server broker verifies agent_reply envelopes against the target
	// device secret it used to sign the request. Direct CLI-to-CLI callers
	// ignore this HMAC, so signing unconditionally keeps both paths compatible.
	if secret := strings.TrimSpace(d.deps.AuthSecret); secret != "" {
		reply.Auth = envelope.Sign(reply, secret)
	}
	raw, err := envelope.Encode(reply)
	if err != nil {
		return err
	}
	return d.send(ctx, toUserID, "RC:TxtMsg", raw)
}

func (d *Dispatcher) permissionSnapshot() *permissions.Snapshot {
	if d.deps.PermissionSnapshot == nil {
		return nil
	}
	return d.deps.PermissionSnapshot()
}

func (d *Dispatcher) agentIdentity() string {
	if d.deps.AgentIdentity != "" {
		return d.deps.AgentIdentity
	}
	return d.deps.AgentName
}

// privateSessionKey keeps per-conversation agent sessions isolated when every
// process on the machine logs in with the same shared RongCloud user account.
// The machine id, executing agent and optional ops entry agent are folded into
// the key; legacy mode keeps the historical key shape byte-for-byte.
func (d *Dispatcher) privateSessionKey(userID, entryAgent string) string {
	if !d.deps.UnifiedAccount {
		return PrivateSessionKey(userID, entryAgent)
	}
	identity := d.agentIdentity()
	if strings.EqualFold(identity, "ops") {
		if trimmed := strings.TrimSpace(entryAgent); trimmed != "" {
			identity += ":" + trimmed
		}
	} else if trimmed := strings.TrimSpace(entryAgent); trimmed != "" && !strings.EqualFold(trimmed, identity) {
		identity += ":" + trimmed
	}
	if machine := strings.TrimSpace(d.deps.MachineID); machine != "" {
		identity = machine + ":" + identity
	}
	return PrivateSessionKey(userID, identity)
}

// commandRouteMatches enforces unified-account addressing on non-text protocol
// messages (command / chat_stop / card_action). All agents on the machine see
// the same P2P traffic because they share one RongCloud account; without this
// filter every agent would answer a request addressed to one of them.
func (d *Dispatcher) commandRouteMatches(raw string) bool {
	if !d.deps.UnifiedAccount {
		return true
	}
	var meta struct {
		MachineID string `json:"machineId"`
		Agent     string `json:"agent"`
	}
	if json.Unmarshal([]byte(raw), &meta) != nil {
		return false
	}
	machine := strings.TrimSpace(meta.MachineID)
	agent := strings.TrimSpace(meta.Agent)
	if machine == "" && agent == "" {
		return false
	}
	if machine != "" && !strings.EqualFold(machine, d.deps.MachineID) {
		return false
	}
	if agent != "" && !strings.EqualFold(agent, d.agentIdentity()) {
		return false
	}
	return true
}

func (d *Dispatcher) logPrivateGate(reason, fromUserID string) {
	node := d.deps.PermissionNodeID
	if node == "" {
		node = d.deps.AgentName
	}
	switch reason {
	case permissions.GateUnrestricted:
		return
	case permissions.GateNoSnapshot:
		d.logf("im in: 私聊闸门无权限快照，降级放行（fail-open，不是 allowPrivate=true） from=%s node=%s", fromUserID, node)
	case permissions.GateEmptyAgents:
		d.logf("im in: 权限快照为空表，私聊闸门降级放行（empty-agents） from=%s node=%s", fromUserID, node)
	case permissions.GateDeniedStranger:
		d.logf("im in: private chat dropped (allowPrivate=false, denied-stranger) from=%s node=%s", fromUserID, node)
	case permissions.GatePeerAgent:
		d.logf("im in: private chat dropped (peer-agent, 对方是另一个 agent 节点，不自动续轮) from=%s node=%s", fromUserID, node)
	case permissions.GateNoAgentEntry:
		d.logf("im in: private chat dropped (no-agent-entry) from=%s node=%s", fromUserID, node)
	case permissions.GateUnclaimedOpen, permissions.GateOwner:
		d.mu.Lock()
		seen := d.loggedGateReasons[reason]
		if !seen {
			d.loggedGateReasons[reason] = true
		}
		d.mu.Unlock()
		if seen {
			return
		}
		if reason == permissions.GateUnclaimedOpen {
			d.logf("未认领设备，私聊闸门降级放行：allowPrivate=false 但 ownerUserId 为空（from=%s）", fromUserID)
		} else {
			d.logf("im in: private chat allowed for device owner (from=%s)", fromUserID)
		}
	}
}

func (d *Dispatcher) sendGateRejectNotice(ctx context.Context, reason, fromUserID string) {
	if reason != permissions.GateNoAgentEntry && reason != permissions.GateDeniedStranger {
		return
	}
	now := d.deps.Now().UnixMilli()
	d.mu.Lock()
	last := d.gateNoticeLastSentAt[fromUserID]
	if last != 0 && now >= last && now-last < 60_000 {
		d.mu.Unlock()
		return
	}
	if len(d.gateNoticeLastSentAt) >= 256 {
		d.gateNoticeLastSentAt = map[string]int64{}
	}
	d.gateNoticeLastSentAt[fromUserID] = now
	d.mu.Unlock()
	agent := d.deps.AgentName
	if agent == "" {
		agent = d.deps.PermissionNodeID
	}
	if agent == "" {
		agent = "agent"
	}
	notice := "（" + agent + " 本轮无法响应：管理员未开放该节点的私聊权限）"
	if reason == permissions.GateNoAgentEntry {
		notice = "（" + agent + " 本轮无法响应：本节点未获得私聊授权，请在管理后台检查权限配置）"
	}
	if err := d.send(ctx, fromUserID, "RC:TxtMsg", d.noticeEnvelope(notice, fromUserID)); err != nil {
		d.logf("private gate notice send failed: %v", err)
	}
}

func jsStringLen(text string) int {
	return len(utf16.Encode([]rune(text)))
}

func sanitizeCardID(cardID string) string {
	var b strings.Builder
	for _, r := range cardID {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	if b.Len() == 0 {
		return "_"
	}
	return b.String()
}

func (d *Dispatcher) deliverAgentReply(ctx context.Context, toUserID, out, opsAgent, sessionID, targetID string) error {
	result := cards.ExtractHtmlFence(out)
	if len(result.Blocks) == 0 {
		return d.send(ctx, toUserID, "RC:TxtMsg", d.replyEnvelope(out, opsAgent, sessionID, targetID))
	}
	cardID := fmt.Sprintf("card-%d-%s", d.deps.Now().UnixMilli(), randomStreamSuffix())
	html := strings.Join(result.Blocks, "\n")
	d.mu.Lock()
	d.htmlCards[cardID] = htmlCardEntry{cardID: cardID, html: html, fromUserID: toUserID}
	d.mu.Unlock()
	payload := map[string]interface{}{
		"msg_type": "card_message",
		"card":     cards.BuildHtmlCard(cardID, result.Rest, html),
	}
	if d.deps.UnifiedAccount {
		payload["machineId"] = d.deps.MachineID
		payload["agent"] = d.agentIdentity()
		payload["agentTargetId"] = d.agentTargetID()
		if opsAgent != "" {
			payload["ops_agent"] = opsAgent
		}
	}
	data, _ := json.Marshal(payload)
	return d.send(ctx, toUserID, "card_message", string(data))
}

func (d *Dispatcher) findHtmlCard(cardID, fromUserID string) (htmlCardEntry, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	entry, ok := d.htmlCards[cardID]
	if !ok || entry.fromUserID != fromUserID {
		return htmlCardEntry{}, false
	}
	return entry, true
}

func (d *Dispatcher) handleCardAction(ctx context.Context, msg InboundIMMessage) error {
	if !d.commandRouteMatches(msg.Content) {
		d.logf("im in: dropping card_action for another machine/agent")
		return nil
	}
	var action struct {
		CardID string            `json:"cardId"`
		Action cardActionPayload `json:"action"`
	}
	if json.Unmarshal([]byte(msg.Content), &action) != nil {
		return nil
	}
	if action.Action.Type == "permission" || action.Action.Type == "answer" {
		if msg.ConversationType != 1 {
			return nil
		}
		return d.handleInteractionAction(ctx, msg, action.Action)
	}
	if action.Action.Kind != "html_revise" {
		return nil
	}
	instruction := ""
	if action.Action.Payload != nil {
		if value, ok := action.Action.Payload["inputValue"].(string); ok && strings.TrimSpace(value) != "" {
			instruction = strings.TrimSpace(value)
		} else if value, ok := action.Action.Payload["instruction"].(string); ok && strings.TrimSpace(value) != "" {
			instruction = strings.TrimSpace(value)
		}
	}
	if instruction == "" {
		return nil
	}
	entry, ok := d.findHtmlCard(action.CardID, msg.FromUserID)
	if !ok {
		return d.send(ctx, msg.FromUserID, "RC:TxtMsg", d.noticeEnvelope("未找到对应的 HTML 卡片，请重新生成。", msg.FromUserID))
	}
	prompt := cards.HtmlRevisePrompt(entry.html, instruction)
	sourcePath := ""
	if jsStringLen(prompt) > agentrun.ArgvPromptMaxChars {
		dir := d.deps.ReviseSourceDir
		if dir == "" {
			dir = os.TempDir()
		}
		sourcePath = filepath.Join(dir, "cm-revise-"+sanitizeCardID(entry.cardID)+".html")
		if err := os.WriteFile(sourcePath, []byte(entry.html), 0o600); err == nil {
			prompt = cards.HtmlReviseFromFilePrompt(sourcePath, instruction, jsStringLen(entry.html))
		} else {
			sourcePath = ""
		}
	}
	if sourcePath != "" {
		defer os.Remove(sourcePath)
	}
	sessionKey := TurnSessionKey(VenuePrivate, msg.FromUserID)
	snapshot := d.permissionSnapshot()
	fsGate := permissions.FsRestrictionFor(snapshot, d.deps.PermissionNodeID, d.agentIdentity())
	behaviorPrompt := permissions.BehaviorPromptFor(snapshot, d.deps.PermissionNodeID, d.deps.AgentName)
	model := d.effectiveModel(d.resolveUserModel(msg.FromUserID, ""))
	out, err := d.withSessionResume(ctx, sessionKey, func(resumeID string) (string, error) {
		return d.deps.Runner.Run(ctx, agentrun.TurnOptions{
			ExecPath: d.deps.ExecPath, AgentName: d.deps.AgentName, AgentIdentity: d.deps.AgentIdentity,
			Prompt: prompt, Model: model, SessionKey: sessionKey, ResumeSessionID: resumeID,
			Cwd: d.deps.Cwd, Env: d.deps.Env, FsRestricted: fsGate.Restricted, BehaviorPrompt: behaviorPrompt,
			OnSessionID: func(id string) {
				if d.deps.AgentSessions != nil {
					d.deps.AgentSessions.Set(sessionKey, id)
				}
			},
		})
	})
	if err != nil {
		return d.send(ctx, msg.FromUserID, "RC:TxtMsg", d.noticeEnvelope("生成失败: "+err.Error(), msg.FromUserID))
	}
	result := cards.ExtractHtmlFence(out)
	if len(result.Blocks) == 0 {
		return d.send(ctx, msg.FromUserID, "RC:TxtMsg", d.noticeEnvelope(out, msg.FromUserID))
	}
	html := strings.Join(result.Blocks, "\n")
	d.mu.Lock()
	d.htmlCards[entry.cardID] = htmlCardEntry{cardID: entry.cardID, html: html, fromUserID: entry.fromUserID}
	d.mu.Unlock()
	payload := map[string]interface{}{
		"msg_type": "card_update", "cardId": entry.cardID, "mode": "replace",
		"card": cards.BuildHtmlCard(entry.cardID, result.Rest, html),
	}
	data, _ := json.Marshal(payload)
	return d.send(ctx, entry.fromUserID, "card_update", string(data))
}

func (d *Dispatcher) resolveUserModel(userID, fallback string) string {
	if d.deps.UserModels != nil {
		if route, ok := d.deps.UserModels.Get(userID); ok && route != "" {
			return route
		}
	}
	return fallback
}

func (d *Dispatcher) effectiveModel(explicit string) string {
	deviceDefault := ""
	if d.deps.AgentDefaultModel != nil {
		if route, ok := d.deps.AgentDefaultModel.Get(); ok {
			deviceDefault = route
		}
	}
	return stores.ResolveTurnModel(explicit, deviceDefault, d.deps.RunModel)
}

func (d *Dispatcher) handleUseModel(ctx context.Context, fromUserID string, command *UseModelCommand) error {
	store := d.deps.UserModels
	if store == nil {
		return d.send(ctx, fromUserID, "RC:TxtMsg", d.noticeEnvelope("本节点不支持按用户切换模型，请在设备管理里调整默认模型。", fromUserID))
	}
	switch command.Kind {
	case UseModelSet:
		store.Set(fromUserID, command.Route)
	case UseModelClear:
		store.Set(fromUserID, "")
	}
	current := ""
	if value, ok := store.Get(fromUserID); ok {
		current = value
	}
	return d.send(ctx, fromUserID, "RC:TxtMsg", d.noticeEnvelope(FormatUseModelAck(command, current), fromUserID))
}

func (d *Dispatcher) HandleRuntimeRecovery(ctx context.Context, msg InboundIMMessage, req *RuntimeRecoveryRequest) error {
	code := "not_found"
	message := "runtime binary not found"
	if d.deps.ProbeRuntime != nil {
		code, message = d.deps.ProbeRuntime(req.Action)
	} else if d.deps.ExecPath != "" {
		found := false
		if strings.ContainsAny(d.deps.ExecPath, "/\\") {
			if info, err := os.Stat(d.deps.ExecPath); err == nil && !info.IsDir() {
				found = true
			}
		} else if _, err := exec.LookPath(d.deps.ExecPath); err == nil {
			found = true
		}
		if found {
			code = "ready"
			message = "runtime binary present"
		}
	}
	response := struct {
		MsgType         string `json:"msg_type"`
		ProtocolVersion int    `json:"protocolVersion"`
		RequestID       string `json:"requestId"`
		Timestamp       int64  `json:"timestamp"`
		Code            string `json:"code"`
		Message         string `json:"message"`
		Data            struct {
			Runtime string `json:"runtime"`
			Worker  string `json:"worker"`
			Agent   string `json:"agent"`
		} `json:"data"`
	}{
		MsgType: RuntimeRecoveryResponseType, ProtocolVersion: 1, RequestID: req.RequestID,
		Timestamp: d.deps.Now().UnixMilli(), Code: code, Message: message,
	}
	response.Data.Runtime = code
	response.Data.Worker = "online"
	response.Data.Agent = d.deps.AgentName
	data, _ := json.Marshal(response)
	return d.send(ctx, msg.FromUserID, "command", string(data))
}

func (d *Dispatcher) handleModelCatalog(ctx context.Context, msg InboundIMMessage, req *ModelCatalogRequest) error {
	var defaultModel interface{}
	providers := []interface{}{}
	if d.deps.LoadModelCatalog != nil {
		if model, list, err := d.deps.LoadModelCatalog(ctx, req.Refresh); err == nil {
			defaultModel = model
			if list != nil {
				providers = list
			}
		} else {
			d.logf("model catalog load failed: %v", err)
		}
	}
	payload := map[string]interface{}{
		"msg_type": "discussion_model_catalog_response", "protocolVersion": 2,
		"requestId": req.RequestID, "defaultModel": defaultModel, "providers": providers,
		"timestamp": d.deps.Now().UnixMilli(),
	}
	data, _ := json.Marshal(payload)
	return d.send(ctx, msg.FromUserID, "command", string(data))
}

func (d *Dispatcher) handleAgentDefaultModel(ctx context.Context, msg InboundIMMessage, req *AgentDefaultModelRequest) error {
	var errText string
	var model *string
	if d.deps.AgentDefaultModel == nil {
		errText = "本节点不支持设置默认模型"
	} else {
		if req.Model == nil {
			d.deps.AgentDefaultModel.Set("")
		} else {
			d.deps.AgentDefaultModel.Set(*req.Model)
		}
		if current, ok := d.deps.AgentDefaultModel.Get(); ok {
			value := current
			model = &value
		}
	}
	payload := map[string]interface{}{
		"msg_type": "discussion_agent_default_model_response", "protocolVersion": 2,
		"requestId": req.RequestID, "ok": errText == "", "model": model,
		"timestamp": d.deps.Now().UnixMilli(),
	}
	if errText != "" {
		payload["error"] = errText
	}
	data, _ := json.Marshal(payload)
	return d.send(ctx, msg.FromUserID, "command", string(data))
}

func (d *Dispatcher) handleDeviceStatus(ctx context.Context, msg InboundIMMessage, req *DeviceStatusRequest) error {
	now := d.deps.Now()
	if IsStaleDeviceStatusRequest(req, now.UnixMilli()) {
		d.logf("device status: skipping stale request %s", req.RequestID)
		return nil
	}
	table := map[string]string{}
	if d.deps.AgentSessions != nil {
		table = d.deps.AgentSessions.Snapshot()
	}
	sessions := SessionsFromTable(table)
	var mem stdruntime.MemStats
	stdruntime.ReadMemStats(&mem)
	uptime := now.Sub(d.startedAt).Seconds()
	diagnostics := BuildRuntimeDiagnostics(os.Getpid(), uptime, float64(mem.Sys), d.deps.AgentName, len(sessions))
	report := BuildDeviceStatusReport(req, DeviceStatusSnapshot{
		Version: d.deps.NodeVersion, AgentName: d.deps.AgentName,
		Sessions: sessions, Diagnostics: diagnostics,
	}, now.UnixMilli())
	if err := d.send(ctx, msg.FromUserID, "command", report); err != nil {
		return err
	}
	d.logf("device status: answered %s (%d session(s))", req.RequestID, len(sessions))
	return nil
}

func (d *Dispatcher) handleTitleSummarize(ctx context.Context, msg InboundIMMessage, cmd *protocol.CommandContent) error {
	req := ParseTitleSummarizeRequest(cmd)
	if req == nil {
		return nil
	}
	now := d.deps.Now()
	if req.HasTimestamp {
		age := now.UnixMilli() - req.Timestamp
		if age > StaleTitleSummarizeRequest.Milliseconds() {
			d.logf("title summarize: skipping stale request %s (%dms old)", req.RequestID, age)
			return nil
		}
	}
	d.mu.Lock()
	answered := d.answeredTitleIDs[req.RequestID]
	d.mu.Unlock()
	if answered {
		d.logf("title summarize: skipping replayed request %s", req.RequestID)
		return nil
	}
	start := now
	fsGate := permissions.FsRestrictionFor(d.permissionSnapshot(), d.deps.PermissionNodeID, d.agentIdentity())
	out, err := d.deps.Runner.Run(ctx, agentrun.TurnOptions{
		ExecPath: d.deps.ExecPath, AgentName: d.deps.AgentName, AgentIdentity: d.deps.AgentIdentity,
		Prompt: BuildTitleSummarizePrompt(req), Model: d.effectiveModel(req.Model),
		Cwd: d.deps.Cwd, Env: d.deps.Env, FsRestricted: fsGate.Restricted,
		Timeout: time.Duration(req.TimeoutMs) * time.Millisecond, Lean: true,
	})
	elapsed := d.deps.Now().Sub(start).Milliseconds()
	var reply string
	if err != nil {
		message := err.Error()
		if message == "" {
			message = "agent turn failed"
		}
		d.logf("title summarize: agent turn failed for %s: %s", req.RequestID, message)
		reply = BuildTitleSummarizeError(req.RequestID, message, &elapsed)
	} else if title, ok := ParseTitleOutput(out); ok {
		reply = BuildTitleSummarizeResponse(req.RequestID, title, &elapsed)
		d.logf("title summarize: answered %s with %q in %dms", req.RequestID, title, elapsed)
	} else {
		reply = BuildTitleSummarizeError(req.RequestID, "title summary invalid", &elapsed)
	}
	if err := d.send(ctx, msg.FromUserID, "command", reply); err != nil {
		return err
	}
	d.mu.Lock()
	if !d.answeredTitleIDs[req.RequestID] {
		d.answeredTitleIDs[req.RequestID] = true
		d.answeredTitleOrder = append(d.answeredTitleOrder, req.RequestID)
	}
	for len(d.answeredTitleOrder) > 256 {
		oldest := d.answeredTitleOrder[0]
		d.answeredTitleOrder = d.answeredTitleOrder[1:]
		delete(d.answeredTitleIDs, oldest)
	}
	d.mu.Unlock()
	return nil
}

func (d *Dispatcher) handleRoleRecommend(ctx context.Context, msg InboundIMMessage, cmd *protocol.CommandContent) error {
	req := ParseRoleRecommendRequest(cmd)
	if req == nil {
		return nil
	}
	if req.HasTimestamp {
		age := d.deps.Now().UnixMilli() - req.Timestamp
		if age > StaleRoleRecommendRequestMs {
			d.logf("role recommend: skipping stale request %s (%dms old)", req.RequestID, age)
			return nil
		}
	}
	d.mu.Lock()
	if d.answeredRoleIDs[req.RequestID] {
		d.mu.Unlock()
		d.logf("role recommend: skipping replayed request %s (already answered)", req.RequestID)
		return nil
	}
	supersededID := ""
	if previous := d.activeRoleRecommend; previous != nil {
		supersededID = previous.requestID
		previous.superseded = true
		previous.cancel()
	}
	turnCtx, cancel := context.WithCancel(ctx)
	state := &activeRoleRecommend{requestID: req.RequestID, cancel: cancel}
	d.activeRoleRecommend = state
	d.mu.Unlock()
	defer cancel()
	if supersededID != "" {
		d.logf("role recommend: aborting superseded request %s (new %s)", supersededID, req.RequestID)
	}
	start := d.deps.Now()
	d.logf("role recommend: request %s max_roles=%d from %s", req.RequestID, req.MaxRoles, msg.FromUserID)
	fsGate := permissions.FsRestrictionFor(d.permissionSnapshot(), d.deps.PermissionNodeID, d.agentIdentity())
	out, err := d.deps.Runner.Run(turnCtx, agentrun.TurnOptions{
		ExecPath: d.deps.ExecPath, AgentName: d.deps.AgentName, AgentIdentity: d.deps.AgentIdentity,
		Prompt: BuildRoleRecommendPrompt(req), Model: d.effectiveModel(req.Model),
		Cwd: d.deps.Cwd, Env: d.deps.Env, FsRestricted: fsGate.Restricted,
		Timeout: time.Duration(req.TimeoutMs) * time.Millisecond, Lean: true,
	})
	elapsed := d.deps.Now().Sub(start).Milliseconds()
	if d.finishActiveRoleRecommend(state) {
		d.logf("role recommend: superseded request %s aborted after %dms", req.RequestID, elapsed)
		d.rememberAnsweredRole(req.RequestID)
		return nil
	}
	var reply string
	if err != nil {
		message := err.Error()
		if message == "" {
			message = "agent turn failed"
		}
		d.logf("role recommend: agent turn failed for %s: %s", req.RequestID, message)
		reply = BuildRoleRecommendationError(req.RequestID, message, &elapsed)
	} else if roles, ok := ParseRoleRecommendationOutput(out, req.MaxRoles); ok {
		reply = BuildRoleRecommendationResponse(req.RequestID, roles, &elapsed)
		d.logf("role recommend: answered %s with %d role(s) in %dms", req.RequestID, len(roles), elapsed)
	} else {
		d.logf("role recommend: could not parse an answer for %s", req.RequestID)
		reply = BuildRoleRecommendationError(req.RequestID, "role recommendation invalid", &elapsed)
	}
	if err := d.send(ctx, msg.FromUserID, "command", reply); err != nil {
		return err
	}
	d.rememberAnsweredRole(req.RequestID)
	return nil
}

func (d *Dispatcher) finishActiveRoleRecommend(state *activeRoleRecommend) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	superseded := state.superseded
	if d.activeRoleRecommend == state {
		d.activeRoleRecommend = nil
	}
	return superseded
}

func (d *Dispatcher) rememberAnsweredRole(requestID string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.answeredRoleIDs[requestID] {
		return
	}
	d.answeredRoleIDs[requestID] = true
	d.answeredRoleOrder = append(d.answeredRoleOrder, requestID)
	for len(d.answeredRoleOrder) > roleRecommendAnsweredCacheLimit {
		oldest := d.answeredRoleOrder[0]
		d.answeredRoleOrder = d.answeredRoleOrder[1:]
		delete(d.answeredRoleIDs, oldest)
	}
}

func (d *Dispatcher) handleDiscussionCancel(ctx context.Context, msg InboundIMMessage, cancel *DiscussionCancelRequest) error {
	d.mu.Lock()
	var candidates []*activeStream
	for _, stream := range d.activeStreams {
		switch {
		case cancel.TargetRequestID != "":
			if stream.requestMessageID == cancel.TargetRequestID {
				candidates = append(candidates, stream)
			}
		case cancel.ChatroomID != "":
			if stream.conversationID == cancel.ChatroomID {
				candidates = append(candidates, stream)
			}
		default:
			if stream.conversationType != 1 {
				candidates = append(candidates, stream)
			}
		}
	}
	alreadyTerminal := false
	if len(candidates) == 0 && cancel.TargetRequestID != "" && d.deps.AnsweredTurns != nil {
		_, alreadyTerminal = d.deps.AnsweredTurns.Get(cancel.TargetRequestID)
	}
	for _, stream := range candidates {
		stream.quietAbort = true
	}
	d.mu.Unlock()
	for _, stream := range candidates {
		stream.cancel()
	}
	result := "not_started"
	if len(candidates) > 0 {
		result = "cancelled"
	} else if alreadyTerminal {
		result = "already_terminal"
	}
	abortedID := ""
	if len(candidates) > 0 {
		abortedID = candidates[0].requestMessageID
	}
	ack := BuildDiscussionCancelAck(cancel, DiscussionCancelAckOptions{
		SelfUserID: d.deps.SelfUserID, AbortedRequestID: abortedID, Result: result,
		Now: d.deps.Now().UnixMilli(),
	})
	if err := d.send(ctx, msg.FromUserID, "command", ack); err != nil {
		d.logf("discussion_cancel: ack send failed: %v", err)
	}
	d.logf("discussion_cancel: result=%s discussion=%s room=%s target_req=%s aborted=%s",
		result, cancel.DiscussionID, cancel.ChatroomID, cancel.TargetRequestID, abortedID)
	return nil
}

func (d *Dispatcher) handleCommand(ctx context.Context, msg InboundIMMessage) error {
	if !d.commandRouteMatches(msg.Content) {
		d.logf("im in: dropping command for another machine/agent")
		return nil
	}
	if req := ParseDeviceStatusRequest(msg.Content); req != nil {
		return d.handleDeviceStatus(ctx, msg, req)
	}
	if req := ParseModelCatalogRequest(msg.Content); req != nil {
		return d.handleModelCatalog(ctx, msg, req)
	}
	if req := ParseAgentDefaultModelRequest(msg.Content); req != nil {
		return d.handleAgentDefaultModel(ctx, msg, req)
	}
	if req := ParseRuntimeRecoveryRequest(msg.Content); req != nil {
		return d.HandleRuntimeRecovery(ctx, msg, req)
	}
	if cancel := ParseDiscussionCancelRequest(msg.Content); cancel != nil {
		return d.handleDiscussionCancel(ctx, msg, cancel)
	}
	cmd := protocol.DecodeCommandContent(msg.Content)
	if cmd == nil || cmd.Service != "discussion" {
		return nil
	}
	if cmd.Action == TitleSummarizeAction {
		return d.handleTitleSummarize(ctx, msg, cmd)
	}
	if cmd.Action == RoleRecommendAction {
		return d.handleRoleRecommend(ctx, msg, cmd)
	}
	if cmd.Action == "reset_session" {
		convID := firstNonEmptyParam(cmd.Params, "conversation_id", "chatroom_id", "chatroomId", "group_id", "groupId")
		if convID == "" {
			return nil
		}
		cleared := 0
		if d.deps.AgentSessions != nil {
			cleared = stores.ClearSessionsForConversation(d.deps.AgentSessions, convID)
		}
		d.logf("im in: reset_session conversation=%s cleared=%d", convID, cleared)
		return nil
	}
	if cmd.Action != "your_turn" {
		return nil
	}
	params := cmd.Params
	if params == nil {
		params = map[string]interface{}{}
	}
	replyTo := stringParam(params, "chatroom_id")
	if replyTo == "" {
		replyTo = msg.FromUserID
	}
	persona := strings.TrimSpace(stringParam(params, "role_prompt"))
	convParam := intParam(params, "conversation_type")
	venue := ResolveTurnVenue(convParam, persona)
	prompt := ""
	if venue == VenueGroup || venue == VenueChatroom {
		if persona != "" {
			prompt = persona
		} else if venue == VenueGroup {
			prompt = "[group chat] 用户刚在群里发言，请直接回应用户。"
		} else {
			prompt = "[chatroom] 用户刚在聊天室发言，请直接回应用户。"
		}
	} else {
		round := "?"
		if value, ok := intParamOK(params, "round"); ok {
			round = fmt.Sprintf("%d", value)
		}
		order := "?"
		if value, ok := intParamOK(params, "speaking_order"); ok {
			order = fmt.Sprintf("%d", value)
		}
		lines := []string{fmt.Sprintf("[discussion] round=%s speaking_order=%s", round, order)}
		if roleName := stringParam(params, "role_name"); roleName != "" {
			lines = append(lines, "role: "+roleName)
		}
		lines = append(lines, "Answer as this node in the discussion.")
		if persona != "" {
			lines = append(lines, "\n"+persona, "Stay in character. Do not repeat or summarise these instructions.")
		}
		prompt = strings.Join(lines, "\n")
	}
	convType := 1
	if convParam == 3 || convParam == 4 || convParam == 1 {
		convType = convParam
	}
	requesterID := stringParam(params, "requester_id")
	if requesterID == "" {
		requesterID = msg.FromUserID
	}
	if d.deps.AnsweredTurns != nil {
		if prior, ok := d.deps.AnsweredTurns.Get(cmd.RequestID); ok {
			return d.replayAnsweredTurn(ctx, cmd.RequestID, prior, replyTo)
		}
	}
	explicitModel := d.resolveUserModel(requesterID, stringParam(params, "model"))
	fsGate := permissions.FsRestrictionFor(d.permissionSnapshot(), d.deps.PermissionNodeID, d.agentIdentity())
	return d.runStreamedTurn(ctx, streamTurnRequest{
		conversationType: convType,
		conversationID:   replyTo,
		requestMessageID: cmd.RequestID,
		requesterID:      requesterID,
		prompt:           prompt,
		model:            d.effectiveModel(explicitModel),
		sessionKey:       TurnSessionKey(venue, replyTo),
		heartbeat:        TurnNeedsHeartbeat(venue),
		yourTurnFrom:     msg.FromUserID,
		fsRestricted:     fsGate.Restricted,
		terse:            venue != VenuePrivate,
		fallback: func(out string, _ string) error {
			result, _ := protocol.EncodeCommandResult(cmd.RequestID, protocol.ResultKindText, map[string]interface{}{"content": out})
			return d.send(ctx, replyTo, "command", result)
		},
		onError: func(errMsg string) error {
			result, _ := protocol.EncodeCommandResult(cmd.RequestID, protocol.ResultKindError, map[string]interface{}{"error": errMsg})
			return d.send(ctx, replyTo, "command", result)
		},
	})
}

func stringParam(params map[string]interface{}, key string) string {
	value, _ := params[key].(string)
	return value
}

func intParam(params map[string]interface{}, key string) int {
	value, _ := intParamOK(params, key)
	return value
}

func intParamOK(params map[string]interface{}, key string) (int, bool) {
	value, ok := params[key].(float64)
	if !ok {
		return 0, false
	}
	return int(value), true
}

func firstNonEmptyParam(params map[string]interface{}, keys ...string) string {
	for _, key := range keys {
		if value := stringParam(params, key); value != "" {
			return value
		}
	}
	return ""
}

func (d *Dispatcher) locateActiveStream(msg InboundIMMessage, streamID, requestMessageID string) (*activeStream, string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if stream := d.activeStreams[streamID]; stream != nil {
		return stream, "stream"
	}
	if requestMessageID != "" {
		for _, stream := range d.activeStreams {
			if stream.requestMessageID == requestMessageID {
				return stream, "request"
			}
		}
	}
	var matches []*activeStream
	for _, stream := range d.activeStreams {
		if stream.conversationType == msg.ConversationType && stream.conversationID == msg.FromUserID {
			matches = append(matches, stream)
		}
	}
	if len(matches) == 1 {
		return matches[0], "conversation"
	}
	return nil, ""
}

func (d *Dispatcher) handleChatStop(ctx context.Context, msg InboundIMMessage) error {
	if !d.commandRouteMatches(msg.Content) {
		d.logf("im in: dropping chat_stop for another machine/agent")
		return nil
	}
	stop := chatstream.ParseChatStopRequest(msg.Content)
	if stop == nil {
		return nil
	}
	found, matchedBy := d.locateActiveStream(msg, stop.StreamID, stop.RequestMessageID)
	status := "rejected"
	code := "no_active_task"
	if found != nil {
		status = "accepted"
		code = "stop_requested"
		d.mu.Lock()
		delete(d.activeStreams, found.streamID)
		d.mu.Unlock()
		found.cancel()
		d.logf("chat_stop: accepted stream=%s match=%s req=%s", found.streamID, matchedBy, found.requestMessageID)
	} else {
		d.logf("chat_stop: rejected no_active_task stream=%s", stop.StreamID)
	}
	result := struct {
		MsgType         string `json:"msg_type"`
		ProtocolVersion int    `json:"protocol_version"`
		RequestID       string `json:"request_id"`
		StreamID        string `json:"stream_id"`
		NodeID          string `json:"node_id"`
		Status          string `json:"status"`
		Code            string `json:"code"`
		MachineID       string `json:"machineId,omitempty"`
		Agent           string `json:"agent,omitempty"`
		AgentTargetID   string `json:"agentTargetId,omitempty"`
	}{
		MsgType: "chat_stop_result", ProtocolVersion: 1, RequestID: stop.RequestID,
		StreamID: stop.StreamID, NodeID: d.nodeID(), Status: status, Code: code,
		MachineID: d.deps.MachineID, Agent: d.agentIdentity(), AgentTargetID: d.agentTargetID(),
	}
	data, _ := json.Marshal(result)
	_ = d.send(ctx, msg.FromUserID, "chat_stop_result", string(data))
	return nil
}

func (d *Dispatcher) replayAnsweredTurn(ctx context.Context, requestID string, prior stores.AnsweredTurn, replyTo string) error {
	if d.deps.SendStream != nil {
		frame, _ := d.buildFrame(chatstream.FrameInput{
			StreamID: prior.StreamID, RequestMessageID: requestID, RequesterID: prior.RequesterID,
			NodeID: d.nodeID(), ConversationType: prior.ConversationType, ConversationID: prior.ConversationID,
			Seq: prior.Seq, Status: chatstream.StatusCompleted, Text: prior.Text,
		})
		for _, wire := range chatstream.EncodeWireFrames(frame) {
			if err := d.deps.SendStream(ctx, prior.ConversationType, prior.ConversationID, wire.ObjectName, wire.Content); err != nil {
				d.logf("answered turn replay frame failed: %v", err)
			}
		}
	}
	result, _ := protocol.EncodeCommandResult(requestID, protocol.ResultKindText, map[string]interface{}{"content": prior.Text})
	if err := d.send(ctx, replyTo, "command", result); err != nil {
		d.logf("answered turn replay result failed: %v", err)
	}
	d.logf("im in: replaying answered turn req=%s text=%d — agent not re-run", requestID, len(prior.Text))
	return nil
}

type streamTurnRequest struct {
	conversationType int
	conversationID   string
	requestMessageID string
	requesterID      string
	prompt           string
	model            string
	sessionKey       string
	resumeSessionID  string
	// explicitSession is true when resumeSessionID came from the caller's
	// message envelope: it must be honoured, never replaced by a fresh session.
	explicitSession bool
	// sessionID is the actual agent session id for this turn (resumed or newly
	// created). It is carried on every frame/reply so clients can pin it.
	sessionID      string
	opsAgent       string
	heartbeat      bool
	yourTurnFrom   string
	fsRestricted   bool
	terse          bool
	behaviorPrompt string
	fallback       func(out, sessionID string) error
	onError        func(errMsg string) error
}

type turnEmitter struct {
	d        *Dispatcher
	ctx      context.Context
	req      streamTurnRequest
	streamID string
	terminal bool
}

func (e *turnEmitter) emit(seq int, status chatstream.Status, text, reasoning, errorCode string, activitySteps []activity.Step, timeline []chatstream.TimelineEntry) {
	if e.d.deps.SendStream == nil {
		return
	}
	frame, err := e.d.buildFrame(chatstream.FrameInput{
		StreamID: e.streamID, RequestMessageID: e.req.requestMessageID,
		RequesterID: e.req.requesterID, NodeID: e.d.nodeID(),
		ConversationType: e.req.conversationType, ConversationID: e.req.conversationID,
		Seq: seq, Status: status, Text: text, Reasoning: reasoning,
		OpsAgent: e.req.opsAgent, Activity: activitySteps, Timeline: timeline, ErrorCode: errorCode,
		SessionID: e.req.sessionID,
	})
	if err != nil {
		return
	}
	isTerminal := status == chatstream.StatusCompleted || status == chatstream.StatusFailed || status == chatstream.StatusCancelled
	if isTerminal {
		e.terminal = true
	}
	retries := []time.Duration{0, 200 * time.Millisecond}
	if isTerminal {
		retries = []time.Duration{0, 400 * time.Millisecond, 900 * time.Millisecond, 1800 * time.Millisecond, 3 * time.Second, 5 * time.Second}
	}
	for _, wire := range chatstream.EncodeWireFrames(frame) {
		for attempt, delay := range retries {
			if delay > 0 {
				select {
				case <-e.ctx.Done():
					return
				case <-time.After(delay):
				}
			}
			if err := e.d.deps.SendStream(e.ctx, e.req.conversationType, e.req.conversationID, wire.ObjectName, wire.Content); err == nil {
				break
			} else if attempt == len(retries)-1 {
				e.d.logf("stream frame send failed: %v", err)
			}
		}
	}
}

func randomStreamSuffix() string {
	buf := make([]byte, 3)
	if _, err := rand.Read(buf); err != nil {
		return fmt.Sprintf("%06x", time.Now().UnixNano()&0xffffff)
	}
	return hex.EncodeToString(buf)
}

func (d *Dispatcher) withSessionResume(ctx context.Context, sessionKey string, run func(resumeID string) (string, error)) (string, error) {
	resumeID := ""
	if sessionKey != "" && d.deps.AgentSessions != nil {
		if value, ok := d.deps.AgentSessions.Get(sessionKey); ok {
			resumeID = value
		}
	}
	out, err := run(resumeID)
	if err != nil && resumeID != "" && stores.IsStaleSessionError(err) {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		d.logf("resume failed for %s (%s); retrying with a fresh session", sessionKey, resumeID)
		if d.deps.AgentSessions != nil {
			d.deps.AgentSessions.Clear(sessionKey)
		}
		return run("")
	}
	return out, err
}

// resumeIDFor returns the agent session id to continue. An explicit id from
// the incoming envelope wins; otherwise the stored session for this key is
// used (legacy behavior).
func (d *Dispatcher) resumeIDFor(req streamTurnRequest) string {
	if strings.TrimSpace(req.resumeSessionID) != "" {
		return strings.TrimSpace(req.resumeSessionID)
	}
	if req.sessionKey != "" && d.deps.AgentSessions != nil {
		if value, ok := d.deps.AgentSessions.Get(req.sessionKey); ok {
			return value
		}
	}
	return ""
}

// runOneTurn runs one agent turn, resolving the resume id from the envelope
// or the local session store.
func (d *Dispatcher) runOneTurn(ctx context.Context, req streamTurnRequest, prompt string, onPermissionRequest func(agentrun.AcpPermissionRequest), opts ...func(*agentrun.TurnOptions)) (string, error) {
	resumeID := d.resumeIDFor(req)
	sessionKey := req.sessionKey
	// openclaw keys sessions by --session-key instead of a resume id; when the
	// caller pinned a sessionId, use it as the key so the turn lands in that
	// session bucket rather than the default per-conversation key.
	identity := d.deps.AgentName
	if identity == "" {
		identity = d.deps.AgentIdentity
	}
	if req.explicitSession && resumeID != "" && strings.EqualFold(identity, "openclaw") {
		sessionKey = resumeID
	}
	base := agentrun.TurnOptions{
		ExecPath: d.deps.ExecPath, AgentName: d.deps.AgentName, AgentIdentity: d.deps.AgentIdentity,
		Prompt: prompt, Model: req.model, SessionKey: sessionKey, ResumeSessionID: resumeID,
		StrictResume: req.explicitSession,
		Cwd:          d.deps.Cwd, Env: d.deps.Env, FsRestricted: req.fsRestricted, BehaviorPrompt: req.behaviorPrompt,
		Terse: req.terse, OnPermissionRequest: onPermissionRequest,
	}
	for _, apply := range opts {
		apply(&base)
	}
	out, err := d.deps.Runner.Run(ctx, base)
	if err != nil && base.ResumeSessionID != "" && stores.IsStaleSessionError(err) {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if req.explicitSession {
			return "", fmt.Errorf("指定的会话 %s 不存在或无法续接: %w", base.ResumeSessionID, err)
		}
		d.logf("resume failed for %s (%s); retrying with a fresh session", req.sessionKey, base.ResumeSessionID)
		if req.sessionKey != "" && d.deps.AgentSessions != nil {
			d.deps.AgentSessions.Clear(req.sessionKey)
		}
		base.ResumeSessionID = ""
		return d.deps.Runner.Run(ctx, base)
	}
	return out, err
}

func (d *Dispatcher) runStreamedTurn(ctx context.Context, req streamTurnRequest) error {
	streamID := "stream-" + req.requestMessageID + "-" + randomStreamSuffix()
	turnCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	activeSessionID := d.resumeIDFor(req)
	req.sessionID = activeSessionID
	stream := &activeStream{
		streamID: streamID, requestMessageID: req.requestMessageID, requesterID: req.requesterID,
		conversationType: req.conversationType, conversationID: req.conversationID, cancel: cancel,
	}
	d.mu.Lock()
	d.activeStreams[streamID] = stream
	d.mu.Unlock()
	defer func() {
		d.mu.Lock()
		if d.activeStreams[streamID] == stream {
			delete(d.activeStreams, streamID)
		}
		d.mu.Unlock()
	}()
	artifactSnapshot := d.snapshotArtifacts()
	var onPermissionRequest func(agentrun.AcpPermissionRequest)
	if req.conversationType == 1 {
		sessionKey := interactionSessionKey(req)
		onPermissionRequest = func(permission agentrun.AcpPermissionRequest) {
			d.registerProtocolPermissionInteraction(ctx, permission, req.requesterID, sessionKey)
		}
	}

	if d.deps.SendStream == nil {
		out, err := d.runOneTurn(turnCtx, req, req.prompt, onPermissionRequest, func(opts *agentrun.TurnOptions) {
			opts.OnSessionID = func(id string) {
				if id != "" {
					activeSessionID = id
					if req.sessionKey != "" && d.deps.AgentSessions != nil {
						d.deps.AgentSessions.Set(req.sessionKey, id)
					}
				}
			}
		})
		if err != nil {
			if turnCtx.Err() != nil {
				return nil
			}
			if req.onError != nil {
				_ = req.onError(err.Error())
			}
			return nil
		}
		uploaded := d.collectArtifacts(ctx, artifactSnapshot)
		out = d.ensureVisibleReply(out, uploaded)
		if req.conversationType == 1 {
			out = d.emitInteractionCardsFromText(ctx, out, req.requesterID, interactionSessionKey(req))
		}
		if req.fallback != nil {
			if err := req.fallback(out, activeSessionID); err != nil {
				d.logf("fallback send failed: %v", err)
				return nil
			}
		}
		d.sendArtifactMessages(ctx, req.conversationType, req.conversationID, uploaded)
		return nil
	}

	emitter := &turnEmitter{d: d, ctx: ctx, req: req, streamID: streamID}
	seq := 0
	emitter.emit(seq, chatstream.StatusProcessing, "", "", "", nil, nil)
	seq++
	var snapshot, reasoningSnapshot string
	var activitySnapshot []activity.Step
	var timeline []chatstream.TimelineEntry
	nativeQuestionHandled := false
	lastSent := d.deps.Now()
	appendStepIDs := func(steps []activity.Step) {
		seen := map[string]bool{}
		for _, entry := range timeline {
			if entry[0] == "s" {
				seen[entry[1]] = true
			}
		}
		for _, step := range steps {
			if step.ID != "" && !seen[step.ID] {
				seen[step.ID] = true
				timeline = append(timeline, chatstream.TimelineEntry{"s", step.ID})
			}
		}
	}
	sendDelta := func(delta, reasoningDelta string, steps []activity.Step) {
		if turnCtx.Err() != nil {
			return
		}
		if delta != "" {
			snapshot += delta
		}
		if reasoningDelta != "" {
			reasoningSnapshot += reasoningDelta
			if len(timeline) > 0 && timeline[len(timeline)-1][0] == "r" {
				timeline[len(timeline)-1][1] += reasoningDelta
			} else {
				timeline = append(timeline, chatstream.TimelineEntry{"r", reasoningDelta})
			}
		}
		if steps != nil {
			appendStepIDs(steps)
			activitySnapshot = append([]activity.Step(nil), steps...)
			if req.conversationType == 1 && !nativeQuestionHandled {
				if d.handleNativeQuestionActivity(ctx, steps, req.requesterID, interactionSessionKey(req)) {
					nativeQuestionHandled = true
					cancel()
					return
				}
			}
		}
		textOnly := delta != "" && reasoningDelta == "" && steps == nil
		interval := 900 * time.Millisecond
		if textOnly {
			interval = 200 * time.Millisecond
		}
		now := d.deps.Now()
		if now.Sub(lastSent) < interval {
			return
		}
		lastSent = now
		emitter.emit(seq, chatstream.StatusStreaming, snapshot, reasoningSnapshot, "", activitySnapshot, timeline)
		seq++
	}

	currentPrompt := req.prompt
	continuationUsed := false
	var out string
	var err error
	for {
		out, err = d.runOneTurn(turnCtx, req, currentPrompt, onPermissionRequest,
			func(opts *agentrun.TurnOptions) {
				opts.OnChunk = func(delta string) { sendDelta(delta, "", nil) }
				opts.OnReasoningChunk = func(chunk string) { sendDelta("", chunk, nil) }
				opts.OnActivity = func(steps []activity.Step) { sendDelta("", "", steps) }
				opts.OnSessionID = func(id string) {
					if id != "" {
						activeSessionID = id
						emitter.req.sessionID = id
					}
					if req.sessionKey != "" && d.deps.AgentSessions != nil {
						d.deps.AgentSessions.Set(req.sessionKey, id)
					}
				}
				opts.Logf = d.logf
			})
		if err == nil {
			break
		}
		if turnCtx.Err() != nil {
			if !emitter.terminal {
				emitter.emit(seq, chatstream.StatusCancelled, snapshot, reasoningSnapshot, "", activitySnapshot, timeline)
			}
			return nil
		}
		var incomplete *agentrun.TurnIncompleteError
		if !continuationUsed && errors.As(err, &incomplete) && incomplete.Code == agentrun.TurnAgentIncompleteCode && incomplete.FailedStep != nil {
			continuationUsed = true
			currentPrompt = agentrun.BuildAutoContinuationPrompt(req.prompt, incomplete)
			d.logf("auto-continue: conv=%d/%s req=%s step=%s", req.conversationType, req.conversationID, req.requestMessageID, incomplete.FailedStep.Label)
			continue
		}
		break
	}
	if err != nil {
		if turnCtx.Err() != nil {
			if !emitter.terminal {
				emitter.emit(seq, chatstream.StatusCancelled, snapshot, reasoningSnapshot, "", activitySnapshot, timeline)
			}
			return nil
		}
		errMsg := err.Error()
		code := agentrun.TurnAgentFailedCode
		failedText := snapshot
		var incomplete *agentrun.TurnIncompleteError
		if errors.As(err, &incomplete) {
			code = incomplete.Code
			if incomplete.PartialText != "" {
				failedText = incomplete.PartialText
			}
		} else {
			code = agentrun.ClassifyTurnError(errMsg)
		}
		d.logf("stream turn failed: conv=%d/%s req=%s code=%s (%s) err=%s", req.conversationType, req.conversationID, req.requestMessageID, code, agentrun.DescribeTurnError(code), errMsg)
		emitter.emit(seq, chatstream.StatusFailed, failedText, reasoningSnapshot, code, activitySnapshot, timeline)
		if req.onError != nil {
			_ = req.onError(errMsg)
		}
		return nil
	}
	if turnCtx.Err() != nil {
		if !emitter.terminal {
			emitter.emit(seq, chatstream.StatusCancelled, snapshot, reasoningSnapshot, "", activitySnapshot, timeline)
		}
		return nil
	}
	uploaded := d.collectArtifacts(ctx, artifactSnapshot)
	visibleText := out
	if visibleText == "" {
		visibleText = snapshot
	}
	visibleText = d.ensureVisibleReply(visibleText, uploaded)
	if req.explicitSession && req.resumeSessionID != "" && activeSessionID != "" && activeSessionID != req.resumeSessionID {
		err = fmt.Errorf("指定的会话 %s 无法续接（实际使用了新会话 %s）", req.resumeSessionID, activeSessionID)
		if req.onError != nil {
			_ = req.onError(err.Error())
		}
		if !emitter.terminal {
			emitter.emit(seq, chatstream.StatusFailed, snapshot, reasoningSnapshot, agentrun.TurnAgentFailedCode, activitySnapshot, timeline)
		}
		return nil
	}
	if req.conversationType == 1 {
		visibleText = d.emitInteractionCardsFromText(ctx, visibleText, req.requesterID, interactionSessionKey(req))
	}
	terminalSeq := seq
	emitter.emit(terminalSeq, chatstream.StatusCompleted, visibleText, reasoningSnapshot, "", activitySnapshot, timeline)
	seq++
	if req.fallback != nil {
		if err := req.fallback(visibleText, activeSessionID); err != nil {
			d.logf("fallback send failed: %v", err)
			if req.onError != nil {
				_ = req.onError(err.Error())
			}
			return nil
		}
	}
	if d.deps.AnsweredTurns != nil && req.requestMessageID != "" {
		d.deps.AnsweredTurns.Remember(req.requestMessageID, stores.AnsweredTurn{
			At: d.deps.Now().UnixMilli(), StreamID: streamID, Seq: terminalSeq, Text: visibleText,
			RequesterID: req.requesterID, ConversationType: req.conversationType, ConversationID: req.conversationID,
		})
	}
	d.sendArtifactMessages(ctx, req.conversationType, req.conversationID, uploaded)
	return nil
}
