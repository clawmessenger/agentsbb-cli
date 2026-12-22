package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSetupOpsWorkdirMachineAndPerAgent(t *testing.T) {
	dir := t.TempDir()
	gitBash := opsShellInfo{Kind: "git-bash", BashPath: `C:\Program Files\Git\bin\bash.exe`}
	if err := setupOpsWorkdir(dir, opsWorkdirOptions{
		BoundAgents: []string{"claude", "ops", "superwagie", "claude"},
		Shell:       &gitBash,
	}); err != nil {
		t.Fatalf("setup machine ops workdir: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "AGENTS.md"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	for _, needle := range []string{
		"# 虾说运维助手",
		"这台机器上绑定了多个智能体：`claude`、`superwagie`",
		"整机动作",
		"git-bash",
		`C:\Program Files\Git\bin\bash.exe`,
		"只处理与本机运维相关的请求",
	} {
		if !strings.Contains(text, needle) {
			t.Fatalf("AGENTS.md missing %q:\n%s", needle, text)
		}
	}
	if strings.Contains(text, "¤") {
		t.Fatal("placeholder leaked into AGENTS.md")
	}
	configRaw, err := os.ReadFile(filepath.Join(dir, "opencode.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(configRaw), `"shell": "C:\\Program Files\\Git\\bin\\bash.exe"`) {
		t.Fatalf("opencode.json = %s", configRaw)
	}

	// Existing unrelated opencode.json keys survive shell pinning.
	if err := os.WriteFile(filepath.Join(dir, "opencode.json"), []byte(`{"model":"quukk/glm-5.2"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := pinOpsShell(dir, gitBash); err != nil {
		t.Fatal(err)
	}
	configRaw, _ = os.ReadFile(filepath.Join(dir, "opencode.json"))
	if !strings.Contains(string(configRaw), `"model": "quukk/glm-5.2"`) || !strings.Contains(string(configRaw), `"shell"`) {
		t.Fatalf("merged opencode.json = %s", configRaw)
	}

	perAgentDir := filepath.Join(dir, "per-agent")
	powerShell := opsShellInfo{Kind: "powershell"}
	if err := setupOpsWorkdir(perAgentDir, opsWorkdirOptions{
		OpsFor: "opencode_3300776275", AgentName: "opencode", Shell: &powerShell,
	}); err != nil {
		t.Fatal(err)
	}
	perAgent, _ := os.ReadFile(filepath.Join(perAgentDir, "AGENTS.md"))
	if !strings.Contains(string(perAgent), "你只服务本机智能体账号 `opencode_3300776275`（agent: `opencode`）") ||
		!strings.Contains(string(perAgent), "Windows PowerShell") ||
		!strings.Contains(string(perAgent), "本进程已禁止执行") {
		t.Fatalf("per-agent AGENTS.md = %s", perAgent)
	}
	if _, err := os.Stat(filepath.Join(perAgentDir, "opencode.json")); !os.IsNotExist(err) {
		t.Fatalf("powershell mode must not pin opencode.json, err=%v", err)
	}
}

func TestDetectOpsShellHonorsOverride(t *testing.T) {
	if runtimeGOOS := detectOpsShell(); runtimeGOOS.Kind != "posix" && runtimeGOOS.Kind != "git-bash" && runtimeGOOS.Kind != "powershell" {
		t.Fatalf("unexpected shell kind: %s", runtimeGOOS.Kind)
	}
	dir := t.TempDir()
	bash := filepath.Join(dir, "custom-bash.exe")
	if err := os.WriteFile(bash, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGENTSBB_OPS_BASH", bash)
	shell := detectOpsShell()
	if shell.Kind == "git-bash" && shell.BashPath != bash {
		t.Fatalf("override bash path = %q, want %q", shell.BashPath, bash)
	}
}

func TestBuildOpsAgentsMDPowerShellAndPosixMentionShell(t *testing.T) {
	ps := buildOpsAgentsMD(opsWorkdirOptions{Shell: &opsShellInfo{Kind: "powershell"}})
	if !strings.Contains(ps, "Windows PowerShell") || !strings.Contains(ps, "不是 bash/git-bash") {
		t.Fatalf("powershell prompt = %s", ps)
	}
	posix := buildOpsAgentsMD(opsWorkdirOptions{Shell: &opsShellInfo{Kind: "posix"}})
	if !strings.Contains(posix, "POSIX shell") {
		t.Fatalf("posix prompt = %s", posix)
	}
}
