package daemon

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func runtimeMcpTestServerNames(t *testing.T, provider string, resolved json.RawMessage) map[string]any {
	t.Helper()
	merged, err := mergeRuntimeAndAgentMcpConfig(provider, resolved)
	if err != nil {
		t.Fatalf("mergeRuntimeAndAgentMcpConfig: %v", err)
	}
	if len(merged) == 0 {
		return nil
	}
	var doc struct {
		McpServers map[string]any `json:"mcpServers"`
	}
	if err := json.Unmarshal(merged, &doc); err != nil {
		t.Fatalf("unmarshal merged document %s: %v", merged, err)
	}
	return doc.McpServers
}

func writeOpencodeRuntimeConfig(t *testing.T, servers string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", "")
	dir := filepath.Join(home, ".config", "opencode")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("create opencode config dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "opencode.json"), []byte(`{"mcp":`+servers+`}`), 0o600); err != nil {
		t.Fatalf("write opencode config: %v", err)
	}
}

// Resolved server config (handler.ResolveAgentMcpConfig output shape) keeps
// runtime servers and agent entries together under mcpServers.
func TestWorkspaceResolveThenRuntimeMergeKeepsLegacyOpencodeServers(t *testing.T) {
	writeOpencodeRuntimeConfig(t, `{"runtime-local":{"command":"runtime-server"}}`)
	resolved := json.RawMessage(`{"mcpServers":{"shared":{"url":"https://shared.example"},"private":{"command":"private-server"}}}`)
	servers := runtimeMcpTestServerNames(t, "opencode", resolved)
	for _, name := range []string{"runtime-local", "shared", "private"} {
		if _, ok := servers[name]; !ok {
			t.Errorf("effective set is missing %q: %v", name, servers)
		}
	}
	if len(servers) != 3 {
		t.Fatalf("effective set = %v, want runtime-local + shared + private", servers)
	}
}

// No bound servers: resolver passes the agent config through verbatim, so the
// daemon still takes its legacy-container fallback.
func TestWorkspaceResolveWithoutBoundServersLeavesLegacyOpencodeAgentAlone(t *testing.T) {
	writeOpencodeRuntimeConfig(t, `{"runtime-local":{"command":"runtime-server"}}`)
	servers := runtimeMcpTestServerNames(t, "opencode", json.RawMessage(`{"mcp":{"private":{"command":"private-server"}}}`))
	if len(servers) != 2 || servers["private"] == nil || servers["runtime-local"] == nil {
		t.Fatalf("effective set = %v, want runtime-local + private", servers)
	}
}

// nil agent config keeps the provider's native inheritance path.
func TestWorkspaceResolveWithNoBindingsKeepsOnlyRuntimeServers(t *testing.T) {
	writeOpencodeRuntimeConfig(t, `{"runtime-local":{"command":"runtime-server"}}`)
	servers := runtimeMcpTestServerNames(t, "opencode", nil)
	if len(servers) != 0 {
		t.Fatalf("effective set = %v, want the native path (no managed document)", servers)
	}
}
