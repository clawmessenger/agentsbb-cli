package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// Platform-neutral filesystem logic for the macOS / Linux autostart
// registration. Everything here takes the home directory as a parameter so
// tests run against a throwaway tree on any OS; the GOOS-specific shells in
// kf_autostart_unix.go only resolve the home and pick the mechanism.
//
// Semantics follow upstream multica 0.8.0 (cmd_daemon_autostart_{darwin,linux}.go):
// files at our paths are only ever written or deleted when they carry our
// ownership marker, writes are content-compared first (idempotent), and
// disable never touches a running daemon — it only removes what the next
// login would start.

// kfEnableAutostartLaunchdAt writes (or refreshes) the LaunchAgent plist.
// changed=false means the identical managed plist was already in place.
func kfEnableAutostartLaunchdAt(home, exe string) (string, bool) {
	path := filepath.Join(home, "Library", "LaunchAgents", "com.xuangene.daemon.plist")
	content := kfLaunchAgentPlist(exe)

	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Sprintf("could not create LaunchAgents directory: %v", err), false
	}
	previous, readErr := os.ReadFile(path)
	// Never overwrite a file at our path that lacks our marker — it is the
	// user's own agent.
	if readErr == nil && !kfPlistManaged(string(previous)) {
		return fmt.Sprintf("%s exists but was not created by Xuangene; refusing to overwrite it. Remove that file yourself if you want Xuangene to manage autostart", path), false
	}
	changed := readErr != nil || string(previous) != content
	if changed {
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			return fmt.Sprintf("could not write LaunchAgent %s: %v", path, err), false
		}
		uid := os.Getuid()
		if out, err := kfAutostartRunner("launchctl", "bootstrap", fmt.Sprintf("gui/%d", uid), path); err != nil {
			if !strings.Contains(strings.ToLower(out), "already loaded") && !strings.Contains(strings.ToLower(out), "service already") {
				if _, err2 := kfAutostartRunner("launchctl", "load", "-w", path); err2 != nil {
					return fmt.Sprintf("could not load LaunchAgent %s: %v (%s)", path, err, strings.TrimSpace(out)), false
				}
			}
		}
	}
	return "", changed
}

// kfDisableAutostartLaunchdAt removes the plist — deliberately WITHOUT
// `launchctl bootout`: bootout would terminate the process launchd is
// supervising right now, and disable means "don't start at the next login",
// not "kill the current session". launchd keeps the already-running process
// going when the plist disappears.
func kfDisableAutostartLaunchdAt(home string) (string, bool) {
	path := filepath.Join(home, "Library", "LaunchAgents", "com.xuangene.daemon.plist")
	previous, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", false
	}
	if err != nil {
		return fmt.Sprintf("could not read LaunchAgent %s: %v", path, err), false
	}
	if !kfPlistManaged(string(previous)) {
		return fmt.Sprintf("%s exists but was not created by Xuangene; refusing to remove it", path), false
	}
	if err := os.Remove(path); err != nil {
		return fmt.Sprintf("could not remove LaunchAgent %s: %v", path, err), false
	}
	return "", true
}

// kfEnableAutostartSystemdAt writes (or refreshes) the user unit and enables
// it. A stale XDG fallback entry is removed so one registration stays
// authoritative after a systemd-capable environment replaced the fallback.
func kfEnableAutostartSystemdAt(home, exe, pathEnv string) (string, bool) {
	path := kfSystemdUnitPathIn(home)
	content := kfSystemdUnit(exe, pathEnv)

	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Sprintf("could not create systemd user dir: %v", err), false
	}
	previous, readErr := os.ReadFile(path)
	// Never overwrite a unit at our path that lacks our marker — a user's
	// hand-written unit (e.g. one with an EnvironmentFile=) lives here.
	if readErr == nil && !kfAutostartCommentMarked(string(previous)) {
		return fmt.Sprintf("%s exists but was not created by Xuangene; refusing to overwrite it. Remove that file yourself if you want Xuangene to manage autostart", path), false
	}
	changed := readErr != nil || string(previous) != content
	if changed {
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			return fmt.Sprintf("could not write systemd unit %s: %v", path, err), false
		}
		// enable creates the default.target.wants symlink; it does NOT start
		// the unit and is idempotent. daemon-reload is best-effort.
		if out, err := kfAutostartRunner("systemctl", "--user", "enable", "xuangene-daemon.service"); err != nil {
			return fmt.Sprintf("could not enable systemd unit: %v (%s)", err, strings.TrimSpace(out)), false
		}
		_, _ = kfAutostartRunner("systemctl", "--user", "daemon-reload")
	}
	if kfRemoveXdgAutostartFile(home) {
		changed = true
	}
	return "", changed
}

// kfEnableAutostartXdgAt writes the fallback .desktop entry for machines
// without a systemd user session.
func kfEnableAutostartXdgAt(home, exe string) (string, bool) {
	path := kfXdgAutostartPathIn(home)
	content := kfXdgAutostartContent(exe)

	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Sprintf("could not create autostart directory: %v", err), false
	}
	previous, readErr := os.ReadFile(path)
	if readErr == nil && !kfAutostartCommentMarked(string(previous)) {
		return fmt.Sprintf("%s exists but was not created by Xuangene; refusing to overwrite it", path), false
	}
	changed := readErr != nil || string(previous) != content
	if changed {
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			return fmt.Sprintf("could not write autostart entry %s: %v", path, err), false
		}
	}
	return "", changed
}

// kfDisableAutostartSystemdAt clears the systemd registration (unlinks and
// removes the managed unit) and any managed XDG fallback entry. Like the
// launchd removal it never stops the running service: `systemctl --user
// disable` only removes the wants link, and the unit file's Restart policy
// keeps supervising the live daemon until it exits on its own.
func kfDisableAutostartSystemdAt(home string) (string, bool) {
	removed := false
	path := kfSystemdUnitPathIn(home)
	if previous, err := os.ReadFile(path); err == nil {
		if !kfAutostartCommentMarked(string(previous)) {
			return fmt.Sprintf("%s exists but was not created by Xuangene; refusing to remove it", path), false
		}
		// Best-effort: without a user bus the wants link is a dead link
		// once the unit file is gone, and systemd ignores those.
		_, _ = kfAutostartRunner("systemctl", "--user", "disable", "xuangene-daemon.service")
		if err := os.Remove(path); err != nil {
			return fmt.Sprintf("could not remove systemd unit %s: %v", path, err), false
		}
		_, _ = kfAutostartRunner("systemctl", "--user", "daemon-reload")
		removed = true
	} else if !errors.Is(err, fs.ErrNotExist) {
		return fmt.Sprintf("could not inspect systemd unit %s: %v", path, err), false
	}
	if kfRemoveXdgAutostartFile(home) {
		removed = true
	}
	return "", removed
}

// kfRemoveXdgAutostartFile deletes the fallback entry if we created it.
// A missing or unreadable file, or one without our marker, is left alone.
func kfRemoveXdgAutostartFile(home string) bool {
	previous, err := os.ReadFile(kfXdgAutostartPathIn(home))
	if err != nil || !kfAutostartCommentMarked(string(previous)) {
		return false
	}
	return os.Remove(kfXdgAutostartPathIn(home)) == nil
}
