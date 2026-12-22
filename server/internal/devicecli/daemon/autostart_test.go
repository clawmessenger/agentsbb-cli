package daemon

import (
	"strings"
	"testing"
)

func TestWindowsStartupVBSQuotesAndLoopFallback(t *testing.T) {
	vbs := windowsStartupVBSScript(`C:\Program Files\AgentsBB\agentsbb.exe`, `C:\work dir`, "kimi")
	if !strings.Contains(vbs, startupVBSTemplateMarker) {
		t.Fatalf("missing template marker: %s", vbs)
	}
	if !strings.Contains(vbs, `sh.Run """C:\Program Files\AgentsBB\agentsbb.exe"" run --model kimi", 0, False`) {
		t.Fatalf("unexpected run line: %s", vbs)
	}
	if !strings.Contains(vbs, `sh.CurrentDirectory = "C:\work dir"`) {
		t.Fatalf("workdir missing: %s", vbs)
	}
	withLoop := appendVBWatchdogLoop(vbs, `C:\Program Files\AgentsBB\agentsbb.exe`)
	if !strings.Contains(withLoop, startupVBSLoopMarker) || !strings.Contains(withLoop, "watchdog --loop") {
		t.Fatalf("watchdog loop line not inserted: %s", withLoop)
	}
	if again := appendVBWatchdogLoop(withLoop, "x"); again != withLoop {
		t.Fatal("watchdog loop insertion must be idempotent")
	}
}

func TestSystemdUnitHasUnquotedWorkingDirectory(t *testing.T) {
	unit := systemdUnitContent("/opt/AgentsBB/agentsbb", "/home/user/my work", "/home/user", "/usr/local/bin:/usr/bin", "")
	if !strings.Contains(unit, "WorkingDirectory=/home/user/my work\n") {
		t.Fatalf("working directory must not be quoted: %s", unit)
	}
	if !strings.Contains(unit, "ExecStart=/opt/AgentsBB/agentsbb run") {
		t.Fatalf("unexpected ExecStart: %s", unit)
	}
	if !strings.Contains(unit, "Restart=always") || !strings.Contains(unit, "WantedBy=") {
		t.Fatalf("missing unit directives: %s", unit)
	}
}

func TestLaunchAgentEscapesXML(t *testing.T) {
	plist := launchAgentContent("/Applications/AgentsBB/agentsbb", "/tmp/a&b", "/home/u", "/bin", "/tmp/log", "")
	if !strings.Contains(plist, "<string>/tmp/a&amp;b</string>") {
		t.Fatalf("xml escape missing: %s", plist)
	}
	if !strings.Contains(plist, "<string>com.agentsbb.supervisor</string>") {
		t.Fatalf("label missing: %s", plist)
	}
}

func TestAutostartDescriptionEmptyInFreshHome(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("USERPROFILE", dir)
	t.Setenv("APPDATA", dir)
	t.Setenv("XDG_CONFIG_HOME", dir)
	paths := testPaths(t)
	if got := AutostartDescription(paths); got != "" {
		t.Fatalf("expected no autostart in fresh home, got %q", got)
	}
}
