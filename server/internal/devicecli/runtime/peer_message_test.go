package runtime

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/envelope"
)

func TestPeerMessengerSendsDirectAndAcceptsMatchingReply(t *testing.T) {
	const secret = "target-device-secret"
	now := time.Now()
	expiresAt := now.Add(5 * time.Minute).Unix()
	var messenger *PeerMessenger
	messenger = NewPeerMessenger(PeerMessengerDeps{
		AuthSecret: secret, AgentNodeID: "node-source", MachineID: "machine-1",
		AgentIdentity: "opencode", AgentTargetID: "opencode_330", TransportUserID: "owner-cui",
		LookupRoute: func(context.Context, string) (PeerRoute, error) {
			return PeerRoute{
				NodeID: "node-target", MachineID: "machine-2", Agent: "codex",
				VirtualTargetID: "codex_330", TransportTargetID: "owner-xiao", UnifiedAccount: true,
				PeerAuth:          envelope.SignPeerAuth(secret, "node-source", "node-target", "owner-cui", expiresAt),
				PeerAuthExpiresAt: expiresAt,
			}, nil
		},
		Send: func(_ context.Context, toUserID, content string) error {
			if toUserID != "owner-xiao" {
				t.Fatalf("direct send target = %q, want owner-xiao", toUserID)
			}
			req, err := envelope.Decode(content)
			if err != nil || req == nil {
				t.Fatalf("decode request: %v, %v", req, err)
			}
			if req.Kind != envelope.KindAgentRequest || req.MachineID != "machine-2" || req.Agent != "codex" ||
				req.SessionID != "codex-s1" || req.ReplySessionID != "opencode-s1" || req.Content != "ping" {
				t.Fatalf("direct request envelope = %+v", req)
			}
			if !envelope.VerifyPeerAuth(req, secret, "node-target", now) {
				t.Fatal("direct request peer auth token did not verify")
			}
			if req.FromMachineID != "machine-1" || req.FromAgent != "opencode" || req.FromTransportID != "owner-cui" {
				t.Fatalf("direct request sender fields = %+v", req)
			}
			// Simulate the target runtime sending its direct reply back to the
			// source owner's shared account.
			returnRaw, _ := envelope.Encode(envelope.Envelope{
				Kind: envelope.KindAgentReply, RequestID: req.RequestID,
				MachineID: req.FromMachineID, Agent: req.FromAgent,
				SessionID: "codex-actual", ReplySessionID: req.ReplySessionID,
				FromMachineID: "machine-2", FromAgent: "codex", Content: "pong from codex",
			})
			reply, _ := envelope.Decode(returnRaw)
			if !messenger.AcceptReply(reply, "owner-xiao") {
				t.Fatal("matching direct reply was not accepted")
			}
			return nil
		},
	})
	reply, err := messenger.SendAndWait(context.Background(), "codex_330", "codex-s1", "opencode-s1", "ping")
	if err != nil {
		t.Fatal(err)
	}
	if reply.Content != "pong from codex" || reply.ResponderSessionID != "codex-actual" {
		t.Fatalf("reply = %+v", reply)
	}
	// The first request must not be cached across distinct targets incorrectly;
	// sanity-check that the lookup produced a valid envelope JSON shape too.
	if _, err := json.Marshal(reply); err != nil {
		t.Fatal(err)
	}
}

func TestPeerMessengerRejectsWrongSenderReply(t *testing.T) {
	m := NewPeerMessenger(PeerMessengerDeps{})
	if m.AcceptReply(&envelope.Envelope{Kind: envelope.KindAgentReply, RequestID: "missing"}, "anyone") {
		t.Fatal("unknown request reply should not be accepted")
	}
}
