package modelcatalog

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/agentrun"
	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/agents"
)

func providerRoutes(c Catalog) []string {
	out := make([]string, 0)
	for _, provider := range c.Providers {
		for _, model := range provider.Models {
			out = append(out, provider.ID+"/"+model.ID)
		}
	}
	return out
}

func TestParseModelListTextAndOpenclawAndQwenpaw(t *testing.T) {
	text := "Default       : openai/gpt-5.6-sol\nquukk/glm-5.2\nquukk/deepseek-v4-pro  default\n"
	catalog := ParseModelListText(text)
	if catalog.DefaultModel == nil || *catalog.DefaultModel != "quukk/deepseek-v4-pro" {
		t.Fatalf("default = %v", catalog.DefaultModel)
	}
	if got := providerRoutes(catalog); !reflect.DeepEqual(got, []string{"openai/gpt-5.6-sol", "quukk/deepseek-v4-pro", "quukk/glm-5.2"}) {
		t.Fatalf("routes = %v", got)
	}

	openclaw := ParseOpenclawModelListJSON("warning\n" + `{"count":2,"models":[{"key":"openai/gpt-5.6-sol","name":"GPT 5.6","tags":["default"]},{"key":"openai/gpt-5","name":"GPT 5","tags":[]}]}`)
	if openclaw == nil || openclaw.DefaultModel == nil || *openclaw.DefaultModel != "openai/gpt-5.6-sol" {
		t.Fatalf("openclaw = %+v", openclaw)
	}
	if openclaw.Providers[0].ID != "openai" || openclaw.Providers[0].Models[0].Name != "GPT 5" {
		t.Fatalf("openclaw provider = %+v", openclaw.Providers[0])
	}

	qwenpaw := ParseQwenpawModelsList("  QuukkAI (quukk) [custom]\n  models :\n    - GLM5.2 (glm-5.2) [user-added]\n    - MiniMax M2.7 Highspeed (MiniMax-M2.7-highspeed)\n  Active Model Slot\n  LLM : quukk / glm-5.2\n")
	if qwenpaw.DefaultModel == nil || *qwenpaw.DefaultModel != "quukk/glm-5.2" {
		t.Fatalf("qwenpaw default = %v routes=%v", qwenpaw.DefaultModel, providerRoutes(qwenpaw))
	}
	if got := providerRoutes(qwenpaw); !reflect.DeepEqual(got, []string{"quukk/MiniMax-M2.7-highspeed", "quukk/glm-5.2"}) {
		t.Fatalf("qwenpaw routes = %v", got)
	}
}

func TestParseOtherAgentCatalogs(t *testing.T) {
	if got := providerRoutes(ParseZeroclawModelsList("[custom.quukk]\n  model: glm-5.2\n  models: deepseek-v4\n")); !reflect.DeepEqual(got, []string{"custom.quukk/deepseek-v4", "custom.quukk/glm-5.2"}) {
		t.Fatalf("zeroclaw = %v", got)
	}
	if catalog := ParseOmpModelsJSON(`{"models":[{"id":"glm-5.2","provider":"quukk","name":"GLM 5.2"},{"id":"x","selector":"deepseek/v4"}]}`); catalog == nil || catalog.Providers[0].ID != "deepseek" || catalog.Providers[1].ID != "quukk" {
		t.Fatalf("omp = %+v", catalog)
	}
	if got := providerRoutes(ParseCursorModelsList("Available models\ncursor-small - Small (default)\ncomposer-2 - Composer\n")); !reflect.DeepEqual(got, []string{"cursor/composer-2", "cursor/cursor-small"}) {
		t.Fatalf("cursor = %v", got)
	}
	if got := providerRoutes(ParseGrokModelsList("Default model: quukk-glm-5.2\n- grok-4.7\n* quukk-glm-5.2 (default)\n")); !reflect.DeepEqual(got, []string{"grok/4.7", "quukk/glm-5.2"}) {
		t.Fatalf("grok = %v", got)
	}
	if catalog := ParseKimiProviderListJSON(`{"providers":{"quukk":{"apiKey":"SECRET"}},"models":{"quukk/glm-5.2":{"displayName":"GLM 5.2","apiKey":"SECRET2"}}}`); catalog == nil || catalog.Providers[0].Models[0].Name != "GLM 5.2" {
		t.Fatalf("kimi = %+v", catalog)
	}
	if got := providerRoutes(ParseAgyModelsList("gemini-3-pro\tGemini 3 Pro\n")); !reflect.DeepEqual(got, []string{"agy/gemini-3-pro"}) {
		t.Fatalf("agy = %v", got)
	}
	if got := providerRoutes(ParsePiModelsList("provider model\nquukk glm-5.2\nWarning: no models match\n")); !reflect.DeepEqual(got, []string{"quukk/glm-5.2"}) {
		t.Fatalf("pi = %v", got)
	}
	dsh := ParseDshModelListJsonl(`{"v":1,"type":"models","models":[{"id":"quukk/glm-5.2","label":"GLM 5.2","provider":"Quukk AI","default":true}]}` + "\n")
	if dsh.DefaultModel == nil || *dsh.DefaultModel != "quukk/glm-5.2" || dsh.Providers[0].Name != "Quukk AI" {
		t.Fatalf("dsh = %+v", dsh)
	}
	if !DshModelsFrameComplete(`{"v":1,"type":"models","models":[{"id":"a/b"}]}`) || DshModelsFrameComplete(`{"v":1,"type":"models","models":[]}`) {
		t.Fatal("dsh completion predicate mismatch")
	}
}

func TestLoaderStaticFallbackCacheAndCLI(t *testing.T) {
	// Unknown agent (e.g. superwagie) has no catalog.
	if got := NewLoader(Options{AgentName: "superwagie"}).Load(context.Background(), false); len(got.Providers) != 0 || got.DefaultModel != nil {
		t.Fatalf("superwagie catalog = %+v", got)
	}
	claude := NewLoader(Options{AgentName: "claude"}).Load(context.Background(), false)
	if claude.DefaultModel == nil || *claude.DefaultModel != "anthropic/claude-sonnet-4-6" || len(claude.Providers) != 1 || len(claude.Providers[0].Models) != 11 {
		t.Fatalf("claude catalog = %+v", claude)
	}
	calls := 0
	loader := NewLoader(Options{
		AgentName: "opencode", ExecPath: "opencode", TTL: time.Hour,
		RunCommand: func(_ context.Context, opts agentrun.RunAgentCommandOptions) (string, error) {
			calls++
			if !reflect.DeepEqual(opts.Argv, []string{"models"}) {
				t.Fatalf("argv = %v", opts.Argv)
			}
			return "quukk/glm-5.2\ndeepseek/v4\n", nil
		},
	})
	first := loader.Load(context.Background(), false)
	if len(first.Providers) != 2 || calls != 1 {
		t.Fatalf("first=%+v calls=%d", first, calls)
	}
	loader.Load(context.Background(), false)
	if calls != 1 {
		t.Fatalf("cached load should not rerun CLI, calls=%d", calls)
	}
	loader.Load(context.Background(), true)
	if calls != 2 {
		t.Fatalf("forced load should rerun CLI, calls=%d", calls)
	}
	// Default model is sanitized: an unknown route must not be returned.
	withDefault := NewLoader(Options{
		AgentName: "opencode", ExecPath: "opencode",
		ReadAgentDefaultModel: func() string { return "quukk/glm-5.2" },
		RunCommand: func(context.Context, agentrun.RunAgentCommandOptions) (string, error) {
			return "quukk/glm-5.2\n", nil
		},
	}).Load(context.Background(), false)
	if withDefault.DefaultModel == nil || *withDefault.DefaultModel != "quukk/glm-5.2" {
		t.Fatalf("valid default = %v", withDefault.DefaultModel)
	}
	bad := NewLoader(Options{
		AgentName: "opencode", ExecPath: "opencode",
		ReadAgentDefaultModel: func() string { return "missing/model" },
		RunCommand: func(context.Context, agentrun.RunAgentCommandOptions) (string, error) {
			return "quukk/glm-5.2\n", nil
		},
	}).Load(context.Background(), false)
	if bad.DefaultModel != nil || len(bad.Providers) != 1 {
		t.Fatalf("invalid default should be null: %+v", bad)
	}
	// Failing CLI command still returns fallback static for claude.
	failingClaude := NewLoader(Options{
		AgentName: "claude", ExecPath: "claude",
		RunCommand: func(context.Context, agentrun.RunAgentCommandOptions) (string, error) {
			return "", context.DeadlineExceeded
		},
	}).Load(context.Background(), false)
	if len(failingClaude.Providers) != 1 || !strings.Contains(failingClaude.Providers[0].ID, "anthropic") {
		t.Fatalf("claude fallback = %+v", failingClaude)
	}
}

func TestLoaderRealEnvironmentSmoke(t *testing.T) {
	if os.Getenv("AGENTSBB_MODELCATALOG_SMOKE") != "1" {
		t.Skip("set AGENTSBB_MODELCATALOG_SMOKE=1 to run local CLI discovery")
	}
	discovered := agents.Discover(nil)
	pathByName := map[string]string{}
	for _, item := range discovered {
		pathByName[item.Name] = item.Path
	}
	for _, agentName := range []string{"claude", "opencode", "openclaw", "qwenpaw", "zeroclaw", "cursor-agent", "hermes"} {
		execPath := pathByName[agentName]
		if execPath == "" {
			t.Logf("%s: not installed", agentName)
			continue
		}
		catalog := NewLoader(Options{
			AgentName: agentName, ExecPath: execPath,
			Logger: func(message string) { t.Log(message) },
		}).Load(context.Background(), false)
		t.Logf("%s: %d provider(s), %d model(s), default=%v", agentName, len(catalog.Providers), len(providerRoutes(catalog)), catalog.DefaultModel)
	}
}

func TestHermesConfigAndProviderProbe(t *testing.T) {
	var gotAuth string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"data": []map[string]string{
				{"id": "glm-5.2"}, {"id": "deepseek-v4-pro"}, {"id": "text-embedding-3"},
			},
		})
	}))
	defer server.Close()
	cfg := parseHermesConfig("model:\n  default: glm-5.2\n  base_url: " + server.URL + "/v1\n  provider: \"custom:wb-proxy\"\ncustom_providers:\n  - name: quukk\n    base_url: " + server.URL + "/v1\n    api_key: test-key\n")
	if len(cfg.endpoints) != 1 || cfg.endpoints[0].id != "quukk" || cfg.endpoints[0].apiKey != "test-key" {
		t.Fatalf("hermes config = %+v", cfg)
	}
	ids := probeProviderModels(context.Background(), server.Client(), cfg.endpoints[0].baseURL, cfg.endpoints[0].apiKey, time.Second)
	if !reflect.DeepEqual(ids, []string{"glm-5.2", "deepseek-v4-pro"}) || gotAuth != "Bearer test-key" {
		t.Fatalf("ids=%v auth=%q", ids, gotAuth)
	}
}

func TestClaudeLiveCatalogParse(t *testing.T) {
	stdout := "noise\n" + `{"type":"control_response","response":{"request_id":"agentsbb-list-models","subtype":"success","response":{"models":[{"value":"default","resolvedModel":"claude-opus-5-5","displayName":"Default (recommended)"},{"value":"opus","resolvedModel":"claude-opus-5-5","displayName":"Opus 5.5"},{"value":"sonnet","resolvedModel":"claude-sonnet-5","displayName":"Sonnet 5"},{"value":"legacy","resolvedModel":"claude-old","displayName":"Old","disabled":true}]}}}` + "\n"
	rows, unsupported, found := parseClaudeListModels(stdout)
	if !found || unsupported || len(rows) != 4 {
		t.Fatalf("rows=%v unsupported=%v found=%v", rows, unsupported, found)
	}
	catalog := claudeCatalogFromRows(rows)
	if catalog.DefaultModel == nil || *catalog.DefaultModel != "anthropic/claude-opus-5-5" {
		t.Fatalf("default = %v", catalog.DefaultModel)
	}
	if len(catalog.Providers) != 1 || len(catalog.Providers[0].Models) != 2 {
		t.Fatalf("catalog = %+v", catalog)
	}
	for _, model := range catalog.Providers[0].Models {
		if model.ID == "claude-old" {
			t.Fatal("disabled model must be skipped")
		}
		if model.ID == "claude-opus-5-5" && model.Name != "Opus 5.5" {
			t.Fatalf("concrete alias should override provisional default label: %+v", model)
		}
	}
	if _, unsupported, found := parseClaudeListModels(`{"type":"control_response","response":{"request_id":"agentsbb-list-models","subtype":"error","error":"Unsupported control request subtype"}}`); !found || !unsupported {
		t.Fatal("unsupported subtype must be detected")
	}
}
