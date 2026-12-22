// Package install keeps the single-file agentsbb binary installed in a
// per-user location, manages the user PATH and performs the one-time takeover
// from a legacy clawmessenger install. Mirrors packages/agentsbb-cli/src/install.ts.
package install

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/daemon"
	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/state"
)

const (
	TakeoverMarker = ".took-over-legacy-install.json"
	rcPathLine     = `export PATH="$HOME/.local/bin:$PATH"`
)

type InstallPaths struct {
	Dir    string
	Exe    string
	Target string
}

// PathsFor returns the per-user install directory and executable path.
func PathsFor(platform, homedir, localAppData string) InstallPaths {
	if platform == "windows" || platform == "win32" {
		base := localAppData
		if base == "" {
			base = filepath.Join(homedir, "AppData", "Local")
		}
		dir := filepath.Join(base, "agentsbb")
		return InstallPaths{Dir: dir, Exe: "agentsbb.exe", Target: filepath.Join(dir, "agentsbb.exe")}
	}
	dir := filepath.Join(homedir, ".local", "bin")
	return InstallPaths{Dir: dir, Exe: "agentsbb", Target: filepath.Join(dir, "agentsbb")}
}

// LegacyPathsFor returns the pre-rebrand install locations. They are only
// recognised by takeover and never written to.
func LegacyPathsFor(platform, homedir, localAppData string) InstallPaths {
	if platform == "windows" || platform == "win32" {
		base := localAppData
		if base == "" {
			base = filepath.Join(homedir, "AppData", "Local")
		}
		dir := filepath.Join(base, "clawmessenger")
		return InstallPaths{Dir: dir, Exe: "clawmessenger.exe", Target: filepath.Join(dir, "clawmessenger.exe")}
	}
	dir := filepath.Join(homedir, ".local", "bin")
	return InstallPaths{Dir: dir, Exe: "clawmessenger", Target: filepath.Join(dir, "clawmessenger")}
}

func IsLegacyExeName(execPath, platform string) bool {
	if execPath == "" {
		return false
	}
	base := filepath.Base(execPath)
	if platform == "windows" || platform == "win32" {
		lower := strings.ToLower(base)
		return lower == "clawmessenger" || lower == "clawmessenger.exe"
	}
	return base == "clawmessenger" || base == "clawmessenger.exe"
}

// UpgradeTargetPath returns the executable an in-place update should replace.
// For the Go single-file binary that is the running executable itself.
func UpgradeTargetPath(platform, execPath, homedir, localAppData string) string {
	if execPath != "" {
		return execPath
	}
	return PathsFor(platform, homedir, localAppData).Target
}

func SamePath(a, b, platform string) bool {
	ra, errA := filepath.Abs(a)
	rb, errB := filepath.Abs(b)
	if errA != nil {
		ra = a
	}
	if errB != nil {
		rb = b
	}
	if platform == "windows" || platform == "win32" {
		return strings.EqualFold(ra, rb)
	}
	return ra == rb
}

var regPathPattern = regexp.MustCompile(`(?i)Path\s+REG_(?:EXPAND_)?SZ\s+([^\r\n]*)`)

// ParseRegPathQuery extracts the Path value from reg query output.
func ParseRegPathQuery(stdout string) string {
	match := regPathPattern.FindStringSubmatch(stdout)
	if match == nil {
		return ""
	}
	value := strings.TrimSpace(match[1])
	if value == "" || strings.HasPrefix(value, "(") {
		return ""
	}
	return value
}

// NextPathValue appends entry to a separated PATH value unless already present.
func NextPathValue(current, entry, platform string) string {
	sep := ":"
	norm := func(s string) string { return strings.TrimSpace(s) }
	if platform == "windows" || platform == "win32" {
		sep = ";"
		norm = func(s string) string { return strings.ToLower(strings.TrimSpace(s)) }
	}
	segments := make([]string, 0)
	for _, segment := range strings.Split(current, sep) {
		segment = strings.TrimSpace(segment)
		if segment != "" {
			segments = append(segments, segment)
		}
	}
	for _, segment := range segments {
		if norm(segment) == norm(entry) {
			return current
		}
	}
	if len(segments) == 0 {
		return entry
	}
	return strings.Join(segments, sep) + sep + entry
}

type InstallResult struct {
	Copied    bool
	PathAdded bool
	Dir       string
	Target    string
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

func writeLegacyCompatEntry(platform string, paths InstallPaths, execPath string) {
	defer func() { _ = recover() }()
	if platform == "windows" || platform == "win32" {
		compat := filepath.Join(paths.Dir, "clawmessenger.exe")
		if SamePath(execPath, compat, "win32") {
			return
		}
		if selfInfo, err := os.Stat(execPath); err == nil {
			if compatInfo, err := os.Stat(compat); err == nil && compatInfo.Size() == selfInfo.Size() {
				return
			}
		}
		tmp := fmt.Sprintf("%s.tmp-%d", compat, os.Getpid())
		if err := copyFile(execPath, tmp); err == nil {
			if err := os.Rename(tmp, compat); err != nil {
				_ = copyFile(execPath, compat)
			}
		}
		_ = os.Remove(tmp)
		return
	}
	compat := filepath.Join(paths.Dir, "clawmessenger")
	if SamePath(execPath, compat, platform) {
		return
	}
	target := strings.ReplaceAll(paths.Target, `"`, `\"`)
	shim := "#!/bin/sh\n# Deprecated alias kept during the ClawMessenger → AgentsBB rename.\nexec \"" + target + "\" \"$@\"\n"
	if existing, err := os.ReadFile(compat); err == nil && string(existing) == shim {
		return
	}
	_ = os.WriteFile(compat, []byte(shim), 0o755)
}

func ensureWindowsPath(dir string) bool {
	query := exec.Command("reg", "query", `HKCU\Environment`, "/v", "Path")
	output, err := query.Output()
	current := ""
	if err == nil {
		current = ParseRegPathQuery(string(output))
	}
	literal := dir
	if os.Getenv("LOCALAPPDATA") != "" {
		literal = `%LOCALAPPDATA%\agentsbb`
	}
	next := NextPathValue(current, literal, "win32")
	if next == current {
		return false
	}
	add := exec.Command("reg", "add", `HKCU\Environment`, "/v", "Path", "/t", "REG_EXPAND_SZ", "/d", next, "/f")
	return add.Run() == nil
}

func ensureUnixPath(dir string) bool {
	for _, entry := range filepath.SplitList(os.Getenv("PATH")) {
		if entry == dir {
			return false
		}
	}
	home, _ := os.UserHomeDir()
	changed := false
	for _, name := range []string{".bashrc", ".zshrc"} {
		rcPath := filepath.Join(home, name)
		data, err := os.ReadFile(rcPath)
		if err == nil {
			if strings.Contains(string(data), ".local/bin") {
				continue
			}
			content := strings.TrimRight(string(data), " \t\r\n") + "\n" + rcPathLine + "\n"
			if os.WriteFile(rcPath, []byte(content), 0o644) == nil {
				changed = true
			}
			continue
		}
		if name == ".bashrc" {
			if os.WriteFile(rcPath, []byte(rcPathLine+"\n"), 0o644) == nil {
				changed = true
			}
		}
	}
	return changed
}

// EnsureInstalled copies the running binary to the per-user install location
// when needed, maintains the legacy command alias and ensures the install
// directory is on the user's PATH. It is best-effort and never blocks the CLI.
func EnsureInstalled() *InstallResult {
	if strings.TrimSpace(os.Getenv("AGENTSBB_DISABLE_SELF_INSTALL")) != "" {
		return nil
	}
	execPath, err := os.Executable()
	if err != nil || execPath == "" {
		return nil
	}
	platform := runtime.GOOS
	home, _ := os.UserHomeDir()
	paths := PathsFor(platform, home, os.Getenv("LOCALAPPDATA"))
	if err := os.MkdirAll(paths.Dir, 0o755); err != nil {
		return nil
	}
	copied := false
	if !SamePath(execPath, paths.Target, platform) {
		tmp := fmt.Sprintf("%s.tmp-%d", paths.Target, os.Getpid())
		err := copyFile(execPath, tmp)
		if err == nil {
			if renameErr := os.Rename(tmp, paths.Target); renameErr != nil {
				if fallbackErr := copyFile(execPath, paths.Target); fallbackErr == nil {
					copied = true
				} else {
					fmt.Fprintf(os.Stderr, "agentsbb: could not self-install to %s: %v\n", paths.Target, fallbackErr)
				}
			} else {
				copied = true
			}
		} else {
			fmt.Fprintf(os.Stderr, "agentsbb: could not self-install to %s: %v\n", paths.Target, err)
		}
		_ = os.Remove(tmp)
	}
	writeLegacyCompatEntry(platform, paths, execPath)
	pathAdded := false
	if platform == "windows" {
		pathAdded = ensureWindowsPath(paths.Dir)
	} else {
		pathAdded = ensureUnixPath(paths.Dir)
	}
	return &InstallResult{Copied: copied, PathAdded: pathAdded, Dir: paths.Dir, Target: paths.Target}
}

type TakeOverResult struct {
	TakenOver bool
	Reason    string
	Target    string
	Removed   []string
}

func removeLegacyAutostart(home string) []string {
	removed := make([]string, 0)
	switch runtime.GOOS {
	case "windows":
		for _, task := range []string{"ClawMessenger Agents", "clawmessenger-watchdog"} {
			if exec.Command("schtasks", "/Delete", "/F", "/TN", task).Run() == nil {
				removed = append(removed, "scheduled task ("+task+")")
			}
		}
		appData := os.Getenv("APPDATA")
		if appData == "" {
			appData = filepath.Join(home, "AppData", "Roaming")
		}
		vbs := filepath.Join(appData, "Microsoft", "Windows", "Start Menu", "Programs", "Startup", "clawmessenger.vbs")
		if _, err := os.Stat(vbs); err == nil {
			if os.Remove(vbs) == nil {
				removed = append(removed, vbs)
			}
		}
	case "linux":
		if exec.Command("systemctl", "disable", "--now", "clawmessenger").Run() == nil {
			removed = append(removed, "systemd clawmessenger.service")
		}
		if exec.Command("systemctl", "--user", "disable", "--now", "clawmessenger").Run() == nil {
			removed = append(removed, "systemd --user clawmessenger.service")
		}
		for _, unit := range []string{"/etc/systemd/system/clawmessenger.service", filepath.Join(home, ".config", "systemd", "user", "clawmessenger.service")} {
			if _, err := os.Stat(unit); err == nil && os.Remove(unit) == nil {
				removed = append(removed, unit)
			}
		}
	case "darwin":
		plist := filepath.Join(home, "Library", "LaunchAgents", "com.clawmessenger.supervisor.plist")
		if exec.Command("launchctl", "remove", "com.clawmessenger.supervisor").Run() == nil {
			removed = append(removed, "launchd com.clawmessenger.supervisor")
		}
		if _, err := os.Stat(plist); err == nil && os.Remove(plist) == nil {
			removed = append(removed, plist)
		}
	}
	return removed
}

// TakeOverLegacy finishes the one-time rename takeover when this process is
// still running under the legacy clawmessenger executable name.
func TakeOverLegacy(paths daemon.Paths, opts daemon.StartOptions) (TakeOverResult, error) {
	execPath, err := os.Executable()
	if err != nil {
		return TakeOverResult{}, err
	}
	if !IsLegacyExeName(execPath, runtime.GOOS) {
		return TakeOverResult{Reason: "not-legacy-name"}, nil
	}
	stateDir := state.StateHome()
	marker := filepath.Join(stateDir, TakeoverMarker)
	if _, err := os.Stat(marker); err == nil {
		return TakeOverResult{Reason: "already-done"}, nil
	}
	home, _ := os.UserHomeDir()
	fmt.Fprint(os.Stderr, "\n已升级为 AgentsBB，正在完成命名迁移（配置目录与自启服务）…\nUpgraded to AgentsBB — finishing the rename (state dir and autostart services)…\n")
	newTarget := PathsFor(runtime.GOOS, home, os.Getenv("LOCALAPPDATA")).Target
	serviceExe := newTarget
	if _, statErr := os.Stat(newTarget); statErr != nil {
		serviceExe = execPath
	}
	if err := daemon.InstallServiceForExe(paths, opts, serviceExe, io.Discard, os.Stderr); err != nil {
		return TakeOverResult{Reason: err.Error()}, nil
	}
	removed := removeLegacyAutostart(home)
	_ = os.MkdirAll(stateDir, 0o755)
	version := os.Getenv("AGENTSBB_VERSION")
	if version == "" {
		version = os.Getenv("CLAWMESSENGER_VERSION")
	}
	payload, _ := json.MarshalIndent(map[string]string{
		"version":       version,
		"at":            time.Now().UTC().Format(time.RFC3339),
		"legacyInstall": execPath,
	}, "", "  ")
	if err := os.WriteFile(marker, append(payload, '\n'), 0o600); err != nil {
		return TakeOverResult{TakenOver: true, Reason: "marker-write-failed: " + err.Error(), Removed: removed}, nil
	}
	return TakeOverResult{TakenOver: true, Target: newTarget, Removed: removed}, nil
}
