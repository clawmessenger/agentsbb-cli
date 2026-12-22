package agentrun

import (
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
)

type SpawnInvocation struct {
	File       string
	Args       []string
	PrefixArgs []string
}

func IsWindowsScript(execPath string) bool {
	if runtime.GOOS != "windows" {
		return false
	}
	lower := strings.ToLower(execPath)
	return strings.HasSuffix(lower, ".cmd") || strings.HasSuffix(lower, ".bat")
}

var shimTargetPattern = regexp.MustCompile("(?i)\"([^\"\\r\\n]+\\.(exe|mjs|cjs|js))\"")
var shimDp0Pattern = regexp.MustCompile("(?i)%~?dp0%?\\\\?")

// ResolveWindowsShim finds the real executable behind an npm-style .cmd/.bat
// shim and returns the spawn invocation that bypasses cmd.exe.
func ResolveWindowsShim(execPath string) (SpawnInvocation, bool) {
	data, err := os.ReadFile(execPath)
	if err != nil {
		return SpawnInvocation{}, false
	}
	matches := shimTargetPattern.FindAllStringSubmatch(string(data), -1)
	if len(matches) == 0 {
		return SpawnInvocation{}, false
	}
	raw := matches[len(matches)-1][1]
	dir := filepath.Dir(execPath)
	dirPrefix := dir
	if !strings.HasSuffix(dirPrefix, string(filepath.Separator)) && !strings.HasSuffix(dirPrefix, "\\") {
		dirPrefix += string(filepath.Separator)
	}
	target := shimDp0Pattern.ReplaceAllStringFunc(raw, func(string) string { return dirPrefix })
	info, err := os.Stat(target)
	if err != nil || info.IsDir() {
		return SpawnInvocation{}, false
	}
	if strings.HasSuffix(strings.ToLower(target), ".exe") {
		return SpawnInvocation{File: target}, true
	}
	nodeExe := filepath.Join(dir, "node.exe")
	file := "node"
	if info, err := os.Stat(nodeExe); err == nil && !info.IsDir() {
		file = nodeExe
	}
	return SpawnInvocation{File: file, PrefixArgs: []string{target}}, true
}

func sanitizeForCmdArgs(args []string) []string {
	out := make([]string, len(args))
	for i, arg := range args {
		arg = strings.ReplaceAll(arg, "\r\n", "⏎")
		arg = strings.ReplaceAll(arg, "\n", "⏎")
		out[i] = arg
	}
	return out
}

func BuildSpawnInvocation(execPath string, args []string) SpawnInvocation {
	if IsWindowsScript(execPath) {
		if real, ok := ResolveWindowsShim(execPath); ok {
			merged := append([]string(nil), real.PrefixArgs...)
			merged = append(merged, args...)
			return SpawnInvocation{File: real.File, Args: merged}
		}
		merged := []string{"/d", "/s", "/c", execPath}
		merged = append(merged, sanitizeForCmdArgs(args)...)
		return SpawnInvocation{File: "cmd.exe", Args: merged}
	}
	return SpawnInvocation{File: execPath, Args: append([]string(nil), args...)}
}
