package agentrun

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/activity"
)

func agentTurnHelperMain() int {
	emitLine := func(s string) { fmt.Fprintln(os.Stdout, s) }
	switch os.Getenv("AGENTTURN_MODE") {
	case "raw":
		fmt.Fprint(os.Stdout, "你好")
	case "stream":
		emitLine("{\"type\":\"system\",\"subtype\":\"init\",\"session_id\":\"550e8400-e29b-41d4-a716-446655440000\"}")
		emitLine("{\"type\":\"stream_event\",\"event\":{\"type\":\"content_block_delta\",\"delta\":{\"type\":\"thinking_delta\",\"thinking\":\"思考中\"}}}")
		emitLine("{\"type\":\"stream_event\",\"event\":{\"type\":\"content_block_delta\",\"delta\":{\"type\":\"text_delta\",\"text\":\"回答\"}}}")
		emitLine("{\"type\":\"result\",\"result\":\"回答\"}")
	case "api-error":
		emitLine("{\"type\":\"stream_event\",\"event\":{\"type\":\"content_block_delta\",\"delta\":{\"type\":\"text_delta\",\"text\":\"部分\"}}}")
		emitLine("{\"type\":\"result\",\"is_error\":true,\"result\":\"API Error: 503 无可用渠道\"}")
	case "exit-error":
		fmt.Fprint(os.Stderr, "boom")
		return 7
	case "hard-partial":
		emitLine("{\"type\":\"text\",\"text\":\"部分\"}")
		time.Sleep(50 * time.Millisecond)
		fmt.Fprint(os.Stdout, strings.Repeat("x", 600))
	case "tool-success":
		emitLine("{\"type\":\"stream_event\",\"event\":{\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"tool_use\",\"id\":\"t1\",\"name\":\"Bash\",\"input\":{\"command\":\"ls\"}}}}")
		emitLine("{\"type\":\"stream_event\",\"event\":{\"type\":\"content_block_stop\",\"index\":0}}")
		emitLine("{\"type\":\"result\",\"result\":\"OK\"}")
	case "failed-tool":
		emitLine("{\"type\":\"stream_event\",\"event\":{\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"tool_use\",\"id\":\"t1\",\"name\":\"Bash\",\"input\":{\"command\":\"bad\"}}}}")
		emitLine("{\"type\":\"user\",\"message\":{\"content\":[{\"type\":\"tool_result\",\"tool_use_id\":\"t1\",\"is_error\":true,\"content\":\"command not found\"}]}}")
	case "openclaw":
		emitLine("{\"payloads\":[{\"text\":\"思考过程\",\"isReasoning\":true},{\"text\":\"最终回答\"}],\"meta\":{\"finalAssistantVisibleText\":\"最终回答\",\"completion\":{\"finishReason\":\"stop\"}},\"toolSummary\":{\"calls\":3,\"tools\":[\"web_search\"],\"failures\":0}}")
	case "openclaw-incomplete":
		emitLine("{\"payloads\":[{\"text\":\"半句\"}],\"meta\":{\"aborted\":true}}")
	case "qwenpaw":
		fmt.Fprint(os.Stdout, "INFO x.py | log line\n{\n  \"status\": \"success\",\n  \"response\": \"OK\"\n}\n")
	case "codearts":
		fmt.Fprint(os.Stdout, "\x1b[90m|\x1b[39m\n\x1b[34m•\x1b[39m  认证失败\n")
	case "sleep":
		time.Sleep(3 * time.Second)
	case "stdin":
		data, _ := io.ReadAll(os.Stdin)
		fmt.Fprint(os.Stdout, string(data))
	case "codex-argv":
		if dumpPath := os.Getenv("AGENTTURN_DUMP"); dumpPath != "" {
			data, _ := json.Marshal(os.Args)
			_ = os.WriteFile(dumpPath, data, 0o644)
		}
		emitLine(`{"type":"item.completed","item":{"type":"agent_message","text":"observed"}}`)
	case "pi-stdin":
		data, _ := io.ReadAll(os.Stdin)
		emitLine(fmt.Sprintf("{\"type\":\"message_update\",\"assistantMessageEvent\":{\"type\":\"text_delta\",\"delta\":\"got:%s\"}}", string(data)))
	case "dsh-stdin":
		data, _ := io.ReadAll(os.Stdin)
		var frame map[string]interface{}
		_ = json.Unmarshal([]byte(strings.TrimSpace(string(data))), &frame)
		prompt, _ := frame["prompt"].(string)
		emitLine(fmt.Sprintf("{\"v\":1,\"type\":\"result\",\"output\":\"dsh:%s\"}", prompt))
	default:
		return 2
	}
	return 0
}

func TestMain(m *testing.M) {
	if os.Getenv("AGENTTURN_HELPER") == "1" {
		os.Exit(agentTurnHelperMain())
	}
	os.Exit(m.Run())
}

func helperTurnOptions(mode, agentName, prompt string) TurnOptions {
	env := append(os.Environ(), "AGENTTURN_HELPER=1", "AGENTTURN_MODE="+mode)
	return TurnOptions{
		ExecPath:  os.Args[0],
		AgentName: agentName,
		Prompt:    prompt,
		Env:       env,
	}
}

func TestCodexTurnInjectsInstructionsWithoutEditingGlobalAgentsFile(t *testing.T) {
	codexHome := t.TempDir()
	dumpPath := filepath.Join(t.TempDir(), "argv.json")
	t.Setenv("CODEX_HOME", codexHome)
	t.Setenv("AGENTTURN_DUMP", dumpPath)

	opts := helperTurnOptions("codex-argv", "codex", "本轮问题")
	opts.BehaviorPrompt = "仅本轮使用行为规则"
	out, err := RunAgentTurn(context.Background(), opts)
	if err != nil || out != "observed" {
		t.Fatalf("codex turn = %q, %v", out, err)
	}
	raw, err := os.ReadFile(dumpPath)
	if err != nil {
		t.Fatal(err)
	}
	var argv []string
	if err := json.Unmarshal(raw, &argv); err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(argv, "\n")
	for _, want := range []string{"【AgentsBB 输出风格】", "仅本轮使用行为规则", "本轮问题"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("codex argv missing %q: %v", want, argv)
		}
	}
	if _, err := os.Stat(filepath.Join(codexHome, "AGENTS.md")); !os.IsNotExist(err) {
		t.Fatalf("codex turn must not write global AGENTS.md: %v", err)
	}
}

func TestRunAgentTurnRawStdout(t *testing.T) {
	var chunks []string
	opts := helperTurnOptions("raw", "custom", "hi")
	opts.OnChunk = func(delta string) { chunks = append(chunks, delta) }
	out, err := RunAgentTurn(context.Background(), opts)
	if err != nil || out != "你好" {
		t.Fatalf("raw turn = %q, %v", out, err)
	}
	if strings.Join(chunks, "") != "你好" {
		t.Fatalf("raw chunks = %q", strings.Join(chunks, ""))
	}
}

func TestRunAgentTurnStreamJSONCallbacks(t *testing.T) {
	var textDeltas []string
	var reasoning []string
	var sessions []string
	opts := helperTurnOptions("stream", "claude", "hi")
	opts.OnChunk = func(delta string) { textDeltas = append(textDeltas, delta) }
	opts.OnReasoningChunk = func(chunk string) { reasoning = append(reasoning, chunk) }
	opts.OnSessionID = func(id string) { sessions = append(sessions, id) }
	out, err := RunAgentTurn(context.Background(), opts)
	if err != nil || out != "回答" {
		t.Fatalf("stream turn = %q, %v", out, err)
	}
	if strings.Join(textDeltas, "") != "回答" {
		t.Fatalf("text deltas = %q", textDeltas)
	}
	if strings.Join(reasoning, "") != "思考中" {
		t.Fatalf("reasoning = %q", reasoning)
	}
	if len(sessions) != 1 || sessions[0] != "550e8400-e29b-41d4-a716-446655440000" {
		t.Fatalf("sessions = %v", sessions)
	}
}

func TestRunAgentTurnAPIErrorKeepsPartialText(t *testing.T) {
	var chunks []string
	opts := helperTurnOptions("api-error", "claude", "hi")
	opts.OnChunk = func(delta string) { chunks = append(chunks, delta) }
	_, err := RunAgentTurn(context.Background(), opts)
	var incomplete *TurnIncompleteError
	if !errors.As(err, &incomplete) {
		t.Fatalf("error = %v, want TurnIncompleteError", err)
	}
	if incomplete.Code != TurnModelUnavailableCode || incomplete.PartialText != "部分" ||
		!strings.Contains(incomplete.Message, "API Error: 503") {
		t.Fatalf("incomplete = %+v", incomplete)
	}
	if strings.Join(chunks, "") != "部分" {
		t.Fatalf("chunks = %v", chunks)
	}
}

func TestRunAgentTurnNonZeroExit(t *testing.T) {
	_, err := RunAgentTurn(context.Background(), helperTurnOptions("exit-error", "claude", "hi"))
	if err == nil || !strings.Contains(err.Error(), "code 7") || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("exit error = %v", err)
	}
}

func TestRunAgentTurnHardLimitKeepsStreamedPartialOnly(t *testing.T) {
	var chunks []string
	opts := helperTurnOptions("hard-partial", "claude", "hi")
	opts.HardOutputBytes = 100
	opts.OnChunk = func(delta string) { chunks = append(chunks, delta) }
	_, err := RunAgentTurn(context.Background(), opts)
	var incomplete *TurnIncompleteError
	if !errors.As(err, &incomplete) {
		t.Fatalf("error = %v, want TurnIncompleteError", err)
	}
	if incomplete.Code != TurnOutputTruncatedCode || incomplete.PartialText != "部分" {
		t.Fatalf("incomplete = %+v", incomplete)
	}
	if strings.Join(chunks, "") != "部分" {
		t.Fatalf("chunks = %v", chunks)
	}
}

func TestRunAgentTurnTimeoutAndAbort(t *testing.T) {
	opts := helperTurnOptions("sleep", "claude", "hi")
	opts.Timeout = 100 * time.Millisecond
	start := time.Now()
	_, err := RunAgentTurn(context.Background(), opts)
	if err == nil || !strings.Contains(err.Error(), "agent turn timeout after 100ms") {
		t.Fatalf("timeout error = %v", err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("timeout took %s", elapsed)
	}

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(50 * time.Millisecond)
		cancel()
	}()
	_, err = RunAgentTurn(ctx, helperTurnOptions("sleep", "claude", "hi"))
	if !errors.Is(err, ErrTurnAborted) {
		t.Fatalf("abort error = %v", err)
	}
}

func TestRunAgentTurnStdinFallbackAndSpecialAgents(t *testing.T) {
	var chunks []string
	opts := helperTurnOptions("stdin", "custom", "from-stdin")
	opts.OnChunk = func(delta string) { chunks = append(chunks, delta) }
	out, err := RunAgentTurn(context.Background(), opts)
	if err != nil || out != "from-stdin" || strings.Join(chunks, "") != "from-stdin" {
		t.Fatalf("stdin fallback = %q chunks=%v err=%v", out, chunks, err)
	}

	opts = helperTurnOptions("pi-stdin", "pi", "pi-prompt")
	opts.OnChunk = func(delta string) { chunks = append(chunks, delta) }
	chunks = nil
	out, err = RunAgentTurn(context.Background(), opts)
	if err != nil || out != "got:pi-prompt" || strings.Join(chunks, "") != "got:pi-prompt" {
		t.Fatalf("pi stdin = %q chunks=%v err=%v", out, chunks, err)
	}

	opts = helperTurnOptions("dsh-stdin", "dsh", "dsh-prompt")
	out, err = RunAgentTurn(context.Background(), opts)
	if err != nil || out != "dsh:dsh-prompt" {
		t.Fatalf("dsh stdin protocol = %q err=%v", out, err)
	}
}

func TestRunAgentTurnActivityTracking(t *testing.T) {
	var snapshots [][]activity.Step
	opts := helperTurnOptions("tool-success", "claude", "hi")
	opts.OnActivity = func(steps []activity.Step) {
		cp := append([]activity.Step(nil), steps...)
		snapshots = append(snapshots, cp)
	}
	out, err := RunAgentTurn(context.Background(), opts)
	if err != nil || out != "OK" {
		t.Fatalf("turn = %q err=%v", out, err)
	}
	if len(snapshots) == 0 {
		t.Fatal("no activity snapshots emitted")
	}
	last := snapshots[len(snapshots)-1]
	if len(last) != 1 || last[0].ID != "t1" || last[0].Kind != activity.KindCommand ||
		last[0].Label != "执行命令" || last[0].Detail != "ls" || last[0].Status != activity.StatusDone ||
		last[0].StartedAt == 0 || last[0].EndedAt == 0 {
		t.Fatalf("last activity = %+v", last)
	}
}

func TestRunAgentTurnFailedToolWithoutFollowUpIsIncomplete(t *testing.T) {
	var snapshots [][]activity.Step
	opts := helperTurnOptions("failed-tool", "claude", "hi")
	opts.OnActivity = func(steps []activity.Step) {
		snapshots = append(snapshots, append([]activity.Step(nil), steps...))
	}
	_, err := RunAgentTurn(context.Background(), opts)
	var incomplete *TurnIncompleteError
	if !errors.As(err, &incomplete) {
		t.Fatalf("error = %v, want TurnIncompleteError", err)
	}
	if incomplete.Code != TurnAgentIncompleteCode || !strings.Contains(incomplete.Message, "failed 执行命令") ||
		!strings.Contains(incomplete.Message, "[cmd: bad]") || !strings.Contains(incomplete.Message, "[output: command not found]") {
		t.Fatalf("incomplete = %+v", incomplete)
	}
	if len(snapshots) == 0 || snapshots[len(snapshots)-1][0].Status != activity.StatusFailed {
		t.Fatalf("activity snapshots = %+v", snapshots)
	}
}

func TestRunAgentTurnEnvelopeAgents(t *testing.T) {
	var chunks []string
	var reasoning []string
	var snapshots [][]activity.Step
	opts := helperTurnOptions("openclaw", "openclaw", "hi")
	opts.OnChunk = func(delta string) { chunks = append(chunks, delta) }
	opts.OnReasoningChunk = func(chunk string) { reasoning = append(reasoning, chunk) }
	opts.OnActivity = func(steps []activity.Step) {
		snapshots = append(snapshots, append([]activity.Step(nil), steps...))
	}
	out, err := RunAgentTurn(context.Background(), opts)
	if err != nil || out != "最终回答" {
		t.Fatalf("openclaw = %q err=%v", out, err)
	}
	if len(chunks) != 0 {
		t.Fatalf("openclaw envelope leaked to raw chunks: %v", chunks)
	}
	if strings.Join(reasoning, "") != "思考过程" {
		t.Fatalf("reasoning = %v", reasoning)
	}
	if len(snapshots) != 1 || snapshots[0][0].ID != "oc-web_search" ||
		snapshots[0][0].Label != "联网搜索" || snapshots[0][0].Detail != "共 3 次" {
		t.Fatalf("activity snapshots = %+v", snapshots)
	}

	opts = helperTurnOptions("openclaw-incomplete", "openclaw", "hi")
	_, err = RunAgentTurn(context.Background(), opts)
	var incomplete *TurnIncompleteError
	if !errors.As(err, &incomplete) || incomplete.Code != TurnAgentIncompleteCode ||
		incomplete.PartialText != "半句" || !strings.Contains(incomplete.Message, "aborted") {
		t.Fatalf("incomplete error = %#v", err)
	}

	if out, err := RunAgentTurn(context.Background(), helperTurnOptions("qwenpaw", "qwenpaw", "hi")); err != nil || out != "OK" {
		t.Fatalf("qwenpaw = %q err=%v", out, err)
	}
	if out, err := RunAgentTurn(context.Background(), helperTurnOptions("codearts", "codearts", "hi")); err != nil || out != "•  认证失败" {
		t.Fatalf("codearts = %q err=%v", out, err)
	}
}
