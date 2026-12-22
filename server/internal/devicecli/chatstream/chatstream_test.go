package chatstream

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"

	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/activity"
)

func baseInput() FrameInput {
	return FrameInput{
		StreamID: "stream-1", RequestMessageID: "req-1", RequesterID: "user-1", NodeID: "node-1",
		ConversationType: 1, ConversationID: "conv-1", Seq: 1, Status: StatusStreaming, Text: "你好",
	}
}

func TestBuildFrameOptionalFields(t *testing.T) {
	raw, err := BuildFrame(baseInput())
	if err != nil {
		t.Fatal(err)
	}
	var frame map[string]interface{}
	if err := json.Unmarshal([]byte(raw), &frame); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"reasoning", "activity", "timeline", "error_code", "ops_agent"} {
		if _, exists := frame[key]; exists {
			t.Fatalf("empty %s should be omitted: %v", key, frame)
		}
	}
	if frame["msg_type"] != "chat_stream" || frame["protocol_version"].(float64) != 1 {
		t.Fatalf("frame = %v", frame)
	}

	input := baseInput()
	input.Reasoning = "让我想想…"
	input.OpsAgent = "codex"
	input.ErrorCode = "boom"
	input.Activity = []activity.Step{{ID: "t1", Kind: activity.KindSearch, Label: "联网搜索", Detail: "虾说", Status: activity.StatusDone}}
	input.Timeline = []TimelineEntry{{TimelineReasoning, "想"}, {TimelineStep, "t1"}}
	raw, _ = BuildFrame(input)
	var full map[string]interface{}
	_ = json.Unmarshal([]byte(raw), &full)
	if full["reasoning"] != "让我想想…" || full["ops_agent"] != "codex" || full["error_code"] != "boom" {
		t.Fatalf("optional fields = %v", full)
	}
	if len(full["activity"].([]interface{})) != 1 || len(full["timeline"].([]interface{})) != 2 {
		t.Fatalf("activity/timeline = %v", full)
	}
}

func TestBuildFrameDoesNotEscapeHTML(t *testing.T) {
	input := baseInput()
	input.Text = "<b>a & b</b>"
	raw, err := BuildFrame(input)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(raw, "<b>a & b</b>") {
		t.Fatalf("HTML was escaped: %s", raw)
	}
}

func TestEncodeWireFramesDirectAndChunked(t *testing.T) {
	smallRaw, _ := BuildFrame(baseInput())
	small := EncodeWireFrames(smallRaw)
	if len(small) != 1 || small[0].ObjectName != "chat_stream" || small[0].Content != smallRaw {
		t.Fatalf("small wire = %+v", small)
	}

	input := baseInput()
	input.Text = strings.Repeat("长", 5000)
	input.Reasoning = strings.Repeat("思", 3000)
	bigRaw, _ := BuildFrame(input)
	var canonical interface{}
	_ = json.Unmarshal([]byte(bigRaw), &canonical)
	rawBytes, _ := json.Marshal(canonical)
	chunks := EncodeWireFrames(string(rawBytes))
	if len(chunks) <= 1 {
		t.Fatalf("expected multiple chunks, got %d", len(chunks))
	}
	sum := sha256.Sum256(rawBytes)
	hash := hex.EncodeToString(sum[:])
	var rebuilt []byte
	for i, frame := range chunks {
		if frame.ObjectName != "chat_stream_chunk" {
			t.Fatalf("chunk %d objectName = %q", i, frame.ObjectName)
		}
		var parsed map[string]interface{}
		if err := json.Unmarshal([]byte(frame.Content), &parsed); err != nil {
			t.Fatalf("chunk %d JSON: %v", i, err)
		}
		if parsed["msg_type"] != "chat_stream_chunk" || parsed["protocolVersion"].(float64) != 2 {
			t.Fatalf("chunk envelope = %v", parsed)
		}
		if parsed["sha256"] != hash || parsed["messageId"] != "wire_"+hash {
			t.Fatalf("chunk hash fields = %v", parsed)
		}
		if int(parsed["chunkIndex"].(float64)) != i || int(parsed["chunkCount"].(float64)) != len(chunks) {
			t.Fatalf("chunk index/count = %v", parsed)
		}
		data, err := base64.StdEncoding.DecodeString(parsed["data"].(string))
		if err != nil {
			t.Fatal(err)
		}
		rebuilt = append(rebuilt, data...)
	}
	if string(rebuilt) != string(rawBytes) {
		t.Fatalf("reassembled frame differs (%d vs %d bytes)", len(rebuilt), len(rawBytes))
	}
}

func TestActivityDetailClippedInFrame(t *testing.T) {
	long := strings.Repeat("a", 300)
	input := baseInput()
	input.Activity = []activity.Step{{
		ID: "t1", Kind: activity.KindCommand, Label: "执行命令", Detail: strings.Repeat("d", 300),
		InputDetail: long, OutputDetail: long, Status: activity.StatusDone,
	}}
	raw, _ := BuildFrame(input)
	var frame struct {
		Activity []activity.Step `json:"activity"`
	}
	if err := json.Unmarshal([]byte(raw), &frame); err != nil {
		t.Fatal(err)
	}
	step := frame.Activity[0]
	if len([]rune(step.InputDetail)) != FrameStepDetailMax || !strings.HasSuffix(step.InputDetail, "…") {
		t.Fatalf("inputDetail len=%d", len([]rune(step.InputDetail)))
	}
	if len([]rune(step.OutputDetail)) != FrameStepDetailMax {
		t.Fatalf("outputDetail len=%d", len([]rune(step.OutputDetail)))
	}
	if step.Detail != strings.Repeat("d", 300) {
		t.Fatalf("detail should stay intact")
	}
}

func TestParseChatStopRequest(t *testing.T) {
	parsed := ParseChatStopRequest("{\"msg_type\":\"chat_stop\",\"stream_id\":\"s1\",\"request_id\":\"r1\"}")
	if parsed == nil || parsed.RequestID != "r1" || parsed.StreamID != "s1" || parsed.RequestMessageID != "" {
		t.Fatalf("parsed = %+v", parsed)
	}
	parsed = ParseChatStopRequest("{\"msg_type\":\"chat_stop\",\"stream_id\":\"s1\",\"request_message_id\":\"D1ER\"}")
	if parsed == nil || parsed.RequestID != "" || parsed.RequestMessageID != "D1ER" {
		t.Fatalf("parsed with message id = %+v", parsed)
	}
	if ParseChatStopRequest("{\"msg_type\":\"other\"}") != nil || ParseChatStopRequest("not json") != nil {
		t.Fatal("non-stop payload should return nil")
	}
	parsed = ParseChatStopRequest("{\"msg_type\":\"chat_stop\",\"stream_id\":\"s1\",\"request_message_id\":42}")
	if parsed == nil || parsed.RequestMessageID != "" {
		t.Fatalf("non-string request_message_id = %+v", parsed)
	}
}

func TestCustomMessageTypesRegistry(t *testing.T) {
	want := map[string][2]bool{
		"command": {false, false}, "card_message": {true, true}, "card_update": {true, true},
		"card_action": {false, false}, "chat_stream": {true, false}, "chat_stream_chunk": {true, false},
		"chat_stop": {false, false}, "chat_stop_result": {false, false}, "file_message": {true, true},
	}
	if len(CustomMessageTypes) != len(want) {
		t.Fatalf("custom types count = %d", len(CustomMessageTypes))
	}
	for _, item := range CustomMessageTypes {
		expected, ok := want[item.Name]
		if !ok || item.Persisted != expected[0] || item.Counted != expected[1] {
			t.Fatalf("custom type %+v mismatch", item)
		}
	}
}
