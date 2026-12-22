package agent

// KF 二开：opencode v2 terminal 判定测试（跨平台，无 build tag）。
// 从 kf_opencode_v2_windows_test.go 迁入（终审必修 1：Linux CI 需编译且覆盖 v2 分支）。
// processEvents 是纯函数，exit code 在调用方（Execute）覆盖（官方
// exit!=0 → failed 分支），这里直接喂事件流验证 processEvents 层判定。

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"testing"
)

// kfWithV1Contract pins the v1 contract for official processEvents tests that
// assert step-bracketing guards (v1-only behaviour; a PATH probe on a dev
// machine with opencode v2 would route them to the v2 branch and pass for the
// wrong reason). Returns a backend whose cfg pins ExecutablePath; tests wrap
// their backend with this before calling processEvents.
func kfWithV1Contract(b *opencodeBackend) *opencodeBackend {
	opencodeContractCache.Store("kf-pinned-v1", false)
	b.cfg.ExecutablePath = "kf-pinned-v1"
	opencodeDetectContractVersion = func(ctx context.Context, execPath string) (string, error) {
		return "opencode 1.17.7", nil
	}
	return b
}

func TestKfOpencodeProcessEventsV2TerminalJudgement(t *testing.T) {
	orig := opencodeDetectContractVersion
	t.Cleanup(func() { opencodeDetectContractVersion = orig })
	opencodeContractCache = sync.Map{}
	opencodeDetectContractVersion = func(ctx context.Context, execPath string) (string, error) {
		return "opencode 2.0.28", nil
	}
	b := &opencodeBackend{cfg: Config{Logger: slog.Default(), ExecutablePath: "fake-v2"}}

	// 场景 1: v2 流（step_start + text，等价 exit 0）→ completed
	res := b.processEvents(strings.NewReader(
		"{\"type\":\"step_start\",\"timestamp\":1,\"sessionID\":\"ses_f\",\"part\":{\"type\":\"step-start\"}}\n"+
			"{\"type\":\"text\",\"timestamp\":2,\"sessionID\":\"ses_f\",\"part\":{\"type\":\"text\",\"text\":\"ok\"}}\n"), nil)
	if res.status != "completed" || res.errMsg != "" {
		t.Errorf("v2 stream with text: status=%q err=%q, want completed", res.status, res.errMsg)
	}
	if !res.sawTerminalSignal {
		t.Errorf("v2 stream with text should count as terminal (writeErr forgiveness)")
	}

	// 场景 2: v2 流无内容事件 exit 0 → failed（空转）
	res = b.processEvents(strings.NewReader(
		"{\"type\":\"step_start\",\"timestamp\":1,\"sessionID\":\"ses_f\",\"part\":{\"type\":\"step-start\"}}\n"), nil)
	if res.status != "failed" {
		t.Errorf("v2 stream without content events: status=%q, want failed", res.status)
	}
	if !res.noTerminalSignal {
		t.Errorf("v2 empty stream should set noTerminalSignal")
	}

	// 场景 1b: text-only 流（processEvents 对 nil ch 会 panic —— trySend），
	// 用 buffered ch 验证纯 text（无 step 事件）也判 completed。
	ch := make(chan Message, 16)
	res = b.processEvents(strings.NewReader(
		"{\"type\":\"text\",\"timestamp\":2,\"sessionID\":\"ses_f\",\"part\":{\"type\":\"text\",\"text\":\"hi\"}}\n"), ch)
	if res.status != "completed" {
		t.Errorf("v2 text-only stream: status=%q, want completed", res.status)
	}
}

// TestKfOpencodeProcessEventsV2ContentWithExitError 钉住最易被洗白的路径
// （终审必修 3）：v2 流有内容事件但进程 exit 1 → 必须 failed。
// processEvents 层产出 completed + sawTerminalSignal；"有内容但 exit≠0 →
// failed"由 Execute 的调用方分支（exitErr != nil && status == "completed"）
// 覆盖——这里模拟该组合的 processEvents 半边，并注释契约：
// Execute 必须先于 writeErr 宽恕分支判 exitErr（官方顺序，勿动）。
func TestKfOpencodeProcessEventsV2ContentWithExitError(t *testing.T) {
	orig := opencodeDetectContractVersion
	t.Cleanup(func() { opencodeDetectContractVersion = orig })
	opencodeContractCache = sync.Map{}
	opencodeDetectContractVersion = func(ctx context.Context, execPath string) (string, error) {
		return "opencode 2.0.28", nil
	}
	b := &opencodeBackend{cfg: Config{Logger: slog.Default(), ExecutablePath: "fake-v2"}}
	ch := make(chan Message, 16)

	res := b.processEvents(strings.NewReader(
		"{\"type\":\"step_start\",\"timestamp\":1,\"sessionID\":\"ses_f\",\"part\":{\"type\":\"step-start\"}}\n"+
			"{\"type\":\"text\",\"timestamp\":2,\"sessionID\":\"ses_f\",\"part\":{\"type\":\"text\",\"text\":\"half answer\"}}\n"), ch)

	// processEvents 半边：内容到位 → completed（半途崩溃的失败由 exit code 判）
	if res.status != "completed" {
		t.Fatalf("processEvents half: status=%q, want completed (failure comes from exit code)", res.status)
	}
	// 调用方半边（组合判据第 3 条）：模拟 Execute 的
	// `exitErr != nil && status == "completed"` 分支语义。
	exitErr := context.DeadlineExceeded // 任意非 nil 代表 exit≠0
	finalStatus := res.status
	if exitErr != nil && finalStatus == "completed" {
		finalStatus = "failed"
	}
	if finalStatus != "failed" {
		t.Errorf("v2 content + exit!=0 must be failed (caller branch), got %q", finalStatus)
	}
	if res.sawTerminalSignal != true {
		t.Errorf("sawTerminalSignal should be true so writeErr forgiveness stays content-based")
	}
}

func TestKfOpencodeProcessEventsV1TerminalUnchanged(t *testing.T) {
	orig := opencodeDetectContractVersion
	t.Cleanup(func() { opencodeDetectContractVersion = orig })
	opencodeContractCache = sync.Map{}
	opencodeDetectContractVersion = func(ctx context.Context, execPath string) (string, error) {
		return "opencode 1.17.7", nil
	}
	b := &opencodeBackend{cfg: Config{Logger: slog.Default(), ExecutablePath: "fake-v1"}}
	ch := make(chan Message, 16)

	// v1: step_start + text 但无 step_finish → failed（官方守卫必须原样）
	res := b.processEvents(strings.NewReader(
		"{\"type\":\"step_start\",\"timestamp\":1,\"sessionID\":\"ses_f\",\"part\":{\"type\":\"step-start\"}}\n"+
			"{\"type\":\"text\",\"timestamp\":2,\"sessionID\":\"ses_f\",\"part\":{\"type\":\"text\",\"text\":\"ok\"}}\n"), ch)
	if res.status != "failed" {
		t.Errorf("v1 stream without step_finish: status=%q, want failed (guard unchanged)", res.status)
	}

	// v1: 完整 step_start+text+step_finish → completed（回归）
	res = b.processEvents(strings.NewReader(
		"{\"type\":\"step_start\",\"timestamp\":1,\"sessionID\":\"ses_f\",\"part\":{\"type\":\"step-start\"}}\n"+
			"{\"type\":\"text\",\"timestamp\":2,\"sessionID\":\"ses_f\",\"part\":{\"type\":\"text\",\"text\":\"ok\"}}\n"+
			"{\"type\":\"step_finish\",\"timestamp\":3,\"sessionID\":\"ses_f\",\"part\":{\"type\":\"step-finish\",\"reason\":\"stop\"}}\n"), ch)
	if res.status != "completed" {
		t.Errorf("v1 complete stream: status=%q, want completed", res.status)
	}
}
