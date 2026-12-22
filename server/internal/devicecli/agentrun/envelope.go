package agentrun

import (
	"encoding/json"
	"regexp"
	"strings"

	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/agentstream"
)

var ansiCsiPattern = regexp.MustCompile("\\x1b(\\[[0-9;?]*[ -/]*[@-~]|\\][^\\x07\\x1b]*(\\x07|\\x1b\\\\))")

func stripAnsi(text string) string {
	return ansiCsiPattern.ReplaceAllString(text, "")
}

func parseOpenclawJSONOutput(raw string) (string, bool) {
	text := strings.TrimSpace(stripAnsi(raw))
	if !strings.HasPrefix(text, "{") {
		return "", false
	}
	var parsed map[string]interface{}
	if json.Unmarshal([]byte(text), &parsed) != nil || parsed == nil {
		return "", false
	}
	if payloads, ok := parsed["payloads"].([]interface{}); ok {
		var texts []string
		for _, rawPayload := range payloads {
			payload, ok := rawPayload.(map[string]interface{})
			if !ok {
				continue
			}
			if payload["isReasoning"] == true || payload["isError"] == true {
				continue
			}
			if text, ok := payload["text"].(string); ok && text != "" {
				texts = append(texts, text)
			}
		}
		if len(texts) > 0 {
			return strings.Join(texts, "\n"), true
		}
	}
	if meta, ok := parsed["meta"].(map[string]interface{}); ok {
		if visible, ok := meta["finalAssistantVisibleText"].(string); ok && visible != "" {
			return visible, true
		}
	}
	return "", false
}

type OpenclawTurnHealth struct {
	Incomplete bool
	Detail     string
}

var incompleteFinishReasons = map[string]bool{
	"length": true, "max_tokens": true, "max_output_tokens": true,
	"content_filter": true, "error": true, "tool_error": true,
}

func OpenclawHealth(raw string) OpenclawTurnHealth {
	text := strings.TrimSpace(stripAnsi(raw))
	if !strings.HasPrefix(text, "{") {
		return OpenclawTurnHealth{}
	}
	var parsed map[string]interface{}
	if json.Unmarshal([]byte(text), &parsed) != nil || parsed == nil {
		return OpenclawTurnHealth{}
	}
	meta, ok := parsed["meta"].(map[string]interface{})
	if !ok {
		return OpenclawTurnHealth{}
	}
	if meta["aborted"] == true {
		return OpenclawTurnHealth{Incomplete: true, Detail: "aborted"}
	}
	var finish interface{}
	if completion, ok := meta["completion"].(map[string]interface{}); ok && completion != nil {
		for _, key := range []string{"finishReason", "stopReason"} {
			if value, exists := completion[key]; exists && value != nil {
				finish = value
				break
			}
		}
	}
	if finish == nil {
		if value, exists := meta["stopReason"]; exists && value != nil {
			finish = value
		}
	}
	if finishText, ok := finish.(string); ok && incompleteFinishReasons[strings.ToLower(strings.TrimSpace(finishText))] {
		return OpenclawTurnHealth{Incomplete: true, Detail: "finishReason=" + finishText}
	}
	return OpenclawTurnHealth{}
}

var openclawLogLinePattern = regexp.MustCompile("^\\[[A-Za-z0-9_\\-/]+\\]")
var multiBlankLinesPattern = regexp.MustCompile("\\n{3,}")

func NormalizeOpenclawOutput(raw string) string {
	lines := strings.Split(stripAnsi(raw), "\n")
	kept := make([]string, 0, len(lines))
	for _, line := range lines {
		trimmed := strings.TrimLeft(line, " \t\r\n")
		loc := openclawLogLinePattern.FindStringIndex(trimmed)
		if loc != nil && (loc[1] == len(trimmed) || trimmed[loc[1]] != '(') {
			continue
		}
		kept = append(kept, line)
	}
	joined := multiBlankLinesPattern.ReplaceAllString(strings.Join(kept, "\n"), "\n\n")
	return strings.TrimSpace(joined)
}

func ExtractOpenclawReply(raw string) string {
	if fromJSON, ok := parseOpenclawJSONOutput(raw); ok && strings.TrimSpace(fromJSON) != "" {
		return strings.TrimSpace(fromJSON)
	}
	if normalized := NormalizeOpenclawOutput(raw); normalized != "" {
		return normalized
	}
	return strings.TrimSpace(raw)
}

var codeartsPipePrefix = regexp.MustCompile("^\\s*\\|\\s?")

func NormalizeCodeartsOutput(raw string) string {
	lines := strings.Split(stripAnsi(raw), "\n")
	for i, line := range lines {
		lines[i] = codeartsPipePrefix.ReplaceAllString(line, "")
	}
	for len(lines) > 0 && strings.TrimSpace(lines[0]) == "" {
		lines = lines[1:]
	}
	for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
		lines = lines[:len(lines)-1]
	}
	return strings.Join(lines, "\n")
}

var qwenpawLogPattern = regexp.MustCompile("(?i)^(INFO|WARNING|DEBUG|ERROR) ")

func ExtractQwenpawReply(raw string) string {
	start := strings.LastIndex(raw, "\n{")
	candidate := strings.TrimSpace(raw)
	if start >= 0 {
		candidate = raw[start+1:]
	}
	if strings.HasPrefix(candidate, "{") {
		var parsed map[string]interface{}
		if json.Unmarshal([]byte(candidate), &parsed) == nil && parsed != nil {
			if response, ok := parsed["response"].(string); ok {
				if reply := strings.TrimSpace(response); reply != "" {
					return reply
				}
			}
			if parsed["status"] == "error" {
				if errText, ok := parsed["error"].(string); ok {
					return "qwenpaw task failed: " + errText
				}
			}
		}
	}
	lines := strings.Split(raw, "\n")
	cleaned := make([]string, 0, len(lines))
	for _, line := range lines {
		if qwenpawLogPattern.MatchString(strings.TrimSpace(line)) {
			continue
		}
		cleaned = append(cleaned, line)
	}
	joined := strings.TrimSpace(strings.Join(cleaned, "\n"))
	if joined != "" {
		return joined
	}
	return strings.TrimSpace(raw)
}

type OpenclawToolDetail struct {
	Name     string
	Calls    int
	Failures int
}

type OpenclawEnvelopeDetails struct {
	Reasoning string
	Tools     []OpenclawToolDetail
}

func ExtractOpenclawEnvelopeDetails(raw string) OpenclawEnvelopeDetails {
	text := strings.TrimSpace(agentstream.StripAnsiCodes(raw))
	if !strings.HasPrefix(text, "{") {
		return OpenclawEnvelopeDetails{}
	}
	var envelope map[string]interface{}
	if json.Unmarshal([]byte(text), &envelope) != nil || envelope == nil {
		return OpenclawEnvelopeDetails{}
	}
	details := OpenclawEnvelopeDetails{}
	if payloads, ok := envelope["payloads"].([]interface{}); ok {
		var reasoning []string
		for _, item := range payloads {
			payload, ok := item.(map[string]interface{})
			if !ok || payload["isReasoning"] != true {
				continue
			}
			if text, ok := payload["text"].(string); ok {
				if trimmed := strings.TrimSpace(text); trimmed != "" {
					reasoning = append(reasoning, trimmed)
				}
			}
		}
		if len(reasoning) > 0 {
			details.Reasoning = strings.Join(reasoning, "\n\n")
		}
	}
	summary, ok := envelope["toolSummary"].(map[string]interface{})
	if !ok {
		return details
	}
	var names []string
	if rawTools, ok := summary["tools"].([]interface{}); ok {
		for _, item := range rawTools {
			if name, ok := item.(string); ok && strings.TrimSpace(name) != "" {
				names = append(names, name)
			}
		}
	}
	if len(names) == 0 {
		return details
	}
	totalCalls := len(names)
	if calls, ok := summary["calls"].(float64); ok && calls > 0 {
		totalCalls = int(calls)
	}
	failures := 0
	if value, ok := summary["failures"].(float64); ok && value > 0 {
		failures = int(value)
	}
	single := len(names) == 1
	for _, name := range names {
		tool := OpenclawToolDetail{Name: name, Calls: 1}
		if single {
			tool.Calls = totalCalls
			tool.Failures = failures
		}
		details.Tools = append(details.Tools, tool)
	}
	return details
}
