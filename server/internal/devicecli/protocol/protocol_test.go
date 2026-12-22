package protocol

import (
	"encoding/json"
	"testing"
)

func TestEncodeDecodeCommand(t *testing.T) {
	raw, err := EncodeCommand("turn_1_1_20260929", "discussion", "your_turn", map[string]interface{}{
		"round": 1, "role_name": "reviewer",
	})
	if err != nil {
		t.Fatal(err)
	}
	var parsed map[string]interface{}
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		t.Fatal(err)
	}
	if parsed["request_id"] != "turn_1_1_20260929" || parsed["service"] != "discussion" || parsed["action"] != "your_turn" {
		t.Fatalf("encoded command = %v", parsed)
	}
	params := parsed["params"].(map[string]interface{})
	if params["round"].(float64) != 1 {
		t.Fatalf("params = %v", params)
	}

	cmd := DecodeCommandContent(raw)
	if cmd == nil || cmd.Action != "your_turn" || cmd.Params["round"].(float64) != 1 {
		t.Fatalf("decoded command = %+v", cmd)
	}
	if DecodeCommandContent("not json") != nil {
		t.Fatal("malformed JSON should decode to nil")
	}
	if DecodeCommandContent("{\"request_id\":\"r1\"}") != nil {
		t.Fatal("missing action should decode to nil")
	}
	noService := DecodeCommandContent("{\"request_id\":\"r1\",\"action\":\"ping\"}")
	if noService == nil || noService.Service != "" {
		t.Fatalf("missing service = %+v", noService)
	}
}

func TestEncodeCommandResult(t *testing.T) {
	raw, err := EncodeCommandResult("r1", ResultKindText, map[string]interface{}{"content": "hi"})
	if err != nil {
		t.Fatal(err)
	}
	var parsed map[string]interface{}
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		t.Fatal(err)
	}
	if parsed["msg_type"] != "command_result" || parsed["request_id"] != "r1" {
		t.Fatalf("result envelope = %v", parsed)
	}
	payload := parsed["payload"].(map[string]interface{})
	if payload["kind"] != "text" || payload["content"] != "hi" {
		t.Fatalf("payload = %v", payload)
	}
	raw, _ = EncodeCommandResult("r2", ResultKindError, map[string]interface{}{"error": "boom"})
	_ = json.Unmarshal([]byte(raw), &parsed)
	payload = parsed["payload"].(map[string]interface{})
	if payload["kind"] != "error" || payload["error"] != "boom" {
		t.Fatalf("error payload = %v", payload)
	}
}

func TestEncodeStreamFrame(t *testing.T) {
	for _, streamType := range []string{StreamTypeStart, StreamTypeChunk, StreamTypeEnd, StreamTypeError} {
		raw, err := EncodeStreamFrame("t1", streamType, "x", nil)
		if err != nil {
			t.Fatal(err)
		}
		var parsed map[string]interface{}
		if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
			t.Fatal(err)
		}
		if parsed["turn_id"] != "t1" || parsed["stream_type"] != streamType || parsed["content"] != "x" {
			t.Fatalf("frame = %v", parsed)
		}
		if _, exists := parsed["error"]; exists {
			t.Fatalf("nil error should be omitted: %v", parsed)
		}
	}
	errText := "boom"
	raw, _ := EncodeStreamFrame("t1", StreamTypeError, "", &errText)
	var parsed map[string]interface{}
	_ = json.Unmarshal([]byte(raw), &parsed)
	if parsed["error"] != "boom" {
		t.Fatalf("error frame = %v", parsed)
	}
}
