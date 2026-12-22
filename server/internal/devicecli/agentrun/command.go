package agentrun

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/agentstream"
)

const (
	DefaultCommandTimeout        = 30 * time.Second
	DefaultCommandMaxOutputBytes = 256 * 1024
)

type RunAgentCommandOptions struct {
	ExecPath       string
	Argv           []string
	Timeout        time.Duration
	MaxOutputBytes int
	Cwd            string
	// Env nil inherits the device process environment; non-nil replaces it.
	Env      []string
	StopWhen func(partialStdout string) bool
}

type commandChunk struct {
	data []byte
	err  error
}

func readPipeChunks(pipe io.Reader, out chan<- commandChunk, stop <-chan struct{}) {
	defer close(out)
	buf := make([]byte, 32*1024)
	for {
		n, err := pipe.Read(buf)
		if n > 0 {
			chunk := make([]byte, n)
			copy(chunk, buf[:n])
			select {
			case out <- commandChunk{data: chunk}:
			case <-stop:
				return
			}
		}
		if err != nil {
			select {
			case out <- commandChunk{err: err}:
			case <-stop:
			}
			return
		}
	}
}

// RunAgentCommand runs a short non-interactive agent subcommand (such as
// opencode models) and returns stdout, falling back to stderr on a clean empty
// stdout. StopWhen allows commands that never exit after printing their frame.
func RunAgentCommand(ctx context.Context, opts RunAgentCommandOptions) (string, error) {
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = DefaultCommandTimeout
	}
	maxBytes := opts.MaxOutputBytes
	if maxBytes <= 0 {
		maxBytes = DefaultCommandMaxOutputBytes
	}
	invocation := BuildSpawnInvocation(opts.ExecPath, opts.Argv)
	cmd := exec.Command(invocation.File, invocation.Args...)
	if opts.Cwd != "" {
		cmd.Dir = opts.Cwd
	}
	if opts.Env != nil {
		cmd.Env = opts.Env
	}
	if hidden := hiddenWindowAttr(); hidden != nil {
		cmd.SysProcAttr = hidden
	}
	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		return "", err
	}
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		return "", err
	}
	if err := cmd.Start(); err != nil {
		return "", err
	}
	stdoutCh := make(chan commandChunk, 16)
	stderrCh := make(chan commandChunk, 16)
	stopCh := make(chan struct{})
	var stopOnce sync.Once
	stopReading := func() { stopOnce.Do(func() { close(stopCh) }) }
	var readers sync.WaitGroup
	readers.Add(2)
	go func() { defer readers.Done(); readPipeChunks(stdoutPipe, stdoutCh, stopCh) }()
	go func() { defer readers.Done(); readPipeChunks(stderrPipe, stderrCh, stopCh) }()
	waitCh := make(chan error, 1)
	go func() {
		readers.Wait()
		waitCh <- cmd.Wait()
	}()

	var chunks [][]byte
	totalBytes := 0
	var stderrRecent strings.Builder
	var stderrChunks []byte
	timer := time.NewTimer(timeout)
	defer timer.Stop()

	reapAfterKill := func() {
		select {
		case <-waitCh:
		case <-time.After(2 * time.Second):
		}
	}
	finishStopWhen := func(snapshot string) (string, error) {
		stopReading()
		killProcessTree(cmd)
		reapAfterKill()
		return snapshot, nil
	}

	for stdoutCh != nil || stderrCh != nil {
		select {
		case <-ctx.Done():
			stopReading()
			killProcessTree(cmd)
			reapAfterKill()
			return "", ctx.Err()
		case <-timer.C:
			stopReading()
			killProcessTree(cmd)
			reapAfterKill()
			return "", fmt.Errorf("agent command timeout after %dms", timeout.Milliseconds())
		case chunk, ok := <-stdoutCh:
			if !ok {
				stdoutCh = nil
				continue
			}
			if chunk.err != nil {
				continue
			}
			if totalBytes >= maxBytes {
				continue
			}
			data := chunk.data
			room := maxBytes - totalBytes
			if len(data) > room {
				data = agentstream.TrimIncompleteUTF8Tail(data[:room])
			}
			chunks = append(chunks, data)
			totalBytes += len(data)
			if opts.StopWhen != nil {
				snapshot := joinChunks(chunks)
				if opts.StopWhen(snapshot) {
					return finishStopWhen(snapshot)
				}
			}
		case chunk, ok := <-stderrCh:
			if !ok {
				stderrCh = nil
				continue
			}
			if chunk.err != nil {
				continue
			}
			text := string(chunk.data)
			stderrRecent.WriteString(text)
			if stderrRecent.Len() > 4000 {
				recent := stderrRecent.String()
				runes := []rune(recent)
				if len(runes) > 2000 {
					recent = string(runes[len(runes)-2000:])
				}
				stderrRecent.Reset()
				stderrRecent.WriteString(recent)
			}
			room := maxBytes - len(stderrChunks)
			if room > 0 {
				data := chunk.data
				if len(data) > room {
					data = data[:room]
				}
				stderrChunks = append(stderrChunks, data...)
			}
		}
	}

	var waitErr error
	select {
	case waitErr = <-waitCh:
	case <-ctx.Done():
		stopReading()
		killProcessTree(cmd)
		reapAfterKill()
		return "", ctx.Err()
	case <-timer.C:
		stopReading()
		killProcessTree(cmd)
		reapAfterKill()
		return "", fmt.Errorf("agent command timeout after %dms", timeout.Milliseconds())
	}
	stdout := joinChunks(chunks)
	if waitErr == nil {
		if strings.TrimSpace(stdout) == "" && len(stderrChunks) > 0 {
			return string(stderrChunks), nil
		}
		return stdout, nil
	}
	code := -1
	var exitErr *exec.ExitError
	if errors.As(waitErr, &exitErr) && exitErr.ProcessState != nil {
		code = exitErr.ProcessState.ExitCode()
	}
	stderr := stderrRecent.String()
	return "", fmt.Errorf("agent command exited with code %d: %s", code, stderr)
}

func joinChunks(chunks [][]byte) string {
	var builder strings.Builder
	total := 0
	for _, chunk := range chunks {
		total += len(chunk)
	}
	builder.Grow(total)
	for _, chunk := range chunks {
		builder.Write(chunk)
	}
	return builder.String()
}
