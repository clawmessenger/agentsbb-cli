package daemon

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func testPaths(t *testing.T) Paths {
	t.Helper()
	dir := t.TempDir()
	return Paths{
		StateDir:  dir,
		LogDir:    filepath.Join(dir, "logs"),
		PidFile:   filepath.Join(dir, "supervisor.pid"),
		StateFile: filepath.Join(dir, "supervisor.json"),
		LockFile:  filepath.Join(dir, "supervisor.lock"),
	}
}

func TestFindLiveSupervisorAndStopClearsState(t *testing.T) {
	paths := testPaths(t)
	if err := WriteState(paths, SupervisorState{
		PID: os.Getpid(), StartedAt: 1, ExecPath: "/bin/agentsbb", Cwd: "/tmp", Agents: []string{"claude"},
	}); err != nil {
		t.Fatalf("write state: %v", err)
	}
	live := FindLiveSupervisor(paths)
	if live == nil || live.PID != os.Getpid() || live.State == nil || len(live.State.Agents) != 1 {
		t.Fatalf("unexpected live supervisor: %+v", live)
	}
	// Force a stale state file with an impossible PID, then Stop clears it.
	if err := WriteState(paths, SupervisorState{PID: 2147483646, Agents: []string{}}); err != nil {
		t.Fatal(err)
	}
	if live := FindLiveSupervisor(paths); live != nil {
		t.Fatalf("expected no live supervisor, got %+v", live)
	}
	var out, errOut bytes.Buffer
	if err := Stop(paths, &out, &errOut); err != nil {
		t.Fatalf("stop: %v", err)
	}
	if !strings.Contains(out.String(), "cleared a stale pid/state file") {
		t.Fatalf("unexpected stop output: %s", out.String())
	}
	if _, err := os.Stat(paths.StateFile); !os.IsNotExist(err) {
		t.Fatalf("state file still exists: %v", err)
	}
}

func TestClearLockOnlyOwnedPid(t *testing.T) {
	paths := testPaths(t)
	if err := os.WriteFile(paths.LockFile, []byte("1234\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ClearLock(paths, 9999)
	if _, err := os.Stat(paths.LockFile); err != nil {
		t.Fatalf("lock removed for wrong pid: %v", err)
	}
	ClearLock(paths, 1234)
	if _, err := os.Stat(paths.LockFile); !os.IsNotExist(err) {
		t.Fatalf("matching lock not removed: %v", err)
	}
}

func TestResolveWorkdirRejectsMissing(t *testing.T) {
	if _, err := resolveWorkdir(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Fatal("expected missing workdir to fail")
	}
	dir := t.TempDir()
	if got, err := resolveWorkdir(dir); err != nil || got != dir {
		t.Fatalf("resolveWorkdir = %q, %v", got, err)
	}
}
