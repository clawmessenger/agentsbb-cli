package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

// kfStub 替换一个包级注入点，用例结束自动还原。
func kfStub[T any](t *testing.T, target *T, value T) {
	t.Helper()
	old := *target
	*target = value
	t.Cleanup(func() { *target = old })
}

// kfNoInstallRecord 让本地安装记录指向一个不存在的文件（默认状态）。
func kfNoInstallRecord(t *testing.T) {
	t.Helper()
	missing := filepath.Join(t.TempDir(), "absent.json")
	kfStub(t, &kfInstallRecordPath, func() string { return missing })
}

// kfSeedInstallRecord 写一份指向 path 的安装记录。
func kfSeedInstallRecord(t *testing.T, path string) {
	t.Helper()
	recordPath := filepath.Join(t.TempDir(), "install.json")
	body := `{"path":` + strconv.Quote(path) + `}`
	if err := os.WriteFile(recordPath, []byte(body), 0o600); err != nil {
		t.Fatalf("write install record: %v", err)
	}
	kfStub(t, &kfInstallRecordPath, func() string { return recordPath })
}

// TestKfWorkbenchManagedBy 覆盖 §13.2 的判定顺序：包归属优先，记录只能佐证。
func TestKfWorkbenchManagedBy(t *testing.T) {
	exe := filepath.Join(t.TempDir(), "xuangene")
	kfStub(t, &kfExecutablePath, func() (string, error) { return exe, nil })

	t.Run("dpkg 返回归属 → package", func(t *testing.T) {
		kfNoInstallRecord(t)
		kfStub(t, &kfPackageOwnerLookup, func(goos, absPath string) (string, error) {
			return "dpkg", nil
		})
		if got := kfBinaryInfo().ManagedBy; got != "package" {
			t.Fatalf("managed_by = %q, want package", got)
		}
	})

	t.Run("无包归属 + 记录路径一致 → download", func(t *testing.T) {
		kfSeedInstallRecord(t, exe)
		kfStub(t, &kfPackageOwnerLookup, func(goos, absPath string) (string, error) {
			return "", nil
		})
		if got := kfBinaryInfo().ManagedBy; got != "download" {
			t.Fatalf("managed_by = %q, want download", got)
		}
	})

	t.Run("记录路径变了 → 不采信记录，仍是 download", func(t *testing.T) {
		kfSeedInstallRecord(t, filepath.Join(t.TempDir(), "old-location", "xuangene"))
		kfStub(t, &kfPackageOwnerLookup, func(goos, absPath string) (string, error) {
			return "", nil
		})
		if got := kfBinaryInfo().ManagedBy; got != "download" {
			t.Fatalf("managed_by = %q, want download", got)
		}
	})

	t.Run("探测命令不存在且无记录 → unknown，不 panic", func(t *testing.T) {
		kfNoInstallRecord(t)
		kfStub(t, &kfPackageOwnerLookup, func(goos, absPath string) (string, error) {
			return "", &exec.Error{Name: "dpkg", Err: exec.ErrNotFound}
		})
		if got := kfBinaryInfo().ManagedBy; got != "unknown" {
			t.Fatalf("managed_by = %q, want unknown", got)
		}
	})
}

// TestKfPackageOwnerBrewPrefixes 与 internal/cli 的前缀表必须一致：Linux 上
// linuxbrew 装的也是 package，否则面板会给「升级」按钮去覆盖 brew 的二进制。
func TestKfPackageOwnerBrewPrefixes(t *testing.T) {
	cases := []struct{ goos, path, want string }{
		{"darwin", "/opt/homebrew/Cellar/xuangene/0.4.37/bin/xuangene", "homebrew"},
		{"darwin", "/usr/local/Cellar/xuangene/0.4.37/bin/xuangene", "homebrew"},
		{"linux", "/home/linuxbrew/.linuxbrew/Cellar/xuangene/0.4.37/bin/xuangene", "homebrew"},
		{"windows", `C:\Users\cq\AppData\Local\xuangene\bin\xuangene.exe`, ""},
	}
	for _, tc := range cases {
		got, err := kfPackageOwnerFromOS(tc.goos, tc.path)
		if err != nil {
			t.Fatalf("kfPackageOwnerFromOS(%q, %q) error = %v", tc.goos, tc.path, err)
		}
		if got != tc.want {
			t.Errorf("kfPackageOwnerFromOS(%q, %q) = %q, want %q", tc.goos, tc.path, got, tc.want)
		}
	}
}

// TestKfWorkbenchAutostartState 把 (bool, detail) 映射成 §13.1 的四态。
func TestKfWorkbenchAutostartState(t *testing.T) {
	cases := []struct {
		name    string
		enabled bool
		detail  string
		want    string
	}{
		{"unsupported", false, "not supported on plan9", "unsupported"},
		{"disabled", false, "not registered", "disabled"},
		{"enabled", true, "some mechanism", "enabled"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			kfStub(t, &kfAutostartProbe, func() (bool, string) { return tc.enabled, tc.detail })
			got := kfAutostartInfo()
			if got.State != tc.want {
				t.Fatalf("autostart.state = %q, want %q", got.State, tc.want)
			}
			if got.Detail != tc.detail {
				t.Fatalf("autostart.detail = %q, want %q", got.Detail, tc.detail)
			}
			if !tc.enabled && got.Method != "none" {
				t.Fatalf("autostart.method = %q, want none when not enabled", got.Method)
			}
		})
	}
}

// TestKfWorkbenchBuildKind covers the fallback: no build-time flag injected.
func TestKfWorkbenchBuildKind(t *testing.T) {
	kfStub(t, &kfExecutablePath, func() (string, error) { return filepath.Join(t.TempDir(), "xuangene"), nil })
	kfNoInstallRecord(t)
	kfStub(t, &kfPackageOwnerLookup, func(goos, absPath string) (string, error) { return "", nil })
	kfStub(t, &buildKind, "")

	cases := []struct{ version, want string }{
		{"dev", "dev"},
		{"1.2.0-rc1", "dev"},
		{"1.1.7-dirty", "dev"},
		{"20261130-abc1234", "dev"},
		{"0.4.37.1-rc1", "dev"},
		{"0.4.37.1-dirty", "dev"},
		{"0.4.37", "release"},
		{"0.4.37.1", "release"},
		{"v0.4.37.1", "release"},
		{"1.1.7", "release"},
		{"v1.1.7", "release"},
	}
	for _, tc := range cases {
		t.Run(tc.version, func(t *testing.T) {
			kfStub(t, &version, tc.version)
			got := kfBinaryInfo()
			if got.Build != tc.want {
				t.Fatalf("build = %q for version %q, want %q", got.Build, tc.version, tc.want)
			}
			if got.InstalledVersion != tc.version {
				t.Fatalf("installed_version = %q, want %q", got.InstalledVersion, tc.version)
			}
		})
	}
}

// TestKfWorkbenchBuildKindFromBuildFlag: the build-time flag wins over the
// version string, in both directions. A local build with a clean version must
// still be dev, and a release with a four-segment version must be release.
func TestKfWorkbenchBuildKindFromBuildFlag(t *testing.T) {
	kfStub(t, &kfExecutablePath, func() (string, error) { return filepath.Join(t.TempDir(), "xuangene"), nil })
	kfNoInstallRecord(t)
	kfStub(t, &kfPackageOwnerLookup, func(goos, absPath string) (string, error) { return "", nil })

	cases := []struct{ buildKind, version, want string }{
		{"release", "0.4.37.1", "release"},
		{"dev", "1.1.7", "dev"},
		{"", "0.4.37.1", "release"},
		{"", "0.4.37.1-rc1", "dev"},
	}
	for _, tc := range cases {
		name := tc.buildKind + "|" + tc.version
		t.Run(name, func(t *testing.T) {
			kfStub(t, &buildKind, tc.buildKind)
			kfStub(t, &version, tc.version)
			if got := kfBinaryInfo().Build; got != tc.want {
				t.Fatalf("build = %q for buildKind=%q version=%q, want %q", got, tc.buildKind, tc.version, tc.want)
			}
		})
	}
}

// TestKfWorkbenchDaemonTimeout 探测卡住 5 秒时 3 秒内返回 unresponsive。
func TestKfWorkbenchDaemonTimeout(t *testing.T) {
	kfStub(t, &kfDaemonProbe, func(profile string) (map[string]any, error) {
		time.Sleep(5 * time.Second)
		return map[string]any{"status": "running"}, nil
	})

	start := time.Now()
	doc, reachable := kfDaemonStatusDoc("")
	elapsed := time.Since(start)

	if reachable {
		t.Fatal("reachable = true, want false on a probe timeout")
	}
	if elapsed >= 4*time.Second {
		t.Fatalf("probe returned after %s, want the 3s hard timeout to win", elapsed)
	}
	if got := doc["status"]; got != "unresponsive" {
		t.Fatalf("status = %v, want unresponsive", got)
	}
	if got := doc["code"]; got != "daemon-timeout" {
		t.Fatalf("code = %v, want daemon-timeout", got)
	}
	if got := doc["ok"]; got != false {
		t.Fatalf("ok = %v, want false", got)
	}
	if _, exists := doc["binary"]; !exists {
		t.Fatal("binary must survive a timeout so the panel can still render")
	}
	if _, exists := doc["autostart"]; !exists {
		t.Fatal("autostart must survive a timeout so the panel can still render")
	}
}

// TestKfWorkbenchStoppedDropsRuntimeKeys 存在性契约：停着的 daemon 不能带着
// 只有运行中才有意义的键（缺失，不是 null）。
func TestKfWorkbenchStoppedDropsRuntimeKeys(t *testing.T) {
	kfStub(t, &kfDaemonProbe, func(profile string) (map[string]any, error) {
		return map[string]any{"status": "stopped"}, nil
	})

	doc, reachable := kfDaemonStatusDoc("")
	if !reachable {
		t.Fatal("reachable = false, want true: answering \"stopped\" is a completed probe")
	}
	if got := doc["ok"]; got != true {
		t.Fatalf("ok = %v, want true", got)
	}
	if got := doc["status"]; got != "stopped" {
		t.Fatalf("status = %v, want stopped", got)
	}
	for _, key := range []string{
		"pid", "started_at", "uptime", "cli_version", "profile",
		"server_url", "agents", "workspaces",
	} {
		if _, exists := doc[key]; exists {
			t.Fatalf("%q must be absent for a stopped daemon, got %v", key, doc[key])
		}
	}
	if _, exists := doc["binary"]; !exists {
		t.Fatal("binary must always be present")
	}
	if _, exists := doc["autostart"]; !exists {
		t.Fatal("autostart must always be present")
	}
}

// TestKfWorkbenchRunningPassthrough 运行中的 daemon 原有键一个不少，且补上
// started_at（RFC3339 UTC）。
func TestKfWorkbenchRunningPassthrough(t *testing.T) {
	health := map[string]any{
		"status":      "running",
		"pid":         float64(1234),
		"uptime":      "1h0m0s",
		"cli_version": "1.1.7",
		"profile":     "",
		"server_url":  "https://example.invalid",
		"agents":      []string{"opencode"},
		"workspaces":  []any{},
	}
	kfStub(t, &kfDaemonProbe, func(profile string) (map[string]any, error) { return health, nil })

	doc, reachable := kfDaemonStatusDoc("")
	if !reachable {
		t.Fatal("reachable = false, want true")
	}
	for key, want := range health {
		if doc[key] == nil && want != nil {
			t.Fatalf("%q missing from the passthrough doc", key)
		}
	}
	if got := doc["ok"]; got != true {
		t.Fatalf("ok = %v, want true", got)
	}
	startedAt, ok := doc["started_at"].(string)
	if !ok {
		t.Fatal("started_at must be present for a running daemon")
	}
	parsed, err := time.Parse(time.RFC3339, startedAt)
	if err != nil {
		t.Fatalf("started_at = %q, want RFC3339: %v", startedAt, err)
	}
	if d := time.Since(parsed); d < 59*time.Minute || d > 61*time.Minute {
		t.Fatalf("started_at = %s, want about one hour ago (uptime 1h0m0s)", startedAt)
	}
}

// TestKfWorkbenchProbeErrorIsReported 非超时的探测错误不能报成 unresponsive。
func TestKfWorkbenchProbeErrorIsReported(t *testing.T) {
	kfStub(t, &kfDaemonProbe, func(profile string) (map[string]any, error) {
		return nil, errors.New("daemon health is not JSON")
	})

	doc, reachable := kfDaemonStatusDoc("")
	if reachable {
		t.Fatal("reachable = true, want false")
	}
	if got := doc["status"]; got != "unknown" {
		t.Fatalf("status = %v, want unknown", got)
	}
	if got := doc["code"]; got != "daemon-probe-failed" {
		t.Fatalf("code = %v, want daemon-probe-failed", got)
	}
}
