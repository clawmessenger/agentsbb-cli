// Package install keeps the single-file agentsbb binary installed in a
// per-user location and manages the user PATH.
package install

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
)

const (
	rcPathLine = `export PATH="$HOME/.local/bin:$PATH"`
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
	pathAdded := false
	if platform == "windows" {
		pathAdded = ensureWindowsPath(paths.Dir)
	} else {
		pathAdded = ensureUnixPath(paths.Dir)
	}
	return &InstallResult{Copied: copied, PathAdded: pathAdded, Dir: paths.Dir, Target: paths.Target}
}
