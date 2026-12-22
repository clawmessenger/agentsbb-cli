package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
)

const kfAutostartTaskName = "XuangeneDaemon"

// kfAutostartNotEnabled is what kfDisableAutostart returns when nothing was
// registered — a normal outcome callers print as information, not an error.
// The string return keeps the cross-platform signature shared with
// kf_autostart_unix.go unchanged.
const kfAutostartNotEnabled = "not enabled"

func kfAutostartLaunchArgs() []string {
	return []string{"daemon", "start", "--autostart"}
}

var kfAutostartRunner = func(name string, args ...string) (string, error) {
	out, err := exec.Command(name, args...).CombinedOutput()
	return string(out), err
}

func kfAutostartExePath() (string, string) {
	exe, err := os.Executable()
	if err != nil {
		return "", fmt.Sprintf("could not resolve CLI executable: %v", err)
	}
	abs, err := filepath.Abs(exe)
	if err != nil {
		return "", fmt.Sprintf("could not resolve CLI executable: %v", err)
	}
	return abs, ""
}
