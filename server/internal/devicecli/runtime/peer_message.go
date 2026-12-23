package runtime

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/envelope"
)

// PeerRoute is the server-resolved direct delivery route of another agent.
type PeerRoute struct {
	NodeID            string
	MachineID         string
	Agent             string
	VirtualTargetID   string
	TransportTargetID string
	UnifiedAccount    bool
	PeerAuth          string
	PeerAuthExpiresAt int64
}

type PeerReply struct {
	RequestID          string
	Content            string
	ResponderSessionID string
	Err                string
}

type PeerMessengerDeps struct {
	Send func(ctx context.Context, toUserID, content string) error
	// LookupRoute asks the server only for addressing/authorization metadata
	// (POST /api/claw/agent-messages/route). No message content is sent there.
	LookupRoute     func(ctx context.Context, to string) (PeerRoute, error)
	AuthSecret      string
	AgentNodeID     string
	MachineID       string
	AgentIdentity   string
	AgentTargetID   string
	TransportUserID string
	Now             func() time.Time
	Logf            func(format string, args ...interface{})
}

type peerPending struct {
	targetTransportID string
	targetMachineID   string
	targetAgent       string
	reply             chan PeerReply
}

type cachedPeerRoute struct {
	route       PeerRoute
	cachedUntil time.Time
}

// PeerMessenger implements direct CLI-to-CLI agent messaging: the server is
// consulted only for a target route + short-lived peer auth token; the actual
// request/reply envelopes travel over this runtime's existing RongCloud
// connection directly to/from the other owner's shared account.
type PeerMessenger struct {
	deps PeerMessengerDeps

	mu      sync.Mutex
	pending map[string]*peerPending
	cache   map[string]cachedPeerRoute
}

func NewPeerMessenger(deps PeerMessengerDeps) *PeerMessenger {
	if deps.Now == nil {
		deps.Now = time.Now
	}
	if deps.Logf == nil {
		deps.Logf = func(string, ...interface{}) {}
	}
	return &PeerMessenger{
		deps: deps, pending: map[string]*peerPending{}, cache: map[string]cachedPeerRoute{},
	}
}

func newPeerRequestID() string {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err == nil {
		return "amsg_" + hex.EncodeToString(buf)
	}
	return fmt.Sprintf("amsg_%d", time.Now().UnixNano())
}

func (m *PeerMessenger) routeFor(ctx context.Context, to string) (PeerRoute, error) {
	if m == nil || m.deps.LookupRoute == nil {
		return PeerRoute{}, errors.New("peer messaging is not configured")
	}
	to = strings.TrimSpace(to)
	if to == "" {
		return PeerRoute{}, errors.New("target agent is required")
	}
	now := m.deps.Now()
	m.mu.Lock()
	if cached, ok := m.cache[to]; ok && now.Before(cached.cachedUntil) && cached.route.PeerAuthExpiresAt > now.Unix()+60 {
		m.mu.Unlock()
		return cached.route, nil
	}
	m.mu.Unlock()
	route, err := m.deps.LookupRoute(ctx, to)
	if err != nil {
		return PeerRoute{}, err
	}
	if !route.UnifiedAccount || strings.TrimSpace(route.MachineID) == "" || strings.TrimSpace(route.Agent) == "" || strings.TrimSpace(route.TransportTargetID) == "" {
		return PeerRoute{}, errors.New("target agent route is incomplete or not in unified-account mode")
	}
	until := now.Add(2 * time.Minute)
	if exp := time.Unix(route.PeerAuthExpiresAt, 0).Add(-30 * time.Second); exp.Before(until) {
		until = exp
	}
	if until.After(now) {
		m.mu.Lock()
		m.cache[to] = cachedPeerRoute{route: route, cachedUntil: until}
		m.mu.Unlock()
	}
	return route, nil
}

// SendAndWait sends a signed agent_request directly over RongCloud and waits
// for the target agent's agent_reply on the same connection.
func (m *PeerMessenger) SendAndWait(ctx context.Context, to, sessionID, replySessionID, content string) (PeerReply, error) {
	if m == nil || m.deps.Send == nil {
		return PeerReply{}, errors.New("peer messaging transport is not configured")
	}
	content = strings.TrimSpace(content)
	if content == "" {
		return PeerReply{}, errors.New("message content is required")
	}
	if strings.TrimSpace(m.deps.TransportUserID) == "" || strings.TrimSpace(m.deps.AgentNodeID) == "" {
		return PeerReply{}, errors.New("this runtime has no shared-account identity for direct messaging")
	}
	route, err := m.routeFor(ctx, to)
	if err != nil {
		return PeerReply{}, err
	}
	m.deps.Logf("peer message: route resolved target=%s/%s transport=%s", route.MachineID, route.Agent, route.TransportTargetID)
	requestID := newPeerRequestID()
	env := envelope.Envelope{
		Kind: envelope.KindAgentRequest, RequestID: requestID,
		MachineID: route.MachineID, Agent: route.Agent,
		SessionID: strings.TrimSpace(sessionID), ReplySessionID: strings.TrimSpace(replySessionID),
		TargetID: route.TransportTargetID, AgentTargetID: route.VirtualTargetID,
		FromMachineID: m.deps.MachineID, FromAgent: m.deps.AgentIdentity,
		FromTargetID: m.deps.AgentTargetID, FromNodeID: m.deps.AgentNodeID,
		FromTransportID: m.deps.TransportUserID,
		Auth:            route.PeerAuth, PeerAuthExpiresAt: route.PeerAuthExpiresAt,
		Content: content,
	}
	raw, err := envelope.Encode(env)
	if err != nil {
		return PeerReply{}, err
	}
	pending := &peerPending{
		targetTransportID: route.TransportTargetID,
		targetMachineID:   route.MachineID,
		targetAgent:       route.Agent,
		reply:             make(chan PeerReply, 1),
	}
	m.mu.Lock()
	m.pending[requestID] = pending
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		delete(m.pending, requestID)
		m.mu.Unlock()
	}()
	m.deps.Logf("peer message: sending request=%s", requestID)
	if err := m.deps.Send(ctx, route.TransportTargetID, raw); err != nil {
		m.deps.Logf("peer message: send failed request=%s err=%v", requestID, err)
		return PeerReply{}, err
	}
	m.deps.Logf("peer message: sent request=%s, waiting for reply", requestID)
	select {
	case <-ctx.Done():
		m.deps.Logf("peer message: wait timeout request=%s", requestID)
		return PeerReply{}, ctx.Err()
	case reply := <-pending.reply:
		if reply.Err != "" {
			return reply, errors.New(reply.Err)
		}
		return reply, nil
	}
}

// AcceptReply matches an inbound direct agent_reply against a locally pending
// request. It returns true only when the reply belongs to this runtime's
// pending request; unmatched replies are ignored by the dispatcher.
func (m *PeerMessenger) AcceptReply(env *envelope.Envelope, fromUserID string) bool {
	if m == nil || env == nil || env.Kind != envelope.KindAgentReply {
		return false
	}
	requestID := strings.TrimSpace(env.RequestID)
	if requestID == "" {
		return false
	}
	m.mu.Lock()
	pending := m.pending[requestID]
	if pending != nil {
		delete(m.pending, requestID)
	}
	m.mu.Unlock()
	if pending == nil {
		return false
	}
	if strings.TrimSpace(fromUserID) != pending.targetTransportID {
		m.deps.Logf("peer reply dropped: sender %s != expected %s (request=%s)", fromUserID, pending.targetTransportID, requestID)
		return false
	}
	if !strings.EqualFold(strings.TrimSpace(env.FromMachineID), pending.targetMachineID) ||
		!strings.EqualFold(strings.TrimSpace(env.FromAgent), pending.targetAgent) {
		m.deps.Logf("peer reply dropped: responder %s/%s != expected %s/%s (request=%s)",
			env.FromMachineID, env.FromAgent, pending.targetMachineID, pending.targetAgent, requestID)
		return false
	}
	reply := PeerReply{
		RequestID: requestID, Content: env.Content,
		ResponderSessionID: strings.TrimSpace(env.SessionID), Err: strings.TrimSpace(env.Error),
	}
	select {
	case pending.reply <- reply:
	default:
	}
	return true
}
