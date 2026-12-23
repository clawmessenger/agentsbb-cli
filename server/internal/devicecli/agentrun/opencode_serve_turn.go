package agentrun

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/agentstream"
)

// opencode serve process lifecycle + turn dispatch. Mirrors agents.ts
// runOpenCodeServerTurn / stopServeProcess and opencode-server parsers.

const (
	serveStartupTimeoutMs = 25_000
	servePasswordGraceMs  = 1200
	serveExitGraceMs      = 1500
	serveExitKillWaitMs   = 1000
)

var serveListeningURLPattern = regexp.MustCompile(`(?i)listening on (https?://[^\s\x1b]+)`)
var serveTrailingPunctPattern = regexp.MustCompile(`[),.;]+$`)
var serveOSCPattern = regexp.MustCompile(`\x1b\][^\x07\x1b\r\n]*(?:\x07|\x1b\\)?`)
var serveCSIPattern = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)
var servePasswordPattern = regexp.MustCompile(`(?m)^server password ([A-Za-z0-9+/=_-]+)[ \t\r]*$`)
var whitespaceRunPattern = regexp.MustCompile(`\s+`)

func ParseServeListeningURL(line string) string {
	match := serveListeningURLPattern.FindStringSubmatch(line)
	if match == nil {
		return ""
	}
	return serveTrailingPunctPattern.ReplaceAllString(match[1], "")
}

func ParseServePassword(text string) string {
	withoutOSC := serveOSCPattern.ReplaceAllString(text, "")
	plain := serveCSIPattern.ReplaceAllString(withoutOSC, "")
	match := servePasswordPattern.FindStringSubmatch(plain)
	if match == nil {
		return ""
	}
	return match[1]
}

func envFlagSet(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

func OpencodeServerEnabled() bool {
	raw := strings.TrimSpace(os.Getenv("AGENTSBB_OPENCODE_SERVER"))
	if raw == "" {
		raw = strings.TrimSpace(os.Getenv("CLAWMESSENGER_OPENCODE_SERVER"))
	}
	if raw == "" {
		return true
	}
	switch strings.ToLower(raw) {
	case "0", "false", "no", "off":
		return false
	default:
		return true
	}
}

func IsOpencodeV2API(parent context.Context, baseURL string) bool {
	ctx, cancel := context.WithTimeout(parent, 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(baseURL, "/")+"/api/event", nil)
	if err != nil {
		return false
	}
	client := &http.Client{}
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	return resp.StatusCode == 401
}

func unsetEnvKey(env []string, key string) []string {
	out := make([]string, 0, len(env))
	for _, entry := range env {
		idx := strings.IndexByte(entry, '=')
		if idx <= 0 {
			out = append(out, entry)
			continue
		}
		name := entry[:idx]
		match := name == key
		if serveEnvCaseInsensitive() {
			match = strings.EqualFold(name, key)
		}
		if !match {
			out = append(out, entry)
		}
	}
	return out
}

// serveEnvCaseInsensitive matches envLookup's Windows semantics.
func serveEnvCaseInsensitive() bool { return os.PathSeparator == '\\' }

func openCodeServeEnv(baseEnv []string, opts TurnOptions) []string {
	env := append([]string(nil), baseEnv...)
	fullRaw := envLookup(env, "AGENTSBB_OPENCODE_FULL_CONFIG")
	if fullRaw == "" {
		fullRaw = envLookup(env, "CLAWMESSENGER_OPENCODE_FULL_CONFIG")
	}
	fullConfig := envFlagSet(fullRaw)
	userManaged := envLookup(env, "OPENCODE_CONFIG") != "" ||
		envLookup(env, "AGENTSBB_OPENCODE_CONFIG") != "" ||
		envLookup(env, "CLAWMESSENGER_OPENCODE_CONFIG") != ""
	lean := opts.Lean
	terse := !opts.Lean && opts.Terse
	if !fullConfig && (lean || terse || !userManaged) {
		identity := opts.AgentIdentity
		if identity == "" {
			identity = opts.AgentName
		}
		input := deviceOpencodeConfigInput{
			AgentName: identity, FsRestricted: opts.FsRestricted, Lean: lean, Terse: terse,
		}
		if identity != "ops" {
			prompt := opts.BehaviorPrompt
			input.BehaviorPrompt = &prompt
		}
		if configPath := ensureDeviceOpencodeConfig(env, input); configPath != "" {
			env = setEnvValue(env, "OPENCODE_CONFIG", configPath)
			env = setEnvValue(env, "XDG_CONFIG_HOME", deviceOpencodeConfigXDGHome(identity, lean, terse))
		}
	}
	return unsetEnvKey(env, "OPENCODE_SERVER_PASSWORD")
}

type serveSerialQueue struct {
	mu    sync.Mutex
	tails map[string]chan struct{}
}

var opencodeServeSerials = &serveSerialQueue{tails: map[string]chan struct{}{}}

func (q *serveSerialQueue) run(key string, task func() (string, error)) (string, error) {
	q.mu.Lock()
	previous := q.tails[key]
	mine := make(chan struct{})
	q.tails[key] = mine
	q.mu.Unlock()
	if previous != nil {
		<-previous
	}
	defer func() {
		close(mine)
		q.mu.Lock()
		if q.tails[key] == mine {
			delete(q.tails, key)
		}
		q.mu.Unlock()
	}()
	return task()
}

func runOpenCodeServerTurn(ctx context.Context, opts TurnOptions) (string, error) {
	if ctx.Err() != nil {
		return "", errors.New("agent turn aborted")
	}
	identity := opts.AgentIdentity
	if identity == "" {
		identity = opts.AgentName
	}
	key := opts.ExecPath + "|" + identity
	return opencodeServeSerials.run(key, func() (string, error) {
		if ctx.Err() != nil {
			return "", errors.New("agent turn aborted")
		}
		return runOpenCodeServerTurnInner(ctx, opts)
	})
}

func processExitCodeText(err error) string {
	if err == nil {
		return "0"
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() >= 0 {
		return strconv.Itoa(exitErr.ExitCode())
	}
	return "null"
}

func waitForProcessExit(exitDone <-chan struct{}, timeout time.Duration) bool {
	select {
	case <-exitDone:
		return true
	case <-time.After(timeout):
		return false
	}
}

func processHasExited(exitDone <-chan struct{}) bool {
	select {
	case <-exitDone:
		return true
	default:
		return false
	}
}

func stopServeProcess(cmd *exec.Cmd, exitDone <-chan struct{}) {
	if cmd == nil || cmd.Process == nil || processHasExited(exitDone) {
		return
	}
	killProcessTree(cmd)
	if processHasExited(exitDone) {
		return
	}
	if waitForProcessExit(exitDone, serveExitGraceMs*time.Millisecond) {
		return
	}
	_ = cmd.Process.Kill()
	waitForProcessExit(exitDone, serveExitKillWaitMs*time.Millisecond)
}

type openCodeServeProcess struct {
	cmd      *exec.Cmd
	exitDone chan struct{}
	waitErr  error
	url      string
	password string
}

func startOpencodeServe(ctx context.Context, opts TurnOptions) (*openCodeServeProcess, error) {
	baseEnv := opts.Env
	if baseEnv == nil {
		baseEnv = os.Environ()
	}
	invocation := BuildSpawnInvocation(opts.ExecPath, []string{"serve", "--port", "0", "--hostname", "127.0.0.1"})
	cmd := exec.Command(invocation.File, invocation.Args...)
	if opts.Cwd != "" {
		cmd.Dir = opts.Cwd
	}
	cmd.Env = openCodeServeEnv(baseEnv, opts)
	if attr := hiddenWindowAttr(); attr != nil {
		cmd.SysProcAttr = attr
	}
	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	proc := &openCodeServeProcess{cmd: cmd, exitDone: make(chan struct{})}
	var tailMu sync.Mutex
	stdoutTail := ""
	stderrTail := ""
	stdoutNotify := make(chan struct{}, 1)
	go func() {
		buf := make([]byte, 4096)
		for {
			n, readErr := stdoutPipe.Read(buf)
			if n > 0 {
				tailMu.Lock()
				stdoutTail += string(buf[:n])
				if len(stdoutTail) > 4000 {
					stdoutTail = stdoutTail[len(stdoutTail)-2000:]
				}
				tailMu.Unlock()
				select {
				case stdoutNotify <- struct{}{}:
				default:
				}
			}
			if readErr != nil {
				return
			}
		}
	}()
	go func() {
		buf := make([]byte, 4096)
		for {
			n, readErr := stderrPipe.Read(buf)
			if n > 0 {
				tailMu.Lock()
				stderrTail += string(buf[:n])
				if len(stderrTail) > 2000 {
					stderrTail = stderrTail[len(stderrTail)-2000:]
				}
				tailMu.Unlock()
			}
			if readErr != nil {
				return
			}
		}
	}()
	go func() {
		proc.waitErr = cmd.Wait()
		close(proc.exitDone)
	}()
	lastStderr := func(limit int) string {
		tailMu.Lock()
		defer tailMu.Unlock()
		text := stderrTail
		if len(text) > limit {
			text = text[len(text)-limit:]
		}
		return text
	}
	getStdoutTail := func() string {
		tailMu.Lock()
		defer tailMu.Unlock()
		return stdoutTail
	}
	startTimer := time.NewTimer(serveStartupTimeoutMs * time.Millisecond)
	defer startTimer.Stop()
	var passwordTimer *time.Timer
	var passwordTimerC <-chan time.Time
	stopPasswordTimer := func() {
		if passwordTimer != nil {
			passwordTimer.Stop()
			passwordTimer = nil
			passwordTimerC = nil
		}
	}
	defer stopPasswordTimer()
	probeCh := make(chan bool, 1)
	urlReady := ""
	for proc.url == "" {
		select {
		case <-ctx.Done():
			stopServeProcess(cmd, proc.exitDone)
			return nil, errors.New("agent turn aborted")
		case <-proc.exitDone:
			return nil, fmt.Errorf("opencode serve exited with code %s: %s", processExitCodeText(proc.waitErr), lastStderr(400))
		case <-startTimer.C:
			stopServeProcess(cmd, proc.exitDone)
			return nil, fmt.Errorf("opencode serve did not report its listening URL within %dms: %s", serveStartupTimeoutMs, lastStderr(400))
		case <-passwordTimerC:
			passwordTimerC = nil
			passwordTimer = nil
			if urlReady != "" {
				go func(target string) { probeCh <- IsOpencodeV2API(ctx, target) }(urlReady)
			}
		case isV2 := <-probeCh:
			if !isV2 && urlReady != "" {
				proc.url = urlReady
			}
		case <-stdoutNotify:
			tail := getStdoutTail()
			foundURL := ParseServeListeningURL(tail)
			foundPassword := ParseServePassword(tail)
			if foundURL != "" && foundPassword != "" {
				proc.url = foundURL
				proc.password = foundPassword
				break
			}
			if foundURL != "" && urlReady == "" {
				urlReady = foundURL
				if passwordTimer == nil {
					passwordTimer = time.NewTimer(servePasswordGraceMs * time.Millisecond)
					passwordTimerC = passwordTimer.C
				}
			}
		}
	}
	return proc, nil
}

func collapseWhitespace(text string) string {
	return strings.TrimSpace(whitespaceRunPattern.ReplaceAllString(text, " "))
}

func openCodeMaxTextChars(hardLimit int64) int {
	if hardLimit <= 0 {
		return 0
	}
	value := hardLimit / 2
	if value < 1 {
		value = 1
	}
	return int(value)
}

func runOpenCodeServerTurnInner(ctx context.Context, opts TurnOptions) (string, error) {
	proc, err := startOpencodeServe(ctx, opts)
	if err != nil {
		return "", err
	}
	defer stopServeProcess(proc.cmd, proc.exitDone)
	streamJSONMode := opts.OnReasoningChunk != nil || agentstream.AgentSupportsReasoning(opts.AgentName)
	hardLimit := opts.HardOutputBytes
	if hardLimit == 0 {
		if streamJSONMode {
			hardLimit = streamJSONHardBytes
		} else {
			hardLimit = defaultTurnHardBytes
		}
	}
	result, err := RunServerSession(ctx, RunServerSessionOptions{
		BaseURL: proc.url, Password: proc.password, Prompt: opts.Prompt, Model: opts.Model,
		Timeout: opts.Timeout, OnText: opts.OnChunk, OnReasoning: opts.OnReasoningChunk,
		OnActivity: opts.OnActivity, OnSessionID: opts.OnSessionID,
		ResumeSessionID: opts.ResumeSessionID, StrictResume: opts.StrictResume,
		MaxTextChars: openCodeMaxTextChars(hardLimit),
	})
	if err != nil {
		return "", err
	}
	if !result.SawDelta && opts.Logf != nil {
		opts.Logf("opencode serve 未上报增量正文事件（message.part.delta / session.text.delta，正文 %d 字）——"+
			"该版本可能不支持增量事件，本轮按整段返回。", jsLen(result.Text))
	}
	if result.EndedOnFailedTool && result.FailedStep != nil {
		step := result.FailedStep
		failedCmd := openCodeClipChars(collapseWhitespace(step.Detail), 120)
		failedOut := openCodeClipChars(collapseWhitespace(step.OutputDetail), 160)
		message := "turn ended on a failed " + step.Label + " with no follow-up text"
		if failedCmd != "" {
			message += " [cmd: " + failedCmd + "]"
		}
		if failedOut != "" {
			message += " [output: " + failedOut + "]"
		}
		return "", NewTurnIncompleteError(TurnAgentIncompleteCode, result.Text, message,
			&TurnFailedStep{Label: step.Label, Command: failedCmd, Output: failedOut})
	}
	return result.Text, nil
}
