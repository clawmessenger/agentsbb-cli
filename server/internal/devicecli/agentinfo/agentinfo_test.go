package agentinfo

import (
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/agents"
)

func TestParseCLIVersion(t *testing.T) {
	cases := []struct {
		raw, hint, want string
	}{
		{"codex-cli 0.144.6\nnode v22.23.2", "codex", "0.144.6"},
		{"node v22.23.2\ncodex-cli 0.144.6", "codex", "0.144.6"},
		{"version 9.9.9-rc.1", "", "9.9.9-rc.1"},
		{"weird-build-version-without-semver-1234567890abcdef", "", "weird-build-version-without-semver-1234567890abc"},
		{"", "", ""},
	}
	for _, tc := range cases {
		if got := ParseCLIVersion(tc.raw, tc.hint); got != tc.want {
			t.Fatalf("ParseCLIVersion(%q,%q) = %q, want %q", tc.raw, tc.hint, got, tc.want)
		}
	}
}

func TestProbeRefreshSnapshotCacheAndDeadBinary(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "opencode.cmd")
	if err := os.WriteFile(bin, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "agent-cli-info.json")
	var mu sync.Mutex
	var calls []string
	probe := NewProbe(Options{
		Path:    path,
		TTL:     time.Hour,
		Timeout: time.Second,
		Discover: func() []agents.AgentInfo {
			return []agents.AgentInfo{
				{Name: "opencode", Path: bin},
			}
		},
		RunVersion: func(execPath string, _ time.Duration) string {
			mu.Lock()
			calls = append(calls, execPath)
			mu.Unlock()
			return "opencode 2.2.7\n"
		},
	})
	probe.Refresh([]string{"ops", "claude", "superwagie"}, false)
	deadline := time.Now().Add(2 * time.Second)
	for {
		snap := probe.Snapshot()
		if len(snap) > 0 || time.Now().After(deadline) {
			if len(snap) != 1 {
				t.Fatalf("snapshot = %+v", snap)
			}
			if snap["ops"].CLIPath != bin || snap["ops"].CLIVersion != "2.2.7" {
				t.Fatalf("ops info = %+v", snap["ops"])
			}
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("cache file not written: %v", err)
	}
	mu.Lock()
	gotCalls := append([]string(nil), calls...)
	mu.Unlock()
	if len(gotCalls) != 1 || gotCalls[0] != bin || !reflect.DeepEqual(probe.Snapshot()["ops"].CLIVersion, "2.2.7") {
		t.Fatalf("runVersion calls = %v", gotCalls)
	}
	// A fresh probe reads the cache and never re-runs --version.
	reloaded := NewProbe(Options{
		Path: path, TTL: time.Hour,
		Discover:   func() []agents.AgentInfo { return nil },
		RunVersion: func(string, time.Duration) string { t.Fatal("fresh cache must not probe"); return "" },
	})
	if snap := reloaded.Snapshot(); len(snap) != 1 || snap["ops"].CLIVersion != "2.2.7" {
		t.Fatalf("reloaded snapshot = %+v", snap)
	}
	// Removing the cached binary hides the ghost entry and marks the cache stale.
	if err := os.Remove(bin); err != nil {
		t.Fatal(err)
	}
	if snap := reloaded.Snapshot(); len(snap) != 0 {
		t.Fatalf("dead binary should be hidden: %+v", snap)
	}
}
