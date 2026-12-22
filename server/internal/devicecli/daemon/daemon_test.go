package daemon

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestStatusRunningAndStale(t *testing.T) {
	dir := t.TempDir()
	paths := Paths{
		StateDir:  dir,
		LogDir:    filepath.Join(dir, "logs"),
		PidFile:   filepath.Join(dir, "supervisor.pid"),
		StateFile: filepath.Join(dir, "supervisor.json"),
		LockFile:  filepath.Join(dir, "supervisor.lock"),
	}
	if err := os.MkdirAll(paths.LogDir, 0o755); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(paths.LogDir, "supervisor-1.log")
	if err := os.WriteFile(logPath, []byte("line1\nline2\nline3\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	state := SupervisorState{
		PID: os.Getpid(), StartedAt: time.Now().Add(-90 * time.Second).UnixMilli(),
		ExecPath: "/tmp/agentsbb", Cwd: "/home/u", Model: "kimi", Agents: []string{"claude", "codex"},
	}
	data, _ := json.Marshal(state)
	if err := os.WriteFile(paths.StateFile, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(paths.PidFile, []byte("99999999\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	report := Status(paths)
	if !report.Running || report.PID != os.Getpid() || report.Model != "kimi" || len(report.Agents) != 2 {
		t.Fatalf("unexpected running report: %+v", report)
	}
	if len(report.Logs) != 1 || report.Logs[0] != logPath {
		t.Fatalf("logs = %v", report.Logs)
	}
	formatted := FormatStatus(report, paths)
	if !strings.Contains(formatted, "running in the background") || !strings.Contains(formatted, "claude, codex") {
		t.Fatalf("unexpected formatted status: %s", formatted)
	}

	// stale files: pid/state point at dead pids, lock has no live owner.
	dead := 99999998
	state.PID = dead
	data, _ = json.Marshal(state)
	_ = os.WriteFile(paths.StateFile, data, 0o600)
	_ = os.WriteFile(paths.PidFile, []byte("99999999\n"), 0o600)
	stale := Status(paths)
	if stale.Running || !stale.Stale {
		t.Fatalf("expected stale report: %+v", stale)
	}
	latest, err := LatestLog(paths)
	if err != nil || latest != logPath {
		t.Fatalf("latest log = %q, %v", latest, err)
	}
	if got := TailLines("a\nb\nc\n", 2); got != "b\nc\n" {
		t.Fatalf("tail = %q", got)
	}
}
