package daemon

import (
	"encoding/json"
	"fmt"
	"path"
	"path/filepath"
	"strings"
)

// Desktop-agent detection (犇马 / SuperWagie first) is a pure function of an
// injected environment so every signal is testable without touching a real
// registry, Spotlight or filesystem. Platform files only fill DetectEnv.
//
// Contract: docs/design/2026-12-11-智能体分cli与desktop-设计与实施.md §3.
// Detection is install-state only; running state comes from probeRuntime.
const (
	// kfDesktopUninstallGUID is the HKCU uninstall subkey name the installer
	// writes. It is a deterministic uuidv5 derived from the installer's appId:
	// changing the appId changes this key, so that is an external contract —
	// notify the desktop-app side before changing it. Reading it directly is
	// the primary install signal; DisplayName matching is the fallback.
	kfDesktopUninstallGUID = "cfeda800-f74e-5423-a4aa-fc231cd65056"

	// Windows: uninstall entry DisplayName and the executable names the
	// installer has used. DisplayName is the fallback signal (it survives an
	// appId change, while the GUID survives a DisplayName format change).
	// Newer installers append the version ("犇马 2.7.176"), so match the name
	// plus an optional " <version>" suffix rather than the exact string.
	kfDesktopDisplayName    = "犇马"
	kfDesktopExeName        = "犇马.exe"
	kfDesktopLegacyExeName  = "SuperWagie.exe"
	kfDesktopInstallDirName = "SuperWagie"
	// macOS: bundle id is the stable identity; mdfind needs it as a query, and
	// the bundle also has a fixed default location.
	kfDesktopBundleID        = "com.quukk.superwagie"
	kfDesktopBundleName      = "犇马.app"
	kfDesktopPlistVersionKey = "CFBundleShortVersionString"
)

// UninstallEntry is one HKCU uninstall-registry entry, reduced to what we use.
type UninstallEntry struct {
	DisplayName     string
	DisplayVersion  string
	InstallLocation string
}

// DetectEnv carries every side effect detection needs. Tests fill it with fakes;
// defaultDetectEnv (per-platform file) fills it with the real readers.
type DetectEnv struct {
	GOOS         string
	Home         string
	LocalAppData string
	// Getenv reads the process environment. Injected so the settings-path
	// override (OPENCHAMBER_DATA_DIR) is unit-testable, not os.Getenv buried in
	// readDesktopPort.
	Getenv func(string) string
	Stat   func(string) (bool, error)
	// ReadUninstallEntry reads one HKCU uninstall subkey by exact name (the
	// deterministic appId-derived GUID). false = key absent/unreadable, which
	// is not "not installed": callers fall through to enumeration.
	ReadUninstallEntry func(name string) (UninstallEntry, bool)
	// ListUninstallEntries enumerates HKCU\...\Uninstall. Returning an error
	// means "unknown", not "not installed" — callers fall through to the
	// directory check either way.
	ListUninstallEntries func() ([]UninstallEntry, error)
	// ReadExeVersion reads a Windows PE FileVersion. false = unreadable.
	ReadExeVersion func(string) (string, bool)
	// Mdfind runs a Spotlight query. Empty result is normal when Spotlight is
	// disabled, which is why the bundle path is still checked.
	Mdfind   func(string) ([]string, error)
	ReadFile func(string) ([]byte, error)
}

// InstallResult is the install half of the observation.
type InstallResult struct {
	Installed bool
	// Version is nil when installed but the version could not be read. That is
	// NOT "not installed" (spec §3.1): the UI shows 「版本未知」.
	Version *string
	// Source is one of registry|install_dir|mdfind|bundle|none.
	Source string
}

// RuntimeResult is the running half of the observation.
type RuntimeResult struct {
	Running bool
	Version *string
	PID     *int
}

// detectInstall decides whether the desktop app is installed on this machine.
func detectInstall(env DetectEnv) InstallResult {
	switch env.GOOS {
	case "windows":
		return detectInstallWindows(env)
	case "darwin":
		return detectInstallDarwin(env)
	default:
		// linux: not implemented — a false negative is cheaper than a wrong
		// positive for an app that does not ship there.
		return InstallResult{Source: "none"}
	}
}

// kfDesktopDisplayNameMatches accepts the plain name and the version-suffixed
// form newer installers write ("犇马 2.7.176").
func kfDesktopDisplayNameMatches(name string) bool {
	return name == kfDesktopDisplayName || strings.HasPrefix(name, kfDesktopDisplayName+" ")
}

func detectInstallWindows(env DetectEnv) InstallResult {
	// Primary: read the appId-derived uninstall GUID directly. It survives any
	// DisplayName format change (npm/electron-builder updates, custom name).
	if env.ReadUninstallEntry != nil {
		if entry, ok := env.ReadUninstallEntry(kfDesktopUninstallGUID); ok {
			return registryInstallResult(env, entry)
		}
	}
	// Fallback: enumerate and match the DisplayName prefix. This survives an
	// appId change, which moves the GUID; both changing at once is the only
	// way detection goes blind.
	if env.ListUninstallEntries != nil {
		if entries, err := env.ListUninstallEntries(); err == nil {
			for _, entry := range entries {
				if !kfDesktopDisplayNameMatches(entry.DisplayName) {
					continue
				}
				return registryInstallResult(env, entry)
			}
		}
	}
	// Directory check is corroboration only: the app can be installed on a
	// drive other than LOCALAPPDATA's (measured: app on D:, LOCALAPPDATA on
	// C:), so a miss here is not proof of uninstall.
	if exe := installedExe(env, desktopInstallDir(env)); exe != "" {
		return InstallResult{Installed: true, Version: exeVersionAt(env, exe), Source: "install_dir"}
	}
	return InstallResult{Source: "none"}
}

// registryInstallResult derives the version for an uninstall-registry hit.
// InstallLocation is empty on the real installer (measured), so DisplayVersion
// is what actually provides the version; exeVersion only covers its absence.
func registryInstallResult(env DetectEnv, entry UninstallEntry) InstallResult {
	version := exeVersion(env, entry.InstallLocation)
	if v := strings.TrimSpace(entry.DisplayVersion); v != "" {
		version = &v
	}
	return InstallResult{Installed: true, Version: version, Source: "registry"}
}

func detectInstallDarwin(env DetectEnv) InstallResult {
	if env.Mdfind != nil {
		if hits, err := env.Mdfind(`kMDItemCFBundleIdentifier == '` + kfDesktopBundleID + `'`); err == nil {
			for _, hit := range hits {
				if strings.TrimSpace(hit) == "" {
					continue
				}
				return InstallResult{Installed: true, Version: plistVersion(env, hit), Source: "mdfind"}
			}
		}
	}
	for _, app := range desktopBundleCandidates(env) {
		if ok, _ := env.Stat(app); ok {
			return InstallResult{Installed: true, Version: plistVersion(env, app), Source: "bundle"}
		}
	}
	return InstallResult{Source: "none"}
}

// probeRuntime asks the local desktop app whether it is up. httpGet is injected
// so the caller owns the 1s timeout (spec §3.2).
func probeRuntime(port int, httpGet func(string) ([]byte, error)) RuntimeResult {
	if port <= 0 || httpGet == nil {
		return RuntimeResult{}
	}
	raw, err := httpGet(fmt.Sprintf("http://127.0.0.1:%d/api/system/info", port))
	if err != nil {
		return RuntimeResult{}
	}
	var info struct {
		OpenChamberVersion string `json:"openchamberVersion"`
		Runtime            string `json:"runtime"`
		PID                int    `json:"pid"`
	}
	if err := json.Unmarshal(raw, &info); err != nil {
		return RuntimeResult{}
	}
	// Some other app can own the port; only "desktop" proves 犇马 answered.
	if info.Runtime != "desktop" {
		return RuntimeResult{}
	}
	result := RuntimeResult{Running: true}
	if v := strings.TrimSpace(info.OpenChamberVersion); v != "" {
		result.Version = &v
	}
	if info.PID > 0 {
		pid := info.PID
		result.PID = &pid
	}
	return result
}

// readDesktopPort reads desktopLocalPort from the desktop app's settings file.
// A port is NOT a login signal: no token, just where to knock (spec §3.3).
//
// The settings path follows the desktop app's own data-dir override:
// OPENCHAMBER_DATA_DIR, when set to an absolute path, replaces the default
// ~/.config/openchamber directory (no extra "openchamber" segment). A relative
// value is ignored: the desktop app does not resolve it and we must not resolve
// it to a different directory than the app does. Empty/whitespace = not set.
func readDesktopPort(home string, readFile func(string) ([]byte, error), getenv func(string) string) int {
	if readFile == nil {
		return 0
	}
	settingsPath := desktopSettingsPath(home, getenv)
	if settingsPath == "" {
		return 0
	}
	raw, err := readFile(settingsPath)
	if err != nil {
		return 0
	}
	var settings struct {
		DesktopLocalPort int `json:"desktopLocalPort"`
	}
	if err := json.Unmarshal(raw, &settings); err != nil {
		return 0
	}
	if settings.DesktopLocalPort <= 0 || settings.DesktopLocalPort > 65535 {
		return 0
	}
	return settings.DesktopLocalPort
}

func desktopSettingsPath(home string, getenv func(string) string) string {
	if getenv != nil {
		if dir := strings.TrimSpace(getenv("OPENCHAMBER_DATA_DIR")); dir != "" && filepath.IsAbs(dir) {
			return filepath.Join(dir, "settings.json")
		}
	}
	if home == "" {
		return ""
	}
	return filepath.Join(home, ".config", "openchamber", "settings.json")
}

// desktopInstallDir is the default install dir only. Measured locally: the
// app was installed on D: while LOCALAPPDATA is on C:, so this path did not
// exist — treat a hit as corroboration, never as proof of "installed".
func desktopInstallDir(env DetectEnv) string {
	if env.LocalAppData == "" {
		return ""
	}
	return filepath.Join(env.LocalAppData, "Programs", kfDesktopInstallDirName)
}

func installedExe(env DetectEnv, dir string) string {
	if dir == "" {
		return ""
	}
	for _, name := range []string{kfDesktopExeName, kfDesktopLegacyExeName} {
		candidate := filepath.Join(dir, name)
		if ok, _ := env.Stat(candidate); ok {
			return candidate
		}
	}
	return ""
}

// exeVersion is a fallback for a missing DisplayVersion. The installer's
// InstallLocation value is empty on real machines, so this normally resolves
// to the LOCALAPPDATA default dir (which also misses when installed on another
// drive) — it is never the primary version source.
func exeVersion(env DetectEnv, installLocation string) *string {
	dir := strings.TrimSpace(installLocation)
	if dir == "" {
		dir = desktopInstallDir(env)
	}
	if exe := installedExe(env, dir); exe != "" {
		return exeVersionAt(env, exe)
	}
	return nil
}

func exeVersionAt(env DetectEnv, exePath string) *string {
	if env.ReadExeVersion == nil {
		return nil
	}
	v, ok := env.ReadExeVersion(exePath)
	v = strings.TrimSpace(v)
	if !ok || v == "" {
		return nil
	}
	return &v
}

func desktopBundleCandidates(env DetectEnv) []string {
	// macOS absolute paths, joined with path (not filepath) so the same values
	// come out when the unit tests run on a non-darwin host.
	candidates := []string{path.Join("/Applications", kfDesktopBundleName)}
	if env.Home != "" {
		candidates = append(candidates, path.Join(env.Home, "Applications", kfDesktopBundleName))
	}
	return candidates
}

// plistVersion extracts CFBundleShortVersionString from an Info.plist. The file
// is a plain XML property list; a full plist parser is not worth a dependency
// for one string.
func plistVersion(env DetectEnv, appPath string) *string {
	if env.ReadFile == nil {
		return nil
	}
	raw, err := env.ReadFile(path.Join(appPath, "Contents", "Info.plist"))
	if err != nil {
		return nil
	}
	text := string(raw)
	key := "<key>" + kfDesktopPlistVersionKey + "</key>"
	idx := strings.Index(text, key)
	if idx < 0 {
		return nil
	}
	rest := text[idx+len(key):]
	start := strings.Index(rest, "<string>")
	if start < 0 {
		return nil
	}
	rest = rest[start+len("<string>"):]
	end := strings.Index(rest, "</string>")
	if end < 0 {
		return nil
	}
	value := strings.TrimSpace(rest[:end])
	if value == "" {
		return nil
	}
	return &value
}
