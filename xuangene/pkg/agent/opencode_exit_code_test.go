package agent

import (
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Regression for the daemon-side false "failed": opencode v2.1.0 on Linux can
// exit non-zero after a mid-run tool error even though the model recovered and
// delivered a complete answer. The backend must keep status=completed in that
// exact shape — terminal signal seen, output non-empty — and demote the exit
// code to a log line; any other exit-error shape stays a failure.
//
// The fake is this test binary re-executed under XUANGENE_OPENCODE_EXIT_HELPER
// (dispatched from TestMain before flag parsing, so the real agent argv
// reaches it unmediated) — same technique as the stdin helper.

func newOpencodeExitStub(t *testing.T, mode string) Backend {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatalf("locate test binary: %v", err)
	}
	fakePath := filepath.Join(t.TempDir(), "opencode.exe")
	selfBytes, err := os.ReadFile(self)
	if err != nil {
		t.Fatalf("read test binary: %v", err)
	}
	writeTestExecutable(t, fakePath, selfBytes)

	backend, err := New("opencode", Config{
		ExecutablePath: fakePath,
		Logger:         slog.Default(),
		Env:            map[string]string{opencodeExitHelperMode: mode},
	})
	if err != nil {
		t.Fatalf("New(opencode): %v", err)
	}
	return backend
}

func TestOpencodeExecuteDeliversAnswerDespiteNonZeroExit(t *testing.T) {
	t.Parallel()

	session, err := newOpencodeExitStub(t, "deliver").Execute(t.Context(), "say something", ExecOptions{
		Timeout: 60 * time.Second,
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	go func() {
		for range session.Messages {
		}
	}()
	result := <-session.Result

	if result.Status != "completed" {
		t.Errorf("status: got %q (error=%q), want completed — a delivered answer must not be discarded", result.Status, result.Error)
	}
	if result.Output != "delivered answer" {
		t.Errorf("output: got %q, want the delivered answer preserved", result.Output)
	}
}

// Control: exit 1 with no terminal signal is a genuine mid-run death and must
// stay failed — the tolerance above must not wave real failures through.
func TestOpencodeExecuteStillFailsWithoutTerminalSignal(t *testing.T) {
	t.Parallel()

	session, err := newOpencodeExitStub(t, "silent").Execute(t.Context(), "say something", ExecOptions{
		Timeout: 60 * time.Second,
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	go func() {
		for range session.Messages {
		}
	}()
	result := <-session.Result

	if result.Status != "failed" {
		t.Errorf("status: got %q, want failed — exit 1 without a terminal signal is a real failure", result.Status)
	}
}
