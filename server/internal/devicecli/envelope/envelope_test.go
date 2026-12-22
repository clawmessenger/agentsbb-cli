package envelope

import (
	"encoding/json"
	"testing"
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
