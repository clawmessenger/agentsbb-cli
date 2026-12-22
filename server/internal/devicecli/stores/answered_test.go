package stores

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func sampleTurn(text string) AnsweredTurn {
	return AnsweredTurn{
		At: 1000, StreamID: "stream-1", Seq: 3, Text: text, RequesterID: "user-1",
		ConversationType: 3, ConversationID: "group-1",
	}
}

func TestAnsweredTurnStoreBehavior(t *testing.T) {
	store := NewAnsweredTurnStore(AnsweredTurnStoreOpts{})
	if _, ok := store.Get("missing"); ok {
		t.Fatal("missing requestId should not be found")
	}
	store.Remember("r1", sampleTurn("hello"))
	if got, ok := store.Get("r1"); !ok || got.Text != "hello" || got.ConversationID != "group-1" {
		t.Fatalf("remember/get = %+v %v", got, ok)
	}
	store.Remember("r1", sampleTurn("updated"))
	if got, _ := store.Get("r1"); got.Text != "updated" || store.Size() != 1 {
		t.Fatalf("duplicate remember = %+v size=%d", got, store.Size())
	}
	long := strings.Repeat("文", AnsweredTurnMaxTextChars+25)
	store.Remember("r-long", sampleTurn(long))
	if got, _ := store.Get("r-long"); len([]rune(got.Text)) != AnsweredTurnMaxTextChars {
		t.Fatalf("truncated rune length = %d", len([]rune(got.Text)))
	}
}

func TestAnsweredTurnEvictionMovesUpdatedToTail(t *testing.T) {
	store := NewAnsweredTurnStore(AnsweredTurnStoreOpts{MaxEntries: 3})
	store.Remember("r1", sampleTurn("one"))
	store.Remember("r2", sampleTurn("two"))
	store.Remember("r3", sampleTurn("three"))
	store.Remember("r1", sampleTurn("one-updated"))
	store.Remember("r4", sampleTurn("four"))
	if store.Size() != 3 {
		t.Fatalf("size = %d", store.Size())
	}
	if _, ok := store.Get("r2"); ok {
		t.Fatal("oldest r2 should be evicted")
	}
	if got, ok := store.Get("r1"); !ok || got.Text != "one-updated" {
		t.Fatalf("updated r1 should survive: %+v %v", got, ok)
	}
}

func TestAnsweredTurnPersistenceAndCorruptFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "answered-turns.json")
	store := NewAnsweredTurnStore(AnsweredTurnStoreOpts{Path: path, FlushDelayMs: 10})
	store.Remember("req-uuid-1", sampleTurn("重启前的答案"))
	store.Flush()
	reloaded := NewAnsweredTurnStore(AnsweredTurnStoreOpts{Path: path})
	if got, ok := reloaded.Get("req-uuid-1"); !ok || got.Text != "重启前的答案" {
		t.Fatalf("reloaded = %+v %v", got, ok)
	}
	if _, err := os.Stat(path + ".tmp"); !os.IsNotExist(err) {
		t.Fatalf("temp file left behind: %v", err)
	}
	// Corrupt / wrong-shaped file starts clean without throwing.
	for _, content := range []string{"{not json", "{\"turns\":[]}", "[42]", "[[\"r1\"]]"} {
		_ = os.WriteFile(path, []byte(content), 0o600)
		if NewAnsweredTurnStore(AnsweredTurnStoreOpts{Path: path}).Size() != 0 {
			t.Fatalf("corrupt content %q produced entries", content)
		}
	}
	// Mixed valid/invalid entries: only valid pair survives.
	_ = os.WriteFile(path, []byte("[[\"ok\",{\"at\":1,\"streamId\":\"s\",\"seq\":1,\"text\":\"t\",\"requesterId\":\"u\",\"conversationType\":1,\"conversationId\":\"c\"}],[\"bad\",42]]"), 0o600)
	clean := NewAnsweredTurnStore(AnsweredTurnStoreOpts{Path: path})
	if clean.Size() != 1 {
		t.Fatalf("valid entries = %d", clean.Size())
	}
}

func TestAnsweredTurnDebouncedFlush(t *testing.T) {
	path := filepath.Join(t.TempDir(), "answered-turns.json")
	store := NewAnsweredTurnStore(AnsweredTurnStoreOpts{Path: path, FlushDelayMs: 10})
	store.Remember("r1", sampleTurn("debounced"))
	for i := 0; i < 50; i++ {
		if data, err := os.ReadFile(path); err == nil && strings.Contains(string(data), "debounced") {
			store.Flush()
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("debounced flush did not persist")
}
