//go:build windows

package main

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"golang.org/x/sys/windows/registry"
)

// kfRunKeyPath is the per-user Run key. It is a variable purely so a test can
// point registration at a throwaway subkey instead of the developer's real
// login entries (same seam as upstream multica 0.8.0).
var kfRunKeyPath = `Software\Microsoft\Windows\CurrentVersion\Run`

// The Run value name doubles as the ownership marker: only we write "Xuangene".
const kfAutostartRunValueName = "Xuangene"

// kfAutostartCommand renders the Run value with the BACKGROUND launcher.
// Windows Explorer allocates a console window to the process it starts; a
// --foreground daemon never exits, so that window would stay on the desktop
// forever. Worse, with stderr attached to that console,
// logger_pkg.StderrIsTerminal() is true and logs go to the window instead of
// daemon.log — operators lose the log entirely. The background launcher instead
// writes the autostart trace, spawns a DETACHED_PROCESS child (stderr redirected
// to daemon.err.log, so StderrIsTerminal() is false), waits for health, then
// exits and the window closes. This matches the launchd / XDG templates; only
// systemd needs --foreground (Type=simple cgroup cleanup kills a background
// launcher's child). --autostart is still recorded by the launcher in
// runDaemonStart before the fork, so the trace is unaffected.
func kfAutostartCommand(exe string) string {
	return fmt.Sprintf(`"%s" daemon start --autostart`, exe)
}

func kfUserPathWithoutSegment(cur, seg string) string {
	parts := []string{}
	for _, p := range strings.Split(cur, ";") {
		if strings.TrimSpace(p) == "" {
			continue
		}
		if !strings.EqualFold(strings.TrimSpace(p), seg) {
			parts = append(parts, p)
		}
	}
	return strings.Join(parts, ";")
}

func kfEnableAutostart() string {
	exe, warn := kfAutostartExePath()
	if warn != "" {
		return warn
	}
	command := kfAutostartCommand(exe)

	// QUERY_VALUE rides along with SET_VALUE because the idempotence check
	// below reads the current value through this same handle — a handle
	// opened write-only denies GetStringValue with ERROR_ACCESS_DENIED
	// (same rationale as upstream multica 0.8.0).
	key, _, err := registry.CreateKey(registry.CURRENT_USER, kfRunKeyPath, registry.SET_VALUE|registry.QUERY_VALUE)
	if err != nil {
		return fmt.Sprintf("could not open Run key HKCU\\%s: %v. If this is blocked, security software (such as 360 or Huorong) may be intercepting autostart registration", kfRunKeyPath, err)
	}
	defer key.Close()

	previous, _, err := key.GetStringValue(kfAutostartRunValueName)
	if err != nil && !errors.Is(err, registry.ErrNotExist) {
		return fmt.Sprintf("could not read Run value %s: %v", kfAutostartRunValueName, err)
	}
	if err == nil && previous == command {
		kfRemoveLegacySchtasksTask()
		return ""
	}
	if err := key.SetStringValue(kfAutostartRunValueName, command); err != nil {
		return fmt.Sprintf("could not write Run value %s: %v. If this is blocked, security software (such as 360 or Huorong) may be intercepting autostart registration", kfAutostartRunValueName, err)
	}
	kfRemoveLegacySchtasksTask()
	return ""
}

// kfRemoveLegacySchtasksTask deletes the pre-migration schtasks-based
// registration (the KF-original mechanism the Run key replaces). Best-effort:
// on a machine where schtasks itself is blocked — the reason for this
// migration — the stale task is left in place silently.
func kfRemoveLegacySchtasksTask() {
	if _, err := kfAutostartRunner("schtasks", "/Query", "/TN", kfAutostartTaskName); err != nil {
		return
	}
	if out, err := kfAutostartRunner("schtasks", "/Delete", "/TN", kfAutostartTaskName, "/F"); err != nil {
		fmt.Fprintf(os.Stderr, "Note: legacy autostart task %q could not be removed: %s\n", kfAutostartTaskName, strings.TrimSpace(out))
	}
}

func kfDisableAutostart() string {
	key, err := registry.OpenKey(registry.CURRENT_USER, kfRunKeyPath, registry.SET_VALUE)
	if err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return kfAutostartNotEnabled
		}
		return fmt.Sprintf("could not open Run key HKCU\\%s: %v; nothing was removed", kfRunKeyPath, err)
	}
	defer key.Close()

	err = key.DeleteValue(kfAutostartRunValueName)
	if errors.Is(err, registry.ErrNotExist) {
		return kfAutostartNotEnabled
	}
	if err != nil {
		return fmt.Sprintf("could not delete Run value %s: %v; nothing was removed", kfAutostartRunValueName, err)
	}
	return ""
}

func kfAutostartStatus() (bool, string) {
	key, err := registry.OpenKey(registry.CURRENT_USER, kfRunKeyPath, registry.QUERY_VALUE)
	if err != nil {
		return false, "not registered"
	}
	defer key.Close()

	command, _, err := key.GetStringValue(kfAutostartRunValueName)
	if err != nil {
		return false, "not registered"
	}
	return true, fmt.Sprintf("windows-run-key at HKCU\\%s\\%s; command: %s", kfRunKeyPath, kfAutostartRunValueName, command)
}
