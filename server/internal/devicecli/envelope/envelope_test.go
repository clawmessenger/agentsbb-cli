package envelope

import (
	"encoding/json"
	"testing"
	"time"
)

func TestRoundTrip(t *testing.T) {
	raw, err := UserMessage("machine-1", "codex", "sess-42", "target-user", "你好")
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]interface{}
	if err := json.Unmarshal([]byte(raw), &decoded); err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{
		"kind": KindUser, "machineId": "machine-1", "agent": "codex",
		"sessionId": "sess-42", "targetId": "target-user", "content": "你好",
	} {
		if got, _ := decoded[key].(string); got != want {
			t.Errorf("field %q = %q, want %q", key, got, want)
		}
	}
	e, err := Decode(raw)
	if err != nil || e == nil {
		t.Fatalf("Decode: %v, %v", e, err)
	}
	if !AddressedTo(e, "machine-1", "codex") {
		t.Fatal("envelope should be addressed to machine-1/codex")
	}
	if AddressedTo(e, "machine-2", "codex") || AddressedTo(e, "machine-1", "claude") {
		t.Fatal("envelope must not match a different machine or agent")
	}
}

func TestDecodeLegacyBodyIsUnaddressed(t *testing.T) {
	e, err := Decode(`{"content":"hello","opsAgent":"ops"}`)
	if err != nil || e == nil {
		t.Fatalf("Decode: %v, %v", e, err)
	}
	if e.Kind != KindUser || e.Content != "hello" || e.OpsAgent != "ops" {
		t.Fatalf("legacy decode = %+v", e)
	}
	if AddressedTo(e, "m", "codex") {
		t.Fatal("legacy body without routing metadata must not be executed by a unified-account agent")
	}
}

func TestAgentReplyRejectedAsInstruction(t *testing.T) {
	raw, err := AgentMessage("m1", "codex", "s1", "target", "done")
	if err != nil {
		t.Fatal(err)
	}
	e, err := Decode(raw)
	if err != nil || e == nil {
		t.Fatalf("Decode: %v, %v", e, err)
	}
	if !IsAgentReply(e) {
		t.Fatal("agent reply must be flagged as such")
	}
	if AddressedTo(e, "m1", "codex") {
		t.Fatal("agent replies must never be treated as user instructions")
	}
}

func TestDecodeBareText(t *testing.T) {
	e, err := Decode("plain text")
	if err != nil || e == nil || e.Content != "plain text" || e.Kind != KindUser {
		t.Fatalf("bare text decode = %+v, %v", e, err)
	}
}

func TestAgentRequestAuthAndTargeting(t *testing.T) {
	req := Envelope{
		Kind: KindAgentRequest, MachineID: "machine-2", Agent: "codex",
		SessionID: "codex-sess", ReplySessionID: "opencode-sess",
		FromMachineID: "machine-1", FromAgent: "opencode", FromTargetID: "opencode_330",
		Content: "ping",
	}
	if AddressedTo(&req, "machine-2", "codex") {
		t.Fatal("AddressedTo must stay user-kind only")
	}
	if !AddressedToTarget(&req, "machine-2", "codex") {
		t.Fatal("agent_request addressed to machine/agent was rejected")
	}
	if AddressedToTarget(&req, "machine-1", "opencode") {
		t.Fatal("agent_request matched the sender instead of the recipient")
	}
	req.Auth = Sign(req, "device-secret")
	if !VerifySignature(&req, "device-secret") {
		t.Fatal("valid agent_request signature rejected")
	}
	if VerifySignature(&req, "other-secret") {
		t.Fatal("signature accepted under the wrong secret")
	}
	req.Content = "tampered"
	if VerifySignature(&req, "device-secret") {
		t.Fatal("tampered agent_request passed signature verification")
	}
	if !IsAgentReply(&Envelope{Kind: KindAgentReply}) || !IsAgentReply(&Envelope{Kind: KindAgent}) {
		t.Fatal("agent reply kinds must be loop-guarded")
	}
	if IsAgentReply(&Envelope{Kind: KindAgentRequest}) {
		t.Fatal("agent_request must not be treated as an echo reply")
	}
}

func TestDecodeAcceptsErrorOnlyAgentReply(t *testing.T) {
	raw, err := Encode(Envelope{Kind: KindAgentReply, RequestID: "r1", Error: "session missing"})
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := Decode(raw)
	if err != nil || decoded == nil || decoded.Error != "session missing" {
		t.Fatalf("Decode(%s) = %+v, %v", raw, decoded, err)
	}
}

func TestAgentMessageSignatureVectorSharedWithServer(t *testing.T) {
	e := Envelope{
		Kind: KindAgentRequest, RequestID: "amt_1", MachineID: "machine-2", Agent: "codex",
		SessionID: "codex-sess", ReplySessionID: "opencode-sess",
		FromMachineID: "machine-1", FromAgent: "opencode", FromTargetID: "opencode_3300776275",
		TargetID: "user-xiao", AgentTargetID: "codex_3300776275", Content: "hello codex",
	}
	const want = "a744dae6fddf54bfac71093ebbaae0ddf8acdbea315a7a190fa522a41a8e23fa"
	if got := Sign(e, "secret-1"); got != want {
		t.Fatalf("signature = %s, want %s (must match server AgentMessageSigningString)", got, want)
	}
}

func TestPeerAuthSignatureVectorSharedWithServer(t *testing.T) {
	const want = "6363569a06bf26989a1b433aa2b90d19df9763f8edd1f6c1e6804921fcfc5860"
	if got := SignPeerAuth("secret-1", "node-src", "node-dst", "owner-cui", 1893456000); got != want {
		t.Fatalf("peer auth signature = %s, want %s", got, want)
	}
	e := Envelope{
		Kind: KindAgentRequest, FromNodeID: "node-src", FromTransportID: "owner-cui",
		Auth: want, PeerAuthExpiresAt: 1893456000,
	}
	if !VerifyPeerAuth(&e, "secret-1", "node-dst", time.Unix(1893456000-60, 0)) {
		t.Fatal("valid peer auth token rejected")
	}
	if VerifyPeerAuth(&e, "secret-1", "other-node", time.Unix(1893456000-60, 0)) {
		t.Fatal("peer auth token accepted for another target node")
	}
	if VerifyPeerAuth(&e, "secret-1", "node-dst", time.Unix(1893456000+61, 0)) {
		t.Fatal("expired peer auth token accepted")
	}
}
