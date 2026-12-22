package daemon

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

func kfDesktopRunningEnv(t *testing.T) DetectEnv {
	t.Helper()
	env := newDetectTestEnv("windows")
	env.Stat = func(p string) (bool, error) { return strings.HasSuffix(p, kfDesktopExeName), nil }
	env.ReadExeVersion = func(string) (string, bool) { return "2.7.100", true }
	env.ReadFile = func(p string) ([]byte, error) {
		if strings.HasSuffix(p, "settings.json") {
			return []byte(`{"desktopLocalPort":60001}`), nil
		}
		return nil, errors.New("missing")
	}
	return env
}

func TestKfDesktopSnapshot(t *testing.T) {
	t.Run("linux reports nothing", func(t *testing.T) {
		got := kfDesktopSnapshot(newDetectTestEnv("linux"), nil)
		if len(got) != 0 {
			t.Fatalf("linux must not report a desktop agent, got %+v", got)
		}
	})

	t.Run("installed and running", func(t *testing.T) {
		env := kfDesktopRunningEnv(t)
		got := kfDesktopSnapshot(env, func(string) ([]byte, error) {
			return []byte(`{"openchamberVersion":"2.7.175","runtime":"desktop","pid":4242}`), nil
		})
		if len(got) != 1 || !got[0].Installed {
			t.Fatalf("running app must be reported installed, got %+v", got)
		}
		if got[0].Provider != kfDesktopProvider {
			t.Fatalf("provider: %s", got[0].Provider)
		}
		if got[0].Version == nil || *got[0].Version != "2.7.175" {
			t.Fatalf("running version must win over the install version, got %v", got[0].Version)
		}
		if got[0].PID == nil || *got[0].PID != 4242 {
			t.Fatalf("pid: %v", got[0].PID)
		}
	})

	t.Run("installed but not running", func(t *testing.T) {
		env := kfDesktopRunningEnv(t)
		got := kfDesktopSnapshot(env, func(string) ([]byte, error) {
			return nil, errors.New("connection refused")
		})
		if len(got) != 1 || !got[0].Installed {
			t.Fatalf("install fingerprint alone must report installed, got %+v", got)
		}
		if got[0].Version == nil || *got[0].Version != "2.7.100" {
			t.Fatalf("version must fall back to the install version, got %v", got[0].Version)
		}
		if got[0].PID != nil {
			t.Fatalf("pid must be nil when not running, got %v", *got[0].PID)
		}
	})

	t.Run("running wins over a missed install fingerprint", func(t *testing.T) {
		// Custom install dir + unreadable registry: detection misses, the probe
		// answers. Reporting "not installed" while the app runs would be wrong.
		env := newDetectTestEnv("windows")
		env.ReadFile = func(p string) ([]byte, error) {
			if strings.HasSuffix(p, "settings.json") {
				return []byte(`{"desktopLocalPort":60001}`), nil
			}
			return nil, errors.New("missing")
		}
		got := kfDesktopSnapshot(env, func(string) ([]byte, error) {
			return []byte(`{"openchamberVersion":"2.7.175","runtime":"desktop","pid":4242}`), nil
		})
		if len(got) != 1 || !got[0].Installed {
			t.Fatalf("a live probe must overrule a missed fingerprint, got %+v", got)
		}
	})

	t.Run("not installed and not running", func(t *testing.T) {
		env := newDetectTestEnv("windows")
		got := kfDesktopSnapshot(env, func(string) ([]byte, error) {
			return nil, errors.New("connection refused")
		})
		if len(got) != 1 || got[0].Installed {
			t.Fatalf("nothing found must still report installed=false so the server can clear the row, got %+v", got)
		}
		if got[0].Version != nil || got[0].PID != nil {
			t.Fatalf("nothing found must carry no version/pid, got %+v", got[0])
		}
	})
}

func TestKfDesktopSnapshot_TwoStepProbe(t *testing.T) {
	desktopJSON := []byte(`{"openchamberVersion":"2.7.176","runtime":"desktop","pid":4242}`)
	webJSON := []byte(`{"openchamberVersion":"1.0.0","runtime":"web","pid":7}`)

	t.Run("settings port answers, default port is not probed", func(t *testing.T) {
		env := kfDesktopRunningEnv(t) // settings.json says 60001
		var urls []string
		got := kfDesktopSnapshot(env, func(u string) ([]byte, error) {
			urls = append(urls, u)
			return desktopJSON, nil
		})
		if len(urls) != 1 || !strings.Contains(urls[0], ":60001/") {
			t.Fatalf("a live settings port must stop the two-step probe, got %v", urls)
		}
		if got[0].PID == nil || *got[0].PID != 4242 {
			t.Fatalf("pid: %v", got[0].PID)
		}
	})

	t.Run("settings missing, default 57123 answers", func(t *testing.T) {
		// Cold start: the app is up but has not written settings.json yet.
		env := newDetectTestEnv("windows")
		env.Stat = func(p string) (bool, error) { return strings.HasSuffix(p, kfDesktopExeName), nil }
		got := kfDesktopSnapshot(env, func(u string) ([]byte, error) {
			if strings.Contains(u, ":57123/") {
				return desktopJSON, nil
			}
			return nil, errors.New("connection refused")
		})
		if len(got) != 1 || got[0].PID == nil || *got[0].PID != 4242 {
			t.Fatalf("default port must be the second step, got %+v", got)
		}
	})

	t.Run("stale settings port, app answers on default 57123", func(t *testing.T) {
		// A crashed run can leave an old desktopLocalPort behind; the app may be
		// back on the default port, so a single-port probe would stay offline.
		env := kfDesktopRunningEnv(t) // settings.json says 60001
		got := kfDesktopSnapshot(env, func(u string) ([]byte, error) {
			if strings.Contains(u, ":57123/") {
				return desktopJSON, nil
			}
			return nil, errors.New("connection refused")
		})
		if len(got) != 1 || got[0].PID == nil || *got[0].PID != 4242 {
			t.Fatalf("stale settings port must fall through to 57123, got %+v", got)
		}
	})

	t.Run("both ports fail means not running", func(t *testing.T) {
		env := kfDesktopRunningEnv(t)
		got := kfDesktopSnapshot(env, func(string) ([]byte, error) {
			return nil, errors.New("connection refused")
		})
		if !got[0].Installed || got[0].PID != nil {
			t.Fatalf("probe failure must not flip install state, got %+v", got[0])
		}
	})

	t.Run("default port owned by another app is not reported as 犇马", func(t *testing.T) {
		env := newDetectTestEnv("windows")
		got := kfDesktopSnapshot(env, func(u string) ([]byte, error) {
			if strings.Contains(u, ":57123/") {
				return webJSON, nil
			}
			return nil, errors.New("connection refused")
		})
		if got[0].Installed || got[0].PID != nil {
			t.Fatalf("runtime=web on 57123 must not be treated as 犇马, got %+v", got[0])
		}
	})
}

func kfDesktopReportWithInterval(t *testing.T, interval time.Duration) {
	t.Helper()
	previous := kfDesktopReportInterval
	kfDesktopReportInterval = interval
	t.Cleanup(func() { kfDesktopReportInterval = previous })
}

func TestKfDesktopReportLoop_SendsEveryTick(t *testing.T) {
	// An unchanged snapshot must still be reported on every tick: last_seen_at
	// is the heartbeat, so throttling it would freeze the online state.
	kfDesktopReportWithInterval(t, 5*time.Millisecond)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var mu sync.Mutex
	calls := map[string]int{}
	done := make(chan struct{})
	go func() {
		defer close(done)
		kfDesktopReportLoop(ctx,
			func() []string { return []string{"ws-a", "ws-b"} },
			func() []DesktopAgentReport {
				return []DesktopAgentReport{{Provider: kfDesktopProvider, Installed: true}}
			},
			func(workspaceID string, _ []DesktopAgentReport) error {
				mu.Lock()
				calls[workspaceID]++
				mu.Unlock()
				return nil
			},
		)
	}()

	deadline := time.Now().Add(3 * time.Second)
	for {
		mu.Lock()
		a, b := calls["ws-a"], calls["ws-b"]
		mu.Unlock()
		if a >= 3 && b >= 3 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("identical snapshots were not re-sent each tick: ws-a=%d ws-b=%d", a, b)
		}
		time.Sleep(time.Millisecond)
	}

	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("loop did not stop on ctx cancel")
	}
}

func TestKfDesktopReportLoop_RetriesWithoutOverlap(t *testing.T) {
	kfDesktopReportWithInterval(t, 5*time.Millisecond)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var mu sync.Mutex
	inFlight, maxInFlight, calls := 0, 0, 0
	done := make(chan struct{})
	go func() {
		defer close(done)
		kfDesktopReportLoop(ctx,
			func() []string { return []string{"ws-a"} },
			func() []DesktopAgentReport { return []DesktopAgentReport{{Provider: kfDesktopProvider}} },
			func(string, []DesktopAgentReport) error {
				mu.Lock()
				inFlight++
				if inFlight > maxInFlight {
					maxInFlight = inFlight
				}
				mu.Unlock()
				defer func() {
					mu.Lock()
					inFlight--
					mu.Unlock()
				}()
				// Slower than the tick: a ticker-driven sequential loop must drop
				// the missed tick, never run two reports at once.
				time.Sleep(12 * time.Millisecond)
				mu.Lock()
				calls++
				n := calls
				mu.Unlock()
				if n == 1 {
					return errors.New("boom")
				}
				return nil
			},
		)
	}()

	deadline := time.Now().Add(3 * time.Second)
	for {
		mu.Lock()
		n := calls
		mu.Unlock()
		if n >= 3 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("failure was not retried on a later tick: calls=%d", n)
		}
		time.Sleep(time.Millisecond)
	}

	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("loop did not stop on ctx cancel")
	}

	mu.Lock()
	defer mu.Unlock()
	if maxInFlight != 1 {
		t.Fatalf("reports must never overlap: max in flight %d", maxInFlight)
	}
}

func TestKfDesktopReportLoop_NoSnapshotNoReports(t *testing.T) {
	kfDesktopReportWithInterval(t, 5*time.Millisecond)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	reported := 0
	done := make(chan struct{})
	go func() {
		defer close(done)
		kfDesktopReportLoop(ctx,
			func() []string { return []string{"ws-a"} },
			func() []DesktopAgentReport { return nil },
			func(string, []DesktopAgentReport) error { reported++; return nil },
		)
	}()
	time.Sleep(30 * time.Millisecond)
	cancel()
	<-done
	if reported != 0 {
		t.Fatalf("an unsupported platform must not report at all, got %d", reported)
	}
}
