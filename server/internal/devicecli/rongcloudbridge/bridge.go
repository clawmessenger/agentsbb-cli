// Package rongcloudbridge manages the local RongCloud SDK sidecar for the Go
// AgentsBB CLI.
//
// RongCloud has no Go client SDK, so the official JS SDK
// (@rongcloud/imlib-next) runs in a small bundled sidecar executable and
// speaks newline-delimited JSON RPC over stdin/stdout. The Go CLI spawns,
// supervises and talks to that process without opening any network port.
package rongcloudbridge

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// ErrClosed is returned when the sidecar process has exited.
var ErrClosed = errors.New("rongcloudbridge: sidecar is closed")

// Message is an inbound RongCloud message forwarded by the sidecar.
type Message struct {
	ObjectName       string `json:"objectName"`
	FromUserID       string `json:"fromUserId"`
	ToUserID         string `json:"toUserId"`
	TargetID         string `json:"targetId"`
	ConversationType int    `json:"conversationType"`
	Content          string `json:"content"`
	MessageUID       string `json:"messageUId,omitempty"`
}

// Event is a non-message event emitted by the sidecar (ready / connection).
type Event struct {
	Event      string
	State      string
	SelfUserID string
	Version    string
	Code       int
	HasCode    bool
	Message    string
}

type rpcRequest struct {
	Type   string                 `json:"type"`
	ID     string                 `json:"id"`
	Method string                 `json:"method"`
	Params map[string]interface{} `json:"params,omitempty"`
}

type rpcResponse struct {
	Type   string          `json:"type"`
	ID     string          `json:"id"`
	OK     bool            `json:"ok"`
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

type rpcEvent struct {
	Type  string          `json:"type"`
	Event string          `json:"event"`
	Data  json.RawMessage `json:"data"`
}

// Options configures the sidecar process.
type Options struct {
	// BinaryPath is the sidecar executable. Empty resolves via env
	// AGENTSBB_RONGCLOUD_BRIDGE, then "agentsbb-rongcloud-bridge" beside the
	// current executable and finally PATH.
	BinaryPath string
	// Args are optional extra arguments passed to the sidecar (tests use this).
	Args []string
	// Stderr is where sidecar logs are forwarded. Nil drops them.
	Stderr io.Writer
	// SysProcAttr optionally customizes child process creation (process group,
	// job object, detached/no-window). Nil uses the default Go attributes.
	SysProcAttr *syscall.SysProcAttr
	// Env adds extra environment variables (KEY=VALUE) to the child process.
	Env []string
	// LosslessMessages blocks the stdout reader when the inbound buffer is
	// full instead of dropping message events. Use only when the consumer is
	// guaranteed to drain (the shared in-process agent host fans out via
	// unbounded per-agent queues); the default keeps the historical
	// drop-when-full behavior for standalone runtimes.
	LosslessMessages bool
}

// Bridge is a running sidecar process.
type Bridge struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	cancel context.CancelFunc

	mu       sync.Mutex
	nextID   atomic.Uint64
	pending  map[string]chan rpcResponse
	closed   bool
	closeErr error
	done     chan struct{}

	messages   chan Message
	events     chan Event
	ready      chan struct{}
	readyOnce  sync.Once
	selfUserID string
	lossless   bool
}

// Start launches the sidecar and returns a handle ready to issue RPCs.
func Start(ctx context.Context, opts Options) (*Bridge, error) {
	bin, err := resolveBinary(opts.BinaryPath)
	if err != nil {
		return nil, err
	}
	runCtx, cancel := context.WithCancel(ctx)
	cmd := exec.CommandContext(runCtx, bin, opts.Args...)
	cmd.SysProcAttr = opts.SysProcAttr
	if len(opts.Env) > 0 {
		cmd.Env = append(os.Environ(), opts.Env...)
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		return nil, fmt.Errorf("rongcloudbridge: stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		return nil, fmt.Errorf("rongcloudbridge: stdout pipe: %w", err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		cancel()
		return nil, fmt.Errorf("rongcloudbridge: stderr pipe: %w", err)
	}
	if err := cmd.Start(); err != nil {
		cancel()
		return nil, fmt.Errorf("rongcloudbridge: start %s: %w", bin, err)
	}
	messageBuffer := 128
	if opts.LosslessMessages {
		messageBuffer = 1024
	}
	b := &Bridge{
		cmd:      cmd,
		stdin:    stdin,
		cancel:   cancel,
		pending:  make(map[string]chan rpcResponse),
		done:     make(chan struct{}),
		messages: make(chan Message, messageBuffer),
		events:   make(chan Event, 32),
		ready:    make(chan struct{}),
		lossless: opts.LosslessMessages,
	}
	go b.readStdout(stdout)
	go b.forwardStderr(stderr, opts.Stderr)
	go b.wait()
	return b, nil
}

// EmbeddedBinary is the sidecar executable baked into the Go binary at build
// time (build tag agentsbb_embed_bridge).
type EmbeddedBinary struct {
	Data    []byte
	Version string
}

var embeddedBinary atomic.Pointer[EmbeddedBinary]

// RegisterEmbedded records the embedded sidecar bundle. Empty data is ignored
// so non-embedded builds keep the external binary fallback path.
func RegisterEmbedded(data []byte, version string) {
	if len(data) == 0 {
		return
	}
	embeddedBinary.Store(&EmbeddedBinary{Data: data, Version: version})
}

func EmbeddedRegistered() bool { return embeddedBinary.Load() != nil }

func resolveBinary(explicit string) (string, error) {
	return resolveBinaryWithEmbedded(explicit, embeddedBinary.Load())
}

// ResolveBinaryPath resolves the sidecar executable the same way Start does
// (explicit > AGENTSBB_RONGCLOUD_BRIDGE > embedded > beside executable > PATH).
// Callers that hand the path to another process (e.g. rc-hub serve) use this
// so embedded builds pass the extracted executable.
func ResolveBinaryPath(explicit string) (string, error) {
	return resolveBinary(explicit)
}

func resolveBinaryWithEmbedded(explicit string, embedded *EmbeddedBinary) (string, error) {
	if explicit != "" {
		return explicit, nil
	}
	if env := os.Getenv("AGENTSBB_RONGCLOUD_BRIDGE"); env != "" {
		return env, nil
	}
	var embedErr error
	if embedded != nil && len(embedded.Data) > 0 {
		path, err := extractEmbeddedBinary(embedded)
		if err == nil {
			return path, nil
		}
		embedErr = err
	}
	if exe, err := os.Executable(); err == nil {
		dir := filepath.Dir(exe)
		name := "agentsbb-rongcloud-bridge"
		if strings.HasSuffix(strings.ToLower(exe), ".exe") {
			name += ".exe"
		}
		candidate := filepath.Join(dir, name)
		if _, err := os.Stat(candidate); err == nil {
			return candidate, nil
		}
	}
	if p, err := exec.LookPath("agentsbb-rongcloud-bridge"); err == nil {
		return p, nil
	}
	if embedErr != nil {
		return "", fmt.Errorf("rongcloudbridge: extract embedded sidecar: %w", embedErr)
	}
	return "", errors.New("rongcloudbridge: sidecar binary not found (set AGENTSBB_RONGCLOUD_BRIDGE)")
}

func embeddedCacheDir() string {
	if override := strings.TrimSpace(os.Getenv("AGENTSBB_BRIDGE_CACHE_DIR")); override != "" {
		return override
	}
	if base, err := os.UserCacheDir(); err == nil && base != "" {
		return filepath.Join(base, "agentsbb", "rongcloud-bridge")
	}
	return filepath.Join(os.TempDir(), "agentsbb-rongcloud-bridge")
}

func sanitizeBridgeVersion(version string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(version) {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '.' || r == '_' || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
		if b.Len() >= 40 {
			break
		}
	}
	if b.Len() == 0 {
		return "embedded"
	}
	return b.String()
}

func embeddedBridgeFilename(bundle *EmbeddedBinary) string {
	sum := sha256.Sum256(bundle.Data)
	hash := hex.EncodeToString(sum[:])[:16]
	suffix := ""
	if runtime.GOOS == "windows" {
		suffix = ".exe"
	}
	return "agentsbb-rongcloud-bridge-" + sanitizeBridgeVersion(bundle.Version) + "-" + hash + suffix
}

func cleanupOldEmbeddedBridges(dir, keep string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		name := entry.Name()
		if name == keep || strings.HasSuffix(name, ".tmp") {
			continue
		}
		if strings.HasPrefix(name, "agentsbb-rongcloud-bridge-") {
			_ = os.Remove(filepath.Join(dir, name))
		}
	}
}

func extractEmbeddedBinary(bundle *EmbeddedBinary) (string, error) {
	dir := embeddedCacheDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	name := embeddedBridgeFilename(bundle)
	target := filepath.Join(dir, name)
	size := int64(len(bundle.Data))
	if info, err := os.Stat(target); err == nil && !info.IsDir() && info.Size() == size {
		cleanupOldEmbeddedBridges(dir, name)
		return target, nil
	}
	tmp, err := os.CreateTemp(dir, ".agentsbb-bridge-*.tmp")
	if err != nil {
		return "", err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(bundle.Data); err != nil {
		_ = tmp.Close()
		return "", err
	}
	if err := tmp.Chmod(0o755); err != nil {
		_ = tmp.Close()
		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	if err := os.Rename(tmpName, target); err != nil {
		if info, statErr := os.Stat(target); statErr == nil && !info.IsDir() && info.Size() == size {
			cleanupOldEmbeddedBridges(dir, name)
			return target, nil
		}
		if removeErr := os.Remove(target); removeErr == nil {
			if retryErr := os.Rename(tmpName, target); retryErr == nil {
				cleanupOldEmbeddedBridges(dir, name)
				return target, nil
			}
		}
		return "", err
	}
	cleanupOldEmbeddedBridges(dir, name)
	return target, nil
}

func (b *Bridge) forwardStderr(r io.Reader, w io.Writer) {
	if w == nil {
		_, _ = io.Copy(io.Discard, r)
		return
	}
	_, _ = io.Copy(w, r)
}

func (b *Bridge) readStdout(r io.Reader) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}
		var env struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal(line, &env); err != nil {
			continue
		}
		switch env.Type {
		case "response":
			var resp rpcResponse
			if json.Unmarshal(line, &resp) != nil {
				continue
			}
			b.mu.Lock()
			ch := b.pending[resp.ID]
			delete(b.pending, resp.ID)
			b.mu.Unlock()
			if ch != nil {
				ch <- resp
			}
		case "event":
			var ev rpcEvent
			if json.Unmarshal(line, &ev) != nil {
				continue
			}
			if ev.Event == "message" {
				var msg Message
				if json.Unmarshal(ev.Data, &msg) == nil {
					if b.lossless {
						select {
						case b.messages <- msg:
						case <-b.done:
						}
					} else {
						select {
						case b.messages <- msg:
						default:
						}
					}
				}
				continue
			}
			var data struct {
				State      string `json:"state"`
				SelfUserID string `json:"selfUserId"`
				Version    string `json:"version"`
				Code       *int   `json:"code"`
				Message    string `json:"message"`
			}
			_ = json.Unmarshal(ev.Data, &data)
			event := Event{Event: ev.Event, State: data.State, SelfUserID: data.SelfUserID, Version: data.Version, Message: data.Message}
			if data.Code != nil {
				event.Code = *data.Code
				event.HasCode = true
			}
			if ev.Event == "ready" {
				b.readyOnce.Do(func() { close(b.ready) })
			}
			select {
			case b.events <- event:
			default:
			}
		}
	}
}

func (b *Bridge) wait() {
	err := b.cmd.Wait()
	b.mu.Lock()
	b.closed = true
	b.closeErr = err
	for id, ch := range b.pending {
		close(ch)
		delete(b.pending, id)
	}
	b.mu.Unlock()
	close(b.done)
	b.cancel()
}

// Done is closed when the sidecar process exits.
func (b *Bridge) Done() <-chan struct{} { return b.done }

// PID returns the sidecar process id, or 0 if it has not started.
func (b *Bridge) PID() int {
	if b.cmd == nil || b.cmd.Process == nil {
		return 0
	}
	return b.cmd.Process.Pid
}

// Messages receives inbound RongCloud messages from the sidecar.
func (b *Bridge) Messages() <-chan Message { return b.messages }

// Events receives lifecycle events (ready / connection state changes).
func (b *Bridge) Events() <-chan Event { return b.events }

// WaitReady waits until the sidecar emits its ready frame.
func (b *Bridge) WaitReady(ctx context.Context) error {
	select {
	case <-b.ready:
		return nil
	case <-b.done:
		return ErrClosed
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Call performs one JSON-lines RPC against the sidecar.
func (b *Bridge) Call(ctx context.Context, method string, params map[string]interface{}, out interface{}) error {
	b.mu.Lock()
	if b.closed {
		err := b.closeErr
		b.mu.Unlock()
		if err != nil {
			return fmt.Errorf("%w: %v", ErrClosed, err)
		}
		return ErrClosed
	}
	id := fmt.Sprintf("%d", b.nextID.Add(1))
	ch := make(chan rpcResponse, 1)
	b.pending[id] = ch
	req := rpcRequest{Type: "request", ID: id, Method: method, Params: params}
	line, err := json.Marshal(req)
	if err != nil {
		delete(b.pending, id)
		b.mu.Unlock()
		return err
	}
	line = append(line, '\n')
	_, werr := b.stdin.Write(line)
	b.mu.Unlock()
	if werr != nil {
		b.mu.Lock()
		delete(b.pending, id)
		b.mu.Unlock()
		return fmt.Errorf("rongcloudbridge: write %s: %w", method, werr)
	}
	select {
	case resp, ok := <-ch:
		if !ok {
			if b.closeErr != nil {
				return fmt.Errorf("%w: %v", ErrClosed, b.closeErr)
			}
			return ErrClosed
		}
		if !resp.OK {
			if resp.Error != nil {
				return fmt.Errorf("%s: %s", resp.Error.Code, resp.Error.Message)
			}
			return fmt.Errorf("rongcloudbridge: %s failed", method)
		}
		if out != nil && len(resp.Result) > 0 {
			return json.Unmarshal(resp.Result, out)
		}
		return nil
	case <-ctx.Done():
		b.mu.Lock()
		delete(b.pending, id)
		b.mu.Unlock()
		return ctx.Err()
	case <-b.done:
		return ErrClosed
	}
}

// Connect logs the sidecar into RongCloud and returns this node's RongCloud user id.
func (b *Bridge) Connect(ctx context.Context, appKey, token string) (string, error) {
	return b.ConnectWithCustomTypes(ctx, appKey, token, nil)
}

// ConnectWithCustomTypes is Connect with an optional customTypes list of
// [name, persisted, counted] triples forwarded to the sidecar.
func (b *Bridge) ConnectWithCustomTypes(ctx context.Context, appKey, token string, customTypes [][3]interface{}) (string, error) {
	var out struct {
		SelfUserID string `json:"selfUserId"`
	}
	params := map[string]interface{}{"appKey": appKey, "token": token}
	if len(customTypes) > 0 {
		params["customTypes"] = customTypes
	}
	err := b.Call(ctx, "connect", params, &out)
	if err == nil {
		b.mu.Lock()
		b.selfUserID = out.SelfUserID
		b.mu.Unlock()
	}
	return out.SelfUserID, err
}

// SelfUserID returns the RongCloud user id reported by the last successful
// connect.
func (b *Bridge) SelfUserID() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.selfUserID
}

// SendPrivate sends a message to a private conversation (conversationType 1).
func (b *Bridge) SendPrivate(ctx context.Context, toUserID, objectName, content string) error {
	return b.Call(ctx, "sendMessage", map[string]interface{}{
		"toUserId": toUserID, "objectName": objectName, "content": content,
	}, nil)
}

// SendMessageTo sends into a private (1), group (3) or chatroom (4) conversation.
func (b *Bridge) SendMessageTo(ctx context.Context, conversationType int, targetID, objectName, content string) error {
	return b.Call(ctx, "sendMessageTo", map[string]interface{}{
		"conversationType": conversationType, "targetId": targetID, "objectName": objectName, "content": content,
	}, nil)
}

// Ping checks that the sidecar event loop is responsive.
func (b *Bridge) Ping(ctx context.Context) error {
	return b.Call(ctx, "ping", nil, nil)
}

// Disconnect closes the RongCloud connection but keeps the sidecar process alive.
func (b *Bridge) Disconnect(ctx context.Context) error {
	return b.Call(ctx, "disconnect", nil, nil)
}

// Close sends disconnect (best effort), closes stdin and waits briefly for exit.
func (b *Bridge) Close() error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = b.Disconnect(ctx)
	b.mu.Lock()
	if !b.closed && b.stdin != nil {
		_ = b.stdin.Close()
	}
	b.mu.Unlock()
	select {
	case <-b.done:
	case <-time.After(3 * time.Second):
		b.cancel()
		<-b.done
	}
	return nil
}
