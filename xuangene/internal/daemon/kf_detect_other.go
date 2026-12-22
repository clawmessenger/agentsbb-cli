//go:build !windows && !darwin

package daemon

import (
	"os"
	"runtime"
)

// defaultDetectEnv on linux/other: the desktop app does not ship there, so
// detectInstall returns "not installed" without touching anything. The env is
// still returned in full shape so the wiring in Task 3 needs no build tags.
func defaultDetectEnv() DetectEnv {
	home, _ := os.UserHomeDir()
	return DetectEnv{
		GOOS:                 runtime.GOOS,
		Home:                 home,
		Getenv:               os.Getenv,
		Stat:                 func(string) (bool, error) { return false, nil },
		ListUninstallEntries: func() ([]UninstallEntry, error) { return nil, nil },
		ReadExeVersion:       func(string) (string, bool) { return "", false },
		Mdfind:               func(string) ([]string, error) { return nil, nil },
		ReadFile:             os.ReadFile,
	}
}
