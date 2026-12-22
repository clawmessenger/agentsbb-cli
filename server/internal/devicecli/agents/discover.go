// Package agents discovers locally installed agent CLIs on PATH.
// The known list mirrors KNOWN_AGENT_CLIS in packages/agentsbb-cli/src/agents.ts
// and knownAgentCLIs in server/internal/integrations/rongcloud/discussion_bridge.go.
package agents

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

var KnownAgentCLIs = []string{
	"claude", "codex", "opencode", "codebuddy", "codearts", "deveco",
	"openclaw", "hermes", "pi", "omp", "cursor-agent", "kimi",
	"reasonix", "dsh", "kiro-cli", "agy", "qodercli", "qoderclicn",
	"traecli", "grok", "qwen", "qwenpaw", "mcode", "dim", "zeroclaw",
}

type AgentInfo struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

func pathDirs() []string {
	return filepath.SplitList(os.Getenv("PATH"))
}

func windowsCandidateDirs() []string {
	if runtime.GOOS != "windows" {
		return nil
	}
	var dirs []string
	push := func(dir string) {
		dir = strings.TrimSpace(dir)
		if dir == "" {
			return
		}
		for _, existing := range dirs {
			if existing == dir {
				return
			}
		}
		dirs = append(dirs, dir)
	}
	if profile := os.Getenv("USERPROFILE"); profile != "" {
		push(filepath.Join(profile, ".opencode", "bin"))
	}
	if appData := os.Getenv("APPDATA"); appData != "" {
		push(filepath.Join(appData, "npm"))
	}
	push(`C:\Program Files\nodejs`)
	push(os.Getenv("NVM_SYMLINK"))
	push(`C:\nvm4w\nodejs`)
	push(os.Getenv("NVM_HOME"))
	return dirs
}

// Discover scans PATH for the known agent CLI executables. When extraPath is
// non-nil (even empty), only those directories are scanned.
func Discover(extraPath *string) []AgentInfo {
	var dirs []string
	if extraPath != nil {
		dirs = filepath.SplitList(*extraPath)
	} else {
		dirs = pathDirs()
		if runtime.GOOS == "windows" {
			for _, dir := range windowsCandidateDirs() {
				found := false
				for _, existing := range dirs {
					if existing == dir {
						found = true
						break
					}
				}
				if !found {
					dirs = append(dirs, dir)
				}
			}
		}
	}
	found := make([]AgentInfo, 0, len(KnownAgentCLIs))
	for _, name := range KnownAgentCLIs {
		if path := findExecutable(name, dirs); path != "" {
			found = append(found, AgentInfo{Name: name, Path: path})
		}
	}
	return found
}

func findExecutable(name string, dirs []string) string {
	var suffixes []string
	if runtime.GOOS == "windows" {
		suffixes = []string{".exe", ".cmd", ".bat", ""}
	} else {
		suffixes = []string{""}
	}
	for _, dir := range dirs {
		dir = strings.TrimSpace(dir)
		if dir == "" {
			continue
		}
		for _, suffix := range suffixes {
			candidate := filepath.Join(dir, name+suffix)
			info, err := os.Stat(candidate)
			if err != nil || info.IsDir() {
				continue
			}
			if runtime.GOOS != "windows" && info.Mode().Perm()&0o111 == 0 {
				continue
			}
			return candidate
		}
	}
	return ""
}
