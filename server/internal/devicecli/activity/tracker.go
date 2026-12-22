package activity

import (
	"encoding/json"
	"sort"
	"strings"
	"time"
)

type stepUpdate struct {
	kind         Kind
	label        string
	detail       string
	inputDetail  string
	outputDetail string
	status       Status
}

// Tracker turns JSONL tool events into incremental tool-step snapshots.
type Tracker struct {
	steps     []Step
	byID      map[string]int
	idByIndex map[int]string
	now       func() int64
}

func NewTracker() *Tracker {
	return &Tracker{
		byID: map[string]int{}, idByIndex: map[int]string{},
		now: func() int64 { return time.Now().UnixMilli() },
	}
}

func (t *Tracker) upsert(id string, update stepUpdate) bool {
	if id == "" {
		return false
	}
	now := t.now()
	if idx, ok := t.byID[id]; ok {
		existing := t.steps[idx]
		merged := existing
		merged.Kind = update.kind
		merged.Label = update.label
		merged.Status = update.status
		if update.detail != "" {
			merged.Detail = update.detail
		}
		if update.inputDetail != "" {
			merged.InputDetail = update.inputDetail
		}
		if update.outputDetail != "" {
			merged.OutputDetail = update.outputDetail
		}
		enteringTerminal := existing.Status == StatusRunning && update.status != StatusRunning
		if enteringTerminal {
			merged.EndedAt = now
		}
		if merged.Kind == existing.Kind && merged.Label == existing.Label &&
			merged.Detail == existing.Detail && merged.Status == existing.Status &&
			merged.InputDetail == existing.InputDetail && merged.OutputDetail == existing.OutputDetail {
			return false
		}
		t.steps[idx] = merged
		return true
	}
	if len(t.steps) >= MaxSteps {
		return false
	}
	step := Step{
		ID: id, Kind: update.kind, Label: update.label, Detail: update.detail,
		InputDetail: update.inputDetail, OutputDetail: update.outputDetail,
		Status: update.status, StartedAt: now,
	}
	t.byID[id] = len(t.steps)
	t.steps = append(t.steps, step)
	return true
}

func (t *Tracker) markDone(id string, status Status) bool {
	idx, ok := t.byID[id]
	if !ok {
		return false
	}
	existing := t.steps[idx]
	return t.upsert(id, stepUpdate{kind: existing.Kind, label: existing.Label, status: status})
}

func (t *Tracker) Finish() bool {
	snapshot := append([]Step(nil), t.steps...)
	changed := false
	for _, step := range snapshot {
		if step.Status != StatusRunning {
			continue
		}
		if t.upsert(step.ID, stepUpdate{kind: step.Kind, label: step.Label, status: StatusDone}) {
			changed = true
		}
	}
	return changed
}

func (t *Tracker) Snapshot() []Step {
	out := make([]Step, len(t.steps))
	copy(out, t.steps)
	return out
}

func parseLine(line string) map[string]interface{} {
	trimmed := strings.TrimSpace(line)
	if !strings.HasPrefix(trimmed, "{") {
		return nil
	}
	var parsed interface{}
	if json.Unmarshal([]byte(trimmed), &parsed) != nil {
		return nil
	}
	rec, _ := parsed.(map[string]interface{})
	return rec
}

func numberIndex(value interface{}) (int, bool) {
	number, ok := value.(float64)
	if !ok {
		return -1, false
	}
	return int(number), true
}

func isBoolTrue(value interface{}) bool {
	flag, ok := value.(bool)
	return ok && flag
}

func isDSHVersionOne(event map[string]interface{}) bool {
	value, ok := event["v"].(float64)
	return ok && value == 1
}

func firstNonNull(rec map[string]interface{}, keys ...string) interface{} {
	for _, key := range keys {
		if value, ok := rec[key]; ok && value != nil {
			return value
		}
	}
	return nil
}

var codexNonToolItems = map[string]bool{"reasoning": true, "agent_message": true, "error": true}

func intString(n int) string {
	if n == 0 {
		return "0"
	}
	digits := []byte{}
	neg := n < 0
	if neg {
		n = -n
	}
	for n > 0 {
		digits = append([]byte{byte('0' + n%10)}, digits...)
		n /= 10
	}
	if neg {
		return "-" + string(digits)
	}
	return string(digits)
}

func (t *Tracker) Push(line string) bool {
	event := parseLine(line)
	if event == nil {
		return false
	}
	eventType := asStringValue(event["type"])
	if eventType == "result" || eventType == "turn.completed" || eventType == "step_finish" {
		return t.Finish()
	}

	// Claude stream_event content blocks.
	if eventType == "stream_event" {
		inner := asRecord(event["event"])
		if inner == nil {
			return false
		}
		innerType := asStringValue(inner["type"])
		block := asRecord(inner["content_block"])
		if innerType == "content_block_start" && block != nil {
			blockType := asStringValue(block["type"])
			index, hasIndex := numberIndex(inner["index"])
			if blockType == "tool_use" {
				name := asStringValue(block["name"])
				id := asStringValue(block["id"])
				if id == "" {
					if hasIndex && index >= 0 {
						id = "cb-" + intString(index)
					} else {
						id = "cb-" + intString(len(t.steps))
					}
				}
				if hasIndex && index >= 0 {
					t.idByIndex[index] = id
				}
				kind, label := ClassifyTool(name)
				return t.upsert(id, stepUpdate{
					kind: kind, label: label, detail: summarizeToolDetail(block["input"]),
					inputDetail: summarizeToolInputDetail(block["input"]), status: StatusRunning,
				})
			}
			if blockType == "tool_result" && hasIndex && index > 0 {
				id := t.idByIndex[index-1]
				if id != "" {
					if idx, ok := t.byID[id]; ok {
						existing := t.steps[idx]
						return t.upsert(id, stepUpdate{
							kind: existing.Kind, label: existing.Label,
							outputDetail: summarizeToolResultDetail(block["content"]), status: StatusDone,
						})
					}
				}
			}
			return false
		}
		if innerType == "content_block_stop" {
			index, hasIndex := numberIndex(inner["index"])
			if hasIndex && index >= 0 {
				if id := t.idByIndex[index]; id != "" {
					return t.markDone(id, StatusDone)
				}
			}
			return false
		}
		return false
	}

	// Claude whole assistant message containing completed tool_use blocks.
	if eventType == "assistant" {
		message := asRecord(event["message"])
		if message == nil {
			return false
		}
		content, ok := message["content"].([]interface{})
		if !ok {
			return false
		}
		changed := false
		for index, item := range content {
			block := asRecord(item)
			if block == nil || asStringValue(block["type"]) != "tool_use" {
				continue
			}
			name := asStringValue(block["name"])
			id := asStringValue(block["id"])
			if id == "" {
				id = "cb-" + intString(index)
			}
			kind, label := ClassifyTool(name)
			if t.upsert(id, stepUpdate{
				kind: kind, label: label, detail: summarizeToolDetail(block["input"]),
				inputDetail: summarizeToolInputDetail(block["input"]), status: StatusRunning,
			}) {
				changed = true
			}
		}
		return changed
	}

	// Claude tool_result feedback in user messages.
	if eventType == "user" {
		message := asRecord(event["message"])
		if message == nil {
			return false
		}
		content, ok := message["content"].([]interface{})
		if !ok {
			return false
		}
		changed := false
		for _, item := range content {
			block := asRecord(item)
			if block == nil || asStringValue(block["type"]) != "tool_result" {
				continue
			}
			id := asStringValue(block["tool_use_id"])
			if id == "" {
				continue
			}
			failed := isBoolTrue(block["is_error"])
			if idx, exists := t.byID[id]; exists {
				existing := t.steps[idx]
				status := StatusDone
				if failed {
					status = StatusFailed
				}
				if t.upsert(id, stepUpdate{
					kind: existing.Kind, label: existing.Label,
					outputDetail: summarizeToolResultDetail(block["content"]), status: status,
				}) {
					changed = true
				}
			} else {
				status := StatusDone
				if failed {
					status = StatusFailed
				}
				if t.markDone(id, status) {
					changed = true
				}
			}
		}
		return changed
	}

	// Codex item started/completed.
	if eventType == "item.started" || eventType == "item.completed" {
		item := asRecord(event["item"])
		if item == nil {
			return false
		}
		itemType := asStringValue(item["type"])
		if itemType == "" || codexNonToolItems[itemType] {
			return false
		}
		id := asStringValue(item["id"])
		if id == "" {
			id = itemType + "-" + intString(len(t.steps))
		}
		name := asStringValue(item["tool"])
		if name == "" {
			name = itemType
		}
		kind, label := ClassifyTool(name)
		failed := itemType == "error" || asRecord(item["error"]) != nil
		status := StatusDone
		if eventType == "item.started" {
			status = StatusRunning
		} else if failed {
			status = StatusFailed
		}
		return t.upsert(id, stepUpdate{
			kind: kind, label: label, detail: summarizeToolDetail(item),
			inputDetail: summarizeToolInputDetail(item), status: status,
		})
	}

	// opencode part-based tool_use and hermes name-based tool_use.
	if eventType == "tool_use" {
		if part := asRecord(event["part"]); part != nil {
			if asStringValue(part["type"]) != "tool" {
				return false
			}
			tool := asStringValue(part["tool"])
			if tool == "" {
				tool = "tool"
			}
			id := asStringValue(part["callID"])
			if id == "" {
				id = asStringValue(part["id"])
			}
			if id == "" {
				id = tool + "-" + intString(len(t.steps))
			}
			state := asRecord(part["state"])
			status := ""
			if state != nil {
				status = asStringValue(state["status"])
			}
			failed := status == "error" || status == "failed"
			kind, label := ClassifyTool(tool)
			detail := ""
			inputDetail := ""
			outputDetail := ""
			if state != nil {
				detail = summarizeToolDetail(state["input"])
				if detail == "" {
					detail = summarizeToolDetail(state["title"])
				}
				inputDetail = summarizeToolInputDetail(state["input"])
				outputDetail = summarizeToolResultDetail(state["output"])
			}
			finalStatus := StatusDone
			if failed {
				finalStatus = StatusFailed
			} else if status == "running" || status == "pending" {
				finalStatus = StatusRunning
			}
			return t.upsert(id, stepUpdate{
				kind: kind, label: label, detail: detail, inputDetail: inputDetail,
				outputDetail: outputDetail, status: finalStatus,
			})
		}
		name := asStringValue(event["name"])
		if name == "" {
			name = "tool"
		}
		id := asStringValue(event["tool_call_id"])
		if id == "" {
			id = name + "-" + intString(len(t.steps))
		}
		kind, label := ClassifyTool(name)
		return t.upsert(id, stepUpdate{
			kind: kind, label: label, detail: summarizeToolDetail(event["input"]),
			inputDetail: summarizeToolInputDetail(event["input"]), status: StatusRunning,
		})
	}

	if eventType == "tool_result" {
		explicit := asStringValue(event["tool_call_id"])
		name := asStringValue(event["name"])
		targetID := ""
		if explicit != "" {
			if _, ok := t.byID[explicit]; ok {
				targetID = explicit
			}
		} else {
			nameLabel := ""
			if name != "" {
				_, nameLabel = ClassifyTool(name)
			}
			for i := len(t.steps) - 1; i >= 0; i-- {
				step := t.steps[i]
				if step.Status == StatusRunning && (name == "" || step.Label == nameLabel) {
					targetID = step.ID
					break
				}
			}
		}
		if targetID == "" {
			return false
		}
		idx := t.byID[targetID]
		target := t.steps[idx]
		status := StatusDone
		if isBoolTrue(event["is_error"]) {
			status = StatusFailed
		}
		return t.upsert(targetID, stepUpdate{
			kind: target.Kind, label: target.Label,
			outputDetail: summarizeToolResultDetail(firstNonNull(event, "result", "content", "output")),
			status:       status,
		})
	}

	// dsh v1 tool frames must be handled before cursor-agent's tool_call branch.
	if isDSHVersionOne(event) && eventType == "tool_call" {
		id := asStringValue(event["call_id"])
		if id == "" {
			id = "dsh-" + intString(len(t.steps))
		}
		kind, label := ClassifyTool(asStringValue(event["name"]))
		input := event["arguments"]
		if text, ok := input.(string); ok {
			var parsed interface{}
			if json.Unmarshal([]byte(text), &parsed) == nil {
				input = parsed
			}
		}
		return t.upsert(id, stepUpdate{
			kind: kind, label: label, detail: summarizeToolDetail(input),
			inputDetail: summarizeToolInputDetail(input), status: StatusRunning,
		})
	}
	if isDSHVersionOne(event) && eventType == "tool_result" {
		id := asStringValue(event["call_id"])
		idx, ok := t.byID[id]
		if !ok {
			return false
		}
		target := t.steps[idx]
		status := StatusDone
		if isBoolTrue(event["is_error"]) {
			status = StatusFailed
		}
		return t.upsert(id, stepUpdate{
			kind: target.Kind, label: target.Label,
			outputDetail: summarizeToolResultDetail(event["output"]), status: status,
		})
	}

	// cursor-agent tool_call started/completed.
	if eventType == "tool_call" {
		subtype := asStringValue(event["subtype"])
		if subtype != "started" && subtype != "completed" {
			return false
		}
		call := asRecord(event["tool_call"])
		toolName := "tool"
		if call != nil {
			keys := make([]string, 0, len(call))
			for key := range call {
				keys = append(keys, key)
			}
			sort.Strings(keys)
			for _, key := range keys {
				if strings.HasSuffix(key, "ToolCall") {
					toolName = strings.TrimSuffix(key, "ToolCall")
					break
				}
			}
		}
		kind, label := ClassifyTool(toolName)
		id := asStringValue(event["call_id"])
		if id == "" {
			id = "cursor-" + intString(len(t.steps))
		}
		if subtype == "started" {
			var args interface{}
			if call != nil {
				if toolCall := asRecord(call[toolName+"ToolCall"]); toolCall != nil {
					args = asRecord(toolCall["args"])
				}
			}
			return t.upsert(id, stepUpdate{
				kind: kind, label: label, detail: summarizeToolDetail(args),
				inputDetail: summarizeToolInputDetail(args), status: StatusRunning,
			})
		}
		return t.upsert(id, stepUpdate{kind: kind, label: label, status: StatusDone})
	}

	// pi / omp tool_execution_start/end.
	if eventType == "tool_execution_start" {
		id := asStringValue(event["toolCallId"])
		if id == "" {
			id = "pi-" + intString(len(t.steps))
		}
		kind, label := ClassifyTool(asStringValue(event["toolName"]))
		return t.upsert(id, stepUpdate{
			kind: kind, label: label, detail: summarizeToolDetail(event["args"]),
			inputDetail: summarizeToolInputDetail(event["args"]), status: StatusRunning,
		})
	}
	if eventType == "tool_execution_end" {
		id := asStringValue(event["toolCallId"])
		idx, ok := t.byID[id]
		if !ok {
			return false
		}
		target := t.steps[idx]
		status := StatusDone
		if isBoolTrue(event["isError"]) {
			status = StatusFailed
		}
		return t.upsert(id, stepUpdate{
			kind: target.Kind, label: target.Label,
			outputDetail: summarizeToolResultDetail(event["result"]), status: status,
		})
	}
	return false
}
