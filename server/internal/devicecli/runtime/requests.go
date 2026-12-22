package runtime

import (
	"encoding/json"
	"math"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/stores"
)

const (
	ModelCatalogRequestType          = "discussion_model_catalog_request"
	AgentDefaultModelRequestType     = "discussion_agent_default_model_request"
	RuntimeRecoveryRequestType       = "claw_runtime_recovery_request"
	RuntimeRecoveryResponseType      = "claw_runtime_recovery_response"
	RoleRecommendAction              = "recommend_roles"
	TitleSummarizeAction             = "summarize_title"
	RuntimeRecoveryProtocolVersion   = 1
	ModelCatalogProtocolVersion      = 2
	AgentDefaultModelProtocolVersion = 2
)

func isSafeInteger(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0) && math.Trunc(v) == v && math.Abs(v) <= 9007199254740991
}

func validRequestID(value string, max int) bool {
	if len(value) < 1 || len(value) > max {
		return false
	}
	return utf8.ValidString(value)
}

type ModelCatalogRequest struct {
	MsgType         string
	ProtocolVersion int
	RequestID       string
	Timestamp       int64
	HasTimestamp    bool
	Refresh         bool
}

func ParseModelCatalogRequest(content string) *ModelCatalogRequest {
	var parsed map[string]interface{}
	if json.Unmarshal([]byte(content), &parsed) != nil || parsed == nil {
		return nil
	}
	if parsed["msg_type"] != ModelCatalogRequestType {
		return nil
	}
	if version, ok := parsed["protocolVersion"].(float64); !ok || !isSafeInteger(version) || int(version) != ModelCatalogProtocolVersion {
		return nil
	}
	requestID, ok := parsed["requestId"].(string)
	if !ok || !validRequestID(requestID, 128) {
		return nil
	}
	req := &ModelCatalogRequest{
		MsgType: ModelCatalogRequestType, ProtocolVersion: ModelCatalogProtocolVersion, RequestID: requestID,
	}
	if raw, exists := parsed["timestamp"]; exists {
		number, ok := raw.(float64)
		if !ok || !isSafeInteger(number) {
			return nil
		}
		req.Timestamp = int64(number)
		req.HasTimestamp = true
	}
	if raw, exists := parsed["refresh"]; exists {
		flag, ok := raw.(bool)
		if !ok {
			return nil
		}
		req.Refresh = flag
	}
	return req
}

type AgentDefaultModelRequest struct {
	MsgType         string
	ProtocolVersion int
	RequestID       string
	// Model is nil when the request clears the default model.
	Model        *string
	Timestamp    int64
	HasTimestamp bool
}

func ParseAgentDefaultModelRequest(content string) *AgentDefaultModelRequest {
	var parsed map[string]interface{}
	if json.Unmarshal([]byte(content), &parsed) != nil || parsed == nil {
		return nil
	}
	if parsed["msg_type"] != AgentDefaultModelRequestType {
		return nil
	}
	if version, ok := parsed["protocolVersion"].(float64); !ok || !isSafeInteger(version) || int(version) != AgentDefaultModelProtocolVersion {
		return nil
	}
	requestID, ok := parsed["requestId"].(string)
	if !ok || !validRequestID(requestID, 128) {
		return nil
	}
	rawModel, modelPresent := parsed["model"]
	if !modelPresent {
		return nil
	}
	var model *string
	if rawModel != nil {
		text, ok := rawModel.(string)
		if !ok || !stores.IsModelRoute(text) {
			return nil
		}
		model = &text
	}
	req := &AgentDefaultModelRequest{
		MsgType: AgentDefaultModelRequestType, ProtocolVersion: AgentDefaultModelProtocolVersion,
		RequestID: requestID, Model: model,
	}
	if raw, exists := parsed["timestamp"]; exists {
		number, ok := raw.(float64)
		if !ok || !isSafeInteger(number) {
			return nil
		}
		req.Timestamp = int64(number)
		req.HasTimestamp = true
	}
	return req
}

var recoveryRequestIDPattern = regexp.MustCompile("^[A-Za-z0-9_-]{1,64}$")

type RuntimeRecoveryRequest struct {
	MsgType         string
	ProtocolVersion int
	RequestID       string
	Timestamp       int64
	Action          string
}

func ParseRuntimeRecoveryRequest(content string) *RuntimeRecoveryRequest {
	var parsed map[string]interface{}
	if json.Unmarshal([]byte(content), &parsed) != nil || parsed == nil {
		return nil
	}
	if len(parsed) != 5 {
		return nil
	}
	for _, key := range []string{"msg_type", "protocolVersion", "requestId", "timestamp", "action"} {
		if _, ok := parsed[key]; !ok {
			return nil
		}
	}
	if parsed["msg_type"] != RuntimeRecoveryRequestType {
		return nil
	}
	if version, ok := parsed["protocolVersion"].(float64); !ok || !isSafeInteger(version) || int(version) != RuntimeRecoveryProtocolVersion {
		return nil
	}
	requestID, ok := parsed["requestId"].(string)
	if !ok || !recoveryRequestIDPattern.MatchString(requestID) {
		return nil
	}
	timestamp, ok := parsed["timestamp"].(float64)
	if !ok || !isSafeInteger(timestamp) {
		return nil
	}
	action, ok := parsed["action"].(string)
	if !ok || (action != "probe" && action != "recover") {
		return nil
	}
	return &RuntimeRecoveryRequest{
		MsgType: RuntimeRecoveryRequestType, ProtocolVersion: RuntimeRecoveryProtocolVersion,
		RequestID: requestID, Timestamp: int64(timestamp), Action: action,
	}
}

var newSessionPatterns = []*regexp.Regexp{
	regexp.MustCompile("^(新开|重开|另开|重新开|新建|开启|开始)(一个|个)?新?(会话|对话|聊天)$"),
	regexp.MustCompile("(?i)^[/／](new|reset|newchat|newsession)$"),
	regexp.MustCompile("^[/／](新会话|新开会话|重置会话)$"),
}

func IsNewSessionCommand(text string) bool {
	trimmed := strings.TrimSpace(text)
	runes := []rune(trimmed)
	if len(runes) == 0 || len(runes) > 12 {
		return false
	}
	for _, pattern := range newSessionPatterns {
		if pattern.MatchString(trimmed) {
			return true
		}
	}
	return false
}

func NewSessionAck(scope TurnVenue, agent string) string {
	where := "这个聊天室"
	switch scope {
	case VenuePrivate:
		where = "这个私聊"
	case VenueGroup:
		where = "这个群"
	case VenueDiscussion:
		where = "这个讨论组"
	}
	return "已为「" + agent + "」在" + where + "开启新会话：接下来这句起不再带之前的上下文，之前的聊天记录仍然保留在会话里。"
}
