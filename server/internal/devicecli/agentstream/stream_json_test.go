package agentstream

import (
	"strings"
	"testing"
)

func TestAgentSupportsReasoning(t *testing.T) {
	for _, name := range []string{
		"claude", "codex", "opencode", "hermes", "qwen", "cursor-agent", "codebuddy",
		"pi", "omp", "kimi", "traecli", "qodercli", "qoderclicn", "dsh", "agy",
		"grok", "mcode", "reasonix",
	} {
		if !AgentSupportsReasoning(name) {
			t.Fatalf("expected reasoning support for %s", name)
		}
	}
	for _, name := range []string{"", "openclaw", "dim", "unknown"} {
		if AgentSupportsReasoning(name) {
			t.Fatalf("unexpected reasoning support for %q", name)
		}
	}
}

func expectDelta(t *testing.T, line string, want *Delta) {
	t.Helper()
	got := ParseStreamJSONLine(line)
	if got == nil || want == nil {
		if got != nil || want != nil {
			t.Fatalf("ParseStreamJSONLine(%s) = %+v, want %+v", line, got, want)
		}
		return
	}
	if *got != *want {
		t.Fatalf("ParseStreamJSONLine(%s) = %+v, want %+v", line, got, want)
	}
}

func TestParseStreamJSONLineCoreFamilies(t *testing.T) {
	expectDelta(t, `{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"thinking_delta","thinking":"思考中"}}}`, &Delta{Reasoning: "思考中"})
	expectDelta(t, `{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"正文"}}}`, &Delta{Text: "正文"})
	expectDelta(t, `{"type":"system","subtype":"init","session_id":"s1"}`, nil)
	expectDelta(t, `{"type":"stream_event","event":{"type":"message_stop"}}`, nil)
	expectDelta(t, `WARNING: noise`, nil)

	expectDelta(t, `{"type":"thinking","subtype":"delta","text":"Reading notes."}`, &Delta{Reasoning: "Reading notes."})
	expectDelta(t, `{"type":"thinking","subtype":"completed"}`, nil)
	expectDelta(t, `{"type":"thinking","subtype":"summary","text":"未知"}`, nil)
	expectDelta(t, `{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"3 lines."}]}}`, &Delta{Text: "3 lines."})
	expectDelta(t, `{"type":"user","message":{"role":"user","content":[{"type":"text","text":"hi"}]}}`, nil)

	expectDelta(t, `{"type":"item.completed","item":{"type":"reasoning","text":"推理"}}`, &Delta{Reasoning: "推理"})
	expectDelta(t, `{"type":"item.completed","item":{"type":"agent_message","text":"回答"}}`, &Delta{Text: "回答"})
	expectDelta(t, `{"type":"item.started","item":{"type":"agent_message"}}`, nil)
	expectDelta(t, `{"type":"turn.completed","usage":{"output_tokens":33}}`, nil)

	expectDelta(t, `{"type":"item.started","item":{"type":"agent_message","contentDelta":"增量"}}`, &Delta{Text: "增量"})
	expectDelta(t, `{"type":"item.updated","item":{"type":"reasoning","contentDelta":"想法"}}`, &Delta{Reasoning: "想法"})
	expectDelta(t, `{"type":"exec.completed","result":{"output":"完整全文"}}`, &Delta{Text: "完整全文"})

	expectDelta(t, `{"type":"message_update","assistantMessageEvent":{"type":"thinking_delta","delta":"想想"}}`, &Delta{Reasoning: "想想"})
	expectDelta(t, `{"type":"message_update","assistantMessageEvent":{"type":"text_delta","delta":"答案"}}`, &Delta{Text: "答案"})
	expectDelta(t, `{"type":"tool_execution_start","toolName":"bash"}`, nil)
	expectDelta(t, `{"type":"message_end","message":{"stopReason":"error","errorMessage":"余额不足"}}`, &Delta{ErrorText: "余额不足"})
	expectDelta(t, `{"type":"agent_end","messages":[{"role":"assistant","stopReason":"error","errorMessage":"失败"}]}`, &Delta{ErrorText: "失败"})

	expectDelta(t, `{"role":"assistant","content":"OK"}`, &Delta{Text: "OK"})
	expectDelta(t, `{"role":"assistant","content":[{"type":"text","text":"你"},{"type":"text","text":"好"}]}`, &Delta{Text: "你好"})
	expectDelta(t, `{"role":"meta","type":"session.resume_hint","session_id":"session_abc"}`, nil)

	expectDelta(t, `{"type":"result","is_error":true,"result":"API Error: 503","subtype":"error_during_execution"}`, &Delta{ErrorText: "API Error: 503"})
	expectDelta(t, `{"type":"result","result":"最终全文"}`, &Delta{Text: "最终全文"})
	expectDelta(t, `{"type":"result","subtype":"success","result":""}`, nil)
}

func TestParseStreamJSONLineAdditionalFamilies(t *testing.T) {
	expectDelta(t, `{"v":1,"type":"thinking","content":"先想"}`, &Delta{Reasoning: "先想"})
	expectDelta(t, `{"v":1,"type":"text","content":"答案"}`, &Delta{Text: "答案"})
	expectDelta(t, `{"v":1,"type":"result","output":"完整"}`, &Delta{Text: "完整"})
	expectDelta(t, `{"v":2,"type":"thinking","content":"新版"}`, nil)
	expectDelta(t, `{"v":1,"type":"ready","runtime":"dsh"}`, nil)

	expectDelta(t, `{"event":"step_update","step_update":{"step_type":"agent_response","text_delta":"答"}}`, &Delta{Text: "答"})
	expectDelta(t, `{"event":"step_update","step_update":{"step_type":"tool_execution","text_delta":"工具输出"}}`, nil)
	expectDelta(t, `{"event":"step_update","step_update":{"step_type":"thinking","thinking_delta":"琢磨"}}`, &Delta{Reasoning: "琢磨"})
	expectDelta(t, `{"event":"step_update","step_update":{"step_type":"thinking","thought_delta":"琢磨"}}`, &Delta{Reasoning: "琢磨"})
	expectDelta(t, `{"event":"result","result":{"status":"SUCCESS","response":"全文"}}`, nil)

	expectDelta(t, `{"kind":"reasoning","text":"想"}`, &Delta{Reasoning: "想"})
	expectDelta(t, `{"kind":"text","text":"正文"}`, &Delta{Text: "正文"})
	expectDelta(t, `{"kind":"message","text":"快照"}`, nil)

	expectDelta(t, `{"type":"thought","data":"思考"}`, &Delta{Reasoning: "思考"})
	expectDelta(t, `{"type":"text","data":"正文"}`, &Delta{Text: "正文"})

	expectDelta(t, `{"type":"assistant","thinking":"a"}`, &Delta{Reasoning: "a"})
	expectDelta(t, `{"type":"assistant","thought":{"text":"a"}}`, &Delta{Reasoning: "a"})
	expectDelta(t, `{"type":"assistant","thinking":""}`, nil)
	expectDelta(t, `{"type":"assistant","thinking":42}`, nil)

	expectDelta(t, `{"type":"text","text":"增量"}`, &Delta{Text: "增量"})
	expectDelta(t, `{"type":"reasoning","text":"想法"}`, &Delta{Reasoning: "想法"})
	expectDelta(t, `{"type":"tool_use","name":"web_search"}`, nil)

	expectDelta(t, `{"type":"reasoning","part":{"id":"prt_r1","type":"reasoning","text":"先跑 ls"}}`, &Delta{Reasoning: "先跑 ls", PartID: "prt_r1", Replace: true})
	expectDelta(t, `{"type":"text","part":{"id":"prt_t1","type":"text","text":"done"}}`, &Delta{Text: "done", PartID: "prt_t1", Replace: true})
	expectDelta(t, `{"type":"text","part":{"id":"prt_x","type":"tool","text":"x"}}`, nil)
	expectDelta(t, `{"type":"reasoning","part":{"type":"text","text":"x"}}`, nil)
	expectDelta(t, `{"type":"text","part":{"type":"text","text":""}}`, nil)
	expectDelta(t, `{"type":"tool_use","part":{"type":"tool","tool":"bash"}}`, nil)
}

func TestExtractStreamJSONFinalText(t *testing.T) {
	joinLines := func(lines ...string) string { return strings.Join(lines, "\n") }
	cases := []struct {
		name string
		raw  string
		want string
		ok   bool
	}{
		{
			name: "claude result authoritative",
			raw: joinLines(
				`{"type":"assistant","message":{"content":[{"type":"text","text":"部分"}]}}`,
				`{"type":"result","result":"最终全文"}`,
			),
			want: "最终全文", ok: true,
		},
		{
			name: "codex agent_message aggregate",
			raw: joinLines(
				`{"type":"item.completed","item":{"type":"reasoning","text":"思考"}}`,
				`{"type":"item.completed","item":{"id":"i0","type":"agent_message","text":"你好"}}`,
				`{"type":"turn.completed","usage":{"output_tokens":33}}`,
			),
			want: "你好", ok: true,
		},
		{
			name: "non json",
			raw:  "完全不是 JSON",
		},
		{
			name: "opencode dedupe parts in order",
			raw: joinLines(
				`{"type":"step_start","part":{"type":"step-start"}}`,
				`{"type":"text","part":{"id":"prt_1","type":"text","text":"答"}}`,
				`{"type":"text","part":{"id":"prt_1","type":"text","text":"答案"}}`,
				`{"type":"text","part":{"id":"prt_2","type":"text","text":"。"}}`,
				`{"type":"step_finish","part":{"type":"step-finish","reason":"stop"}}`,
			),
			want: "答案。", ok: true,
		},
		{
			name: "hermes result beats deltas",
			raw: joinLines(
				`{"type":"system","subtype":"init"}`,
				`{"type":"text","text":"上海"}`,
				`{"type":"text","text":"多云。"}`,
				`{"type":"result","exit_code":0,"text":"上海多云。"}`,
			),
			want: "上海多云。", ok: true,
		},
		{
			name: "hermes delta fallback",
			raw: joinLines(
				`{"type":"text","text":"a"}`,
				`{"type":"text","text":"b"}`,
			),
			want: "ab", ok: true,
		},
		{
			name: "dsh result output",
			raw: joinLines(
				`{"v":1,"type":"text","content":"答"}`,
				`{"v":1,"type":"result","output":"答案"}`,
			),
			want: "答案", ok: true,
		},
		{
			name: "agy result response",
			raw: joinLines(
				`{"event":"step_update","step_update":{"step_type":"agent_response","text_delta":"答"}}`,
				`{"event":"result","result":{"status":"SUCCESS","response":"答案"}}`,
			),
			want: "答案", ok: true,
		},
		{
			name: "agy tool step ignored",
			raw:  `{"event":"step_update","step_update":{"step_type":"tool_execution","text_delta":"工具输出"}}`,
		},
		{
			name: "pi deltas preferred over snapshot",
			raw: joinLines(
				`{"type":"message_update","assistantMessageEvent":{"type":"text_delta","delta":"增"}}`,
				`{"type":"message_update","assistantMessageEvent":{"type":"text_delta","delta":"量"}}`,
				`{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"快照"}]}}`,
			),
			want: "增量", ok: true,
		},
		{
			name: "pi snapshot fallback",
			raw:  `{"type":"message_end","message":{"role":"assistant","content":[{"type":"thinking","text":"x"},{"type":"text","text":"快照正文"}]}}`,
			want: "快照正文", ok: true,
		},
		{
			name: "grok deltas",
			raw: joinLines(
				`{"type":"text","data":"上"}`,
				`{"type":"text","data":"海"}`,
				`{"type":"end","sessionId":"abc"}`,
			),
			want: "上海", ok: true,
		},
		{
			name: "mcode authoritative output",
			raw: joinLines(
				`{"type":"item.updated","item":{"type":"agent_message","contentDelta":"过"}}`,
				`{"type":"exec.completed","result":{"output":"完整"}}`,
			),
			want: "完整", ok: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := ExtractStreamJSONFinalText(tc.raw)
			if ok != tc.ok || got != tc.want {
				t.Fatalf("got (%q, %v), want (%q, %v)", got, ok, tc.want, tc.ok)
			}
		})
	}
}

func TestIsTextSnapshotLine(t *testing.T) {
	for _, line := range []string{
		`{"type":"result","result":"全文"}`,
		`{"v":1,"type":"result","output":"全文"}`,
		`{"type":"exec.completed","result":{"output":"全文"}}`,
		`{"type":"assistant","message":{"content":[{"type":"text","text":"x"}]}}`,
	} {
		if !IsTextSnapshotLine(line) {
			t.Fatalf("expected snapshot line: %s", line)
		}
	}
	for _, line := range []string{
		"plain text",
		`{"type":"stream_event","event":{}}`,
		`{"type":"result","result":42}`,
		`{"type":"assistant","message":{"content":"x"}}`,
		`{"v":2,"type":"result","output":"x"}`,
	} {
		if IsTextSnapshotLine(line) {
			t.Fatalf("unexpected snapshot line: %s", line)
		}
	}
}

func TestExtractSessionID(t *testing.T) {
	cases := map[string]string{
		`{"type":"system","subtype":"init","session_id":"550e8400-e29b-41d4-a716-446655440000"}`: "550e8400-e29b-41d4-a716-446655440000",
		`{"type":"step","sessionID":"opencode_sess_1"}`:                                          "opencode_sess_1",
		`{"type":"end","sessionId":"grok-session-1"}`:                                            "grok-session-1",
		`{"role":"meta","type":"session.resume_hint","session_id":"session_abc"}`:                "session_abc",
		`{"type":"thread.started","thread_id":"thread_abc123"}`:                                  "thread_abc123",
	}
	for line, want := range cases {
		got, ok := ExtractSessionID(line)
		if !ok || got != want {
			t.Fatalf("ExtractSessionID(%s) = %q %v, want %q", line, got, ok, want)
		}
	}
	for _, line := range []string{
		"plain text",
		`{"type":"system","subtype":"init"}`,
		`{"type":"system","session_id":"short"}`,
		`{"type":"system","session_id":42}`,
	} {
		if _, ok := ExtractSessionID(line); ok {
			t.Fatalf("unexpected session id in %s", line)
		}
	}
}

func TestHardStopPartialText(t *testing.T) {
	if got := HardStopPartialText(" 已输出 ", "raw", true); got != "已输出" {
		t.Fatalf("streamed text = %q", got)
	}
	if got := HardStopPartialText("", `{"type":"message_start"}`, true); got != "" {
		t.Fatalf("event stream leaked as text: %q", got)
	}
	if got := HardStopPartialText("", "纯文本回答", true); got != "纯文本回答" {
		t.Fatalf("plain text = %q", got)
	}
	if got := HardStopPartialText("", "raw", false); got != "raw" {
		t.Fatalf("non stream-json = %q", got)
	}
}

func TestTrimIncompleteUTF8TailAndStripANSI(t *testing.T) {
	valid := []byte("你好")
	if got := string(TrimIncompleteUTF8Tail(valid)); got != "你好" {
		t.Fatalf("valid utf8 = %q", got)
	}
	partial := append([]byte("你"), 0xe5, 0xa5) // half of '好'
	if got := TrimIncompleteUTF8Tail(partial); string(got) != "你" {
		t.Fatalf("partial trim = %q", string(got))
	}
	ascii := []byte("hello")
	if got := TrimIncompleteUTF8Tail(ascii); string(got) != "hello" {
		t.Fatalf("ascii = %q", got)
	}
	colored := "\x1b[90m|\x1b[39m 你好 \x1b[0m"
	if got := StripAnsiCodes(colored); got != "| 你好 " {
		t.Fatalf("strip ansi = %q", got)
	}
}
