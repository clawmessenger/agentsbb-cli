package install

import (
	"path/filepath"
	"testing"
)

func TestPathsForPlatforms(t *testing.T) {
	win := PathsFor("windows", "C:\\Users\\u", "C:\\Users\\u\\AppData\\Local")
	if win.Dir != filepath.Join("C:\\Users\\u\\AppData\\Local", "agentsbb") || win.Exe != "agentsbb.exe" {
		t.Fatalf("unexpected windows paths: %+v", win)
	}
	legacy := LegacyPathsFor("win32", "C:\\Users\\u", "")
	if legacy.Exe != "clawmessenger.exe" || filepath.Base(legacy.Dir) != "clawmessenger" {
		t.Fatalf("unexpected legacy windows paths: %+v", legacy)
	}
	unix := PathsFor("linux", "/home/u", "")
	if unix.Target != filepath.Join("/home/u", ".local", "bin", "agentsbb") || unix.Exe != "agentsbb" {
		t.Fatalf("unexpected unix paths: %+v", unix)
	}
}

func TestIsLegacyExeName(t *testing.T) {
	if !IsLegacyExeName(`C:\\Users\\u\\AppData\\Local\\clawmessenger\\CLAWMESSENGER.EXE`, "windows") {
		t.Fatal("windows legacy name should match case-insensitively")
	}
	if !IsLegacyExeName("/home/u/.local/bin/clawmessenger", "linux") {
		t.Fatal("unix legacy name should match")
	}
	if IsLegacyExeName("/home/u/.local/bin/agentsbb", "linux") {
		t.Fatal("agentsbb must not be treated as legacy")
	}
}

func TestUpgradeTargetPathUsesRunningExecutable(t *testing.T) {
	if got := UpgradeTargetPath("linux", "/opt/agentsbb/agentsbb", "/home/u", ""); got != "/opt/agentsbb/agentsbb" {
		t.Fatalf("target = %q", got)
	}
	if got := UpgradeTargetPath("linux", "", "/home/u", ""); got != filepath.Join("/home/u", ".local", "bin", "agentsbb") {
		t.Fatalf("fallback target = %q", got)
	}
}

func TestParseRegPathQueryAndNextPathValue(t *testing.T) {
	out := "\r\nHKEY_CURRENT_USER\\Environment\r\n    Path    REG_EXPAND_SZ    C:\\Tools;%LOCALAPPDATA%\\agentsbb\r\n\r\n"
	current := ParseRegPathQuery(out)
	if current != `C:\Tools;%LOCALAPPDATA%\agentsbb` {
		t.Fatalf("parsed path = %q", current)
	}
	if next := NextPathValue(current, `%LOCALAPPDATA%\agentsbb`, "win32"); next != current {
		t.Fatalf("existing entry should not be duplicated: %q", next)
	}
	if next := NextPathValue(`C:\Tools`, `%LOCALAPPDATA%\agentsbb`, "win32"); next != `C:\Tools;%LOCALAPPDATA%\agentsbb` {
		t.Fatalf("appended path = %q", next)
	}
	if next := NextPathValue("", "/home/u/.local/bin", "linux"); next != "/home/u/.local/bin" {
		t.Fatalf("empty path value = %q", next)
	}
	if ParseRegPathQuery("Path REG_SZ (value not set)") != "" {
		t.Fatal("placeholder value should parse as empty")
	}
}

func TestSamePathCaseInsensitiveOnWindows(t *testing.T) {
	if !SamePath(`C:\AgentsBB\agentsbb.exe`, `c:\agentsbb\AGENTSBB.EXE`, "win32") {
		t.Fatal("windows paths should compare case-insensitively")
	}
	if SamePath("/opt/a", "/opt/A", "linux") {
		t.Fatal("linux paths are case-sensitive")
	}
}
