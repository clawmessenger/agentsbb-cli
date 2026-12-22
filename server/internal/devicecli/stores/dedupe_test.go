package stores

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestInboundReplayDedupeSemantics(t *testing.T) {
	d := NewInboundReplayDedupe(InboundReplayDedupeOpts{MaxEntries: 2})
	if d.IsDuplicate("uid-1") {
		t.Fatal("query must not record")
	}
	d.MarkProcessed("")
	if d.Size() != 0 || d.IsDuplicate("") {
		t.Fatal("empty UID should be ignored and never deduped")
	}
	d.MarkProcessed("a")
	d.MarkProcessed("a")
	if d.Size() != 1 || !d.IsDuplicate("a") {
		t.Fatalf("idempotent mark size=%d", d.Size())
	}
	d.MarkProcessed("b")
	d.MarkProcessed("c")
	if d.Size() != 2 {
		t.Fatalf("bounded size = %d", d.Size())
	}
	if d.IsDuplicate("a") {
		t.Fatal("oldest UID should have been evicted")
	}
	if !d.IsDuplicate("b") || !d.IsDuplicate("c") {
		t.Fatal("newest UIDs should remain")
	}
}

func TestInboundReplayDedupePersistence(t *testing.T) {
	path := filepath.Join(t.TempDir(), "processed-uids.json")
	first := NewInboundReplayDedupe(InboundReplayDedupeOpts{Path: path})
	if first.IsDuplicate("uid-1") {
		t.Fatal("unknown uid")
	}
	first.Flush()
	if NewInboundReplayDedupe(InboundReplayDedupeOpts{Path: path}).Size() != 0 {
		t.Fatal("arrival without dispatch must not persist")
	}
	first.MarkProcessed("uid-1")
	first.Flush()
	second := NewInboundReplayDedupe(InboundReplayDedupeOpts{Path: path})
	if second.Size() != 1 || !second.IsDuplicate("uid-1") || second.IsDuplicate("uid-2") {
		t.Fatalf("reloaded = size %d", second.Size())
	}

	_ = os.WriteFile(path, []byte("{ not json"), 0o600)
	if NewInboundReplayDedupe(InboundReplayDedupeOpts{Path: path}).Size() != 0 {
		t.Fatal("corrupt file should start clean")
	}
	_ = os.WriteFile(path, []byte("[\"ok\",42,null]"), 0o600)
	mixed := NewInboundReplayDedupe(InboundReplayDedupeOpts{Path: path})
	if mixed.Size() != 1 || !mixed.IsDuplicate("ok") {
		t.Fatalf("mixed file size = %d", mixed.Size())
	}
}

func TestInboundReplayDedupeDebouncedFlush(t *testing.T) {
	path := filepath.Join(t.TempDir(), "processed-uids.json")
	d := NewInboundReplayDedupe(InboundReplayDedupeOpts{Path: path, FlushDelayMs: 10})
	d.MarkProcessed("uid-debounced")
	for i := 0; i < 50; i++ {
		if data, err := os.ReadFile(path); err == nil && strings.Contains(string(data), "uid-debounced") {
			d.Flush()
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("debounced flush did not persist")
}
