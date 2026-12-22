package runtime

import (
	"math"
	"regexp"
	"strings"
	"time"

	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/protocol"
)

const (
	TitleMaxChars              = 10
	TitleMaxRawChars           = 120
	TitleTurnTimeout           = 20 * time.Second
	StaleTitleSummarizeRequest = 10 * time.Minute
)

type TitleSummarizeRequest struct {
	RequestID    string
	Topic        string
	Goal         string
	Model        string
	TimeoutMs    int64
	HasTimestamp bool
	Timestamp    int64
}

func TitleTurnTimeoutMs(timeoutSeconds interface{}) int64 {
	var seconds float64
	switch value := timeoutSeconds.(type) {
	case float64:
		seconds = value
	case int:
		seconds = float64(value)
	case int64:
		seconds = float64(value)
	}
	if math.IsNaN(seconds) || math.IsInf(seconds, 0) || seconds <= 0 {
		return TitleTurnTimeout.Milliseconds()
	}
	budget := int64(seconds*1000) - 3000
	if budget < 5000 {
		budget = 5000
	}
	if budget > 60_000 {
		budget = 60_000
	}
	return budget
}

func ParseTitleSummarizeRequest(cmd *protocol.CommandContent) *TitleSummarizeRequest {
	if cmd == nil || cmd.Params == nil {
		return nil
	}
	params := cmd.Params
	topic, ok := params["topic"].(string)
	if !ok || strings.TrimSpace(topic) == "" {
		return nil
	}
	req := &TitleSummarizeRequest{
		RequestID: cmd.RequestID, Topic: topic,
		TimeoutMs: TitleTurnTimeoutMs(params["timeout_seconds"]),
	}
	if goal, ok := params["goal"].(string); ok {
		req.Goal = goal
	}
	if model, ok := params["model"].(string); ok {
		req.Model = strings.TrimSpace(model)
	}
	if ts, ok := params["timestamp"].(float64); ok && !math.IsNaN(ts) && !math.IsInf(ts, 0) {
		req.Timestamp = int64(ts)
		req.HasTimestamp = true
	}
	return req
}

func BuildTitleSummarizePrompt(request *TitleSummarizeRequest) string {
	lines := []string{
		"为下面这个多智能体讨论组起一个简短标题，用作会话列表里的名字。",
		"议题：" + request.Topic,
	}
	if goal := strings.TrimSpace(request.Goal); goal != "" {
		lines = append(lines, "目标："+goal)
	}
	lines = append(lines,
		"要求：只输出标题本身，不超过 "+itoaInt(TitleMaxChars)+" 个中文字（标点也算一个字）；不要引号、不要书名号、不要结尾标点、不要「标题：」之类的前缀、不要解释。",
		"标题要能让人一眼认出这场讨论在聊什么，直接用议题里的核心词。",
	)
	return strings.Join(lines, "\n")
}

var (
	titleTrailingPunct = regexp.MustCompile("[，。！？、；：,.!?;:\\s]+$")
	titleLeadingMarks  = regexp.MustCompile("^[\"'“”‘’「」『』《》*_\\x60#\\s]+")
	titleTrailingMarks = regexp.MustCompile("[\"'“”‘’「」『』《》*_\\x60#\\s]+$")
)

func ParseTitleOutput(output string) (string, bool) {
	text := strings.TrimSpace(output)
	if text == "" {
		return "", false
	}
	if idx := strings.IndexByte(text, '\n'); idx >= 0 {
		text = text[:idx]
	}
	text = strings.TrimSpace(text)
	for i := 0; i < 3; i++ {
		cleaned := titleTrailingPunct.ReplaceAllString(text, "")
		cleaned = titleLeadingMarks.ReplaceAllString(cleaned, "")
		cleaned = titleTrailingMarks.ReplaceAllString(cleaned, "")
		cleaned = strings.TrimSpace(cleaned)
		if cleaned == text {
			break
		}
		text = cleaned
	}
	if text == "" {
		return "", false
	}
	chars := []rune(text)
	if len(chars) == 0 || len(chars) > TitleMaxRawChars {
		return "", false
	}
	if len(chars) > TitleMaxChars {
		chars = chars[:TitleMaxChars]
	}
	return string(chars), true
}

func BuildTitleSummarizeResponse(requestID, title string, elapsedMs *int64) string {
	payload := map[string]interface{}{"title": title}
	if elapsedMs != nil {
		payload["elapsed_ms"] = *elapsedMs
	}
	encoded, _ := protocol.EncodeCommandResult(requestID, protocol.ResultKindText, payload)
	return encoded
}

func BuildTitleSummarizeError(requestID, message string, elapsedMs *int64) string {
	payload := map[string]interface{}{"error": message}
	if elapsedMs != nil {
		payload["elapsed_ms"] = *elapsedMs
	}
	encoded, _ := protocol.EncodeCommandResult(requestID, protocol.ResultKindError, payload)
	return encoded
}

func itoaInt(n int) string {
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
