package agentrun

import (
	"strings"
	"testing"
)

func TestBuildAgentArgsCore(t *testing.T) {
	cases := []struct {
		name       string
		prompt     string
		model      string
		sessionKey string
		ctx        *ArgvContext
		want       string
	}{
		{"claude", "hi", "sonnet-4", "", nil, "-p|hi|--output-format|stream-json|--verbose|--include-partial-messages|--model|sonnet-4"},
		{"codex", "hi", "gpt-5", "", nil, "exec|--sandbox|danger-full-access|hi|--json|--skip-git-repo-check|-m|gpt-5"},
		{"codex", "hi", "quukk_direct/glm-5.2", "", &ArgvContext{CWD: "D:\\work", FsRestricted: true, ResumeSessionID: "11111111-2222-3333-4444-555555555555"}, "exec|--sandbox|read-only|--cd|D:\\work|resume|11111111-2222-3333-4444-555555555555|hi|--json|--skip-git-repo-check|-c|model_provider=quukk_direct|-m|glm-5.2"},
		{"codex", "hi", "quukk_direct/glm-5.2", "", &ArgvContext{CodexCredentialArgs: []string{"-c", "provider.env_key=KEY"}}, "exec|--sandbox|danger-full-access|hi|--json|--skip-git-repo-check|-c|model_provider=quukk_direct|-m|glm-5.2|-c|provider.env_key=KEY"},
		{"codex", "hi", "gpt-5", "", &ArgvContext{CWD: "D:\\work"}, "exec|--sandbox|workspace-write|-c|windows.sandbox=\"elevated\"|--cd|D:\\work|hi|--json|--skip-git-repo-check|-m|gpt-5"},
		{"opencode", "hi", "glm-4.7", "cm-group-g1", nil, "run|hi|--format|json|--thinking|--model|glm-4.7"},
		{"openclaw", "hi", "m1", "cm-group-g1", nil, "agent|--local|--json|-m|hi|--session-key|cm-group-g1|--model|m1"},
		{"hermes", "hi", "quukk/glm-5.3", "cm-group-g1", nil, "chat|-q|hi|--oneshot|--format|stream-json|-m|glm-5.3|--provider|quukk"},
		{"qwen", "hi", "quukk/glm-5.2", "", nil, "-p|hi|--output-format|stream-json|--include-partial-messages|--approval-mode|yolo|--model|glm-5.2"},
		{"qwen", "hi", "glm-5.2", "", &ArgvContext{FsRestricted: true}, "-p|hi|--output-format|stream-json|--include-partial-messages|--approval-mode|plan|--model|glm-5.2"},
		{"cursor-agent", "hi", "quukk/glm-5.2", "", nil, "-p|hi|--output-format|stream-json|--model|glm-5.2"},
		{"codebuddy", "hi", "quukk/glm-5.2", "", nil, "-p|hi|--output-format|stream-json|--verbose|--include-partial-messages|--port|0"},
		{"pi", "hi", "anthropic/claude-sonnet-5", "", nil, "-p|--mode|json|--model|anthropic/claude-sonnet-5"},
		{"omp", "hi", "anthropic/claude-sonnet-5", "", nil, "-p|--mode|json|--model|anthropic/claude-sonnet-5"},
		{"kimi", "hi", "quukk/glm-5.2", "", nil, "-p|hi|--output-format|stream-json|-m|quukk/glm-5.2"},
		{"traecli", "hi", "quukk/glm-5.2", "", nil, "exec|hi|--json"},
		{"qodercli", "hi", "quukk/glm-5.2", "", nil, "-p|hi|--output-format|stream-json"},
		{"qoderclicn", "hi", "quukk/glm-5.2", "", nil, "-p|hi|--output-format|stream-json"},
		{"dsh", "hi", "deepseek/dsh-r2", "", nil, "--profile|multica|--stdio"},
		{"agy", "hi", "gemini-3-pro", "", nil, "-p|hi|--dangerously-skip-permissions|--output-format|stream-json|--model|gemini-3-pro"},
		{"deveco", "hi", "quukk/glm-5.2", "", nil, "run|hi|--model|quukk/glm-5.2"},
		{"codearts", "hi", "quukk/glm-5.2", "", nil, "run|hi|--model|quukk/glm-5.2"},
		{"mcode", "hi", "quukk/glm-5.2", "", nil, "exec|hi|--output-format|stream-json|--model|quukk/glm-5.2"},
		{"qwenpaw", "hi", "quukk/glm-5.2", "", nil, "task|-i|hi|--model|quukk/glm-5.2"},
		{"dim", "hi", "quukk/glm-5.2", "", nil, "exec|hi"},
		{"grok", "hi", "quukk/glm-5.2", "", nil, "-p|hi|--output-format|streaming-json|-m|quukk-glm-5.2"},
		{"reasonix", "hi", "quukk/glm-5.2", "", nil, "-p|hi|--output-format|stream-json"},
		{"zeroclaw", "hi", "custom.quukk/glm-5.2", "", nil, "agent|-a|default|-m|hi|-p|custom.quukk|--model|glm-5.2"},
	}
	for _, tc := range cases {
		got := strings.Join(BuildAgentArgs(tc.name, tc.prompt, tc.model, tc.sessionKey, tc.ctx), "|")
		if got != tc.want {
			t.Fatalf("BuildAgentArgs(%q) = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestBuildAgentArgsResumeAndLimits(t *testing.T) {
	sid := "session_43b264e7-a286-439d-8685-a0f77eb4af58"
	if got := strings.Join(BuildAgentArgs("kimi", "hi", "", "", &ArgvContext{ResumeSessionID: sid}), "|"); got != "-p|hi|--output-format|stream-json|--session|"+sid {
		t.Fatalf("kimi resume = %q", got)
	}
	if got := strings.Join(BuildAgentArgs("grok", "hi", "", "", &ArgvContext{ResumeSessionID: sid}), "|"); got != "-p|hi|--output-format|streaming-json|--resume|"+sid {
		t.Fatalf("grok resume = %q", got)
	}
	if got := strings.Join(BuildAgentArgs("codebuddy", "hi", "", "", &ArgvContext{ResumeSessionID: sid}), "|"); !strings.Contains(got, "--resume|"+sid) || !strings.Contains(got, "--port|0") {
		t.Fatalf("codebuddy resume = %q", got)
	}
	if got := BuildAgentArgs("copilot", "hi", "", "", nil); len(got) != 0 {
		t.Fatalf("unknown = %v", got)
	}
	if got := BuildAgentArgs("claude", strings.Repeat("a", ArgvPromptMaxChars+1), "", "", nil); len(got) != 0 {
		t.Fatalf("too long should be stdin mode: %d args", len(got))
	}
	if got := BuildAgentArgs("claude", strings.Repeat("a", ArgvPromptMaxChars), "", "", nil); len(got) == 0 {
		t.Fatal("exact max length should fit argv")
	}
	// JS string length counts astral code points as two UTF-16 code units.
	if got := BuildAgentArgs("claude", strings.Repeat("😀", 4001), "", "", nil); len(got) != 0 {
		t.Fatal("UTF-16 length limit should apply")
	}
}
