package runtime

import (
	"encoding/json"
	"math"
	"strings"
	"time"
)

type DiscussionCancelRequest struct {
	ProtocolVersion int
	DiscussionID    string
	ChatroomID      string
	RequestID       string
	TargetRequestID string
	TargetMemberID  string
	StateVersion    int
	Round           int
	RoundRevision   int
	Timestamp       int64
	Reason          string
}

func asTrimmedString(value interface{}) string {
	text, _ := value.(string)
	return strings.TrimSpace(text)
}

func asFiniteNumber(value interface{}) float64 {
	number, ok := value.(float64)
	if !ok || math.IsNaN(number) || math.IsInf(number, 0) {
		return 0
	}
	return number
}

func ParseDiscussionCancelRequest(raw string) *DiscussionCancelRequest {
	var parsed map[string]interface{}
	if json.Unmarshal([]byte(raw), &parsed) != nil || parsed == nil {
		return nil
	}
	if asTrimmedString(parsed["msg_type"]) != "discussion_cancel" {
		return nil
	}
	version := int(asFiniteNumber(parsed["protocolVersion"]))
	if version == 0 {
		version = 2
	}
	reason := asTrimmedString(parsed["reason"])
	if reason == "" {
		reason = "cancelled"
	}
	return &DiscussionCancelRequest{
		ProtocolVersion: version,
		DiscussionID:    asTrimmedString(parsed["discussionId"]),
		ChatroomID:      asTrimmedString(parsed["chatroomId"]),
		RequestID:       asTrimmedString(parsed["requestId"]),
		TargetRequestID: asTrimmedString(parsed["targetRequestId"]),
		TargetMemberID:  asTrimmedString(parsed["targetMemberId"]),
		StateVersion:    int(asFiniteNumber(parsed["stateVersion"])),
		Round:           int(asFiniteNumber(parsed["round"])),
		RoundRevision:   int(asFiniteNumber(parsed["roundRevision"])),
		Timestamp:       int64(asFiniteNumber(parsed["timestamp"])),
		Reason:          reason,
	}
}

type DiscussionCancelAckOptions struct {
	SelfUserID       string
	AbortedRequestID string
	Result           string
	RequestID        string
	Now              int64
}

func BuildDiscussionCancelAck(request *DiscussionCancelRequest, options DiscussionCancelAckOptions) string {
	targetRequestID := request.TargetRequestID
	if targetRequestID == "" {
		targetRequestID = options.AbortedRequestID
	}
	targetMemberID := request.TargetMemberID
	if targetMemberID == "" {
		targetMemberID = options.SelfUserID
	}
	requestID := options.RequestID
	if requestID == "" {
		requestID = request.RequestID
	}
	now := options.Now
	if now == 0 {
		now = time.Now().UnixMilli()
	}
	if requestID == "" {
		requestID = "cancel-ack-" + itoaInt64(now)
	}
	payload := struct {
		MsgType         string `json:"msg_type"`
		ProtocolVersion int    `json:"protocolVersion"`
		DiscussionID    string `json:"discussionId"`
		ChatroomID      string `json:"chatroomId"`
		RequestID       string `json:"requestId"`
		StateVersion    int    `json:"stateVersion"`
		Round           int    `json:"round"`
		RoundRevision   int    `json:"roundRevision"`
		Timestamp       int64  `json:"timestamp"`
		TargetRequestID string `json:"targetRequestId"`
		TargetMemberID  string `json:"targetMemberId"`
		Result          string `json:"result"`
	}{
		MsgType: "discussion_cancel_ack", ProtocolVersion: request.ProtocolVersion,
		DiscussionID: request.DiscussionID, ChatroomID: request.ChatroomID,
		RequestID: requestID, StateVersion: request.StateVersion,
		Round: request.Round, RoundRevision: request.RoundRevision, Timestamp: now,
		TargetRequestID: targetRequestID, TargetMemberID: targetMemberID, Result: options.Result,
	}
	data, _ := json.Marshal(payload)
	return string(data)
}

func itoaInt64(n int64) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var digits []byte
	for n > 0 {
		digits = append([]byte{byte('0' + n%10)}, digits...)
		n /= 10
	}
	if neg {
		return "-" + string(digits)
	}
	return string(digits)
}
