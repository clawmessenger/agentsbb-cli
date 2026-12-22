package agentrun

import (
	"strings"
	"testing"
)

func TestSplitModelRoute(t *testing.T) {
	route, ok := SplitModelRoute("quukk/glm-5.2")
	if !ok || route.Provider != "quukk" || route.Model != "glm-5.2" {
		t.Fatalf("route = %+v %v", route, ok)
	}
	for _, invalid := range []string{"", "bare", "a/b/c", "/b", "a/", "a b/c"} {
		if _, ok := SplitModelRoute(invalid); ok {
			t.Fatalf("expected invalid route %q", invalid)
		}
	}
}

func TestBuildModelArgs(t *testing.T) {
	cases := []struct {
		name  string
		model string
		want  string
	}{
		{"claude", "anthropic/claude-sonnet-4-6", "--model|claude-sonnet-4-6"},
		{"claude", "claude-sonnet-4-6", "--model|claude-sonnet-4-6"},
		{"qwen", "quukk/glm-5.2", "--model|glm-5.2"},
		{"agy", "agy/gemini-3-pro", "--model|gemini-3-pro"},
		{"cursor-agent", "cursor/gpt-5", "--model|gpt-5"},
		{"codebuddy", "quukk/glm-5.2", "--port|0"},
		{"codebuddy", "", "--port|0"},
		{"kimi", "quukk/glm-5.2", "-m|quukk/glm-5.2"},
		{"kimi", "", ""},
		{"codex", "quukk/glm-5.2", "-c|model_provider=quukk|-m|glm-5.2"},
		{"hermes", "quukk/glm-5.2", "-m|glm-5.2|--provider|quukk"},
		{"traecli", "quukk/glm-5.2", ""},
		{"qodercli", "quukk/glm-5.2", ""},
		{"qoderclicn", "quukk/glm-5.2", ""},
		{"pi", "quukk/glm-5.2", "--model|quukk/glm-5.2"},
		{"omp", "quukk/glm-5.2", "--model|quukk/glm-5.2"},
		{"grok", "quukk/glm-5.2", "-m|quukk-glm-5.2"},
		{"zeroclaw", "custom.quukk/glm-5.2", "-p|custom.quukk|--model|glm-5.2"},
		{"zeroclaw", "glm-5.2", "--model|glm-5.2"},
		{"zeroclaw", "", ""},
		{"deveco", "quukk/glm-5.2", "--model|quukk/glm-5.2"},
		{"codearts", "quukk/glm-5.2", "--model|quukk/glm-5.2"},
		{"mcode", "quukk/glm-5.2", "--model|quukk/glm-5.2"},
		{"qwenpaw", "quukk/glm-5.2", "--model|quukk/glm-5.2"},
		{"dim", "quukk/glm-5.2", ""},
		{"reasonix", "quukk/glm-5.2", ""},
		{"dsh", "quukk/glm-5.2", ""},
		{"unknown", "quukk/glm-5.2", ""},
		{"claude", "", ""},
	}
	for _, tc := range cases {
		got := strings.Join(BuildModelArgs(tc.name, tc.model), "|")
		if got != tc.want {
			t.Fatalf("BuildModelArgs(%q, %q) = %q, want %q", tc.name, tc.model, got, tc.want)
		}
	}
}

func TestGrokIDRoundTrip(t *testing.T) {
	for cliID, route := range map[string]string{
		"quukk-glm-5.2":        "quukk/glm-5.2",
		"quukk-kimi-k2-7-code": "quukk/kimi-k2-7-code",
		"grok-4.7":             "grok/4.7",
		"deepseek-v4-pro":      "deepseek/v4-pro",
	} {
		got, ok := GrokRouteFromCliModelID(cliID)
		if !ok || got != route {
			t.Fatalf("route(%q) = %q %v, want %q", cliID, got, ok, route)
		}
		if back := GrokCliModelID(route); back != cliID {
			t.Fatalf("roundtrip %q -> %q -> %q", cliID, route, back)
		}
	}
	for _, invalid := range []string{"   ", "grok4.7", "-4.7", "grok-"} {
		if _, ok := GrokRouteFromCliModelID(invalid); ok {
			t.Fatalf("expected invalid grok id %q", invalid)
		}
	}
	if got := GrokCliModelID("grok-4.7"); got != "grok-4.7" {
		t.Fatalf("bare grok id = %q", got)
	}
}
