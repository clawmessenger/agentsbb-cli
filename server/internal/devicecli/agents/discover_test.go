package agents

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestDiscoverScansExtraPathForKnownCLIs(t *testing.T) {
	dir := t.TempDir()
	create := func(name string) {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatalf("write fake agent: %v", err)
		}
	}
	if runtime.GOOS == "windows" {
		create("claude.cmd")
		create("codex.exe")
		create("not-an-agent.exe")
	} else {
		create("claude")
		create("codex")
		create("not-an-agent")
	}
	extra := dir
	found := Discover(&extra)
	names := make([]string, 0, len(found))
	for _, item := range found {
		names = append(names, item.Name)
	}
	if len(names) != 2 || names[0] != "claude" || names[1] != "codex" {
		t.Fatalf("found = %v, want [claude codex]", names)
	}
}

func TestDiscoverEmptyPath(t *testing.T) {
	empty := ""
	if found := Discover(&empty); len(found) != 0 {
		t.Fatalf("expected no agents, got %+v", found)
	}
}
