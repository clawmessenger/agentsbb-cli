// Package agentstream parses the JSONL event streams emitted by agent CLIs.
package agentstream

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/stores"
)

const dshProtocolVersion = 1

var streamJSONAgents = map[string]bool{
	"claude": true, "codex": true, "opencode": true, "hermes": true, "qwen": true,
	"cursor-agent": true, "codebuddy": true, "pi": true, "omp": true, "kimi": true,
	"traecli": true, "qodercli": true, "qoderclicn": true, "dsh": true, "agy": true,
	"grok": true, "mcode": true, "reasonix": true,
}

func AgentSupportsReasoning(name string) bool {
	return streamJSONAgents[name]
}

// Delta is one parsed text/reasoning increment or runtime error report.
type Delta struct {
	Text      string
	Reasoning string
	PartID    string
	ErrorText string
	Replace   bool
}

var ansiEscapePattern = regexp.MustCompile("\\x1b(\\[[0-9;?]*[ -/]*[@-~]|\\][^\\x07\\x1b]*(\\x07|\\x1b\\\\))")

func StripAnsiCodes(text string) string {
	return ansiEscapePattern.ReplaceAllString(text, "")
}

func utf8SequenceLength(lead byte) int {
	switch {
	case lead&0xe0 == 0xc0:
		return 2
	case lead&0xf0 == 0xe0:
		return 3
	case lead&0xf8 == 0xf0:
		return 4
	default:
		return 1
	}
}

func TrimIncompleteUTF8Tail(buf []byte) []byte {
	end := len(buf)
	max := 4
	if end < max {
		max = end
	}
	for i := 1; i <= max; i++ {
		b := buf[end-i]
		if b&0x80 == 0 {
			return buf
		}
		if b&0xe0 == 0xc0 || b&0xf0 == 0xe0 || b&0xf8 == 0xf0 {
			need := utf8SequenceLength(b)
			if i < need {
				return buf[:end-i]
			}
			return buf
		}
	}
	cut := end - 4
	if cut < 0 {
		cut = 0
	}
	return buf[:cut]
}

func parseJSONObject(raw string) map[string]interface{} {
	trimmed := strings.TrimSpace(raw)
	if !strings.HasPrefix(trimmed, "{") {
		return nil
	}
	var parsed interface{}
	if json.Unmarshal([]byte(trimmed), &parsed) != nil {
		return nil
	}
	obj, _ := parsed.(map[string]interface{})
	return obj
}

func asMap(value interface{}) map[string]interface{} {
	obj, _ := value.(map[string]interface{})
	return obj
}

func asString(value interface{}) (string, bool) {
	text, ok := value.(string)
	return text, ok
}

func asArray(value interface{}) ([]interface{}, bool) {
	arr, ok := value.([]interface{})
	return arr, ok
}

func isNumber(value interface{}, expected int) bool {
	number, ok := value.(float64)
	return ok && int(number) == expected && float64(int(number)) == number
}

func textBlocksText(content []interface{}) (string, bool) {
	parts := make([]string, 0)
	for _, raw := range content {
		block := asMap(raw)
		if block == nil || block["type"] != "text" {
			continue
		}
		text, ok := asString(block["text"])
		if !ok {
			return "", false
		}
		parts = append(parts, text)
	}
	if len(parts) == 0 {
		return "", false
	}
	return strings.Join(parts, ""), true
}

func piMessageText(raw interface{}) string {
	message := asMap(raw)
	if message == nil || message["role"] != "assistant" {
		return ""
	}
	content, ok := asArray(message["content"])
	if !ok {
		return ""
	}
	var parts []string
	for _, item := range content {
		block := asMap(item)
		if block == nil || block["type"] != "text" {
			continue
		}
		if text, ok := asString(block["text"]); ok {
			parts = append(parts, text)
		}
	}
	return strings.Join(parts, "")
}

func piFailureOf(raw interface{}) *Delta {
	message := asMap(raw)
	if message == nil || message["stopReason"] != "error" {
		return nil
	}
	reason, _ := asString(message["errorMessage"])
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return nil
	}
	return &Delta{ErrorText: reason}
}

func looksLikeEventStream(raw string) bool {
	for _, line := range strings.Split(raw, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if !strings.HasPrefix(trimmed, "{") {
			return false
		}
		event := parseJSONObject(trimmed)
		if event == nil {
			return false
		}
		_, isString := asString(event["type"])
		return isString
	}
	return false
}

func HardStopPartialText(streamedText, stdout string, streamJSONMode bool) string {
	trimmed := strings.TrimSpace(streamedText)
	if trimmed != "" {
		return trimmed
	}
	if streamJSONMode && looksLikeEventStream(stdout) {
		return ""
	}
	return stdout
}

func IsTextSnapshotLine(line string) bool {
	event := parseJSONObject(line)
	if event == nil {
		return false
	}
	if isNumber(event["v"], dshProtocolVersion) {
		return event["type"] == "result"
	}
	if event["type"] == "result" {
		if _, ok := asString(event["result"]); ok {
			return true
		}
	}
	if event["type"] == "exec.completed" {
		return true
	}
	if event["type"] == "assistant" {
		message := asMap(event["message"])
		if message != nil {
			if _, ok := asArray(message["content"]); ok {
				return true
			}
		}
	}
	return false
}

func ExtractSessionID(line string) (string, bool) {
	if !strings.Contains(line, "session") && !strings.Contains(line, "thread") {
		return "", false
	}
	event := parseJSONObject(line)
	if event == nil {
		return "", false
	}
	for _, key := range []string{"session_id", "sessionID", "sessionId", "thread_id", "threadId"} {
		if value, ok := asString(event[key]); ok && stores.IsSessionID(value) {
			return value, true
		}
	}
	return "", false
}

func parseLooseThoughtLine(event map[string]interface{}) *Delta {
	candidates := []interface{}{event["delta"], event["text"], event["content"]}
	for _, field := range []string{"thinking", "thought", "reasoning"} {
		value, exists := event[field]
		if !exists {
			continue
		}
		if text, ok := asString(value); ok && text != "" {
			return &Delta{Reasoning: text}
		}
		if nested := asMap(value); nested != nil {
			for _, candidate := range candidates {
				if text, ok := asString(candidate); ok && text != "" {
					return &Delta{Reasoning: text}
				}
			}
			var nestedDelta interface{}
			for _, key := range []string{"delta", "text", "content"} {
				if candidate, exists := nested[key]; exists && candidate != nil {
					nestedDelta = candidate
					break
				}
			}
			if text, ok := asString(nestedDelta); ok && text != "" {
				return &Delta{Reasoning: text}
			}
		}
	}
	return nil
}

func dshLooseThoughtDelta(step map[string]interface{}) string {
	for _, field := range []string{"thinking_delta", "thought_delta", "reasoning_delta"} {
		if text, ok := asString(step[field]); ok && text != "" {
			return text
		}
	}
	return ""
}

func ParseStreamJSONLine(line string) *Delta {
	event := parseJSONObject(line)
	if event == nil {
		return nil
	}

	// Claude (also codebuddy/qwen isomorphic events), stream_event deltas.
	if event["type"] == "stream_event" {
		inner := asMap(event["event"])
		if inner == nil {
			return nil
		}
		delta := asMap(inner["delta"])
		if delta == nil {
			return nil
		}
		if delta["type"] == "thinking_delta" {
			if text, ok := asString(delta["thinking"]); ok {
				return &Delta{Reasoning: text}
			}
		}
		if delta["type"] == "text_delta" {
			if text, ok := asString(delta["text"]); ok {
				return &Delta{Text: text}
			}
		}
		return nil
	}

	// cursor-agent top-level thinking delta.
	if event["type"] == "thinking" && event["subtype"] == "delta" {
		if text, ok := asString(event["text"]); ok {
			return &Delta{Reasoning: text}
		}
		return nil
	}

	// Kimi assistant message (role-based framing).
	if event["role"] == "assistant" {
		if text, ok := asString(event["content"]); ok && text != "" {
			return &Delta{Text: text}
		}
		if blocks, ok := asArray(event["content"]); ok {
			var parts []string
			for _, blockRaw := range blocks {
				block := asMap(blockRaw)
				if block == nil || block["type"] != "text" {
					continue
				}
				if text, ok := asString(block["text"]); ok && text != "" {
					parts = append(parts, text)
				}
			}
			if len(parts) > 0 {
				return &Delta{Text: strings.Join(parts, "")}
			}
		}
		return nil
	}

	// Claude-shaped result frame and error report.
	if event["type"] == "result" && event["is_error"] == true {
		reason, _ := asString(event["result"])
		if reason == "" {
			reason, _ = asString(event["error"])
		}
		if reason == "" {
			subtype := event["subtype"]
			var label string
			if subtype == nil {
				label = "unknown subtype"
			} else if text, ok := asString(subtype); ok {
				label = text
			} else {
				label = fmt.Sprint(subtype)
			}
			reason = fmt.Sprintf("agent reported an error (%s)", label)
		}
		return &Delta{ErrorText: reason}
	}
	if event["type"] == "result" {
		if text, ok := asString(event["result"]); ok && text != "" {
			return &Delta{Text: text}
		}
	}
	if event["type"] == "assistant" {
		message := asMap(event["message"])
		var content []interface{}
		hasContentArray := false
		if message != nil {
			if parsed, ok := asArray(message["content"]); ok {
				content = parsed
				hasContentArray = true
			}
		}
		if hasContentArray {
			if text, ok := textBlocksText(content); ok && text != "" {
				return &Delta{Text: text}
			}
		} else if text, ok := asString(event["text"]); ok && text != "" {
			return &Delta{Text: text}
		}
	}

	// Codex item.completed.
	if event["type"] == "item.completed" {
		item := asMap(event["item"])
		if item == nil {
			return nil
		}
		if item["type"] == "reasoning" {
			if text, ok := asString(item["text"]); ok {
				return &Delta{Reasoning: text}
			}
		}
		if item["type"] == "agent_message" {
			if text, ok := asString(item["text"]); ok {
				return &Delta{Text: text}
			}
		}
		return nil
	}

	// mcode item deltas.
	if event["type"] == "item.started" || event["type"] == "item.updated" {
		item := asMap(event["item"])
		if item == nil {
			return nil
		}
		delta, _ := asString(item["contentDelta"])
		if delta == "" {
			return nil
		}
		if item["type"] == "reasoning" {
			return &Delta{Reasoning: delta}
		}
		if item["type"] == "agent_message" {
			return &Delta{Text: delta}
		}
		return nil
	}
	if event["type"] == "exec.completed" {
		result := asMap(event["result"])
		if result != nil {
			if text, ok := asString(result["output"]); ok && text != "" {
				return &Delta{Text: text}
			}
		}
		return nil
	}

	// pi/omp message_update deltas.
	if event["type"] == "message_update" {
		inner := asMap(event["assistantMessageEvent"])
		if inner == nil {
			return nil
		}
		if inner["type"] == "thinking_delta" {
			if text, ok := asString(inner["delta"]); ok {
				return &Delta{Reasoning: text}
			}
		}
		if inner["type"] == "text_delta" {
			if text, ok := asString(inner["delta"]); ok {
				return &Delta{Text: text}
			}
		}
		return nil
	}
	if event["type"] == "message_end" || event["type"] == "turn_end" {
		return piFailureOf(event["message"])
	}
	if event["type"] == "agent_end" {
		messages, ok := asArray(event["messages"])
		if !ok {
			return nil
		}
		for i := len(messages) - 1; i >= 0; i-- {
			if failure := piFailureOf(messages[i]); failure != nil {
				return failure
			}
		}
		return nil
	}

	// dsh versioned protocol.
	if isNumber(event["v"], dshProtocolVersion) {
		if event["type"] == "thinking" {
			if text, ok := asString(event["content"]); ok {
				return &Delta{Reasoning: text}
			}
		}
		if event["type"] == "text" {
			if text, ok := asString(event["content"]); ok {
				return &Delta{Text: text}
			}
		}
		if event["type"] == "result" {
			if text, ok := asString(event["output"]); ok && text != "" {
				return &Delta{Text: text}
			}
		}
		return nil
	}

	// agy event-keyed frames.
	if event["event"] == "step_update" {
		step := asMap(event["step_update"])
		if step == nil {
			return nil
		}
		if thought := dshLooseThoughtDelta(step); thought != "" {
			return &Delta{Reasoning: thought}
		}
		if step["step_type"] != "agent_response" {
			return nil
		}
		if text, ok := asString(step["text_delta"]); ok && text != "" {
			return &Delta{Text: text}
		}
		return nil
	}
	if event["event"] == "result" {
		return nil
	}

	// reasonix kind-keyed deltas.
	if event["kind"] == "reasoning" {
		if text, ok := asString(event["text"]); ok && text != "" {
			return &Delta{Reasoning: text}
		}
	}
	if event["kind"] == "text" {
		if text, ok := asString(event["text"]); ok && text != "" {
			return &Delta{Text: text}
		}
	}
	if event["kind"] == "message" {
		return nil
	}

	// grok data-keyed deltas.
	if event["type"] == "thought" {
		if text, ok := asString(event["data"]); ok && text != "" {
			return &Delta{Reasoning: text}
		}
	}
	if event["type"] == "text" {
		if text, ok := asString(event["data"]); ok && text != "" {
			_, hasPart := event["part"]
			_, hasStringText := asString(event["text"])
			if !hasPart && !hasStringText {
				return &Delta{Text: text}
			}
		}
	}

	// Loose thinking match (traecli / qodercli / agy etc).
	if loose := parseLooseThoughtLine(event); loose != nil {
		return loose
	}

	// hermes text/reasoning deltas without part.
	if event["type"] == "text" {
		_, hasPart := event["part"]
		if !hasPart {
			if text, ok := asString(event["text"]); ok {
				return &Delta{Text: text}
			}
		}
	}
	if event["type"] == "reasoning" {
		_, hasPart := event["part"]
		if !hasPart {
			if text, ok := asString(event["text"]); ok && text != "" {
				return &Delta{Reasoning: text}
			}
		}
	}

	// opencode part-based whole-part updates.
	if event["type"] == "reasoning" || event["type"] == "text" {
		part := asMap(event["part"])
		if part == nil {
			return nil
		}
		text, ok := asString(part["text"])
		if !ok || text == "" {
			return nil
		}
		partType, _ := asString(part["type"])
		id, _ := asString(part["id"])
		if event["type"] == "reasoning" {
			if partType != "" && partType != "reasoning" {
				return nil
			}
			return &Delta{Reasoning: text, PartID: id, Replace: true}
		}
		if partType != "" && partType != "text" {
			return nil
		}
		return &Delta{Text: text, PartID: id, Replace: true}
	}
	return nil
}

func ExtractStreamJSONFinalText(raw string) (string, bool) {
	var texts []string
	claudeResult := ""
	var hermesDeltas []string
	hermesResult := ""
	opencodeOrder := make([]string, 0)
	opencodeTexts := map[string]string{}
	var dshDeltas []string
	dshResult := ""
	var agyDeltas []string
	agyResult := ""
	var piDeltas []string
	piSnapshot := ""
	var grokDeltas []string
	mcodeResult := ""

lines:
	for _, line := range strings.Split(raw, "\n") {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "{") {
			continue
		}
		event := parseJSONObject(trimmed)
		if event == nil {
			continue
		}
		if event["type"] == "text" {
			part := asMap(event["part"])
			if part != nil {
				text, ok := asString(part["text"])
				partType, hasType := asString(part["type"])
				if ok && text != "" && (!hasType || partType == "text") {
					id, hasID := asString(part["id"])
					if !hasID {
						id = fmt.Sprintf("anon-%d", len(opencodeTexts))
					}
					if _, exists := opencodeTexts[id]; !exists {
						opencodeOrder = append(opencodeOrder, id)
					}
					opencodeTexts[id] = text
				} else if eventText, ok := asString(event["text"]); ok && eventText != "" {
					hermesDeltas = append(hermesDeltas, eventText)
				}
			} else if eventText, ok := asString(event["text"]); ok && eventText != "" {
				hermesDeltas = append(hermesDeltas, eventText)
			}
		}
		if event["type"] == "result" {
			if result, ok := asString(event["result"]); ok {
				claudeResult = result
			}
			if text, ok := asString(event["text"]); ok {
				hermesResult = text
			}
		}
		if isNumber(event["v"], dshProtocolVersion) {
			if event["type"] == "text" {
				if content, ok := asString(event["content"]); ok && content != "" {
					dshDeltas = append(dshDeltas, content)
				}
			}
			if event["type"] == "result" {
				if output, ok := asString(event["output"]); ok {
					dshResult = output
				}
			}
		}
		if event["event"] == "step_update" {
			step := asMap(event["step_update"])
			if step != nil && step["step_type"] == "agent_response" {
				if delta, ok := asString(step["text_delta"]); ok && delta != "" {
					agyDeltas = append(agyDeltas, delta)
				}
			}
		}
		if event["type"] == "message_update" {
			inner := asMap(event["assistantMessageEvent"])
			if inner != nil && inner["type"] == "text_delta" {
				if delta, ok := asString(inner["delta"]); ok && delta != "" {
					piDeltas = append(piDeltas, delta)
				}
			}
		}
		if event["type"] == "message_end" || event["type"] == "turn_end" {
			if snap := piMessageText(event["message"]); snap != "" {
				piSnapshot = snap
			}
		}
		if event["type"] == "agent_end" {
			if messages, ok := asArray(event["messages"]); ok {
				for i := len(messages) - 1; i >= 0; i-- {
					if snap := piMessageText(messages[i]); snap != "" {
						piSnapshot = snap
						break
					}
				}
			}
		}
		if event["type"] == "text" {
			if data, ok := asString(event["data"]); ok && data != "" {
				_, hasPart := event["part"]
				_, hasTextString := asString(event["text"])
				if !hasPart && !hasTextString {
					grokDeltas = append(grokDeltas, data)
				}
			}
		}
		if event["type"] == "exec.completed" {
			result := asMap(event["result"])
			if result != nil {
				if output, ok := asString(result["output"]); ok && strings.TrimSpace(output) != "" {
					mcodeResult = output
				}
			}
		}
		if event["event"] == "result" {
			result := asMap(event["result"])
			if result != nil {
				if response, ok := asString(result["response"]); ok {
					agyResult = response
				}
			}
		}
		if event["type"] == "assistant" || event["role"] == "assistant" {
			var content interface{}
			if direct, ok := asString(event["content"]); ok && direct != "" {
				content = direct
			} else if message := asMap(event["message"]); message != nil {
				content = message["content"]
			}
			if text, ok := asString(content); ok {
				if text != "" {
					texts = append(texts, text)
				}
				continue lines
			}
			if contentArray, ok := asArray(content); ok {
				if text, ok := textBlocksText(contentArray); ok {
					texts = append(texts, text)
				}
			}
		}
		if event["type"] == "item.completed" {
			item := asMap(event["item"])
			if item != nil && item["type"] == "agent_message" {
				if text, ok := asString(item["text"]); ok {
					texts = append(texts, text)
				}
			}
		}
	}

	if claudeResult != "" {
		return claudeResult, true
	}
	if strings.TrimSpace(hermesResult) != "" {
		return hermesResult, true
	}
	if len(hermesDeltas) > 0 {
		joined := strings.Join(hermesDeltas, "")
		if strings.TrimSpace(joined) != "" {
			return joined, true
		}
	}
	if len(opencodeOrder) > 0 {
		parts := make([]string, 0, len(opencodeOrder))
		for _, id := range opencodeOrder {
			parts = append(parts, opencodeTexts[id])
		}
		joined := strings.TrimSpace(strings.Join(parts, ""))
		if joined != "" {
			return joined, true
		}
	}
	if strings.TrimSpace(dshResult) != "" {
		return dshResult, true
	}
	if len(dshDeltas) > 0 {
		joined := strings.Join(dshDeltas, "")
		if strings.TrimSpace(joined) != "" {
			return joined, true
		}
	}
	if strings.TrimSpace(agyResult) != "" {
		return agyResult, true
	}
	if len(agyDeltas) > 0 {
		joined := strings.Join(agyDeltas, "")
		if strings.TrimSpace(joined) != "" {
			return joined, true
		}
	}
	if len(piDeltas) > 0 {
		joined := strings.Join(piDeltas, "")
		if strings.TrimSpace(joined) != "" {
			return joined, true
		}
	}
	if strings.TrimSpace(piSnapshot) != "" {
		return piSnapshot, true
	}
	if len(grokDeltas) > 0 {
		joined := strings.Join(grokDeltas, "")
		if strings.TrimSpace(joined) != "" {
			return joined, true
		}
	}
	if strings.TrimSpace(mcodeResult) != "" {
		return mcodeResult, true
	}
	joined := strings.TrimSpace(strings.Join(texts, "\n"))
	if joined != "" {
		return joined, true
	}
	return "", false
}
