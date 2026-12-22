package activity

import (
	"strings"
	"testing"
	"time"
)

func TestClassifyToolAndSummaries(t *testing.T) {
	if kind, label := ClassifyTool("WebSearch"); kind != KindSearch || label != "联网搜索" {
		t.Fatalf("WebSearch = %s %s", kind, label)
	}
	if kind, label := ClassifyTool("Bash"); kind != KindCommand || label != "执行命令" {
		t.Fatalf("Bash = %s %s", kind, label)
	}
	if kind, label := ClassifyTool("LinearSearch"); kind != KindTool || label != "LinearSearch" {
		t.Fatalf("unknown = %s %s", kind, label)
	}
	if kind, label := ClassifyTool("   "); kind != KindTool || label != "工具" {
		t.Fatalf("blank = %s %s", kind, label)
	}
	if got := summarizeToolDetail(map[string]interface{}{"command": "ls -la", "other": 1}); got != "ls -la" {
		t.Fatalf("detail = %q", got)
	}
	changes := map[string]interface{}{"changes": []interface{}{
		map[string]interface{}{"path": "a.ts"}, map[string]interface{}{"path": "b.ts"},
	}}
	if got := summarizeToolDetail(changes); got != "a.ts、b.ts" {
		t.Fatalf("changes detail = %q", got)
	}
	long := summarizeToolDetail(map[string]interface{}{"query": strings.Repeat("x", 500)})
	if len([]rune(long)) != DetailMaxChars || !strings.HasSuffix(long, "…") {
		t.Fatalf("long summary len=%d", len([]rune(long)))
	}
	if got := summarizeToolDetail(map[string]interface{}{"n": 1}); got != "" {
		t.Fatalf("no string detail = %q", got)
	}
}

func TestTrackerClaudeAndTimestamps(t *testing.T) {
	tr := NewTracker()
	if !tr.Push(`{"type":"stream_event","event":{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"toolu_1","name":"WebSearch","input":{"query":"虾说 讨论组"}}}}`) {
		t.Fatal("start should change")
	}
	steps := tr.Snapshot()
	if len(steps) != 1 || steps[0].ID != "toolu_1" || steps[0].Kind != KindSearch ||
		steps[0].Label != "联网搜索" || steps[0].Detail != "虾说 讨论组" || steps[0].Status != StatusRunning ||
		steps[0].StartedAt == 0 || steps[0].EndedAt != 0 {
		t.Fatalf("running step = %+v", steps)
	}
	time.Sleep(5 * time.Millisecond)
	if !tr.Push(`{"type":"stream_event","event":{"type":"content_block_stop","index":1}}`) {
		t.Fatal("stop should change")
	}
	done := tr.Snapshot()[0]
	if done.Status != StatusDone || done.StartedAt != steps[0].StartedAt || done.EndedAt < done.StartedAt || done.EndedAt == 0 {
		t.Fatalf("done step = %+v running=%+v", done, steps[0])
	}
	if tr.Finish() {
		t.Fatal("finish with no running should be no-op")
	}

	tr = NewTracker()
	tr.Push(`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t2","name":"Bash","input":{"command":"git status"}}]}}`)
	steps = tr.Snapshot()
	if len(steps) != 1 || steps[0].Kind != KindCommand || steps[0].Detail != "git status" || steps[0].Status != StatusRunning {
		t.Fatalf("assistant step = %+v", steps)
	}
	tr.Push(`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t2","is_error":true,"content":"boom"}]}}`)
	if got := tr.Snapshot()[0]; got.Status != StatusFailed || got.OutputDetail != "boom" || got.Detail != "git status" {
		t.Fatalf("failed result step = %+v", got)
	}
	tr = NewTracker()
	tr.Push(`{"type":"stream_event","event":{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"tok","name":"Glob","input":{"pattern":"*.ts"}}}}`)
	if !tr.Push(`{"type":"result","result":"ok"}`) || tr.Snapshot()[0].Status != StatusDone {
		t.Fatalf("result finish = %+v", tr.Snapshot())
	}
}

func TestTrackerCodexOpencodeAndRobustness(t *testing.T) {
	tr := NewTracker()
	for _, noise := range []string{"", "not json", "{broken", "[1,2]"} {
		if tr.Push(noise) {
			t.Fatalf("noise changed: %q", noise)
		}
	}
	if tr.Push(`{"type":"system","subtype":"init"}`) || len(tr.Snapshot()) != 0 {
		t.Fatal("unknown event produced step")
	}
	tr.Push(`{"type":"item.started","item":{"id":"i1","type":"command_execution","command":"npm test"}}`)
	if got := tr.Snapshot()[0]; got.Status != StatusRunning || got.Label != "执行命令" || got.Detail != "npm test" {
		t.Fatalf("codex running = %+v", got)
	}
	tr.Push(`{"type":"item.completed","item":{"id":"i1","type":"command_execution","command":"npm test"}}`)
	if tr.Snapshot()[0].Status != StatusDone {
		t.Fatalf("codex done = %+v", tr.Snapshot()[0])
	}
	tr.Push(`{"type":"item.completed","item":{"id":"r1","type":"reasoning","text":"think"}}`)
	tr.Push(`{"type":"item.started","item":{"id":"i3","type":"mcp_tool_call","tool":"LinearSearch"}}`)
	if !tr.Push(`{"type":"turn.completed","usage":{}}`) || tr.Snapshot()[1].Status != StatusDone {
		t.Fatalf("turn.completed = %+v", tr.Snapshot())
	}

	// opencode running -> completed updates same step; error/read maps failed file.
	tr = NewTracker()
	tr.Push(`{"type":"tool_use","part":{"type":"tool","tool":"bash","callID":"call_2","state":{"status":"running","input":{"command":"npm test"}}}}`)
	tr.Push(`{"type":"tool_use","part":{"type":"tool","tool":"bash","callID":"call_2","state":{"status":"completed","input":{"command":"npm test"}}}}`)
	steps := tr.Snapshot()
	if len(steps) != 1 || steps[0].Status != StatusDone || steps[0].Detail != "npm test" {
		t.Fatalf("opencode update = %+v", steps)
	}
	tr.Push(`{"type":"tool_use","part":{"type":"tool","tool":"read","callID":"call_3","state":{"status":"error","input":{"filePath":"/tmp/a.txt"},"output":"denied"}}}`)
	if got := tr.Snapshot()[1]; got.Kind != KindFile || got.Label != "读取文件" || got.Detail != "/tmp/a.txt" || got.Status != StatusFailed || got.OutputDetail != "denied" {
		t.Fatalf("opencode failed = %+v", got)
	}
	tr.Push(`{"type":"tool_use","part":{"type":"tool","tool":"grep","callID":"call_4","state":{"status":"running","input":{"pattern":"TODO"}}}}`)
	if !tr.Push(`{"type":"step_finish","part":{"type":"step-finish"}}`) || tr.Snapshot()[2].Status != StatusDone {
		t.Fatalf("step_finish = %+v", tr.Snapshot())
	}

	// Hermes tool_use/result and fallback matching by label.
	tr = NewTracker()
	tr.Push(`{"type":"tool_use","name":"terminal","input":{"command":"ls -la"}}`)
	if got := tr.Snapshot()[0]; got.Label != "执行命令" || got.Detail != "ls -la" {
		t.Fatalf("hermes = %+v", got)
	}
	if !tr.Push(`{"type":"tool_result","name":"terminal","is_error":true}`) || tr.Snapshot()[0].Status != StatusFailed {
		t.Fatalf("hermes failed = %+v", tr.Snapshot())
	}

	// Cursor, dsh and pi tool events.
	tr = NewTracker()
	tr.Push(`{"type":"tool_call","subtype":"started","call_id":"c1","tool_call":{"readToolCall":{"args":{"filePath":"x.ts"}}}}`)
	tr.Push(`{"type":"tool_call","subtype":"completed","call_id":"c1","tool_call":{"readToolCall":{}}}`)
	if got := tr.Snapshot()[0]; got.Label != "读取文件" || got.Detail != "x.ts" || got.Status != StatusDone {
		t.Fatalf("cursor = %+v", got)
	}
	tr = NewTracker()
	tr.Push(`{"v":1,"type":"tool_call","call_id":"d1","name":"bash","arguments":"{\"command\":\"ls\"}"}`)
	tr.Push(`{"v":1,"type":"tool_result","call_id":"d1","output":"ok"}`)
	if got := tr.Snapshot()[0]; got.Label != "执行命令" || got.Detail != "ls" || got.OutputDetail != "ok" || got.Status != StatusDone {
		t.Fatalf("dsh = %+v", got)
	}
	tr = NewTracker()
	tr.Push(`{"type":"tool_execution_start","toolCallId":"p1","toolName":"web_search","args":{"query":"天气"}}`)
	tr.Push(`{"type":"tool_execution_end","toolCallId":"p1","result":[{"type":"text","text":"晴"}]}`)
	if got := tr.Snapshot()[0]; got.Label != "联网搜索" || got.Detail != "天气" || got.OutputDetail != "晴" || got.Status != StatusDone {
		t.Fatalf("pi = %+v", got)
	}
}

func TestTrackerMaxStepsAndSnapshotCopy(t *testing.T) {
	tr := NewTracker()
	for i := 0; i < MaxSteps+5; i++ {
		tr.Push(`{"type":"stream_event","event":{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","name":"Bash","input":{"command":"ls"}}}}`)
	}
	// All events share empty id and same index -> one step updated, not > max.
	if len(tr.Snapshot()) != 1 {
		t.Fatalf("same id steps = %d", len(tr.Snapshot()))
	}
	tr = NewTracker()
	for i := 0; i < MaxSteps+5; i++ {
		tr.Push(`{"type":"item.started","item":{"type":"command_execution","command":"ls"}}`)
	}
	if len(tr.Snapshot()) != MaxSteps {
		t.Fatalf("max steps = %d", len(tr.Snapshot()))
	}
	snap := tr.Snapshot()
	snap[0].Status = StatusFailed
	if tr.Snapshot()[0].Status == StatusFailed {
		t.Fatal("snapshot is not a copy")
	}
}
