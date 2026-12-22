package stores

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestIsModelRoute(t *testing.T) {
	for _, valid := range []string{"openai/gpt-5", "quukk/glm-5.2", "kimi/k2"} {
		if !IsModelRoute(valid) {
			t.Fatalf("expected valid route %q", valid)
		}
	}
	for _, invalid := range []string{"", "bad", "a/b/c", "provider /model", "/model", "provider/", "a b/c", "x/", "ab"} {
		if IsModelRoute(invalid) {
			t.Fatalf("expected invalid route %q", invalid)
		}
	}
}

func TestResolveTurnModelPriority(t *testing.T) {
	if got := ResolveTurnModel("openai/gpt-5", "anthropic/claude-x", "kimi"); got != "openai/gpt-5" {
		t.Fatalf("explicit priority = %q", got)
	}
	if got := ResolveTurnModel("", "anthropic/claude-x", "kimi"); got != "anthropic/claude-x" {
		t.Fatalf("device default priority = %q", got)
	}
	if got := ResolveTurnModel("", "", "kimi"); got != "kimi" {
		t.Fatalf("run model fallback = %q", got)
	}
	if got := ResolveTurnModel("", "", ""); got != "" {
		t.Fatalf("all empty = %q", got)
	}
}

func TestFileUserModelStore(t *testing.T) {
	path := filepath.Join(t.TempDir(), "user-models-node1.json")
	store := NewFileUserModelStore(path)
	store.Set("user-a", " openai/gpt-5 ")
	store.Set("user-b", "anthropic/claude-x")
	if got, ok := store.Get("user-a"); !ok || got != "openai/gpt-5" {
		t.Fatalf("user-a = %q %v", got, ok)
	}
	if got, ok := store.Get("user-b"); !ok || got != "anthropic/claude-x" {
		t.Fatalf("user-b = %q %v", got, ok)
	}
	// A fresh store reads from disk.
	reloaded := NewFileUserModelStore(path)
	if got, ok := reloaded.Get("user-a"); !ok || got != "openai/gpt-5" {
		t.Fatalf("reloaded user-a = %q %v", got, ok)
	}
	reloaded.Set("user-a", "")
	if _, ok := reloaded.Get("user-a"); ok {
		t.Fatal("blank route should clear preference")
	}
	if got, ok := reloaded.Get("user-b"); !ok || got != "anthropic/claude-x" {
		t.Fatalf("clearing one user affected another: %q %v", got, ok)
	}
	if _, err := os.Stat(path + ".tmp"); !os.IsNotExist(err) {
		t.Fatalf("temp file left behind: %v", err)
	}

	// Corrupt / non-string data degrades to empty instead of throwing.
	_ = os.WriteFile(path, []byte("{not json"), 0o600)
	if _, ok := NewFileUserModelStore(path).Get("user-a"); ok {
		t.Fatal("corrupt file should read empty")
	}
	_ = os.WriteFile(path, []byte("{\"user-a\":42,\"user-c\":\"  kimi/k2  \"}"), 0o600)
	clean := NewFileUserModelStore(path)
	if _, ok := clean.Get("user-a"); ok {
		t.Fatal("non-string junk should be dropped")
	}
	if got, ok := clean.Get("user-c"); !ok || got != "kimi/k2" {
		t.Fatalf("trimmed entry = %q %v", got, ok)
	}
}

func TestMemoryUserModelStore(t *testing.T) {
	store := NewMemoryUserModelStore(map[string]string{"u1": "a/b"})
	if got, ok := store.Get("u1"); !ok || got != "a/b" {
		t.Fatalf("initial = %q %v", got, ok)
	}
	store.Set("u1", "  ")
	if _, ok := store.Get("u1"); ok {
		t.Fatal("blank should clear")
	}
	store.Set("u2", " c/d ")
	snap := store.Snapshot()
	if snap["u2"] != "c/d" {
		t.Fatalf("snapshot = %v", snap)
	}
	snap["u2"] = "x/y"
	if got, _ := store.Get("u2"); got != "c/d" {
		t.Fatal("snapshot must be a copy")
	}
}

func TestFileAgentDefaultModelStore(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agent-default-model-node1.json")
	store := NewFileAgentDefaultModelStore(path)
	if _, ok := store.Get(); ok {
		t.Fatal("unset store returned a value")
	}
	store.Set("quukk/glm-5.2")
	if got, ok := store.Get(); !ok || got != "quukk/glm-5.2" {
		t.Fatalf("default model = %q %v", got, ok)
	}
	reloaded := NewFileAgentDefaultModelStore(path)
	if got, ok := reloaded.Get(); !ok || got != "quukk/glm-5.2" {
		t.Fatalf("reloaded default = %q %v", got, ok)
	}
	reloaded.Set("not-a-route")
	if _, ok := reloaded.Get(); ok {
		t.Fatal("illegal route should clear")
	}
	data, err := os.ReadFile(path)
	if err != nil || strings.TrimSpace(string(data)) != "{}" {
		t.Fatalf("cleared file = %q, %v", string(data), err)
	}
	_ = os.WriteFile(path, []byte("{broken"), 0o600)
	if _, ok := NewFileAgentDefaultModelStore(path).Get(); ok {
		t.Fatal("corrupt file should read unset")
	}
}

func TestMemoryAgentDefaultModelStore(t *testing.T) {
	store := NewMemoryAgentDefaultModelStore(" a/b ")
	if got, ok := store.Get(); !ok || got != "a/b" {
		t.Fatalf("initial = %q %v", got, ok)
	}
	store.Set("bad")
	if _, ok := store.Get(); ok {
		t.Fatal("invalid route should clear")
	}
}
