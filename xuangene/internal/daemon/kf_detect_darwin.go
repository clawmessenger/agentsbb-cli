//go:build darwin

package daemon

import (
	"os"
	"os/exec"
	"strings"
)

// defaultDetectEnv wires the real readers. mdfind is the primary signal because
// it survives custom install locations; the fixed bundle paths are the fallback
// for machines where Spotlight is disabled.
func defaultDetectEnv() DetectEnv {
	home, _ := os.UserHomeDir()
	return DetectEnv{
		GOOS:   "darwin",
		Home:   home,
		Getenv: os.Getenv,
		Stat: func(path string) (bool, error) {
			_, err := os.Stat(path)
			return err == nil, err
		},
		ListUninstallEntries: func() ([]UninstallEntry, error) { return nil, nil },
		ReadExeVersion:       func(string) (string, bool) { return "", false },
		Mdfind: func(query string) ([]string, error) {
			out, err := exec.Command("mdfind", query).Output()
			if err != nil {
				return nil, err
			}
			lines := strings.Split(strings.TrimSpace(string(out)), "\n")
			hits := make([]string, 0, len(lines))
			for _, line := range lines {
				if line = strings.TrimSpace(line); line != "" {
					hits = append(hits, line)
				}
			}
			return hits, nil
		},
		ReadFile: os.ReadFile,
	}
}
