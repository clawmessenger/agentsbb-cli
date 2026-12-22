package rchub

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestMain doubles as a fake long-running hub process for the ensureHub
// cancellation test below. The real tests run normally otherwise.
func TestMain(m *testing.M) {
	if os.Getenv("RCHUB_TEST_HELPER_HUB") == "1" && len(os.Args) > 1 && os.Args[1] == "serve" {
		if pidFile := os.Getenv("RCHUB_TEST_HELPER_PID"); pidFile != "" {
			_ = os.WriteFile(pidFile, []byte(strconv.Itoa(os.Getpid())), 0o600)
		}
		hb := os.Getenv("RCHUB_TEST_HELPER_HB")
		for i := 0; hb != "" && i < 200; i++ {
			_ = os.WriteFile(hb, []byte(strconv.Itoa(i)), 0o600)
			time.Sleep(50 * time.Millisecond)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestEnsureHubProcessSurvivesClientContextCancel(t *testing.T) {
	if testing.Short() {
		t.Skip("spawns helper process")
	}
	dir := t.TempDir()
	accountDir := filepath.Join(dir, "9faddc07c7df4573")
	bridge := filepath.Join(dir, "agentsbb-rongcloud-bridge")
	if err := os.WriteFile(bridge, []byte("test bridge"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(bridge, 0o755); err != nil {
		t.Fatal(err)
	}
	pidFile := filepath.Join(dir, "helper.pid")
	hbFile := filepath.Join(dir, "heartbeat")
	t.Setenv("RCHUB_TEST_HELPER_HUB", "1")
	t.Setenv("RCHUB_TEST_HELPER_PID", pidFile)
	t.Setenv("RCHUB_TEST_HELPER_HB", hbFile)

	m := NewManager(ManagerConfig{
		HubPath:     os.Args[0],
		BridgePath:  bridge,
		IdleTimeout: 60 * time.Second,
	})
	ctx, cancel := context.WithCancel(context.Background())
	if err := m.ensureHub(ctx, accountDir, filepath.Join(accountDir, "hub.sock")); err != nil {
		cancel()
		t.Fatalf("ensureHub: %v", err)
	}

	var pid int
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		raw, err := os.ReadFile(pidFile)
		if err == nil {
			pid, _ = strconv.Atoi(strings.TrimSpace(string(raw)))
			if pid > 0 {
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	if pid == 0 {
		cancel()
		t.Fatal("helper hub did not start")
	}

	// Let the helper write at least one heartbeat, then cancel the client ctx.
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(hbFile); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	first := readHeartbeat(t, hbFile)
	cancel()
	time.Sleep(300 * time.Millisecond)
	second := readHeartbeat(t, hbFile)
	if second <= first {
		t.Fatalf("hub helper died after client ctx cancel (heartbeat %d -> %d)", first, second)
	}
	// Clean up the helper process.
	if proc, err := os.FindProcess(pid); err == nil {
		_ = proc.Kill()
	}
}

func readHeartbeat(t *testing.T, path string) int {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read heartbeat: %v", err)
	}
	n, _ := strconv.Atoi(strings.TrimSpace(string(raw)))
	return n
}
