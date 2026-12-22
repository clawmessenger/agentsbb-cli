package daemon

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

const kfTestPlist = `<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
<key>CFBundleIdentifier</key><string>com.quukk.superwagie</string>
<key>CFBundleShortVersionString</key><string>2.7.175</string>
</dict></plist>`

// newDetectTestEnv returns an environment where nothing is installed and every
// reader is a fake. Individual tests override just the signals they exercise.
func newDetectTestEnv(goos string) DetectEnv {
	return DetectEnv{
		GOOS:                 goos,
		Home:                 "/home/tester",
		LocalAppData:         filepath.Join(string(filepath.Separator)+"local", "appdata"),
		Getenv:               func(string) string { return "" },
		Stat:                 func(string) (bool, error) { return false, nil },
		ReadUninstallEntry:   func(string) (UninstallEntry, bool) { return UninstallEntry{}, false },
		ListUninstallEntries: func() ([]UninstallEntry, error) { return nil, nil },
		ReadExeVersion:       func(string) (string, bool) { return "", false },
		Mdfind:               func(string) ([]string, error) { return nil, nil },
		ReadFile:             func(string) ([]byte, error) { return nil, errors.New("missing") },
	}
}

func TestDetectInstall_Windows_RegistryHit(t *testing.T) {
	env := newDetectTestEnv("windows")
	env.ListUninstallEntries = func() ([]UninstallEntry, error) {
		return []UninstallEntry{{DisplayName: kfDesktopDisplayName, DisplayVersion: "2.7.175"}}, nil
	}

	got := detectInstall(env)
	if !got.Installed || got.Source != "registry" {
		t.Fatalf("registry hit must mark installed via registry, got %+v", got)
	}
	if got.Version == nil || *got.Version != "2.7.175" {
		t.Fatalf("version must come from DisplayVersion, got %v", got.Version)
	}
}

func TestDetectInstall_Windows_GUIDHitIgnoresDisplayNameFormat(t *testing.T) {
	// Primary signal: the deterministic appId-derived GUID. A renamed
	// DisplayName (or a changed "<productName> <version>" format) must not
	// break detection while the key path is unchanged.
	env := newDetectTestEnv("windows")
	env.ReadUninstallEntry = func(name string) (UninstallEntry, bool) {
		if name != kfDesktopUninstallGUID {
			t.Fatalf("must read the uninstall GUID %q, got %q", kfDesktopUninstallGUID, name)
		}
		return UninstallEntry{DisplayName: "Renamed Product 2.7.176", DisplayVersion: "2.7.176"}, true
	}
	env.ListUninstallEntries = func() ([]UninstallEntry, error) {
		t.Fatal("enumeration must not run when the GUID key hits")
		return nil, nil
	}

	got := detectInstall(env)
	if !got.Installed || got.Source != "registry" {
		t.Fatalf("GUID hit must mark installed via registry, got %+v", got)
	}
	if got.Version == nil || *got.Version != "2.7.176" {
		t.Fatalf("version must come from DisplayVersion, got %v", got.Version)
	}
}

func TestDetectInstall_Windows_GUIDMissFallsBackToDisplayName(t *testing.T) {
	// GUID misses after an appId change; the DisplayName prefix keeps working.
	env := newDetectTestEnv("windows")
	env.ListUninstallEntries = func() ([]UninstallEntry, error) {
		return []UninstallEntry{{DisplayName: kfDesktopDisplayName + " 2.7.176", DisplayVersion: "2.7.176"}}, nil
	}

	got := detectInstall(env)
	if !got.Installed || got.Source != "registry" {
		t.Fatalf("DisplayName fallback must mark installed via registry, got %+v", got)
	}
	if got.Version == nil || *got.Version != "2.7.176" {
		t.Fatalf("version must come from DisplayVersion, got %v", got.Version)
	}
}

func TestDetectInstall_Windows_GUIDAndDisplayNameBothMiss(t *testing.T) {
	env := newDetectTestEnv("windows")
	env.ListUninstallEntries = func() ([]UninstallEntry, error) {
		return []UninstallEntry{{DisplayName: "Some Other App", DisplayVersion: "9.9.9"}}, nil
	}

	got := detectInstall(env)
	if got.Installed || got.Source != "none" {
		t.Fatalf("GUID miss + non-matching enumeration must be not installed, got %+v", got)
	}
}

func TestDetectInstall_Windows_RegistryDisplayNameWithVersionSuffix(t *testing.T) {
	// Newer installers write "犇马 <version>" as DisplayName; an exact match
	// misses it and the app then looks uninstalled whenever it is not running.
	env := newDetectTestEnv("windows")
	env.ListUninstallEntries = func() ([]UninstallEntry, error) {
		return []UninstallEntry{{DisplayName: kfDesktopDisplayName + " 2.7.176", DisplayVersion: "2.7.176"}}, nil
	}

	got := detectInstall(env)
	if !got.Installed || got.Source != "registry" {
		t.Fatalf("version-suffixed DisplayName must mark installed via registry, got %+v", got)
	}
	if got.Version == nil || *got.Version != "2.7.176" {
		t.Fatalf("version must come from DisplayVersion, got %v", got.Version)
	}
}

func TestDetectInstall_Windows_RegistryHitWithoutVersionFallsBackToExe(t *testing.T) {
	env := newDetectTestEnv("windows")
	env.ListUninstallEntries = func() ([]UninstallEntry, error) {
		return []UninstallEntry{{DisplayName: kfDesktopDisplayName}}, nil
	}
	env.Stat = func(p string) (bool, error) { return filepath.Base(p) == kfDesktopExeName, nil }
	env.ReadExeVersion = func(string) (string, bool) { return "2.7.200", true }

	got := detectInstall(env)
	if !got.Installed || got.Source != "registry" {
		t.Fatalf("registry hit must stay installed, got %+v", got)
	}
	if got.Version == nil || *got.Version != "2.7.200" {
		t.Fatalf("version must fall back to the exe, got %v", got.Version)
	}
}

func TestDetectInstall_Windows_InstallDirOnly(t *testing.T) {
	env := newDetectTestEnv("windows")
	env.Stat = func(p string) (bool, error) { return filepath.Base(p) == kfDesktopLegacyExeName, nil }
	env.ReadExeVersion = func(string) (string, bool) { return "2.6.1", true }

	got := detectInstall(env)
	if !got.Installed || got.Source != "install_dir" {
		t.Fatalf("exe in the default dir must mark installed via install_dir, got %+v", got)
	}
	if got.Version == nil || *got.Version != "2.6.1" {
		t.Fatalf("version must come from the exe, got %v", got.Version)
	}
}

func TestDetectInstall_Windows_VersionUnreadableIsStillInstalled(t *testing.T) {
	env := newDetectTestEnv("windows")
	env.Stat = func(p string) (bool, error) { return filepath.Base(p) == kfDesktopExeName, nil }

	got := detectInstall(env)
	if !got.Installed {
		t.Fatalf("an unreadable version must not flip the verdict, got %+v", got)
	}
	if got.Version != nil {
		t.Fatalf("version must stay nil when unreadable, got %v", *got.Version)
	}
}

func TestDetectInstall_Windows_OtherUninstallEntryIsIgnored(t *testing.T) {
	env := newDetectTestEnv("windows")
	env.ListUninstallEntries = func() ([]UninstallEntry, error) {
		return []UninstallEntry{{DisplayName: "Some Other App", DisplayVersion: "9.9.9"}}, nil
	}

	got := detectInstall(env)
	if got.Installed || got.Source != "none" {
		t.Fatalf("only DisplayName=%s counts, got %+v", kfDesktopDisplayName, got)
	}
}

func TestDetectInstall_Windows_Nothing(t *testing.T) {
	got := detectInstall(newDetectTestEnv("windows"))
	if got.Installed || got.Source != "none" {
		t.Fatalf("nothing found must be not installed, got %+v", got)
	}
}

func TestDetectInstall_Darwin_MdfindHit(t *testing.T) {
	env := newDetectTestEnv("darwin")
	env.Mdfind = func(query string) ([]string, error) {
		if !strings.Contains(query, kfDesktopBundleID) {
			t.Fatalf("mdfind must query the bundle id, got %q", query)
		}
		return []string{"/Applications/犇马.app"}, nil
	}
	env.ReadFile = func(p string) ([]byte, error) {
		if !strings.HasSuffix(filepath.ToSlash(p), "犇马.app/Contents/Info.plist") {
			t.Fatalf("plist path: %s", p)
		}
		return []byte(kfTestPlist), nil
	}

	got := detectInstall(env)
	if !got.Installed || got.Source != "mdfind" {
		t.Fatalf("mdfind hit must mark installed via mdfind, got %+v", got)
	}
	if got.Version == nil || *got.Version != "2.7.175" {
		t.Fatalf("version must come from Info.plist, got %v", got.Version)
	}
}

func TestDetectInstall_Darwin_MdfindEmptyFallsBackToBundlePath(t *testing.T) {
	// Spotlight disabled: mdfind returns nothing, the fixed path still proves it.
	env := newDetectTestEnv("darwin")
	env.Stat = func(p string) (bool, error) {
		return filepath.ToSlash(p) == "/Applications/犇马.app", nil
	}
	env.ReadFile = func(string) ([]byte, error) { return []byte(kfTestPlist), nil }

	got := detectInstall(env)
	if !got.Installed || got.Source != "bundle" {
		t.Fatalf("bundle path must be the fallback signal, got %+v", got)
	}
	if got.Version == nil || *got.Version != "2.7.175" {
		t.Fatalf("version must come from Info.plist, got %v", got.Version)
	}
}

func TestDetectInstall_Darwin_UnreadablePlistIsStillInstalled(t *testing.T) {
	env := newDetectTestEnv("darwin")
	env.Mdfind = func(string) ([]string, error) {
		return []string{"/Applications/犇马.app"}, nil
	}

	got := detectInstall(env)
	if !got.Installed {
		t.Fatalf("unreadable version must not flip the verdict, got %+v", got)
	}
	if got.Version != nil {
		t.Fatalf("version must stay nil, got %v", *got.Version)
	}
}

func TestDetectInstall_Darwin_Nothing(t *testing.T) {
	got := detectInstall(newDetectTestEnv("darwin"))
	if got.Installed || got.Source != "none" {
		t.Fatalf("nothing found must be not installed, got %+v", got)
	}
}

func TestDetectInstall_LinuxIsAlwaysNotInstalled(t *testing.T) {
	env := newDetectTestEnv("linux")
	// Even if the injected readers claim a hit, linux must not report the app:
	// it does not ship there.
	env.Stat = func(string) (bool, error) { return true, nil }
	env.Mdfind = func(string) ([]string, error) { return []string{"/opt/犇马.app"}, nil }

	got := detectInstall(env)
	if got.Installed || got.Source != "none" {
		t.Fatalf("linux must stay not installed, got %+v", got)
	}
}

func TestProbeRuntime_Desktop(t *testing.T) {
	var requested string
	got := probeRuntime(60001, func(u string) ([]byte, error) {
		requested = u
		return []byte(`{"openchamberVersion":"2.7.175","runtime":"desktop","pid":12345}`), nil
	})
	if requested != "http://127.0.0.1:60001/api/system/info" {
		t.Fatalf("probe URL: %s", requested)
	}
	if !got.Running {
		t.Fatal("runtime=desktop must be running")
	}
	if got.Version == nil || *got.Version != "2.7.175" {
		t.Fatalf("version: %v", got.Version)
	}
	if got.PID == nil || *got.PID != 12345 {
		t.Fatalf("pid: %v", got.PID)
	}
}

func TestProbeRuntime_OtherAppOnThePortIsNotRunning(t *testing.T) {
	got := probeRuntime(60001, func(string) ([]byte, error) {
		return []byte(`{"openchamberVersion":"1.0.0","runtime":"web","pid":7}`), nil
	})
	if got.Running {
		t.Fatalf("runtime=%q must not be treated as 犇马, got %+v", "web", got)
	}
}

func TestProbeRuntime_Failures(t *testing.T) {
	cases := map[string]func(string) ([]byte, error){
		"dial error":   func(string) ([]byte, error) { return nil, errors.New("connection refused") },
		"invalid json": func(string) ([]byte, error) { return []byte("not json"), nil },
	}
	for name, httpGet := range cases {
		if got := probeRuntime(60001, httpGet); got.Running {
			t.Fatalf("%s must be not running, got %+v", name, got)
		}
	}
	if got := probeRuntime(0, func(string) ([]byte, error) { return nil, nil }); got.Running {
		t.Fatalf("port 0 must be not running, got %+v", got)
	}
}

func TestReadDesktopPort(t *testing.T) {
	noEnv := func(string) string { return "" }
	readOK := func(p string) ([]byte, error) {
		if !strings.HasSuffix(filepath.ToSlash(p), ".config/openchamber/settings.json") {
			t.Fatalf("settings path: %s", p)
		}
		return []byte(`{"desktopLocalPort":60001}`), nil
	}
	if got := readDesktopPort("/home/tester", readOK, noEnv); got != 60001 {
		t.Fatalf("port: got %d want 60001", got)
	}

	missing := func(string) ([]byte, error) { return nil, errors.New("no file") }
	// Missing settings yields 0; the caller then probes kfDesktopDefaultPort as
	// its second step (cold start: the app is up before settings.json exists).
	if got := readDesktopPort("/home/tester", missing, noEnv); got != 0 {
		t.Fatalf("missing settings must yield 0, got %d", got)
	}

	malformed := func(string) ([]byte, error) { return []byte("{"), nil }
	if got := readDesktopPort("/home/tester", malformed, noEnv); got != 0 {
		t.Fatalf("malformed settings must yield 0, got %d", got)
	}

	outOfRange := func(string) ([]byte, error) { return []byte(`{"desktopLocalPort":70000}`), nil }
	if got := readDesktopPort("/home/tester", outOfRange, noEnv); got != 0 {
		t.Fatalf("out-of-range port must yield 0, got %d", got)
	}
	if got := readDesktopPort("", readOK, noEnv); got != 0 {
		t.Fatalf("empty home must yield 0, got %d", got)
	}
}

func TestReadDesktopPort_DataDirOverride(t *testing.T) {
	// The desktop app joins OPENCHAMBER_DATA_DIR directly with settings.json
	// (early-startup.mjs), so an absolute override must not gain an extra
	// "openchamber" segment.
	dataDir, err := filepath.Abs("openchamber-data")
	if err != nil {
		t.Fatalf("abs data dir: %v", err)
	}
	expectDataDir := func(p string) ([]byte, error) {
		if p != filepath.Join(dataDir, "settings.json") {
			t.Fatalf("override must be <dir>/settings.json, got %s", p)
		}
		return []byte(`{"desktopLocalPort":60002}`), nil
	}
	getDataDir := func(key string) string {
		if key != "OPENCHAMBER_DATA_DIR" {
			t.Fatalf("unexpected env key %q", key)
		}
		return dataDir
	}
	if got := readDesktopPort("/home/tester", expectDataDir, getDataDir); got != 60002 {
		t.Fatalf("absolute override port: got %d want 60002", got)
	}

	// A relative override is ignored: the desktop app and the daemon would
	// resolve it against different working directories, so following it would
	// silently watch the wrong file.
	expectFallback := func(p string) ([]byte, error) {
		if !strings.HasSuffix(filepath.ToSlash(p), ".config/openchamber/settings.json") {
			t.Fatalf("relative override must fall back to home settings, got %s", p)
		}
		return []byte(`{"desktopLocalPort":60003}`), nil
	}
	for name, value := range map[string]string{
		"relative path":   "relative/data",
		"empty string":    "",
		"whitespace only": "   ",
	} {
		t.Run(name, func(t *testing.T) {
			if got := readDesktopPort("/home/tester", expectFallback, func(string) string { return value }); got != 60003 {
				t.Fatalf("value %q must fall back to home settings, got %d", value, got)
			}
		})
	}
}
