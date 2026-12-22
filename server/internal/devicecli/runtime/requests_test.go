package runtime

import (
	"testing"
)

func TestParseModelCatalogRequest(t *testing.T) {
	valid := "{\"msg_type\":\"discussion_model_catalog_request\",\"protocolVersion\":2,\"requestId\":\"req-1\",\"timestamp\":123,\"refresh\":true}"
	req := ParseModelCatalogRequest(valid)
	if req == nil || req.RequestID != "req-1" || !req.HasTimestamp || req.Timestamp != 123 || !req.Refresh {
		t.Fatalf("parsed = %+v", req)
	}
	if req := ParseModelCatalogRequest("{\"msg_type\":\"discussion_model_catalog_request\",\"protocolVersion\":2,\"requestId\":\"r\"}"); req == nil || req.Refresh || req.HasTimestamp {
		t.Fatalf("minimal = %+v", req)
	}
	invalid := []string{
		"not json",
		"[]",
		"{\"msg_type\":\"other\",\"protocolVersion\":2,\"requestId\":\"r\"}",
		"{\"msg_type\":\"discussion_model_catalog_request\",\"protocolVersion\":1,\"requestId\":\"r\"}",
		"{\"msg_type\":\"discussion_model_catalog_request\",\"protocolVersion\":2}",
		"{\"msg_type\":\"discussion_model_catalog_request\",\"protocolVersion\":2,\"requestId\":\"r\",\"timestamp\":1.5}",
		"{\"msg_type\":\"discussion_model_catalog_request\",\"protocolVersion\":2,\"requestId\":\"r\",\"refresh\":\"yes\"}",
	}
	for _, raw := range invalid {
		if ParseModelCatalogRequest(raw) != nil {
			t.Fatalf("expected nil for %s", raw)
		}
	}
}

func TestParseAgentDefaultModelRequest(t *testing.T) {
	req := ParseAgentDefaultModelRequest("{\"msg_type\":\"discussion_agent_default_model_request\",\"protocolVersion\":2,\"requestId\":\"r1\",\"model\":\"quukk/glm-5.2\"}")
	if req == nil || req.Model == nil || *req.Model != "quukk/glm-5.2" {
		t.Fatalf("parsed = %+v", req)
	}
	clearReq := ParseAgentDefaultModelRequest("{\"msg_type\":\"discussion_agent_default_model_request\",\"protocolVersion\":2,\"requestId\":\"r2\",\"model\":null}")
	if clearReq == nil || clearReq.Model != nil {
		t.Fatalf("clear = %+v", clearReq)
	}
	invalid := []string{
		"not json",
		"{\"msg_type\":\"discussion_agent_default_model_request\",\"protocolVersion\":1,\"requestId\":\"r\",\"model\":null}",
		"{\"msg_type\":\"discussion_agent_default_model_request\",\"protocolVersion\":2,\"requestId\":\"r\"}",
		"{\"msg_type\":\"discussion_agent_default_model_request\",\"protocolVersion\":2,\"requestId\":\"r\",\"model\":\"bad\"}",
		"{\"msg_type\":\"discussion_agent_default_model_request\",\"protocolVersion\":2,\"requestId\":\"r\",\"model\":123}",
		"{\"msg_type\":\"discussion_agent_default_model_request\",\"protocolVersion\":2,\"requestId\":\"r\",\"model\":null,\"timestamp\":1.2}",
	}
	for _, raw := range invalid {
		if ParseAgentDefaultModelRequest(raw) != nil {
			t.Fatalf("expected nil for %s", raw)
		}
	}
}

func TestParseRuntimeRecoveryRequest(t *testing.T) {
	valid := "{\"msg_type\":\"claw_runtime_recovery_request\",\"protocolVersion\":1,\"requestId\":\"rec-1\",\"timestamp\":123,\"action\":\"recover\"}"
	req := ParseRuntimeRecoveryRequest(valid)
	if req == nil || req.RequestID != "rec-1" || req.Action != "recover" || req.Timestamp != 123 {
		t.Fatalf("parsed = %+v", req)
	}
	invalid := []string{
		"{\"msg_type\":\"claw_runtime_recovery_request\",\"protocolVersion\":1,\"requestId\":\"rec-1\",\"timestamp\":123,\"action\":\"probe\",\"extra\":1}",
		"{\"msg_type\":\"claw_runtime_recovery_request\",\"protocolVersion\":1,\"requestId\":\"bad id\",\"timestamp\":123,\"action\":\"probe\"}",
		"{\"msg_type\":\"claw_runtime_recovery_request\",\"protocolVersion\":1,\"requestId\":\"rec-1\",\"timestamp\":123,\"action\":\"install\"}",
		"{\"msg_type\":\"claw_runtime_recovery_request\",\"protocolVersion\":2,\"requestId\":\"rec-1\",\"timestamp\":123,\"action\":\"probe\"}",
		"{\"msg_type\":\"claw_runtime_recovery_request\",\"protocolVersion\":1,\"requestId\":\"rec-1\",\"timestamp\":\"123\",\"action\":\"probe\"}",
	}
	for _, raw := range invalid {
		if ParseRuntimeRecoveryRequest(raw) != nil {
			t.Fatalf("expected nil for %s", raw)
		}
	}
}

func TestNewSessionCommandAndAck(t *testing.T) {
	for _, text := range []string{"新开会话", "  新开会话  ", "新开一个会话", "重开对话", "开启新会话", "/new", "/reset", "／new", "/新开会话"} {
		if !IsNewSessionCommand(text) {
			t.Fatalf("expected session command: %q", text)
		}
	}
	for _, text := range []string{"", "   ", "新开一个项目", "新开会话新开会话新开会话", "please reset"} {
		if IsNewSessionCommand(text) {
			t.Fatalf("ordinary text treated as command: %q", text)
		}
	}
	ack := NewSessionAck(VenueGroup, "openclaw")
	if ack != "已为「openclaw」在这个群开启新会话：接下来这句起不再带之前的上下文，之前的聊天记录仍然保留在会话里。" {
		t.Fatalf("ack = %q", ack)
	}
}
