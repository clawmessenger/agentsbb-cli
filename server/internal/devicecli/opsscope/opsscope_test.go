package opsscope

import (
	"os"
	"strings"
	"testing"
)

func TestNormalizeAgentNames(t *testing.T) {
	got := NormalizeAgentNames([]string{" opencode ", "OpenCode", "ops", "ops@codex", "", "qwen-paw"})
	if strings.Join(got, ",") != "opencode,qwen-paw" {
		t.Fatalf("normalized = %v", got)
	}
}

func TestResolveOpsScope(t *testing.T) {
	agents := []string{"opencode", "openclaw", "pi"}
	res := Resolve("帮我重启 opencode", agents, "")
	if res.Target != "opencode" || len(res.Ambiguous) != 0 {
		t.Fatalf("single target = %+v", res)
	}
	res = Resolve("请检查 OpenClaw 和 opencode", agents, "")
	if res.Target != "" || strings.Join(res.Ambiguous, ",") != "opencode,openclaw" {
		t.Fatalf("ambiguous = %+v", res)
	}
	res = Resolve("帮我看看", agents, "")
	if res.Target != "" || len(res.Ambiguous) != 0 {
		t.Fatalf("unspecified = %+v", res)
	}
	res = Resolve("check api and opencode-x", agents, "")
	if res.Target != "" || len(res.Ambiguous) != 0 {
		t.Fatalf("boundary check = %+v", res)
	}
	res = Resolve("看看 qwen-paw", []string{"qwen-paw"}, "")
	if res.Target != "qwen-paw" {
		t.Fatalf("hyphenated mention = %+v", res)
	}
	res = Resolve("获取版本号", agents, " OpenClaw ")
	if res.Target != "openclaw" {
		t.Fatalf("entry fallback = %+v", res)
	}
	res = Resolve("顺便看看 pi", agents, "opencode")
	if res.Target != "pi" {
		t.Fatalf("explicit beats entry = %+v", res)
	}
	res = Resolve("帮我看看", agents, "unknown-agent")
	if res.Target != "" {
		t.Fatalf("unknown entry should not pick a target = %+v", res)
	}
	if got := Resolve("opencode pi", agents, "openclaw"); len(got.Ambiguous) != 2 {
		t.Fatalf("entry must not disambiguate = %+v", got)
	}
}

func TestOpsScopeHeaderAndWithHeader(t *testing.T) {
	agents := []string{"opencode", "openclaw"}
	header := Header(Resolution{Target: "openclaw"}, agents)
	if !strings.Contains(header, "【运维对象】openclaw") || !strings.Contains(header, "只允许操作 openclaw") {
		t.Fatalf("target header = %q", header)
	}
	header = Header(Resolution{Ambiguous: []string{"opencode", "openclaw"}}, agents)
	if !strings.Contains(header, "未确定") || !strings.Contains(header, "opencode、openclaw") || !strings.Contains(header, "不许猜") {
		t.Fatalf("ambiguous header = %q", header)
	}
	header = Header(Resolution{}, agents)
	if !strings.Contains(header, "未指定") || !strings.Contains(header, "opencode、openclaw") || !strings.Contains(header, "都检查一遍") {
		t.Fatalf("unspecified header = %q", header)
	}
	if got := WithHeader("帮我重启一下", "【运维对象】qwen"); got != "【运维对象】qwen\n\n帮我重启一下" {
		t.Fatalf("with header = %q", got)
	}
}

func TestScopeFileRoundTrip(t *testing.T) {
	home := t.TempDir()
	if got := ReadScopeSync(home); got != "" {
		t.Fatalf("missing file scope = %q", got)
	}
	if err := WriteScope("qwen", home); err != nil {
		t.Fatal(err)
	}
	if got := ReadScopeSync(home); got != "qwen" {
		t.Fatalf("scope after write = %q", got)
	}
	file := ScopeFile(home)
	if !strings.HasSuffix(file, "ops/scope.json") && !strings.HasSuffix(file, "ops\\scope.json") {
		t.Fatalf("scope file = %q", file)
	}
	if err := WriteScope("", home); err != nil {
		t.Fatal(err)
	}
	if got := ReadScopeSync(home); got != "" {
		t.Fatalf("cleared scope = %q", got)
	}
	if err := WriteScope("qwen", home); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := ReadScopeSync(home); got != "" {
		t.Fatalf("corrupt scope = %q", got)
	}
}
