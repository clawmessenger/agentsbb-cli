package stores

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestIsSessionID(t *testing.T) {
	for _, valid := range []string{"sess_1234", "550e8400-e29b-41d4-a716-446655440000", "abc:def:123"} {
		if !IsSessionID(valid) {
			t.Fatalf("expected valid session id %q", valid)
		}
	}
	for _, invalid := range []string{"", "short", "has space123", "-leading123", "bad/name123", "x1234567!", strings.Repeat("a", 201)} {
		if IsSessionID(invalid) {
			t.Fatalf("expected invalid session id %q", invalid)
		}
	}
}

func TestIsStaleSessionError(t *testing.T) {
	stale := []string{
		"no rollout found for thread xyz",
		"no conversation found with session ID abc",
		"no saved session",
		"no saved copy of session",
		"Session \"abc\" not found",
		"session id abc not found",
		"not found session id abc",
		"unknown session",
		"invalid session",
		"session abc does not exist",
		"session abc has expired",
		"Error: thread/resume: thread/resume failed: paginated_threads is not supported yet (code -32601)",
		"thread/resume failed: no rollout found for thread xyz",
		"paginated_threads is not supported yet (code -32601)",
	}
	for _, message := range stale {
		if !IsStaleSessionError(errors.New(message)) {
			t.Fatalf("expected stale error for %q", message)
		}
	}
	for _, message := range []string{"", "rate limit exceeded", "exit status 1", "network timeout", "thread/resume failed: transport closed"} {
		if IsStaleSessionError(errors.New(message)) {
			t.Fatalf("normal error misclassified as stale: %q", message)
		}
	}
	if IsStaleSessionError(nil) {
		t.Fatal("nil error is not stale")
	}
}

func TestFileAgentSessionStore(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agent-sessions-node1.json")
	store := NewFileAgentSessionStore(path)
	store.Set("cm-private-user-a", "550e8400-e29b-41d4-a716-446655440000")
	store.Set("cm-group-room1", "sess_1234")
	store.Set("cm-discussion-room1", "room_sess_99")
	store.Set("bad", "short")
	if _, ok := store.Get("bad"); ok {
		t.Fatal("invalid session id should not be stored")
	}
	reloaded := NewFileAgentSessionStore(path)
	if got, ok := reloaded.Get("cm-group-room1"); !ok || got != "sess_1234" {
		t.Fatalf("reloaded = %q %v", got, ok)
	}
	reloaded.Clear("cm-private-user-a")
	if _, ok := reloaded.Get("cm-private-user-a"); ok {
		t.Fatal("clear did not remove key")
	}
	cleared := ClearSessionsForConversation(reloaded, "room1")
	if cleared != 2 {
		t.Fatalf("cleared = %d, want 2", cleared)
	}
	if _, ok := reloaded.Get("cm-group-room1"); ok {
		t.Fatal("group room1 should be cleared")
	}
	// Corrupt file becomes an empty table.
	_ = os.WriteFile(path, []byte("[not object"), 0o600)
	if len(NewFileAgentSessionStore(path).Snapshot()) != 0 {
		t.Fatal("corrupt file should load empty")
	}
	// Invalid ids in a hand-edited file are ignored.
	_ = os.WriteFile(path, []byte("{\"ok\":\"valid_session_id\",\"bad\":\"x\"}"), 0o600)
	clean := NewFileAgentSessionStore(path)
	if got, ok := clean.Get("ok"); !ok || got != "valid_session_id" {
		t.Fatalf("valid loaded = %q %v", got, ok)
	}
	if _, ok := clean.Get("bad"); ok {
		t.Fatal("invalid id loaded from file")
	}
}

func TestMemoryAgentSessionStore(t *testing.T) {
	store := NewMemoryAgentSessionStore(map[string]string{"good": "valid_session_id", "bad": "x"})
	if _, ok := store.Get("bad"); ok {
		t.Fatal("invalid initial id accepted")
	}
	store.Set("k", "abcdefgh")
	snap := store.Snapshot()
	snap["k"] = "changed"
	if got, _ := store.Get("k"); got != "abcdefgh" {
		t.Fatal("snapshot must copy")
	}
	store.Clear("k")
	if _, ok := store.Get("k"); ok {
		t.Fatal("clear failed")
	}
}
