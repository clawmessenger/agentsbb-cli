// Package envelope implements the unified AgentsBB IM message envelope.
//
// After the "one account" identity change, a user, every agent on every
// machine, and the ops agent all connect to RongCloud with the SAME user
// account. There is no longer an IM account per agent to isolate messages,
// so every message body carries routing metadata:
//
//	kind       "user" (an instruction from the human) or "agent" (a reply
//	           from one of the user's agents). Replaces the old
//	           fromUserId == selfUserId loop guard, which becomes useless
//	           once all processes share one account.
//	machineId  the machine the message is addressed to (or replies from).
//	agent      the agent identity on that machine (e.g. codex, ops).
//	sessionId  the agent conversation/session id used to resume context.
//	targetId   the RongCloud conversation id (private peer user id, group
//	           id or chatroom id). The transport message already carries it;
//	           it is duplicated here so the business layer routes uniformly.
//	content    the human-readable text. Legacy bodies are plain
//	           {"content": "...", "opsAgent": "..."}; Decode accepts them.
//
// Encoding never emits the legacy shape: once a process opts into the unified
// account it speaks the envelope on both send and receive.
package envelope

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strconv"
	"strings"
	"time"
)

const (
	KindUser         = "user"
	KindAgent        = "agent"
	KindAgentRequest = "agent_request"
	KindAgentReply   = "agent_reply"
)

// Envelope is the wire shape of an AgentsBB IM text message body.
type Envelope struct {
	Kind      string `json:"kind,omitempty"`
	MachineID string `json:"machineId,omitempty"`
	Agent     string `json:"agent,omitempty"`
	SessionID string `json:"sessionId,omitempty"`
	TargetID  string `json:"targetId,omitempty"`
	// AgentTargetID is the virtual agent/node RongCloud id (the conversation
	// id clients render). In the single-account model TargetID is the physical
	// transport target (the shared user id), so clients need this extra field
	// to put an inbound message back into the right virtual conversation.
	AgentTargetID string `json:"agentTargetId,omitempty"`
	Content       string `json:"content"`
	// Agent-to-agent routing (see runtime.dispatcher deliverAgentReplyEnvelope).
	RequestID       string `json:"requestId,omitempty"`
	ReplySessionID  string `json:"replySessionId,omitempty"`
	FromMachineID   string `json:"fromMachineId,omitempty"`
	FromAgent       string `json:"fromAgent,omitempty"`
	FromTargetID    string `json:"fromTargetId,omitempty"`
	FromNodeID      string `json:"fromNodeId,omitempty"`
	FromTransportID string `json:"fromTransportId,omitempty"`
	// Auth is an HMAC-SHA256 over SigningString() using the target device
	// credential secret. It authenticates server-originated agent_request
	// envelopes (which bypass the human private-chat gate) and lets the server
	// verify agent_reply envelopes sent by devices.
	Auth string `json:"auth,omitempty"`
	// PeerAuthExpiresAt is set on direct CLI-to-CLI agent_request envelopes.
	// In that mode Auth is the short-lived peer capability token signed by the
	// server with the target device secret (see SignPeerAuth).
	PeerAuthExpiresAt int64  `json:"peerAuthExpiresAt,omitempty"`
	Error             string `json:"error,omitempty"`
	// OpsAgent is kept for backwards compatibility with the legacy private
	// ops flow. New callers should use Agent + Kind instead.
	OpsAgent string `json:"opsAgent,omitempty"`
}

func marshalNoHTML(value interface{}) (string, error) {
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return "", err
	}
	return strings.TrimSuffix(buf.String(), string([]byte{10})), nil
}

// Encode writes the envelope to a JSON string. machineId/agent/sessionId/
// targetId are emitted only when non-empty so callers can build partial
// envelopes (e.g. an ack before a session exists).
func Encode(e Envelope) (string, error) {
	return marshalNoHTML(e)
}

// AgentMessage builds a reply envelope addressed back to the requester.
// targetID is the RongCloud conversation the reply belongs to.
func AgentMessage(machineID, agent, sessionID, targetID, content string) (string, error) {
	return Encode(Envelope{
		Kind: KindAgent, MachineID: machineID, Agent: agent,
		SessionID: sessionID, TargetID: targetID, Content: content,
	})
}

// UserMessage builds an outbound user instruction envelope. This is used by
// tooling/tests that generate traffic on behalf of the user; the real app
// sends the same JSON from the client SDK.
func UserMessage(machineID, agent, sessionID, targetID, content string) (string, error) {
	return Encode(Envelope{
		Kind: KindUser, MachineID: machineID, Agent: agent,
		SessionID: sessionID, TargetID: targetID, Content: content,
	})
}

// Decode parses an envelope. A plain legacy text body
// ({"content":"...","opsAgent":"..."} or even raw text) is upgraded to an
// envelope with KindUser and no routing metadata; callers treat a missing
// machineId/agent as "not addressed" when strict routing is required.
func Decode(raw string) (*Envelope, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, nil
	}
	var e Envelope
	if err := json.Unmarshal([]byte(raw), &e); err != nil {
		// Legacy clients sometimes send bare, non-JSON text.
		return &Envelope{Kind: KindUser, Content: raw}, nil
	}
	if e.Content == "" && e.Error == "" {
		return nil, nil
	}
	if e.Kind == "" {
		e.Kind = KindUser
	}
	return &e, nil
}

// AddressedTo reports whether the envelope targets the given machine/agent.
// An empty machineId or agent in the envelope means "unaddressed" (legacy
// broadcast); such messages are ignored by a unified-account process rather
// than being executed by every agent.
func AddressedTo(e *Envelope, machineID, agent string) bool {
	if e == nil || e.Kind != KindUser {
		return false
	}
	if e.MachineID == "" || e.Agent == "" {
		return false
	}
	return strings.EqualFold(e.MachineID, machineID) && strings.EqualFold(e.Agent, agent)
}

// AddressedToTarget reports whether the envelope is addressed to the given
// machine/agent identity. Unlike AddressedTo it also covers server-originated
// agent_request instructions, which must carry the same recipient routing
// fields as human user messages.
func AddressedToTarget(e *Envelope, machineID, agent string) bool {
	if e == nil || (e.Kind != KindUser && e.Kind != KindAgentRequest && e.Kind != KindAgentReply) {
		return false
	}
	if e.MachineID == "" || e.Agent == "" {
		return false
	}
	return strings.EqualFold(e.MachineID, machineID) && strings.EqualFold(e.Agent, agent)
}

// SigningString is the canonical byte string covered by Envelope.Auth. Keep
// it byte-for-byte in sync with server/internal/integrations/rongcloud
// (AgentMessageSigningString). Unknown fields are not covered by design:
// every security-relevant field is listed explicitly here.
func SigningString(e Envelope) string {
	return strings.Join([]string{
		e.Kind, e.RequestID, e.MachineID, e.Agent, e.SessionID, e.ReplySessionID,
		e.FromMachineID, e.FromAgent, e.FromTargetID, e.TargetID, e.AgentTargetID,
		e.Content, e.Error,
	}, "\n")
}

// Sign computes the HMAC-SHA256 signature (lower-case hex) for e excluding
// the Auth field itself.
func Sign(e Envelope, secret string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(SigningString(e)))
	return hex.EncodeToString(mac.Sum(nil))
}

// VerifySignature reports whether e.Auth is a valid MAC for e under secret.
func VerifySignature(e *Envelope, secret string) bool {
	if e == nil || strings.TrimSpace(e.Auth) == "" || strings.TrimSpace(secret) == "" {
		return false
	}
	expected := Sign(*e, secret)
	return hmac.Equal([]byte(expected), []byte(strings.ToLower(strings.TrimSpace(e.Auth))))
}

// PeerAuthPayload is the canonical capability-token string shared with the
// server's AgentPeerAuthPayload. The server signs it with the target node's
// device secret when the source runtime resolves a direct route.
func PeerAuthPayload(sourceNodeID, targetNodeID, sourceTransportID string, expiresAt int64) string {
	return strings.Join([]string{
		"peer_auth", sourceNodeID, targetNodeID, sourceTransportID, strconv.FormatInt(expiresAt, 10),
	}, "\n")
}

func SignPeerAuth(secret, sourceNodeID, targetNodeID, sourceTransportID string, expiresAt int64) string {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(PeerAuthPayload(sourceNodeID, targetNodeID, sourceTransportID, expiresAt)))
	return hex.EncodeToString(mac.Sum(nil))
}

// VerifyPeerAuth validates a direct CLI-to-CLI agent_request capability token
// against this device's own node id and secret, plus its expiry.
func VerifyPeerAuth(e *Envelope, secret, targetNodeID string, now time.Time) bool {
	if e == nil || strings.TrimSpace(secret) == "" || strings.TrimSpace(targetNodeID) == "" {
		return false
	}
	if e.PeerAuthExpiresAt <= 0 || now.Unix() > e.PeerAuthExpiresAt+60 {
		return false
	}
	if strings.TrimSpace(e.FromNodeID) == "" || strings.TrimSpace(e.FromTransportID) == "" {
		return false
	}
	expected := SignPeerAuth(secret, e.FromNodeID, targetNodeID, e.FromTransportID, e.PeerAuthExpiresAt)
	return hmac.Equal([]byte(expected), []byte(strings.ToLower(strings.TrimSpace(e.Auth))))
}

// IsAgentReply reports whether the envelope is a reply from an agent. Such
// messages are echoed back to the shared account and must be ignored by all
// agents (they replaced the old self-message loop guard).
func IsAgentReply(e *Envelope) bool {
	return e != nil && (e.Kind == KindAgent || e.Kind == KindAgentReply)
}
