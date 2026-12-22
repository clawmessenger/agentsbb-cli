package supervisor

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	deviceapi "github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/api"
	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/selfupdate"
)

func runtimePlatformTag() string {
	platform := runtime.GOOS
	arch := runtime.GOARCH
	switch platform {
	case "windows":
		platform = "win32"
	case "linux":
	default:
	}
	switch arch {
	case "amd64":
		arch = "x64"
	}
	return platform + "-" + arch
}

func TestSplitPlatformTag(t *testing.T) {
	if p, a := SplitPlatformTag("win32-x64"); p != "win32" || a != "x64" {
		t.Fatalf("split = %q/%q", p, a)
	}
	if p, a := SplitPlatformTag("linux-arm64"); p != "linux" || a != "arm64" {
		t.Fatalf("split = %q/%q", p, a)
	}
}

func TestForcedUpgradeStagesSwapsRelaunchesAndReports(t *testing.T) {
	newBytes := []byte("new-agentsbb-binary")
	sum := sha256.Sum256(newBytes)
	sumHex := hex.EncodeToString(sum[:])
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/download" {
			_, _ = w.Write(newBytes)
			return
		}
		http.NotFound(w, r)
	}))
	defer server.Close()

	dir := t.TempDir()
	target := filepath.Join(dir, "agentsbb.exe")
	if err := os.WriteFile(target, []byte("old-agentsbb-binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	inflightPath := filepath.Join(dir, "upgrade-inflight.json")
	platform := runtimePlatformTag()
	asset := selfupdate.AssetNameForPlatform(platform[:strings.LastIndex(platform, "-")], platform[strings.LastIndex(platform, "-")+1:])
	api := &fakeAPI{}
	api.setSnapshot(deviceapi.DeviceControlSnapshot{Upgrade: &deviceapi.DeviceUpgradeIntent{
		Generation: 7, TargetVersion: "2.0.0", AssetName: asset, SHA256: sumHex, Force: true,
		Mirrors: []string{"/download"},
	}})
	var relaunchMu sync.Mutex
	relaunchTarget, relaunchModel, relaunchWorkdir := "", "", ""
	relaunchPID := 0
	relaunched := make(chan struct{}, 1)
	sup := New(Options{
		NodeID: "node", CredentialID: "cred", DeviceSecret: "secret", ServerURL: server.URL,
		Version: "1.3.70", Platform: platform, Hostname: "host", InstallDir: dir,
		PermissionSnapshotPath: filepath.Join(dir, "permissions.json"),
		UpgradeTarget:          target, UpgradeInflightPath: inflightPath,
		UpgradeHTTPClient: server.Client(),
		Model:             "test-model", Workdir: dir,
		API: api,
		Relaunch: func(targetPath string, waitPID int, model, workdir string) error {
			relaunchMu.Lock()
			relaunchTarget, relaunchPID, relaunchModel, relaunchWorkdir = targetPath, waitPID, model, workdir
			relaunchMu.Unlock()
			select {
			case relaunched <- struct{}{}:
			default:
			}
			return nil
		},
		Stdout: &safeBuffer{}, Stderr: &safeBuffer{},
	})
	sup.pollOnce(context.Background())
	select {
	case <-relaunched:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for relaunch")
	}
	select {
	case <-sup.shutdownCh:
	case <-time.After(2 * time.Second):
		t.Fatal("supervisor did not request shutdown after relaunch")
	}
	if data, _ := os.ReadFile(target); string(data) != string(newBytes) {
		t.Fatalf("target content = %q", data)
	}
	relaunchMu.Lock()
	defer relaunchMu.Unlock()
	if relaunchTarget != target || relaunchModel != "test-model" || relaunchWorkdir != dir || relaunchPID <= 0 {
		t.Fatalf("unexpected relaunch args: target=%q pid=%d model=%q workdir=%q", relaunchTarget, relaunchPID, relaunchModel, relaunchWorkdir)
	}
	statuses := make([]string, 0)
	for _, report := range api.upgradeReports() {
		statuses = append(statuses, report.Status)
		if report.ReportedVersion != "1.3.70" || report.ReportedPlatform != platform || report.InstallDir != dir {
			t.Fatalf("report missing environment facts: %+v", report)
		}
	}
	joined := strings.Join(statuses, ",")
	if !strings.Contains(joined, "downloading") || !strings.Contains(joined, "verifying") || !strings.Contains(joined, "restarting") {
		t.Fatalf("unexpected upgrade report sequence: %s", joined)
	}
	raw, err := os.ReadFile(inflightPath)
	if err != nil {
		t.Fatalf("inflight file missing: %v", err)
	}
	var inflight inflightUpgrade
	if err := json.Unmarshal(raw, &inflight); err != nil || inflight.Generation != 7 || inflight.TargetVersion != "2.0.0" || inflight.Phase != "restarting" {
		t.Fatalf("unexpected inflight record %q: %v", raw, err)
	}

	// The new process proves the upgrade by reporting succeeded from the inflight record.
	newAPI := &fakeAPI{}
	newSup := New(Options{
		NodeID: "node", CredentialID: "cred", DeviceSecret: "secret", ServerURL: server.URL,
		Version: "2.0.0", Platform: platform, Hostname: "host", InstallDir: dir,
		UpgradeTarget: target, UpgradeInflightPath: inflightPath,
		API: newAPI, Stdout: &safeBuffer{}, Stderr: &safeBuffer{},
	})
	newSup.finishInflightUpgrade()
	reports := newAPI.upgradeReports()
	if len(reports) != 1 || reports[0].Status != "succeeded" || reports[0].Generation != 7 {
		t.Fatalf("finish reports = %+v", reports)
	}
	if _, err := os.Stat(inflightPath); !os.IsNotExist(err) {
		t.Fatalf("inflight file should be cleared after delivery, err=%v", err)
	}

	// A restart into a different image is reported as restart_failed.
	if err := os.WriteFile(inflightPath, []byte(`{"generation":8,"targetVersion":"3.0.0","phase":"restarting"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	newSup.finishInflightUpgrade()
	reports = newAPI.upgradeReports()
	if len(reports) != 2 || reports[1].Status != "failed" || reports[1].ErrorCode != "restart_failed" {
		t.Fatalf("mismatch reports = %+v", reports)
	}
}

func TestUpgradeWaitsForIdleUnlessForced(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "agentsbb.exe")
	if err := os.WriteFile(target, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	inflightPath := filepath.Join(dir, "upgrade-inflight.json")
	platform := runtimePlatformTag()
	api := &fakeAPI{}
	api.setSnapshot(deviceapi.DeviceControlSnapshot{Upgrade: &deviceapi.DeviceUpgradeIntent{
		Generation: 3, TargetVersion: "2.0.0", AssetName: "agentsbb-linux-x64", SHA256: strings.Repeat("a", 64),
		Mirrors: []string{"/download"},
	}})
	sup := New(Options{
		NodeID: "node", CredentialID: "cred", DeviceSecret: "secret", ServerURL: "https://srv.test",
		Version: "1.3.70", Platform: platform, Hostname: "host", InstallDir: dir,
		PermissionSnapshotPath: filepath.Join(dir, "permissions.json"),
		UpgradeTarget:          target, UpgradeInflightPath: inflightPath,
		Model: "m", Workdir: dir,
		API: api, Stdout: &safeBuffer{}, Stderr: &safeBuffer{},
		Relaunch: func(string, int, string, string) error {
			t.Fatal("relaunch should not be called while the device is busy")
			return nil
		},
	})
	sup.opts.upgradeIdle = 10 * time.Second
	sup.pollOnce(context.Background())
	reports := api.upgradeReports()
	if len(reports) != 1 || reports[0].Status != "waiting_idle" {
		t.Fatalf("expected waiting_idle report, got %+v", reports)
	}
	if data, _ := os.ReadFile(target); string(data) != "old" {
		t.Fatalf("target changed while busy: %q", data)
	}
	if _, err := os.Stat(inflightPath); !os.IsNotExist(err) {
		t.Fatal("no inflight record should be written while waiting for idle")
	}

	// With the device quiet long enough, the next poll claims and executes.
	failServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	defer failServer.Close()
	sup2 := New(Options{
		NodeID: "node", CredentialID: "cred", DeviceSecret: "secret", ServerURL: failServer.URL,
		Version: "1.3.70", Platform: platform, Hostname: "host", InstallDir: dir,
		PermissionSnapshotPath: filepath.Join(dir, "permissions2.json"),
		UpgradeTarget:          target, UpgradeInflightPath: inflightPath,
		UpgradeHTTPClient: failServer.Client(),
		API:               api, Stdout: &safeBuffer{}, Stderr: &safeBuffer{},
		Relaunch: func(string, int, string, string) error { return nil },
	})
	sup2.lastActivityAt = time.Now().Add(-time.Hour).UnixNano()
	sup2.opts.upgradeIdle = time.Second
	sup2.opts.upgradeQuietPolls = 1
	// It will fail checksum because the server is unreachable, but it must claim
	// the generation and move past waiting_idle.
	sup2.pollOnce(context.Background())
	waitFor(t, 2*time.Second, "upgrade failure report", func() bool {
		for _, report := range api.upgradeReports() {
			if report.Generation == 3 && report.Status == "failed" && report.ErrorCode == "download_failed" {
				return true
			}
		}
		return false
	})
	if _, err := os.Stat(inflightPath); !os.IsNotExist(err) {
		t.Fatalf("failed download should clear the inflight record, err=%v reports=%+v", err, api.upgradeReports())
	}
}

func TestUnsupportedPlatformUpgradeReportsFailure(t *testing.T) {
	api := &fakeAPI{}
	api.setSnapshot(deviceapi.DeviceControlSnapshot{Upgrade: &deviceapi.DeviceUpgradeIntent{
		Generation: 4, TargetVersion: "2.0.0", Force: true,
	}})
	sup := New(Options{
		NodeID: "node", CredentialID: "cred", DeviceSecret: "secret", ServerURL: "https://srv.test",
		Version: "1.3.70", Platform: "plan9-mips", Hostname: "host", InstallDir: "/tmp",
		PermissionSnapshotPath: filepath.Join(t.TempDir(), "permissions.json"),
		UpgradeTarget:          filepath.Join(t.TempDir(), "agentsbb"),
		UpgradeInflightPath:    filepath.Join(t.TempDir(), "inflight.json"),
		API:                    api, Stdout: &safeBuffer{}, Stderr: &safeBuffer{},
	})
	sup.pollOnce(context.Background())
	reports := api.upgradeReports()
	if len(reports) != 1 || reports[0].Status != "failed" || reports[0].ErrorCode != "platform_unsupported" {
		t.Fatalf("unexpected reports: %+v", reports)
	}
}

func TestPendingUpgradeReportRetries(t *testing.T) {
	api := &fakeAPI{upgradeErr: errors.New("offline")}
	sup := New(Options{
		NodeID: "node", CredentialID: "cred", DeviceSecret: "secret", ServerURL: "https://srv.test",
		Version: "1.3.70", Platform: "linux-x64", Hostname: "host", InstallDir: "/tmp",
		API: api, Stdout: &safeBuffer{}, Stderr: &safeBuffer{},
	})
	if ok := sup.reportUpgrade(5, "downloading", "", ""); ok {
		t.Fatal("report should fail while API returns an error")
	}
	api.mu.Lock()
	api.upgradeErr = nil
	api.mu.Unlock()
	sup.flushPendingReports()
	reports := api.upgradeReports()
	if len(reports) != 2 || reports[0].Status != "downloading" || reports[1].Status != "downloading" {
		t.Fatalf("retry reports = %+v", reports)
	}
	sup.upgradeMu.Lock()
	remaining := len(sup.pendingReports)
	sup.upgradeMu.Unlock()
	if remaining != 0 {
		t.Fatalf("pending reports should be empty, have %d", remaining)
	}
}
