package agentrun

import (
	"regexp"
	"strings"
)

const (
	TurnModelQuotaExhaustedCode   = "model_quota_exhausted"
	TurnModelBalanceExhaustedCode = "model_balance_exhausted"
	TurnModelAuthFailedCode       = "model_auth_failed"
	TurnModelRateLimitedCode      = "model_rate_limited"
	TurnModelUnavailableCode      = "model_unavailable"
	TurnProviderBlockedCode       = "provider_blocked"
	TurnTimeoutCode               = "turn_timeout"
	TurnAgentBusyCode             = "agent_busy"
)

func compilePatterns(patterns ...string) []*regexp.Regexp {
	out := make([]*regexp.Regexp, 0, len(patterns))
	for _, pattern := range patterns {
		out = append(out, regexp.MustCompile(pattern))
	}
	return out
}

var quotaPatterns = compilePatterns(
	"\\[1308\\]",
	"使用上限",
	"额度(已|不足|用完|用尽|耗尽)",
	"配额(已|不足|用完|用尽|耗尽|超出)",
	"(?i)insufficient_?quota",
	"(?i)exceeded your current quota",
	"(?i)out of credits",
)

var balancePatterns = compilePatterns(
	"(?i)insufficient balance",
	"余额不足",
	"欠费",
	"\\b402\\b",
	"(?i)payment required",
)

var unavailablePatterns = compilePatterns(
	"无可用渠道",
	"(?i)no available channel",
	"(?i)no available provider(s)?",
	"(?i)\\bno such model\\b",
	"(?i)model not found",
	"(?i)model (_not_available|unavailable)",
	"(?i)api error: ?503",
	"(?i)service unavailable",
	"(?i)\\b503\\b.*\\b(upstream|gateway|distributor)\\b",
)

var providerBlockedPatterns = compilePatterns(
	"(?i)provider blocked",
	"(?i)content[_ -]?filte(r|red)",
)

var authPatterns = compilePatterns(
	"(?i)invalid api key",
	"(?i)incorrect api key",
	"(?i)invalid[_ ]?x-api-key",
	"(?i)unauthorized",
	"\\b401\\b",
	"(?i)authentication(_error| failed| error)",
	"(?i)/login\\b",
	"(?i)login required",
	"(?i)not logged in",
	"(?i)please (run |re-?)?login",
	"(?i)authentication required",
	"请先登录|未登录|需要登录",
)

var timeoutPatterns = compilePatterns(
	"(?i)agent turn timeout",
	"(?i)turn timeout after",
)

var rateLimitPatterns = compilePatterns(
	"\\b429\\b",
	"(?i)rate[_ -]?limit(ed)?",
	"(?i)too many requests",
)

var abortedPattern = regexp.MustCompile("(?i)agent turn aborted")

func matchesAnyPattern(text string, patterns []*regexp.Regexp) bool {
	for _, pattern := range patterns {
		if pattern.MatchString(text) {
			return true
		}
	}
	return false
}

func ClassifyTurnError(raw string) string {
	runes := []rune(raw)
	if len(runes) > 4000 {
		runes = runes[:4000]
	}
	text := string(runes)
	if abortedPattern.MatchString(text) {
		return TurnAgentFailedCode
	}
	if matchesAnyPattern(text, quotaPatterns) {
		return TurnModelQuotaExhaustedCode
	}
	if matchesAnyPattern(text, balancePatterns) {
		return TurnModelBalanceExhaustedCode
	}
	if matchesAnyPattern(text, providerBlockedPatterns) {
		return TurnProviderBlockedCode
	}
	if matchesAnyPattern(text, unavailablePatterns) {
		return TurnModelUnavailableCode
	}
	if matchesAnyPattern(text, authPatterns) {
		return TurnModelAuthFailedCode
	}
	if matchesAnyPattern(text, timeoutPatterns) {
		return TurnTimeoutCode
	}
	if matchesAnyPattern(text, rateLimitPatterns) {
		return TurnModelRateLimitedCode
	}
	return TurnAgentFailedCode
}

func DescribeTurnError(code string) string {
	switch code {
	case TurnModelQuotaExhaustedCode:
		return "模型额度已用完"
	case TurnModelBalanceExhaustedCode:
		return "模型账户余额不足"
	case TurnModelAuthFailedCode:
		return "模型鉴权失败（key 无效/无权限）"
	case TurnModelRateLimitedCode:
		return "模型请求被限流"
	case TurnModelUnavailableCode:
		return "该模型在上游没有可用的服务渠道（未开通或临时过载）"
	case TurnProviderBlockedCode:
		return "上游供应商内容安全拦截了这轮响应"
	case TurnTimeoutCode:
		return "本轮执行超时"
	case TurnAgentBusyCode:
		return "上一个任务还在执行，本条消息被丢弃"
	case TurnOutputTruncatedCode:
		return "设备端输出超出上限被截断，本轮没有答完"
	case TurnAgentIncompleteCode:
		return "运行时没有正常收尾，本轮没有答完"
	default:
		return "agent 执行失败"
	}
}

type TurnFailedStep struct {
	Label   string
	Command string
	Output  string
}

type TurnIncompleteError struct {
	Code        string
	PartialText string
	Message     string
	FailedStep  *TurnFailedStep
}

func (e *TurnIncompleteError) Error() string {
	if e.Message != "" {
		return e.Message
	}
	return "turn incomplete: " + e.Code
}

func NewTurnIncompleteError(code, partialText, detail string, failedStep *TurnFailedStep) *TurnIncompleteError {
	return &TurnIncompleteError{Code: code, PartialText: partialText, Message: detail, FailedStep: failedStep}
}

func BuildAutoContinuationPrompt(originalPrompt string, incomplete *TurnIncompleteError) string {
	lines := []string{originalPrompt, "", "---"}
	label := "工具调用"
	var step *TurnFailedStep
	if incomplete != nil {
		step = incomplete.FailedStep
	}
	if step != nil && step.Label != "" {
		label = step.Label
	}
	lines = append(lines,
		"系统提示（不要原样复述给用户）：你上一轮处理这个请求时没有答完——最后一步「"+label+"」失败了，之后你就停住了，用户只看到了半句话。",
	)
	if step != nil {
		if step.Command != "" {
			lines = append(lines, "失败命令："+step.Command)
		}
		if step.Output != "" {
			lines = append(lines, "错误输出："+step.Output)
		}
	}
	lines = append(lines,
		"请先用一句话向用户说明刚才那步为什么失败，然后换一种可行的写法继续把用户上面的请求办完。"+
			"如果失败原因是 shell 语法不兼容（command not found、不是 cmdlet、重定向报错等），"+
			"不要再猜 shell 种类：改用与 shell 无关的写法——读文件用内置文件工具、"+
			"运维动作用 agentsbb 子命令（status / logs / agent start|stop|restart）。",
	)
	return strings.Join(lines, "\n")
}
