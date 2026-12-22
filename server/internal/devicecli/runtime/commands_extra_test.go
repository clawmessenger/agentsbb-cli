package runtime

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/agentrun"
	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/protocol"
	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/stores"
)

func TestTitleSummarizeHelpers(t *testing.T) {
	if got := TitleTurnTimeoutMs(nil); got != 20_000 {
		t.Fatalf("default timeout = %d", got)
	}
	if got := TitleTurnTimeoutMs(float64(10)); got != 7_000 {
		t.Fatalf("10s timeout = %d", got)
	}
	if got := TitleTurnTimeoutMs(float64(2)); got != 5_000 {
		t.Fatalf("2s timeout = %d", got)
	}
	if got := TitleTurnTimeoutMs(float64(100)); got != 60_000 {
		t.Fatalf("100s timeout = %d", got)
	}
	cmd := &protocol.CommandContent{
		RequestID: "req-title", Service: "discussion", Action: TitleSummarizeAction,
		Params: map[string]interface{}{
			"topic": "讨论蓝色主题", "goal": " 确定方案 ", "model": " quukk/glm-5.3 ",
			"timeout_seconds": float64(10), "timestamp": float64(1234),
		},
	}
	req := ParseTitleSummarizeRequest(cmd)
	if req == nil || req.Topic != "讨论蓝色主题" || req.Goal != " 确定方案 " || req.Model != "quukk/glm-5.3" ||
		req.TimeoutMs != 7000 || !req.HasTimestamp || req.Timestamp != 1234 {
		t.Fatalf("request = %+v", req)
	}
	if ParseTitleSummarizeRequest(&protocol.CommandContent{RequestID: "x", Params: map[string]interface{}{"topic": "  "}}) != nil {
		t.Fatal("blank topic accepted")
	}
	prompt := BuildTitleSummarizePrompt(req)
	if !strings.Contains(prompt, "议题：讨论蓝色主题") || !strings.Contains(prompt, "目标：确定方案") ||
		!strings.Contains(prompt, "不超过 10 个中文字") {
		t.Fatalf("prompt = %q", prompt)
	}
	if title, ok := ParseTitleOutput("  《蓝色主题讨论》。 \n解释文字"); !ok || title != "蓝色主题讨论" {
		t.Fatalf("parsed title = %q %v", title, ok)
	}
	if title, ok := ParseTitleOutput("一二三四五六七八九十十一"); !ok || title != "一二三四五六七八九十" {
		t.Fatalf("truncated title = %q %v", title, ok)
	}
	if _, ok := ParseTitleOutput(strings.Repeat("x", TitleMaxRawChars+1)); ok {
		t.Fatal("overlong raw title accepted")
	}
	if _, ok := ParseTitleOutput("   "); ok {
		t.Fatal("blank title accepted")
	}
	elapsed := int64(42)
	response := BuildTitleSummarizeResponse("req-title", "标题", &elapsed)
	var parsed map[string]interface{}
	_ = json.Unmarshal([]byte(response), &parsed)
	payload := parsed["payload"].(map[string]interface{})
	if parsed["msg_type"] != "command_result" || payload["kind"] != "text" || payload["title"] != "标题" ||
		payload["elapsed_ms"].(float64) != 42 {
		t.Fatalf("response = %+v", parsed)
	}
	errorResp := BuildTitleSummarizeError("req-title", "boom", nil)
	_ = json.Unmarshal([]byte(errorResp), &parsed)
	payload = parsed["payload"].(map[string]interface{})
	if payload["kind"] != "error" || payload["error"] != "boom" {
		t.Fatalf("error response = %+v", parsed)
	}
}

func TestDeviceStatusHelpers(t *testing.T) {
	now := time.Now().UnixMilli()
	req := ParseDeviceStatusRequest(`{"msg_type":"device_status_request","request_id":" r1 ","timestamp":1234}`)
	if req == nil || req.RequestID != "r1" || !req.HasTimestamp || req.Timestamp != 1234 {
		t.Fatalf("request = %+v", req)
	}
	if ParseDeviceStatusRequest(`{"msg_type":"other","request_id":"r1"}`) != nil {
		t.Fatal("wrong msg_type accepted")
	}
	if ParseDeviceStatusRequest(`{"msg_type":"device_status_request"}`) != nil {
		t.Fatal("missing request id accepted")
	}
	if IsStaleDeviceStatusRequest(&DeviceStatusRequest{RequestID: "r"}, now+100000) {
		t.Fatal("missing timestamp should not be stale")
	}
	oldSec := float64(now/1000 - 120)
	if !IsStaleDeviceStatusRequest(&DeviceStatusRequest{HasTimestamp: true, Timestamp: oldSec}, now) {
		t.Fatal("old seconds timestamp should be stale")
	}
	if IsStaleDeviceStatusRequest(&DeviceStatusRequest{HasTimestamp: true, Timestamp: float64(now)}, now) {
		t.Fatal("fresh timestamp marked stale")
	}
	sessions := SessionsFromTable(map[string]string{"b": "s2", "a": "s1"})
	if len(sessions) != 2 || sessions[0].SessionKey != "a" || sessions[1].SessionID != "s2" || sessions[0].State != "idle" {
		t.Fatalf("sessions = %+v", sessions)
	}
	if got := FormatUptime(42); got != "42 秒" {
		t.Fatalf("uptime seconds = %q", got)
	}
	if got := FormatUptime(180); got != "3 分钟" {
		t.Fatalf("uptime minutes = %q", got)
	}
	if got := FormatUptime(3600*25 + 60*12); got != "1 天 1 小时" {
		t.Fatalf("uptime days = %q", got)
	}
	if got := FormatUptime(3600*3 + 60*12); got != "3 小时 12 分" {
		t.Fatalf("uptime hours = %q", got)
	}
	if got := FormatMegabytes(184 * 1024 * 1024); got != "184 MB" {
		t.Fatalf("megabytes = %q", got)
	}
	if got := FormatMegabytes(2.5 * 1024 * 1024 * 1024); got != "2.5 GB" {
		t.Fatalf("gigabytes = %q", got)
	}
	report := BuildDeviceStatusReport(req, DeviceStatusSnapshot{
		Version: "1.3.70", AgentName: "claude", Sessions: sessions,
		Diagnostics: map[string]string{"进程 PID": "1"},
	}, 9999)
	var parsed map[string]interface{}
	if err := json.Unmarshal([]byte(report), &parsed); err != nil {
		t.Fatal(err)
	}
	if parsed["msg_type"] != "device_status_report" || parsed["request_id"] != "r1" ||
		parsed["timestamp"].(float64) != 9999 || parsed["status"] != "success" {
		t.Fatalf("report = %+v", parsed)
	}
	data := parsed["data"].(map[string]interface{})
	if data["version"] != "1.3.70" || data["agent"] != "claude" || len(data["sessions"].([]interface{})) != 2 ||
		len(data["cron_jobs"].([]interface{})) != 0 {
		t.Fatalf("report data = %+v", data)
	}
	var inner map[string]interface{}
	_ = json.Unmarshal([]byte(parsed["content"].(string)), &inner)
	if inner["status"] != "success" {
		t.Fatalf("inner content = %+v", inner)
	}
}

func TestDiscussionCancelHelpers(t *testing.T) {
	req := ParseDiscussionCancelRequest(`{"msg_type":"discussion_cancel","discussionId":" d1 ","chatroomId":"room-1","requestId":"cancel-1","targetRequestId":"req-1","targetMemberId":"member-1","stateVersion":5,"round":2,"roundRevision":1,"timestamp":100}`)
	if req == nil || req.ProtocolVersion != 2 || req.DiscussionID != "d1" || req.ChatroomID != "room-1" ||
		req.TargetRequestID != "req-1" || req.TargetMemberID != "member-1" || req.StateVersion != 5 ||
		req.Round != 2 || req.RoundRevision != 1 || req.Reason != "cancelled" {
		t.Fatalf("cancel = %+v", req)
	}
	if ParseDiscussionCancelRequest(`{"msg_type":"other"}`) != nil {
		t.Fatal("wrong msg_type accepted")
	}
	ack := BuildDiscussionCancelAck(req, DiscussionCancelAckOptions{
		SelfUserID: "self-1", Result: "cancelled", Now: 777,
	})
	var parsed map[string]interface{}
	_ = json.Unmarshal([]byte(ack), &parsed)
	if parsed["msg_type"] != "discussion_cancel_ack" || parsed["requestId"] != "cancel-1" ||
		parsed["targetRequestId"] != "req-1" || parsed["targetMemberId"] != "member-1" ||
		parsed["result"] != "cancelled" || parsed["timestamp"].(float64) != 777 {
		t.Fatalf("ack = %+v", parsed)
	}
	v2 := &DiscussionCancelRequest{ProtocolVersion: 2, ChatroomID: "room-1", RequestID: "cancel-2", DiscussionID: "d1"}
	ack = BuildDiscussionCancelAck(v2, DiscussionCancelAckOptions{SelfUserID: "self-1", AbortedRequestID: "aborted-1", Result: "cancelled", Now: 888})
	_ = json.Unmarshal([]byte(ack), &parsed)
	if parsed["targetRequestId"] != "aborted-1" || parsed["targetMemberId"] != "self-1" {
		t.Fatalf("v2 ack fallback = %+v", parsed)
	}
}

func TestDispatcherDeviceStatusTitleAndDiscussionCancel(t *testing.T) {
	h := newDispatcherHarness(t)
	h.dispatch.deps.NodeVersion = "1.3.70"
	h.sessions.Set("cm-private-user-1", "session_abc_123")
	statusPayload, _ := json.Marshal(map[string]interface{}{
		"msg_type": "device_status_request", "request_id": "status-1", "timestamp": time.Now().UnixMilli(),
	})
	if err := h.dispatch.Handle(context.Background(), InboundIMMessage{
		ObjectName: "command", FromUserID: "user-1", Content: string(statusPayload),
	}); err != nil {
		t.Fatal(err)
	}
	var statusResponse map[string]interface{}
	_ = json.Unmarshal([]byte(h.lastSent(t).Content), &statusResponse)
	if statusResponse["msg_type"] != "device_status_report" || statusResponse["request_id"] != "status-1" {
		t.Fatalf("status response = %+v", statusResponse)
	}
	statusData := statusResponse["data"].(map[string]interface{})
	if statusData["version"] != "1.3.70" || statusData["agent"] != "claude" ||
		len(statusData["sessions"].([]interface{})) != 1 {
		t.Fatalf("status data = %+v", statusData)
	}
	sentBefore := len(h.sent())
	stalePayload, _ := json.Marshal(map[string]interface{}{
		"msg_type": "device_status_request", "request_id": "status-old",
		"timestamp": time.Now().Add(-2 * time.Minute).UnixMilli(),
	})
	_ = h.dispatch.Handle(context.Background(), InboundIMMessage{
		ObjectName: "command", FromUserID: "user-1", Content: string(stalePayload),
	})
	if len(h.sent()) != sentBefore {
		t.Fatal("stale device status request was answered")
	}

	h.runner.fn = func(_ context.Context, opts agentrun.TurnOptions) (string, error) {
		if !strings.Contains(opts.Prompt, "议题：蓝色主题") || !opts.Lean || opts.Timeout != 7*time.Second {
			t.Errorf("title runner opts = %+v", opts)
		}
		return "《蓝色主题讨论》。", nil
	}
	titleContent, _ := protocol.EncodeCommand("title-req-1", "discussion", TitleSummarizeAction, map[string]interface{}{
		"topic": "蓝色主题", "goal": "确定方案", "timeout_seconds": float64(10),
	})
	titleMsg := InboundIMMessage{ObjectName: "command", FromUserID: "user-1", Content: titleContent, MessageUID: "title-uid-1"}
	if err := h.dispatch.Handle(context.Background(), titleMsg); err != nil {
		t.Fatal(err)
	}
	var titleResponse map[string]interface{}
	_ = json.Unmarshal([]byte(h.lastSent(t).Content), &titleResponse)
	titlePayload := titleResponse["payload"].(map[string]interface{})
	if titleResponse["request_id"] != "title-req-1" || titlePayload["kind"] != "text" ||
		titlePayload["title"] != "蓝色主题讨论" {
		t.Fatalf("title response = %+v", titleResponse)
	}
	callsBefore := h.runner.callCount()
	titleMsg.MessageUID = "title-uid-2"
	if err := h.dispatch.Handle(context.Background(), titleMsg); err != nil {
		t.Fatal(err)
	}
	if h.runner.callCount() != callsBefore {
		t.Fatal("replayed title request re-ran agent")
	}

	started := make(chan struct{})
	done := make(chan error, 1)
	h.runner.fn = func(ctx context.Context, _ agentrun.TurnOptions) (string, error) {
		close(started)
		<-ctx.Done()
		return "", ctx.Err()
	}
	turnContent, _ := protocol.EncodeCommand("turn-cancel-1", "discussion", "your_turn", map[string]interface{}{
		"chatroom_id": "room-1", "conversation_type": float64(4),
		"role_prompt": "[group chat] hi", "requester_id": "user-1",
	})
	go func() {
		done <- h.dispatch.Handle(context.Background(), InboundIMMessage{
			ObjectName: "command", FromUserID: "sys-host", Content: turnContent, MessageUID: "turn-uid",
			ConversationType: 1,
		})
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("your_turn did not start")
	}
	cancelContent, _ := json.Marshal(map[string]interface{}{
		"msg_type": "discussion_cancel", "protocolVersion": 3, "discussionId": "d1",
		"chatroomId": "room-1", "requestId": "cancel-1", "targetRequestId": "turn-cancel-1",
		"targetMemberId": "member-1", "stateVersion": 5, "round": 2, "roundRevision": 1, "timestamp": 100,
	})
	if err := h.dispatch.Handle(context.Background(), InboundIMMessage{
		ObjectName: "command", FromUserID: "sys-host", Content: string(cancelContent), MessageUID: "cancel-uid",
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("cancelled your_turn did not exit")
	}
	var cancelAck map[string]interface{}
	foundAck := false
	for _, item := range h.sent() {
		if item.ObjectName == "command" {
			var parsed map[string]interface{}
			_ = json.Unmarshal([]byte(item.Content), &parsed)
			if parsed["msg_type"] == "discussion_cancel_ack" && parsed["requestId"] == "cancel-1" {
				cancelAck = parsed
				foundAck = true
			}
		}
	}
	if !foundAck || cancelAck["result"] != "cancelled" || cancelAck["targetRequestId"] != "turn-cancel-1" {
		t.Fatalf("cancel ack = %+v", cancelAck)
	}
	frames := h.streamFrames(t)
	if frames[len(frames)-1]["status"] != "cancelled" {
		t.Fatalf("last turn frame = %+v", frames[len(frames)-1])
	}
	h.answered.Remember("old-turn", stores.AnsweredTurn{
		At: 1, StreamID: "stream-old", Seq: 1, Text: "done", RequesterID: "user-1",
		ConversationType: 4, ConversationID: "room-1",
	})
	cancelContent, _ = json.Marshal(map[string]interface{}{
		"msg_type": "discussion_cancel", "protocolVersion": 3, "requestId": "cancel-2",
		"targetRequestId": "old-turn",
	})
	_ = h.dispatch.Handle(context.Background(), InboundIMMessage{
		ObjectName: "command", FromUserID: "sys-host", Content: string(cancelContent),
	})
	var terminalAck map[string]interface{}
	_ = json.Unmarshal([]byte(h.lastSent(t).Content), &terminalAck)
	if terminalAck["msg_type"] != "discussion_cancel_ack" || terminalAck["result"] != "already_terminal" {
		t.Fatalf("terminal ack = %+v", terminalAck)
	}
}
