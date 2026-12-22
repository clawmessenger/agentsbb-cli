package main

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestEnvCompatNewWinsIncludingEmpty(t *testing.T) {
	t.Setenv("CLAWMESSENGER_SUPERVISED", "1")
	t.Setenv("AGENTSBB_SUPERVISED", "0")
	if isSupervisedChild() {
		t.Fatal("new empty/false value must shadow legacy value")
	}
	if _, ok := os.LookupEnv("AGENTSBB_SUPERVISED"); !ok {
		t.Fatal("test env missing")
	}
	t.Setenv("AGENTSBB_SUPERVISED", "1")
	if !isSupervisedChild() {
		t.Fatal("AGENTSBB_SUPERVISED=1 should be supervised")
	}
}

func TestOpsScopeAgentName(t *testing.T) {
	cases := map[string]string{
		"opencode_3300776275":     "opencode",
		"opencode_3300776275_ops": "opencode",
		"rc_node_abc123_claude":   "claude",
		"rc_node_abc123":          "rc_node_abc123",
		"qwen":                    "qwen",
		"":                        "",
	}
	for input, want := range cases {
		if got := opsScopeAgentName(input); got != want {
			t.Fatalf("opsScopeAgentName(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestSupervisedAndOpsScopeGuards(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("AGENTSBB_HOME", dir)
	t.Setenv("AGENTSBB_SUPERVISED", "1")
	t.Setenv("CLAWMESSENGER_SUPERVISED", "0")
	stopMsg := supervisedSelfKillRejection("stop")
	if !strings.Contains(stopMsg, "`agentsbb stop` 不能在智能体自己的进程里执行") {
		t.Fatalf("stop self-kill rejection = %q", stopMsg)
	}
	if !strings.Contains(supervisedSelfKillRejection("restart"), "`agentsbb restart`") {
		t.Fatal("restart rejection missing")
	}
	if got := supervisedSelfKillRejection("update"); got != "" && !strings.Contains(got, "不重启 supervisor") {
		t.Fatalf("update self-kill message = %q", got)
	}
	t.Setenv("AGENTSBB_SUPERVISED", "0")
	if got := supervisedSelfKillRejection("stop"); got != "" {
		t.Fatalf("non-supervised stop should be allowed, got %q", got)
	}

	// Per-agent ops scope from env wins over scope.json.
	t.Setenv("AGENTSBB_OPS_SCOPE", "claude_rc1")
	t.Setenv("AGENTSBB_OPS_AGENT", "1")
	if got := currentOpsScope(); got != "claude_rc1" {
		t.Fatalf("env scope = %q", got)
	}
	if got := wholeMachineActionRejection("stop"); !strings.Contains(got, "claude_rc1") || !strings.Contains(got, "不能整机下线") {
		t.Fatalf("whole-machine stop rejection = %q", got)
	}
	if got := opsScopeTargetRejection("claude", "codex"); !strings.Contains(got, "不能操作 codex") {
		t.Fatalf("target rejection = %q", got)
	}
	t.Setenv("AGENTSBB_OPS_SCOPE", "")
	if err := os.MkdirAll(filepath.Join(dir, "ops"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "ops", "scope.json"), []byte(`{"scope":"qwen"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	// Empty env var shadows legacy but is trimmed to empty, so fall through.
	if got := currentOpsScope(); got != "qwen" {
		t.Fatalf("machine-level scope from scope.json = %q", got)
	}
	gotAgents := filterStatusAgents([]string{"ops", "qwen", "ops@qwen", "codex"}, "qwen")
	wantAgents := []string{"qwen", "ops@qwen"}
	if !reflect.DeepEqual(gotAgents, wantAgents) {
		t.Fatalf("filtered agents = %v, want %v", gotAgents, wantAgents)
	}
	gotAgents = filterStatusAgents([]string{"ops@claude_rc1", "claude", "ops@claude", "codex"}, "claude_rc1")
	wantAgents = []string{"ops@claude_rc1", "claude", "ops@claude"}
	if !reflect.DeepEqual(gotAgents, wantAgents) {
		t.Fatalf("per-agent filtered agents = %v, want %v", gotAgents, wantAgents)
	}
	// A non-ops child never reads scope.json.
	dir2 := t.TempDir()
	t.Setenv("AGENTSBB_HOME", dir2)
	t.Setenv("AGENTSBB_OPS_AGENT", "0")
	t.Setenv("AGENTSBB_OPS_SCOPE", "")
	if got := currentOpsScope(); got != "" {
		t.Fatalf("non-ops child scope = %q", got)
	}
}

func TestAgentControlErrorText(t *testing.T) {
	if got := agentControlErrorText("POST /api/claw/device/control/set: HTTP 404", "qwen", "qwen"); !strings.Contains(got, "服务端还不支持按账号启停") {
		t.Fatalf("route missing text = %q", got)
	}
	if got := agentControlErrorText("POST /api/claw/device/control/set: HTTP 404: 没有找到", "qwen", ""); !strings.Contains(got, "本账号对应的名字是 `?`") {
		t.Fatalf("server 404 text = %q", got)
	}
	if got := agentControlErrorText("boom", "qwen", "qwen"); got != "boom" {
		t.Fatalf("other error = %q", got)
	}
}
