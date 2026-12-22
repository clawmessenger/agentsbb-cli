package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/rchub"
)

const (
	logMaxBytes  = 10 * 1024 * 1024
	logMaxFiles  = 3
	logLineLimit = 4096
)

// hubLogger appends JSON-lines to hub.log and rotates at 10 MiB x 3 files.
type hubLogger struct {
	mu     sync.Mutex
	dir    string
	path   string
	f      *os.File
	size   int64
	rotate bool
}

func newHubLogger(dir string) (*hubLogger, error) {
	l := &hubLogger{dir: dir, path: filepath.Join(dir, rchub.HubLogName), rotate: true}
	if err := l.open(); err != nil {
		return nil, err
	}
	return l, nil
}

func (l *hubLogger) open() error {
	f, err := os.OpenFile(l.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	_ = rchub.HardenPrivateFile(l.path)
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return err
	}
	l.f = f
	l.size = info.Size()
	return nil
}

// Logf writes one sanitized JSON line. It never receives tokens or message content.
func (l *hubLogger) Logf(format string, args ...any) {
	msg := scrubLogText(formatLogf(format, args...))
	if len(msg) > logLineLimit {
		msg = msg[:logLineLimit]
	}
	entry := struct {
		At  string `json:"at"`
		PID int    `json:"pid"`
		Msg string `json:"msg"`
	}{At: time.Now().UTC().Format(time.RFC3339Nano), PID: os.Getpid(), Msg: msg}
	line, err := json.Marshal(entry)
	if err != nil {
		return
	}
	line = append(line, '\n')
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f == nil {
		return
	}
	if l.rotate && l.size+int64(len(line)) > logMaxBytes {
		l.rotateLocked()
	}
	n, err := l.f.Write(line)
	if err == nil {
		l.size += int64(n)
	}
}

func (l *hubLogger) rotateLocked() {
	_ = l.f.Close()
	l.f = nil
	for i := logMaxFiles - 1; i >= 1; i-- {
		src := l.path
		if i > 1 {
			src = l.path + "." + itoa(i-1)
		}
		dst := l.path + "." + itoa(i)
		_ = os.Rename(src, dst)
	}
	_ = os.Remove(l.path)
	if err := l.open(); err != nil {
		l.f = nil
	}
}

func (l *hubLogger) Close() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f != nil {
		_ = l.f.Close()
		l.f = nil
	}
}

func itoa(n int) string {
	if n < 10 {
		return string(rune('0' + n))
	}
	return itoa(n/10) + string(rune('0'+n%10))
}

func formatLogf(format string, args ...any) string {
	if len(args) == 0 {
		return format
	}
	return strings.TrimSpace(fmt.Sprintf(format, args...))
}

var (
	logSecretKV   = regexp.MustCompile(`(?i)(token|appkey|app_key|authorization|auth|content|password|secret)\s*[=:]\s*(?:bearer\s+)?("[^"]*"|\S+)`)
	logLongSecret = regexp.MustCompile(`[A-Za-z0-9+/=_-]{32,}`)
)

// scrubLogText masks credential-ish substrings before they reach hub.log.
func scrubLogText(s string) string {
	s = logSecretKV.ReplaceAllString(s, "$1=****")
	s = logLongSecret.ReplaceAllString(s, "****")
	return s
}

// stderrLogger forwards bridge stderr one sanitized line per JSON log entry.
type stderrLogger struct {
	logf func(string, ...any)
}

func (w stderrLogger) Write(p []byte) (int, error) {
	for _, line := range strings.Split(strings.TrimSpace(string(p)), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			w.logf("bridge stderr: %s", line)
		}
	}
	return len(p), nil
}
