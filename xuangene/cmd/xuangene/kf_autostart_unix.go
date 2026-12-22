//go:build !windows

package main

import (
	"fmt"
	"os"
	"runtime"
)

func kfAutostartHomeDir() (string, string) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Sprintf("could not resolve home directory: %v", err)
	}
	return home, ""
}

func kfEnableAutostart() string {
	exe, warn := kfAutostartExePath()
	if warn != "" {
		return warn
	}
	home, warn := kfAutostartHomeDir()
	if warn != "" {
		return warn
	}
	switch runtime.GOOS {
	case "darwin":
		w, _ := kfEnableAutostartLaunchdAt(home, exe)
		return w
	case "linux":
		var w string
		if kfSystemdAvailable() {
			// PATH 快照在注册时抓——开机由 systemd 拉起时 PATH 极简，
			// agent CLI（claude/codex/npx）找不到会导致「daemon 起来了但任务全失败」。
			w, _ = kfEnableAutostartSystemdAt(home, exe, os.Getenv("PATH"))
			if w == "" {
				// 自动开启 linger 并复查：让 enable 真正一步到位。
				// 返回值 ""=成功 / kfAutostartDegraded=无 loginctl 静默降级 /
				// "✗ …"=复查仍 no（CLI 层据此不打 ✓）。
				w = kfEnableAutostartLinuxLingerStep()
			}
		} else {
			// No systemd user session: fall back to an XDG autostart entry
			// instead of giving up.
			w, _ = kfEnableAutostartXdgAt(home, exe)
			if w == "" {
				w = kfAutostartLoginOnly // 注册成功但只在登录后启动；CLI 层诚实输出
			}
		}
		return w
	default:
		return fmt.Sprintf("autostart is not supported on %s; start the daemon manually with 'xuangene daemon start' after each reboot", runtime.GOOS)
	}
}

func kfDisableAutostart() string {
	switch runtime.GOOS {
	case "darwin", "linux":
		home, warn := kfAutostartHomeDir()
		if warn != "" {
			return warn
		}
		var w string
		var removed bool
		if runtime.GOOS == "darwin" {
			w, removed = kfDisableAutostartLaunchdAt(home)
		} else {
			w, removed = kfDisableAutostartSystemdAt(home)
		}
		if w != "" {
			return w
		}
		if !removed {
			return kfAutostartNotEnabled
		}
		return ""
	default:
		return kfAutostartNotEnabled
	}
}

func kfAutostartStatus() (bool, string) {
	switch runtime.GOOS {
	case "darwin":
		return kfAutostartStatusLaunchd()
	case "linux":
		home, warn := kfAutostartHomeDir()
		if warn != "" {
			return false, warn
		}
		return kfAutostartStatusLinux(home)
	default:
		return false, "not supported on " + runtime.GOOS
	}
}

func kfAutostartStatusLaunchd() (bool, string) {
	home, warn := kfAutostartHomeDir()
	if warn != "" {
		return false, warn
	}
	plistPath := home + "/Library/LaunchAgents/com.xuangene.daemon.plist"
	if content, err := os.ReadFile(plistPath); err == nil {
		_ = content
		return true, "LaunchAgent at " + plistPath
	}
	return false, "not registered"
}

func kfSystemdAvailable() bool {
	_, err := kfAutostartRunner("systemctl", "--user", "is-system-running")
	return err == nil
}

// kfAutostartStatusLinux 见 kf_autostart_boot.go（无 build tag，便于跨平台编译测试）。
