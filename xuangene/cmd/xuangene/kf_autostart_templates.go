package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Ownership markers. A file at our path that does NOT carry the platform's
// marker was written by the user (their own systemd unit with an
// EnvironmentFile=, a hand-crafted LaunchAgent, ...): enable/disable refuse
// to touch it rather than silently destroying their configuration.
const (
	// kfAutostartManagedComment prefixes every unit / .desktop file we write.
	kfAutostartManagedComment = "# Managed by Xuangene (xuangene daemon autostart); remove with 'xuangene daemon autostart disable'"
	// kfPlistMarkerKey/Value are a key/value pair we write into every
	// LaunchAgent; launchd ignores unknown plist keys.
	kfPlistMarkerKey   = "ManagedBy"
	kfPlistMarkerValue = "xuangene-daemon-autostart"

	kfXdgAutostartFileName = "xuangene-daemon.desktop"
)

// kfAutostartCommentMarked reports whether a unit / .desktop file body
// carries our managed-by comment.
func kfAutostartCommentMarked(content string) bool {
	return strings.Contains(content, kfAutostartManagedComment)
}

// kfPlistManaged reports whether a plist carries our ownership marker. The
// Run value name is the marker on Windows; a plist has no comment channel,
// so the key/value pair plays that role.
func kfPlistManaged(content string) bool {
	return strings.Contains(content, "<key>"+kfPlistMarkerKey+"</key>") &&
		strings.Contains(content, "<string>"+kfPlistMarkerValue+"</string>")
}

func kfLaunchAgentPlist(exe string) string {
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>%s</key>
	<string>%s</string>
	<key>Label</key>
	<string>com.xuangene.daemon</string>
	<key>ProgramArguments</key>
	<array>
		<string>%s</string>
		<string>daemon</string>
		<string>start</string>
		<string>--autostart</string>
	</array>
	<key>RunAtLoad</key>
	<true/>
	<key>StandardOutPath</key>
	<string>/tmp/xuangene-daemon.launchd.log</string>
	<key>StandardErrorPath</key>
	<string>/tmp/xuangene-daemon.launchd.err.log</string>
</dict>
</plist>
`, kfPlistMarkerKey, kfPlistMarkerValue, exe)
}

// kfSystemdExecArg escapes one ExecStart word: '%' is a systemd specifier and
// must be doubled, and anything whitespace/quote-bearing goes through
// systemd's C-style quoting.
func kfSystemdExecArg(s string) string {
	s = strings.ReplaceAll(s, "%", "%%")
	if s == "" {
		return `""`
	}
	if !strings.ContainsAny(s, " \t\"'\\") {
		return s
	}
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `"`, `\"`)
	return `"` + s + `"`
}

// kfSystemdEscapeEnvValue escapes a value inside a quoted systemd setting:
// '%' is specifier-expanded there too, and backslash starts C escapes.
func kfSystemdEscapeEnvValue(s string) string {
	s = strings.ReplaceAll(s, "%", "%%")
	s = strings.ReplaceAll(s, `\`, `\\`)
	return s
}

// kfSystemdUnit renders the systemd user unit. Unlike the login-only
// launchd/XDG entries this one runs the FOREGROUND daemon (Type=simple would
// let the background launcher's exit-0 cgroup cleanup kill the daemon), carries
// a PATH snapshot so agent CLIs are discoverable at boot, and bounds restarts.
// pathEnv is captured at registration time (os.Getenv("PATH")).
func kfSystemdUnit(exe, pathEnv string) string {
	exec := []string{
		kfSystemdExecArg(exe),
		kfSystemdExecArg("daemon"),
		kfSystemdExecArg("start"),
		kfSystemdExecArg("--foreground"),
		// 与 launchd / XDG / Windows Run 三个模板一致：带上 --autostart，
		// 让 runDaemonStart 能认出「这次是自启拉起的」并写留痕。
		// --foreground 下它只做「已运行则静默退出 0」，exit 0 不算失败，
		// 不会触发 Restart=on-failure 的重启风暴。
		kfSystemdExecArg("--autostart"),
	}
	var b strings.Builder
	b.WriteString(kfAutostartManagedComment + "\n")
	b.WriteString("# xuangene-daemon.service\n")
	b.WriteString("[Unit]\n")
	b.WriteString("Description=Xuangene CLI daemon\n")
	b.WriteString("StartLimitIntervalSec=120\n")
	b.WriteString("StartLimitBurst=5\n")
	b.WriteString("\n[Service]\n")
	b.WriteString("Type=simple\n")
	b.WriteString("ExecStart=" + strings.Join(exec, " ") + "\n")
	if pathEnv != "" {
		b.WriteString(`Environment="PATH=` + kfSystemdEscapeEnvValue(pathEnv) + "\"\n")
	}
	b.WriteString("Restart=on-failure\n")
	b.WriteString("RestartSec=10\n")
	b.WriteString("\n[Install]\n")
	b.WriteString("WantedBy=default.target\n")
	return b.String()
}

// kfDesktopExecArg escapes one Exec word per the desktop-entry spec: '%'
// introduces field codes (double it), and reserved characters require
// double-quoted grouping with \ and " backslash-escaped inside.
func kfDesktopExecArg(s string) string {
	s = strings.ReplaceAll(s, "%", "%%")
	if s == "" {
		return `""`
	}
	if !strings.ContainsAny(s, " \t\"'`$&;|<>~*?#(){}[]\\") {
		return s
	}
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `"`, `\"`)
	return `"` + s + `"`
}

// kfXdgAutostartContent renders the fallback entry used when no systemd user
// session is available. The session manager starts it at login. NoDisplay
// keeps it out of application menus; it exists only to autostart.
func kfXdgAutostartContent(exe string) string {
	words := []string{exe, "daemon", "start", "--autostart"}
	quoted := make([]string, 0, len(words))
	for _, w := range words {
		quoted = append(quoted, kfDesktopExecArg(w))
	}
	return fmt.Sprintf(`[Desktop Entry]
%s
Type=Application
Version=1.0
Name=Xuangene daemon
Comment=Start the Xuangene CLI daemon at login
Exec=%s
Terminal=false
NoDisplay=true
X-GNOME-Autostart-enabled=true
`, kfAutostartManagedComment, strings.Join(quoted, " "))
}

func kfSystemdUnitPathIn(home string) string {
	return filepath.Join(home, ".config", "systemd", "user", "xuangene-daemon.service")
}

// kfSystemdUnitLinkedIn reports whether the unit is enabled the way
// `systemctl --user enable` leaves it: a wants symlink under
// default.target.wants. A unit FILE alone is not evidence of enablement
// (disable keeps the file; a hand-written unit may never have been linked),
// which is exactly the "status lied" bug this replaces.
func kfSystemdUnitLinkedIn(home string) bool {
	unitPath := kfSystemdUnitPathIn(home)
	// systemctl --user enable 放的是指向 unit 的 symlink；这里只判该 wants 项
	// 是否存在（Lstat 而非 Stat，悬空链接也算「曾 enable 过」）。不强制
	// ModeSymlink：Linux 上产物本就是链接，且这样在 Windows 测试里可用一个
	// 普通文件作为 wants 项的替身，无需管理员权限即可覆盖正向路径。
	wants := filepath.Join(filepath.Dir(unitPath), "default.target.wants", filepath.Base(unitPath))
	_, err := os.Lstat(wants)
	return err == nil
}

func kfXdgAutostartPathIn(home string) string {
	return filepath.Join(home, ".config", "autostart", kfXdgAutostartFileName)
}
