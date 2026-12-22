package agent

// KF D13 测试（docs/bugs/20261021-resume-loses-join-group.md §7 D13）：
// 线上 provider 类 error 事件把 message 放在顶层 error 对象
// （type/message/status/response），官方结构体此前只认 name/data.message，
// 两空 → 上层回落 "unknown opencode error"，真因被吞（事故 run 86ff27a2，
// AI.Error.RateLimit [1310] 配额上限）。修法 = opencodeError 补顶层
// message 字段 + Message() 兜底顺序 Data.Message → Msg → Name。

import (
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
)

// ① 真实事件（小王 2026-10-22 实证原文）：顶层 message 必须被 Message()
// 接住；端到端 finalStatus=failed 且 errMsg 含 1310。
func TestKfOpencodeProviderErrorMessage(t *testing.T) {
	line := `{"type":"error","sessionID":"ses_e9dd8a514ffeNyEqWbcSg1hvy0","error":{"type":"provider.rate-limit","message":"[1310][您已达到每周/每月使用上限，您的限额将在 2026-10-26 09:37:54 重置。][20261022135006d132d0e21f7348c5]","status":429,"response":{"body":"..."}}}`
	want := "[1310][您已达到每周/每月使用上限，您的限额将在 2026-10-26 09:37:54 重置。][20261022135006d132d0e21f7348c5]"

	var event opencodeEvent
	if err := json.Unmarshal([]byte(line), &event); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got := event.Error.Message(); got != want {
		t.Fatalf("Message() = %q, want %q", got, want)
	}

	b := &opencodeBackend{cfg: Config{Logger: slog.Default()}}
	ch := make(chan Message, 10)
	status, errMsg := "completed", ""
	b.handleErrorEvent(event, ch, &status, &errMsg)

	if status != "failed" {
		t.Fatalf("status = %q, want failed", status)
	}
	if !strings.Contains(errMsg, "1310") {
		t.Fatalf("errMsg = %q, want it to contain 1310 (not unknown opencode error)", errMsg)
	}
}

// ② v1 优先级零回归：data.message 仍优先于顶层 message/name。
func TestKfOpencodeDataMessagePrecedence(t *testing.T) {
	e := &opencodeError{
		Name: "RateLimitError",
		Msg:  "top-level message",
		Data: &opencodeErrData{Message: "details"},
	}
	if got := e.Message(); got != "details" {
		t.Fatalf("Message() = %q, want data.message %q (v1 precedence)", got, "details")
	}
}
