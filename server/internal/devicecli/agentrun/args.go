package agentrun

const ArgvPromptMaxChars = 8000

type ArgvContext struct {
	ResumeSessionID     string
	CWD                 string
	FsRestricted        bool
	CodexCredentialArgs []string
}

var argvAgentNames = map[string]bool{
	"claude": true, "codex": true, "opencode": true, "openclaw": true, "hermes": true,
	"qwen": true, "cursor-agent": true, "codebuddy": true, "pi": true, "omp": true,
	"kimi": true, "traecli": true, "qodercli": true, "qoderclicn": true, "dsh": true,
	"agy": true, "deveco": true, "codearts": true, "mcode": true, "qwenpaw": true,
	"dim": true, "grok": true, "reasonix": true, "zeroclaw": true,
}

func jsStringLength(text string) int {
	length := 0
	for _, r := range text {
		if r > 0xFFFF {
			length += 2
		} else {
			length++
		}
	}
	return length
}

func appendIf(args []string, condition bool, values ...string) []string {
	if condition {
		return append(args, values...)
	}
	return args
}

// BuildAgentArgs returns argv for a one-shot agent turn. Empty/nil means the
// caller must use stdin mode (unknown agent or prompt beyond argv capacity).
func BuildAgentArgs(name, prompt, model, sessionKey string, ctx *ArgvContext) []string {
	if !argvAgentNames[name] || jsStringLength(prompt) > ArgvPromptMaxChars {
		return nil
	}
	resumeID := ""
	cwd := ""
	fsRestricted := false
	var codexCredArgs []string
	if ctx != nil {
		resumeID = ctx.ResumeSessionID
		cwd = ctx.CWD
		fsRestricted = ctx.FsRestricted
		codexCredArgs = ctx.CodexCredentialArgs
	}
	switch name {
	case "claude":
		args := []string{"-p", prompt, "--output-format", "stream-json", "--verbose", "--include-partial-messages"}
		args = appendIf(args, resumeID != "", "--resume", resumeID)
		return append(args, BuildModelArgs("claude", model)...)
	case "codex":
		args := []string{"exec"}
		if fsRestricted {
			args = append(args, "--sandbox", "read-only")
		} else if cwd != "" {
			// Configured workDir: confine writes to that directory. Windows
			// needs the elevated sandbox backend selected explicitly.
			args = append(args, "--sandbox", "workspace-write", "-c", `windows.sandbox="elevated"`)
		} else {
			// No configured workDir keeps the historical unrestricted behaviour.
			args = append(args, "--sandbox", "danger-full-access")
		}
		args = appendIf(args, cwd != "", "--cd", cwd)
		if resumeID != "" {
			args = append(args, "resume", resumeID, prompt)
		} else {
			args = append(args, prompt)
		}
		args = append(args, "--json", "--skip-git-repo-check")
		args = append(args, BuildModelArgs("codex", model)...)
		args = append(args, codexCredArgs...)
		return args
	case "opencode":
		args := []string{"run", prompt, "--format", "json", "--thinking"}
		args = appendIf(args, resumeID != "", "-s", resumeID)
		return append(args, BuildModelArgs("opencode", model)...)
	case "openclaw":
		args := []string{"agent", "--local", "--json", "-m", prompt}
		args = appendIf(args, sessionKey != "", "--session-key", sessionKey)
		return append(args, BuildModelArgs("openclaw", model)...)
	case "hermes":
		args := []string{"chat", "-q", prompt, "--oneshot", "--format", "stream-json"}
		args = appendIf(args, resumeID != "", "--resume", resumeID)
		return append(args, BuildModelArgs("hermes", model)...)
	case "qwen":
		args := []string{"-p", prompt, "--output-format", "stream-json", "--include-partial-messages"}
		args = appendIf(args, resumeID != "", "-r", resumeID)
		// Qwen Code headless defaults to requiring approval for edits and
		// shell commands, which hides those tools in non-interactive mode.
		// Honour this agent's own allowFs switch: yolo when allowed, plan
		// (read-only) when restricted.
		if fsRestricted {
			args = append(args, "--approval-mode", "plan")
		} else {
			args = append(args, "--approval-mode", "yolo")
		}
		return append(args, BuildModelArgs("qwen", model)...)
	case "cursor-agent":
		args := []string{"-p", prompt, "--output-format", "stream-json"}
		return append(args, BuildModelArgs("cursor-agent", model)...)
	case "codebuddy":
		args := []string{"-p", prompt, "--output-format", "stream-json", "--verbose", "--include-partial-messages"}
		args = appendIf(args, resumeID != "", "--resume", resumeID)
		return append(args, BuildModelArgs("codebuddy", "")...)
	case "pi":
		args := []string{"-p", "--mode", "json"}
		return append(args, BuildModelArgs("pi", model)...)
	case "omp":
		args := []string{"-p", "--mode", "json"}
		return append(args, BuildModelArgs("omp", model)...)
	case "kimi":
		args := []string{"-p", prompt, "--output-format", "stream-json"}
		args = appendIf(args, resumeID != "", "--session", resumeID)
		return append(args, BuildModelArgs("kimi", model)...)
	case "traecli":
		return []string{"exec", prompt, "--json"}
	case "qodercli", "qoderclicn":
		return []string{"-p", prompt, "--output-format", "stream-json"}
	case "dsh":
		args := []string{"--profile", "multica", "--stdio"}
		return append(args, BuildModelArgs("dsh", model)...)
	case "agy":
		args := []string{"-p", prompt, "--dangerously-skip-permissions", "--output-format", "stream-json"}
		return append(args, BuildModelArgs("agy", model)...)
	case "deveco":
		args := []string{"run", prompt}
		return append(args, BuildModelArgs("deveco", model)...)
	case "codearts":
		args := []string{"run", prompt}
		return append(args, BuildModelArgs("codearts", model)...)
	case "mcode":
		args := []string{"exec", prompt, "--output-format", "stream-json"}
		return append(args, BuildModelArgs("mcode", model)...)
	case "qwenpaw":
		args := []string{"task", "-i", prompt}
		return append(args, BuildModelArgs("qwenpaw", model)...)
	case "dim":
		return []string{"exec", prompt}
	case "grok":
		args := []string{"-p", prompt, "--output-format", "streaming-json"}
		args = appendIf(args, resumeID != "", "--resume", resumeID)
		return append(args, BuildModelArgs("grok", model)...)
	case "reasonix":
		return []string{"-p", prompt, "--output-format", "stream-json"}
	case "zeroclaw":
		args := []string{"agent", "-a", "default", "-m", prompt}
		return append(args, BuildModelArgs("zeroclaw", model)...)
	}
	return nil
}
