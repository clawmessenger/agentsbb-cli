package runtime

import (
	"context"
	"testing"

	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/agentrun"
	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/agents"
	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/envelope"
)

// Every supported agent platform goes through the same dispatcher path for
// agent-to-agent requests. This test locks that genericity across the 25
// known agent CLIs plus the two virtual agents (superwagie and ops): adding a
// new platform must not require a per-platform branch to send/receive agent
// messages.
func TestEveryAgentPlatformHandlesAgentRequestGenerically(t *testing.T) {
	platforms := append([]string{}, agents.KnownAgentCLIs...)
	platforms = append(platforms, "superwagie", "ops")
	if len(platforms) != 27 {
		t.Fatalf("platform count = %d, want 27: %v", len(platforms), platforms)
	}
	const secret = "platform-device-secret"
	for _, name := range platforms {
		name := name
		t.Run(name, func(t *testing.T) {
			h := newUnifiedHarness(t)
			deps := h.dispatch.deps
			deps.AuthSecret = secret
			deps.AgentName = name
			deps.AgentIdentity = name
			if name == "ops" {
				deps.MachineOps = true
				deps.OpsBoundAgents = []string{"codex", "opencode"}
			}
			h.dispatch = NewDispatcher(deps)
			sessionID := "sess-" + name
			var seenResume string
			h.runner.fn = func(_ context.Context, opts agentrun.TurnOptions) (string, error) {
				seenResume = opts.ResumeSessionID
				if opts.OnSessionID != nil {
					opts.OnSessionID(sessionID)
				}
				return "reply from " + name, nil
			}
			msg := signedAgentRequest(t, "machine-1", name, "machine-2", "opencode", sessionID, "opencode-sess", "ping", secret)
			if err := h.dispatch.Handle(context.Background(), msg); err != nil {
				t.Fatal(err)
			}
			if h.runner.callCount() != 1 {
				t.Fatalf("runner calls = %d, want 1", h.runner.callCount())
			}
			if seenResume != sessionID {
				t.Fatalf("resume session = %q, want %q", seenResume, sessionID)
			}
			item := h.lastSent(t)
			if item.To != "system-node" || item.ObjectName != "RC:TxtMsg" {
				t.Fatalf("reply transport = %+v", item)
			}
			reply, err := envelope.Decode(item.Content)
			if err != nil || reply == nil {
				t.Fatalf("decode reply: %v, %v", reply, err)
			}
			if reply.Kind != envelope.KindAgentReply || reply.RequestID != "req-agent-1" ||
				reply.ReplySessionID != "opencode-sess" || reply.Agent != name ||
				reply.Content != "reply from "+name || reply.Error != "" {
				t.Fatalf("reply envelope = %+v", reply)
			}
			if !envelope.VerifySignature(reply, secret) {
				t.Fatal("reply signature did not verify")
			}
		})
	}
}
