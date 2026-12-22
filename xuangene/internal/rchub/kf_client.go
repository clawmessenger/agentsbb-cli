package rchub

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// SwitchEnv is the xuangene feature switch. POC defaults to off; 0/1/unset/
// invalid semantics are frozen (invalid logs a warning and uses the default).
const SwitchEnv = "XUANGENE_RC_HUB"

// ParseSwitch resolves XUANGENE_RC_HUB. The returned warning is non-empty for
// an invalid value (caller logs it; the default is used).
func ParseSwitch(raw string) (enabled bool, warning string) {
	switch raw {
	case "1":
		return true, ""
	case "0", "":
		// TODO(GA): per architect ruling, once POC graduates an unset value
		// defaults to enabled (true); POC keeps it off.
		return false, ""
	default:
		return false, fmt.Sprintf("invalid %s value %q; using default", SwitchEnv, raw)
	}
}

// Credentials are the RongCloud account values used only in memory and IPC.
// They must never be logged, written to disk, or passed in argv.
type Credentials struct {
	AppKey string
	UserID string
	Token  string
}

// DegradeError carries one of the frozen degrade reasons.
type DegradeError struct {
	Reason string
	Err    error
}

func (e *DegradeError) Error() string {
	if e.Err != nil {
		return e.Reason + ": " + e.Err.Error()
	}
	return e.Reason
}
func (e *DegradeError) Unwrap() error { return e.Err }

// ManagerConfig wires the thin client into xuangene's daemon. Credentials are
// fetched lazily (POST /api/kf/im/token) and refreshed once on auth_failed.
type ManagerConfig struct {
	RootDir       string // --hub-dir override (RC_HUB_DIR handled inside)
	HubPath       string // --hub-path / XUANGENE_RC_HUB_PATH
	BridgePath    string // --bridge-path / XUANGENE_BRIDGE_PATH
	ExePath       string // xuangene executable for same-dir lookup
	ClientVersion string
	ClientPID     int
	IdleTimeout   time.Duration
	Credentials   func(ctx context.Context) (Credentials, error)
	OnMessage     func(MessageData)
	Logf          func(format string, args ...any)

	// attach/ensure budgets are vars so tests can shrink them.
	attachTimeout time.Duration
	ensureTimeout time.Duration
	dial          func(ctx context.Context, endpoint string) (net.Conn, error)
}

// HubMeta mirrors the frozen hub.json pointer (never contains credentials).
type HubMeta struct {
	ProtocolVersion int    `json:"protocolVersion"`
	HubVersion      string `json:"hubVersion"`
	PID             int    `json:"pid"`
	Endpoint        string `json:"endpoint"`
	StartedAt       string `json:"startedAt"`
	AccountKey      string `json:"accountKey"`
}

// HubRootDir resolves the shared hub root (not the account directory).
func HubRootDir(explicit string) string {
	if explicit != "" {
		return explicit
	}
	if env := os.Getenv("RC_HUB_DIR"); env != "" {
		return env
	}
	if runtime.GOOS == "windows" {
		if local := os.Getenv("LOCALAPPDATA"); local != "" {
			return filepath.Join(local, "agentsbb", "rc-hub")
		}
	}
	base := os.Getenv("XDG_RUNTIME_DIR")
	if base == "" {
		if home, err := os.UserHomeDir(); err == nil {
			base = filepath.Join(home, ".cache")
		} else {
			base = os.TempDir()
		}
	}
	return filepath.Join(base, "agentsbb", "rc-hub")
}

func binaryName(base string) string {
	if runtime.GOOS == "windows" {
		return base + ".exe"
	}
	return base
}

func executableFile(path string) bool {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return false
	}
	if runtime.GOOS == "windows" {
		return true
	}
	return info.Mode().Perm()&0o111 != 0
}

// findBinary implements explicit > env > same dir as xuangene > PATH.
func findBinary(explicit, envKey, exePath, base string) string {
	name := binaryName(base)
	if explicit != "" {
		if executableFile(explicit) {
			return explicit
		}
		return ""
	}
	if env := os.Getenv(envKey); env != "" {
		if executableFile(env) {
			return env
		}
		return ""
	}
	if exePath != "" {
		p := filepath.Join(filepath.Dir(exePath), name)
		if executableFile(p) {
			return p
		}
	}
	if p, err := exec.LookPath(name); err == nil && executableFile(p) {
		return p
	}
	return ""
}

func readHubToken(accountDir string) (string, error) {
	if err := checkPrivateDir(accountDir); err != nil {
		return "", err
	}
	path := filepath.Join(accountDir, "hub.token")
	if err := checkPrivateFile(path); err != nil {
		return "", err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	tok := strings.TrimRight(string(data), "\r\n")
	if tok == "" {
		return "", errors.New("empty hub.token")
	}
	return tok, nil
}

func readHubMeta(accountDir string) (HubMeta, error) {
	data, err := os.ReadFile(filepath.Join(accountDir, "hub.json"))
	if err != nil {
		return HubMeta{}, err
	}
	var meta HubMeta
	if err := json.Unmarshal(data, &meta); err != nil {
		return HubMeta{}, err
	}
	return meta, nil
}

// Manager owns the thin client lifecycle and the additive rc_hub status.
type Manager struct {
	cfg ManagerConfig

	mu     sync.Mutex
	status RcHubStatus
}

// NewManager starts with enabled=true attached=false and empty degradeReason
// (contract: enabled but not yet attached).
func NewManager(cfg ManagerConfig) *Manager {
	if cfg.IdleTimeout <= 0 {
		cfg.IdleTimeout = IdleTimeout
	}
	if cfg.dial == nil {
		// Production uses validated dialEndpoint; tests may inject cfg.dial.
	}
	if cfg.attachTimeout <= 0 {
		cfg.attachTimeout = AttachTimeout
	}
	if cfg.ensureTimeout <= 0 {
		cfg.ensureTimeout = EnsureTimeout
	}
	if cfg.ClientVersion == "" {
		cfg.ClientVersion = "0.0.0"
	}
	if cfg.ClientPID <= 0 {
		cfg.ClientPID = os.Getpid()
	}
	return &Manager{cfg: cfg, status: RcHubStatus{Enabled: true}}
}

// Status returns a snapshot for /health and `daemon status --output json`.
func (m *Manager) Status() RcHubStatus {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.status
}

func (m *Manager) setStatus(s RcHubStatus) {
	m.mu.Lock()
	m.status = s
	m.mu.Unlock()
}

func (m *Manager) setDegraded(reason string) {
	m.setStatus(DegradedRcHubStatus(reason))
}

func (m *Manager) logf(format string, args ...any) {
	if m.cfg.Logf != nil {
		m.cfg.Logf(format, args...)
	}
}

type attachError struct {
	reason       string
	unauthorized bool
}

func (e *attachError) Error() string { return e.reason }

type session struct {
	m    *Manager
	conn net.Conn
	br   *bufio.Reader
	dir  string

	writeMu sync.Mutex
	nextID  atomic.Int64

	mu            sync.Mutex
	pending       map[int64]chan Response
	hello         HelloResult
	state         atomic.Value // string
	fatal         string
	authAttempted bool
	authInFlight  bool
	closed        bool
	done          chan struct{}
	closeOnce     sync.Once
}

// Run reconnects until ctx is cancelled, degrading to pure polling whenever
// the hub cannot be attached. It never blocks sends and never panics on hub
// failures.
func (m *Manager) Run(ctx context.Context) {
	backoff := 500 * time.Millisecond
	rapidFailures := 0

	for ctx.Err() == nil {
		creds, err := m.loadCredentials(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			reason := DegradeNoCredentials
			var de *DegradeError
			if errors.As(err, &de) {
				reason = de.Reason
			} else if ctx.Err() == nil {
				m.logf("rc-hub credentials failed: %v", err)
			}
			m.setDegraded(reason)
			if !sleepCtx(ctx, advanceBackoff(&backoff, &rapidFailures)) {
				return
			}
			continue
		}

		accountKey, err := AccountKey(creds.AppKey, creds.UserID)
		if err != nil {
			m.setDegraded(DegradeInvalidConfig)
			if !sleepCtx(ctx, advanceBackoff(&backoff, &rapidFailures)) {
				return
			}
			continue
		}
		root := HubRootDir(m.cfg.RootDir)
		accountDir := filepath.Join(root, accountKey)
		endpoint, err := endpointFor(accountDir, accountKey)
		if err != nil {
			m.setDegraded(DegradeInvalidConfig)
			if !sleepCtx(ctx, advanceBackoff(&backoff, &rapidFailures)) {
				return
			}
			continue
		}

		sess, reason := m.attachOrEnsure(ctx, creds, accountDir, endpoint)
		if reason != "" {
			if ctx.Err() != nil {
				return
			}
			m.setDegraded(reason)
			if !sleepCtx(ctx, advanceBackoff(&backoff, &rapidFailures)) {
				return
			}
			continue
		}

		rapidFailures = 0
		backoff = 500 * time.Millisecond
		meta, _ := readHubMeta(accountDir)
		m.setStatus(RcHubStatus{
			Enabled:         true,
			Attached:        true,
			PID:             meta.PID,
			HubVersion:      sess.hello.HubVersion,
			ProtocolVersion: sess.hello.ProtocolVersion,
			ConnectionState: sess.connState(),
		})

		sess.run(ctx)
		sess.close()
		if ctx.Err() != nil {
			return
		}
		if err := sess.fatalReason(); err != "" {
			m.setDegraded(err)
			if !sleepCtx(ctx, advanceBackoff(&backoff, &rapidFailures)) {
				return
			}
		} else {
			m.setDegraded(DegradeHubUnavailable)
			if !sleepCtx(ctx, advanceBackoff(&backoff, &rapidFailures)) {
				return
			}
		}
	}
}

func (m *Manager) loadCredentials(ctx context.Context) (Credentials, error) {
	if m.cfg.Credentials == nil {
		return Credentials{}, &DegradeError{Reason: DegradeNoCredentials}
	}
	creds, err := m.cfg.Credentials(ctx)
	if err != nil {
		return Credentials{}, err
	}
	if creds.AppKey == "" || creds.UserID == "" {
		return Credentials{}, &DegradeError{Reason: DegradeInvalidConfig}
	}
	if creds.Token == "" {
		return Credentials{}, &DegradeError{Reason: DegradeNoCredentials}
	}
	return creds, nil
}

func advanceBackoff(backoff *time.Duration, rapid *int) time.Duration {
	delay := *backoff
	*rapid++
	if *rapid >= 5 {
		*backoff = 60 * time.Second
	} else {
		next := *backoff * 2
		if next > 30*time.Second {
			next = 30 * time.Second
		}
		*backoff = next
	}
	return delay
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func (m *Manager) attachOrEnsure(ctx context.Context, creds Credentials, accountDir, endpoint string) (*session, string) {
	sess, aerr := m.tryAttach(ctx, creds, accountDir, endpoint)
	if aerr == nil {
		return sess, ""
	}
	if aerr.reason == DegradeProtocolMismatch {
		return nil, DegradeProtocolMismatch
	}

	if err := m.ensureHub(ctx, accountDir, endpoint); err != nil {
		return nil, DegradeHubUnavailable
	}
	deadline := time.Now().Add(m.cfg.ensureTimeout)
	for {
		if ctx.Err() != nil {
			return nil, DegradeHubUnavailable
		}
		sess, aerr = m.tryAttach(ctx, creds, accountDir, endpoint)
		if aerr == nil {
			return sess, ""
		}
		if aerr.reason == DegradeProtocolMismatch {
			return nil, DegradeProtocolMismatch
		}
		if time.Now().After(deadline) {
			return nil, DegradeHubUnavailable
		}
		if !sleepCtx(ctx, 100*time.Millisecond) {
			return nil, DegradeHubUnavailable
		}
	}
}

// tryAttach reads hub.token, performs hello, and retries once after re-reading
// the token on unauthorized (hub restart rotates it).
func (m *Manager) tryAttach(ctx context.Context, creds Credentials, accountDir, endpoint string) (*session, *attachError) {
	tok, err := readHubToken(accountDir)
	if err != nil {
		return nil, &attachError{reason: DegradeHubUnavailable}
	}
	sess, aerr := m.attachOnce(ctx, creds, accountDir, endpoint, tok)
	if aerr != nil && aerr.unauthorized {
		tok, err = readHubToken(accountDir)
		if err != nil {
			return nil, &attachError{reason: DegradeHubUnavailable}
		}
		sess, aerr = m.attachOnce(ctx, creds, accountDir, endpoint, tok)
	}
	return sess, aerr
}

func (m *Manager) attachOnce(ctx context.Context, creds Credentials, accountDir, endpoint, hubToken string) (*session, *attachError) {
	attachCtx, cancel := context.WithTimeout(ctx, m.cfg.attachTimeout)
	defer cancel()
	dial := m.cfg.dial
	if dial == nil {
		// Validate the endpoint's parent dir and socket before sending the
		// RongCloud token to it (prevents forged hub sockets in /tmp).
		if err := validateEndpoint(endpoint); err != nil {
			m.logf("rc-hub endpoint rejected by permission check: %v", err)
			return nil, &attachError{reason: DegradeHubUnavailable}
		}
		dial = dialEndpoint
	}
	conn, err := dial(attachCtx, endpoint)
	if err != nil {
		return nil, &attachError{reason: DegradeHubUnavailable}
	}
	ok := false
	defer func() {
		if !ok {
			_ = conn.Close()
		}
	}()
	if deadline, okDL := attachCtx.Deadline(); okDL {
		_ = conn.SetDeadline(deadline)
	}

	hello := HelloParams{
		ProtocolVersion: ProtocolVersion,
		Client:          ClientInfo{Name: "xuangene", Version: m.cfg.ClientVersion, PID: m.cfg.ClientPID},
		AppKey:          creds.AppKey,
		UserID:          creds.UserID,
		Token:           creds.Token,
		Auth:            hubToken,
		Subscribe:       []string{ObjectNameTeam},
	}
	if err := WriteFrame(conn, Request{ID: 1, Method: MethodHello, Params: mustMarshal(hello)}); err != nil {
		return nil, &attachError{reason: DegradeHubUnavailable}
	}
	br := bufio.NewReader(conn)
	var helloResult HelloResult
	gotHello := false
	var snap ConnectionData
	gotSnap := false
	for !gotHello || !gotSnap {
		line, err := ReadFrame(br)
		if err != nil {
			return nil, &attachError{reason: DegradeHubUnavailable}
		}
		frame, err := DecodeFrame(line)
		if err != nil {
			return nil, &attachError{reason: DegradeHubUnavailable}
		}
		switch frame.Kind {
		case FrameResponse:
			resp := *frame.Response
			if resp.ID != 1 {
				continue
			}
			if resp.Error != nil {
				code := resp.Error.Code
				if code == ErrCodeUnauthorized {
					return nil, &attachError{reason: DegradeHubUnavailable, unauthorized: true}
				}
				if code == ErrCodeProtocolMismatch {
					return nil, &attachError{reason: DegradeProtocolMismatch}
				}
				return nil, &attachError{reason: DegradeHubUnavailable}
			}
			if err := json.Unmarshal(resp.Result, &helloResult); err != nil || helloResult.ProtocolVersion != ProtocolVersion {
				return nil, &attachError{reason: DegradeHubUnavailable}
			}
			gotHello = true
		case FrameEvent:
			if frame.Event.Event != EventConnection {
				continue
			}
			if err := json.Unmarshal(frame.Event.Params, &snap); err != nil || !validConnState(snap.State) {
				return nil, &attachError{reason: DegradeHubUnavailable}
			}
			gotSnap = true
		default:
			return nil, &attachError{reason: DegradeHubUnavailable}
		}
	}
	_ = conn.SetDeadline(time.Time{})
	ok = true

	s := &session{
		m:       m,
		conn:    conn,
		br:      br,
		dir:     accountDir,
		hello:   helloResult,
		pending: make(map[int64]chan Response),
		done:    make(chan struct{}),
	}
	s.state.Store(snap.State)
	return s, nil
}

func validConnState(state string) bool {
	switch state {
	case StateConnected, StateConnecting, StateDisconnected, StateAuthFailed:
		return true
	}
	return false
}

func mustMarshal(v any) json.RawMessage {
	data, _ := json.Marshal(v)
	return data
}

func (m *Manager) ensureHub(ctx context.Context, accountDir, endpoint string) error {
	if !ensurePrivateDir(accountDir) {
		return errors.New("unsafe account directory")
	}
	if endpointDir := filepath.Dir(endpoint); endpointDir != accountDir {
		// The unix fallback directory lives under /tmp. If it already exists,
		// it must be ours and 0700; never blindly reuse a foreign directory.
		if _, err := os.Lstat(endpointDir); err == nil {
			if err := checkPrivateDir(endpointDir); err != nil {
				m.logf("rc-hub fallback directory rejected: %v", err)
				return err
			}
		} else if !os.IsNotExist(err) {
			return err
		}
	}
	hubPath := findBinary(m.cfg.HubPath, "XUANGENE_RC_HUB_PATH", m.cfg.ExePath, HubBinaryName)
	if hubPath == "" {
		m.logf("rc-hub binary not found; falling back to polling")
		return errors.New("hub binary unavailable")
	}
	bridgePath := findBinary(m.cfg.BridgePath, "XUANGENE_BRIDGE_PATH", m.cfg.ExePath, BridgeBinaryName)
	if bridgePath == "" {
		m.logf("rc-bridge binary not found; falling back to polling")
		return errors.New("bridge binary unavailable")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	args := []string{"serve", "--dir", accountDir, "--bridge-path", bridgePath,
		"--idle-timeout", fmt.Sprintf("%ds", int(m.cfg.IdleTimeout/time.Second))}
	// Do NOT use CommandContext: the hub is shared across clients and owns its
	// own idle lifecycle. Killing it on this client's ctx cancellation would
	// disrupt other attached clients.
	cmd := exec.Command(hubPath, args...)
	cmd.SysProcAttr = detachedSysProcAttr()
	if err := cmd.Start(); err != nil {
		m.logf("start rc-hub failed: %v", err)
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

func ensurePrivateDir(path string) bool {
	if _, err := os.Lstat(path); err == nil {
		return checkPrivateDir(path) == nil
	} else if !os.IsNotExist(err) {
		return false
	}
	if err := os.MkdirAll(path, 0o700); err != nil {
		return false
	}
	return checkPrivateDir(path) == nil
}

func (s *session) run(ctx context.Context) {
	go func() {
		<-ctx.Done()
		s.close()
	}()
	s.readLoop()
}

func (s *session) close() {
	s.closeOnce.Do(func() {
		s.mu.Lock()
		s.closed = true
		s.mu.Unlock()
		close(s.done)
		_ = s.conn.Close()
	})
}

func (s *session) fatalReason() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.fatal
}

func (s *session) connState() string {
	v, _ := s.state.Load().(string)
	return v
}

func (s *session) readLoop() {
	for {
		line, err := ReadFrame(s.br)
		if err != nil {
			return
		}
		frame, err := DecodeFrame(line)
		if err != nil {
			return
		}
		switch frame.Kind {
		case FrameResponse:
			resp := *frame.Response
			if resp.ID == 0 {
				continue
			}
			s.mu.Lock()
			ch := s.pending[resp.ID]
			s.mu.Unlock()
			if ch != nil {
				select {
				case ch <- resp:
				default:
				}
			}
		case FrameEvent:
			switch frame.Event.Event {
			case EventConnection:
				var c ConnectionData
				if json.Unmarshal(frame.Event.Params, &c) != nil || !validConnState(c.State) {
					continue
				}
				s.handleConnection(c)
			case EventMessage:
				var msg MessageData
				if json.Unmarshal(frame.Event.Params, &msg) != nil {
					continue
				}
				if s.m.cfg.OnMessage != nil {
					s.m.cfg.OnMessage(msg)
				}
			}
		}
	}
}

func (s *session) handleConnection(c ConnectionData) {
	s.state.Store(c.State)
	s.m.mu.Lock()
	s.m.status.ConnectionState = c.State
	s.m.mu.Unlock()
	if c.State == StateConnected {
		s.mu.Lock()
		s.authAttempted = false
		s.authInFlight = false
		s.mu.Unlock()
		return
	}
	if c.State == StateAuthFailed {
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			return
		}
		if s.authInFlight {
			s.mu.Unlock()
			return
		}
		if s.authAttempted {
			s.fatal = DegradeTokenRejected
			s.mu.Unlock()
			s.close()
			return
		}
		s.authInFlight = true
		s.authAttempted = true
		s.mu.Unlock()
		go s.refreshToken()
	}
}

func (s *session) refreshToken() {
	ctx, cancel := context.WithTimeout(context.Background(), RPCTimeout)
	defer cancel()
	if s.m.cfg.Credentials == nil {
		s.degrade(DegradeTokenRejected)
		return
	}
	creds, err := s.m.cfg.Credentials(ctx)
	if err != nil {
		var de *DegradeError
		if errors.As(err, &de) {
			s.degrade(de.Reason)
		} else {
			s.degrade(DegradeTokenRejected)
		}
		return
	}
	if creds.AppKey == "" || creds.UserID == "" || creds.Token == "" {
		s.degrade(DegradeTokenRejected)
		return
	}
	// Account switch: drop this session; the next attach uses the new account.
	key, err := AccountKey(creds.AppKey, creds.UserID)
	if err != nil || filepath.Base(s.dir) != key {
		s.close()
		return
	}
	result, err := s.call(ctx, MethodUpdateToken, UpdateTokenParams{
		AppKey: creds.AppKey, UserID: creds.UserID, Token: creds.Token,
	})
	if err != nil {
		s.degrade(DegradeTokenRejected)
		return
	}
	var upd UpdateTokenResult
	if json.Unmarshal(result, &upd) != nil || !upd.OK || upd.ConnectionState != StateConnecting {
		s.degrade(DegradeTokenRejected)
		return
	}
	s.mu.Lock()
	s.authInFlight = false
	s.mu.Unlock()
}

func (s *session) degrade(reason string) {
	s.mu.Lock()
	s.fatal = reason
	s.mu.Unlock()
	s.close()
}

func (s *session) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	id := s.nextID.Add(1)
	ch := make(chan Response, 1)
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil, errors.New("session closed")
	}
	s.pending[id] = ch
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.pending, id)
		s.mu.Unlock()
	}()

	s.writeMu.Lock()
	err := WriteFrame(s.conn, Request{ID: id, Method: method, Params: mustMarshal(params)})
	s.writeMu.Unlock()
	if err != nil {
		return nil, err
	}
	select {
	case resp := <-ch:
		if resp.Error != nil {
			return nil, fmt.Errorf("rpc %s: %s", method, resp.Error.Code)
		}
		return resp.Result, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-s.done:
		return nil, errors.New("session closed")
	}
}

// SetLoginCredentialsProvider is unused production wiring helper; kept out of
// the public API. The daemon supplies Credentials via ManagerConfig.
