package runtime

import "testing"

func TestResolveTurnVenue(t *testing.T) {
	relayPrompt := "[group chat] 这是普通群聊的一次自由对话。"
	if got := ResolveTurnVenue(3, relayPrompt); got != VenueGroup {
		t.Fatalf("type 3 = %q", got)
	}
	if got := ResolveTurnVenue(4, relayPrompt); got != VenueChatroom {
		t.Fatalf("type 4 relay = %q", got)
	}
	if got := ResolveTurnVenue(4, "你是主持人，负责收敛分歧。"); got != VenueDiscussion {
		t.Fatalf("type 4 role = %q", got)
	}
	if got := ResolveTurnVenue(1, ""); got != VenuePrivate {
		t.Fatalf("type 1 = %q", got)
	}
	if got := ResolveTurnVenue(0, "  "+relayPrompt); got != VenueChatroom {
		t.Fatalf("missing type relay = %q", got)
	}
	if got := ResolveTurnVenue(0, "你是架构师"); got != VenueDiscussion {
		t.Fatalf("missing type role = %q", got)
	}
}

func TestSessionKeysAndHeartbeat(t *testing.T) {
	if got := TurnSessionKey(VenueGroup, "group_rc"); got != "cm-group-group_rc" {
		t.Fatalf("group key = %q", got)
	}
	if TurnSessionKey(VenueGroup, "room_rc") == TurnSessionKey(VenueDiscussion, "room_rc") {
		t.Fatal("group and discussion keys must not collide")
	}
	if got := PrivateSessionKey("user_a", " OpenClaw "); got != "cm-private-user_a#openclaw" {
		t.Fatalf("private session key = %q", got)
	}
	if got := PrivateSessionKey("user_a", " "); got != "cm-private-user_a" {
		t.Fatalf("plain private key = %q", got)
	}
	if !TurnNeedsHeartbeat(VenueDiscussion) || !TurnNeedsHeartbeat(VenueGroup) ||
		!TurnNeedsHeartbeat(VenueChatroom) || TurnNeedsHeartbeat(VenuePrivate) {
		t.Fatal("heartbeat venue mapping wrong")
	}
}

func TestIsOpsTurn(t *testing.T) {
	yes := []OpsTurnInput{
		{OpsAgent: "codex"},
		{ConversationID: "rc_node_x_ops"},
		{ConversationID: "ops_key1"},
		{ConversationID: "om_node1"},
		{ConversationID: "user_a", Prompt: "【运维对象】codex\n\n查版本"},
		{ConversationID: "user_a", Prompt: "  【运维对象】未指定\n\n查版本"},
		{ConversationID: "user_a", SessionKey: "cm-private-user_a#codex"},
	}
	for _, input := range yes {
		if !IsOpsTurn(input) {
			t.Fatalf("expected ops turn: %+v", input)
		}
	}
	no := []OpsTurnInput{
		{ConversationID: "user-1"},
		{OpsAgent: "  ", ConversationID: "group_9"},
		{},
		{ConversationID: "user-1", Prompt: "普通问题"},
		{ConversationID: "user-1", SessionKey: "cm-private-user-1"},
	}
	for _, input := range no {
		if IsOpsTurn(input) {
			t.Fatalf("expected non-ops turn: %+v", input)
		}
	}
}
