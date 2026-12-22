package agentrun

import (
	"strings"
	"testing"
)

func TestClassifyTurnError(t *testing.T) {
	cases := map[string]string{
		"HTTP 429: [1308][已达到 5 小时的使用上限。您的限额将在 19:40 重置。]":           TurnModelQuotaExhaustedCode,
		"Error: insufficient_quota: You exceeded your current quota": TurnModelQuotaExhaustedCode,
		"OpenAI 400: 配额已用尽":                                 TurnModelQuotaExhaustedCode,
		"上游返回：模型额度已用完":                                      TurnModelQuotaExhaustedCode,
		"HTTP 429 rate_limit_exceeded: out of credits":      TurnModelQuotaExhaustedCode,
		"openai error 402: Insufficient Balance":            TurnModelBalanceExhaustedCode,
		"HTTP 402 payment required":                         TurnModelBalanceExhaustedCode,
		"账户余额不足，请充值":                                        TurnModelBalanceExhaustedCode,
		"401 Unauthorized: Invalid API key":                 TurnModelAuthFailedCode,
		"Please run /login":                                 TurnModelAuthFailedCode,
		"未登录":                                               TurnModelAuthFailedCode,
		"{\"error\":{\"message\":\"no such model glm-9\"}}": TurnModelUnavailableCode,
		"API Error: 503 分组 default 下模型 X 无可用渠道（distributor）": TurnModelUnavailableCode,
		"HTTP 503 Service Unavailable":                           TurnModelUnavailableCode,
		"no available providers for this model":                  TurnModelUnavailableCode,
		"opencode session failed: Provider blocked the response": TurnProviderBlockedCode,
		"{\"finishReason\":\"content_filter\"}":                  TurnProviderBlockedCode,
		"HTTP 429 Too Many Requests":                             TurnModelRateLimitedCode,
		"agent turn timeout after 300000ms":                      TurnTimeoutCode,
		"agent turn aborted":                                     TurnAgentFailedCode,
		"":                                                       TurnAgentFailedCode,
		"\x00\x07":                                               TurnAgentFailedCode,
	}
	for raw, want := range cases {
		got := ClassifyTurnError(raw)
		if got != want {
			t.Fatalf("classify(%q) = %q, want %q", raw, got, want)
		}
		if strings.TrimSpace(DescribeTurnError(got)) == "" {
			t.Fatalf("describe(%q) is empty", got)
		}
	}
	for _, code := range []string{
		ClassifyTurnError("[1308] 使用上限"), ClassifyTurnError("insufficient balance"),
		ClassifyTurnError("401"), ClassifyTurnError("429 too many requests"),
		ClassifyTurnError("503 无可用渠道"), ClassifyTurnError("agent turn timeout after 1ms"),
		ClassifyTurnError("boom"),
	} {
		if len(code) == 0 || len(code) > 256 || strings.TrimSpace(code) != code || strings.ContainsAny(code, "\r\n\t") {
			t.Fatalf("unsafe code %q", code)
		}
	}
}

func TestBuildAutoContinuationPrompt(t *testing.T) {
	incomplete := &TurnIncompleteError{
		Code: TurnAgentIncompleteCode, PartialText: "……",
		Message: "turn ended on a failed 执行命令 with no follow-up text",
		FailedStep: &TurnFailedStep{
			Label: "执行命令", Command: "Get-Content x -Tail 50", Output: "Get-Content: command not found",
		},
	}
	prompt := BuildAutoContinuationPrompt("设备上线", incomplete)
	for _, needle := range []string{"设备上线", "执行命令", "Get-Content x -Tail 50", "command not found", "shell 语法不兼容", "agentsbb 子命令"} {
		if !strings.Contains(prompt, needle) {
			t.Fatalf("prompt missing %q: %s", needle, prompt)
		}
	}
	bare := &TurnIncompleteError{Code: TurnAgentIncompleteCode, PartialText: "半句", Message: "aborted"}
	barePrompt := BuildAutoContinuationPrompt("原问题", bare)
	if !strings.Contains(barePrompt, "原问题") || !strings.Contains(barePrompt, "没有答完") {
		t.Fatalf("bare prompt = %q", barePrompt)
	}
}
