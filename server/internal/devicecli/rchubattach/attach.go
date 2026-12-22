// Package rchubattach is the agentsbb client side of the rc-hub protocol:
// attach/ensure discovery, hello handshake, RPC multiplexing and message/event
// fan-out. It only depends on rchub (protocol + local transport).
package rchubattach

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/rchub"
)

const (
	EnvSwitch     = "AGENTSBB_RC_HUB"
	EnvHubPath    = "AGENTSBB_RC_HUB_PATH"
	EnvBridgePath = "AGENTSBB_BRIDGE_PATH"

	DefaultAttachBudget = 2 * time.Second
	DefaultEnsureBudget = 10 * time.Second
	EnsurePollInterval  = 100 * time.Millisecond
	DefaultEventTimeout = 10 * time.Second

	// Degrade reasons (protocol §8.4).
	ReasonDisabled            = "disabled"
	ReasonNoCredentials       = "no_credentials"
	ReasonUnboundUnihub       = "unbound_unihub"
	ReasonHubUnavailable      = "hub_unavailable"
	ReasonProtocolMismatch    = "protocol_mismatch"
	ReasonTokenRejected       = "token_rejected"
	ReasonUnifiedAccountFalse = "unified_account_false"
	ReasonInvalidConfig       = "invalid_config"
)

// ParseSwitch interprets AGENTSBB_RC_HUB: "1" on, "0" off, unset/empty uses
// the POC default (off), anything else warns and uses the default.
func ParseSwitch(raw string) (enabled bool, warning string) {
	switch strings.TrimSpace(raw) {
	case "1":
		return true, ""
	case "", "0":
		return false, ""
	default:
		return false, fmt.Sprintf("%s=%q is invalid; using default (0)", EnvSwitch, raw)
	}
}

// DegradeError carries one of the protocol §8.4 degrade reasons.
type DegradeError struct {
	Reason string
	Err    error
	// skipEnsure marks errors returned after the hub answered hello with an
	// application error frame: spawning serve cannot fix them (§8.1.4).
	skipEnsure bool
}

func (e *DegradeError) Error() string {
	if e.Err == nil {
		return "rc-hub degraded: " + e.Reason
	}
	return fmt.Sprintf("rc-hub degraded: %s: %v", e.Reason, e.Err)
}

func (e *DegradeError) Unwrap() error { return e.Err }

// DegradeReason extracts the degrade reason from err, or "" when absent.
func DegradeReason(err error) string {
	var de *DegradeError
	if errors.As(err, &de) {
		return de.Reason
	}
	return ""
}

// HubError is a protocol error frame returned by the hub.
type HubError struct {
	Code    string
	Message string
}

func (e *HubError) Error() string { return fmt.Sprintf("rc-hub: %s: %s", e.Code, e.Message) }

// IsHubError reports whether err is a hub error with one of the given codes.
func IsHubError(err error, codes ...string) bool {
	var he *HubError
	if !errors.As(err, &he) {
		return false
	}
	for _, code := range codes {
		if he.Code == code {
			return true
		}
	}
	return false
}

// Message is an inbound RongCloud message delivered by the hub.
type Message struct {
	ObjectName       string `json:"objectName"`
	FromUserID       string `json:"fromUserId"`
	ToUserID         string `json:"toUserId,omitempty"`
	TargetID         string `json:"targetId"`
	ConversationType int    `json:"conversationType"`
	Content          string `json:"content"`
	MessageUID       string `json:"messageUId,omitempty"`
}

// Event is a hub connection state change (§5.2).
type Event struct {
	State      string
	Reason     string
	SelfUserID string
	Code       int
	HasCode    bool
	At         string
}

// AgentsBBSubscriptions returns the protocol allowlist minus xuangene_team:
// agentsbb subscribes to RC:TxtMsg + its 9 custom types.
func AgentsBBSubscriptions() []string {
	all := rchub.AllowedSubscriptions()
	out := make([]string, 0, len(all))
	for _, name := range all {
		if name != "xuangene_team" {
			out = append(out, name)
		}
	}
	return out
}

// Options configures attach/ensure for one account.
type Options struct {
	AccountDir    string
	AppKey        string
	UserID        string
	Token         string
	ClientName    string
	ClientVersion string
	ClientPID     int
	Subscriptions []string
	HubPath       string
	BridgePath    string
	IdleTimeout   time.Duration
	AttachBudget  time.Duration
	EnsureBudget  time.Duration
	Logf          func(format string, args ...any)

	// Test hooks (unexported; used by rchubattach tests only).
	afterUnauthorized func()
	spawnHub          func(hubPath string, args []string) error
}

func (o Options) withDefaults() Options {
	if o.ClientName == "" {
		o.ClientName = "agentsbb"
	}
	if o.ClientVersion == "" {
		o.ClientVersion = "0.0.0"
	}
	if o.ClientPID <= 0 {
		o.ClientPID = os.Getpid()
		if o.ClientPID <= 0 {
			o.ClientPID = 1
		}
	}
	if o.AttachBudget <= 0 {
		o.AttachBudget = DefaultAttachBudget
	}
	if o.EnsureBudget <= 0 {
		o.EnsureBudget = DefaultEnsureBudget
	}
	if o.Logf == nil {
		o.Logf = func(string, ...any) {}
	}
	return o
}

type rawError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type rawFrame struct {
	ID     *int64          `json:"id"`
	Result json.RawMessage `json:"result"`
	Error  *rawError       `json:"error"`
	Event  string          `json:"event"`
	Params json.RawMessage `json:"params"`
}

type deadlineConn interface {
	SetReadDeadline(time.Time) error
	SetWriteDeadline(time.Time) error
}

var errClosed = errors.New("rc-hub: connection closed")

// Client is one authenticated hub connection.
type Client struct {
	conn     rchub.Conn
	br       *bufio.Reader
	hubToken string

	writeMu sync.Mutex
	nextID  atomic.Int64

	mu      sync.Mutex
	pending map[int64]chan rawFrame
	closed  bool

	selfUserID      string
	hubVersion      string
	protocolVersion int
	hubPID          int
	state           string

	events    chan Event
	messages  chan Message
	done      chan struct{}
	closeOnce sync.Once
}

func newClient(conn rchub.Conn, br *bufio.Reader, hubToken string, res helloResult, info rchub.HubInfo) *Client {
	c := &Client{
		conn:            conn,
		br:              br,
		hubToken:        hubToken,
		pending:         make(map[int64]chan rawFrame),
		selfUserID:      res.UserID,
		hubVersion:      res.HubVersion,
		protocolVersion: res.ProtocolVersion,
		hubPID:          info.PID,
		state:           res.ConnectionState,
		events:          make(chan Event, 128),
		messages:        make(chan Message, 512),
		done:            make(chan struct{}),
	}
	go c.readLoop()
	return c
}

type helloResult struct {
	ProtocolVersion int    `json:"protocolVersion"`
	HubVersion      string `json:"hubVersion"`
	UserID          string `json:"userId"`
	ConnectionState string `json:"connectionState"`
}

func (c *Client) readLoop() {
	defer func() {
		c.closeOnce.Do(func() {
			close(c.done)
			c.mu.Lock()
			c.closed = true
			c.mu.Unlock()
		})
	}()
	for {
		line, blank, oversized, err := rchub.ReadFrameLine(c.br, rchub.FrameMaxBytes)
		if err != nil {
			return
		}
		if blank || oversized || len(line) == 0 {
			continue
		}
		var f rawFrame
		if json.Unmarshal(line, &f) != nil {
			continue
		}
		switch {
		case f.Event != "":
			c.dispatchEvent(f.Event, f.Params)
		case f.ID != nil:
			c.mu.Lock()
			ch := c.pending[*f.ID]
			delete(c.pending, *f.ID)
			c.mu.Unlock()
			if ch != nil {
				select {
				case ch <- f:
				default:
				}
			}
		}
	}
}

func (c *Client) dispatchEvent(name string, params json.RawMessage) {
	switch name {
	case rchub.EventMessage:
		var m Message
		if json.Unmarshal(params, &m) == nil {
			select {
			case c.messages <- m:
			default:
			}
		}
	case rchub.EventConnection:
		var p struct {
			State      string `json:"state"`
			Reason     string `json:"reason"`
			SelfUserID string `json:"selfUserId"`
			Code       *int   `json:"code"`
			At         string `json:"at"`
		}
		if json.Unmarshal(params, &p) != nil {
			return
		}
		ev := Event{State: p.State, Reason: p.Reason, SelfUserID: p.SelfUserID, At: p.At}
		if p.Code != nil {
			ev.Code = *p.Code
			ev.HasCode = true
		}
		c.mu.Lock()
		c.state = ev.State
		if ev.SelfUserID != "" {
			c.selfUserID = ev.SelfUserID
		}
		c.mu.Unlock()
		select {
		case c.events <- ev:
		default:
		}
	}
}

// Attach performs one attach attempt: dial + hello within AttachBudget. It
// re-reads hub.token and retries once on unauthorized.
func Attach(ctx context.Context, opts Options) (*Client, error) {
	opts = opts.withDefaults()
	if opts.AccountDir == "" || opts.AppKey == "" || opts.UserID == "" || opts.Token == "" {
		return nil, &DegradeError{Reason: ReasonInvalidConfig, Err: errors.New("missing account dir or credentials")}
	}
	info, err := rchub.ReadHubInfo(opts.AccountDir)
	if err != nil {
		return nil, &DegradeError{Reason: ReasonHubUnavailable, Err: err}
	}
	if info.ProtocolVersion != 0 && info.ProtocolVersion != rchub.ProtocolVersion {
		return nil, &DegradeError{Reason: ReasonProtocolMismatch, Err: fmt.Errorf("hub protocolVersion=%d", info.ProtocolVersion)}
	}
	token, err := rchub.ReadHubToken(opts.AccountDir)
	if err != nil {
		return nil, &DegradeError{Reason: ReasonHubUnavailable, Err: err}
	}
	client, err := dialAndHello(ctx, opts, info, token)
	if err == nil {
		return client, nil
	}
	if !IsHubError(err, rchub.CodeUnauthorized) {
		return nil, err
	}
	// hub may have restarted and rotated hub.token; re-read once and retry.
	if opts.afterUnauthorized != nil {
		opts.afterUnauthorized()
	}
	token2, rerr := rchub.ReadHubToken(opts.AccountDir)
	if rerr != nil {
		return nil, &DegradeError{Reason: ReasonHubUnavailable, Err: rerr}
	}
	client, err2 := dialAndHello(ctx, opts, info, token2)
	if err2 != nil {
		var de *DegradeError
		if errors.As(err2, &de) {
			return nil, de
		}
		if IsHubError(err2, rchub.CodeUnauthorized) {
			return nil, &DegradeError{Reason: ReasonHubUnavailable, Err: err2, skipEnsure: true}
		}
		return nil, &DegradeError{Reason: ReasonHubUnavailable, Err: err2}
	}
	return client, nil
}

func dialAndHello(ctx context.Context, opts Options, info rchub.HubInfo, hubToken string) (*Client, error) {
	if err := ctx.Err(); err != nil {
		return nil, &DegradeError{Reason: ReasonHubUnavailable, Err: err}
	}
	budget := opts.AttachBudget
	conn, err := rchub.DialHub(info.Endpoint, budget)
	if err != nil {
		return nil, &DegradeError{Reason: ReasonHubUnavailable, Err: err}
	}
	if d, ok := conn.(deadlineConn); ok {
		_ = d.SetReadDeadline(time.Now().Add(budget))
		_ = d.SetWriteDeadline(time.Now().Add(budget))
	}
	br := bufio.NewReader(conn)
	params := map[string]any{
		"protocolVersion": rchub.ProtocolVersion,
		"client": map[string]any{
			"name": opts.ClientName, "version": opts.ClientVersion, "pid": opts.ClientPID,
		},
		"appKey": opts.AppKey,
		"userId": opts.UserID,
		"token":  opts.Token,
		"auth":   hubToken,
	}
	if len(opts.Subscriptions) > 0 {
		params["subscribe"] = opts.Subscriptions
	}
	req := map[string]any{"id": int64(1), "method": rchub.MethodHello, "params": params}
	line, err := json.Marshal(req)
	if err != nil {
		_ = conn.Close()
		return nil, &DegradeError{Reason: ReasonInvalidConfig, Err: err}
	}
	line = append(line, '\n')
	if _, err := conn.Write(line); err != nil {
		_ = conn.Close()
		return nil, &DegradeError{Reason: ReasonHubUnavailable, Err: err}
	}
	for {
		frameLine, blank, oversized, rerr := rchub.ReadFrameLine(br, rchub.FrameMaxBytes)
		if rerr != nil {
			_ = conn.Close()
			return nil, &DegradeError{Reason: ReasonHubUnavailable, Err: rerr}
		}
		if blank {
			continue
		}
		if oversized {
			_ = conn.Close()
			return nil, &DegradeError{Reason: ReasonHubUnavailable, Err: errors.New("hello frame too large")}
		}
		var f rawFrame
		if json.Unmarshal(frameLine, &f) != nil {
			_ = conn.Close()
			return nil, &DegradeError{Reason: ReasonHubUnavailable, Err: errors.New("malformed frame")}
		}
		if f.Event != "" || f.ID == nil {
			continue
		}
		if f.Error != nil {
			_ = conn.Close()
			he := &HubError{Code: f.Error.Code, Message: f.Error.Message}
			if f.Error.Code == rchub.CodeUnauthorized {
				return nil, he
			}
			reason := ReasonHubUnavailable
			switch f.Error.Code {
			case rchub.CodeProtocolMismatch:
				reason = ReasonProtocolMismatch
			case rchub.CodeAccountMismatch, rchub.CodeInvalidParams:
				reason = ReasonInvalidConfig
			case rchub.CodeRateLimited, rchub.CodeHubBusy:
				reason = ReasonHubUnavailable
			}
			return nil, &DegradeError{Reason: reason, Err: he, skipEnsure: true}
		}
		var res helloResult
		if err := json.Unmarshal(f.Result, &res); err != nil {
			_ = conn.Close()
			return nil, &DegradeError{Reason: ReasonHubUnavailable, Err: err}
		}
		if d, ok := conn.(deadlineConn); ok {
			_ = d.SetReadDeadline(time.Time{})
			_ = d.SetWriteDeadline(time.Time{})
		}
		return newClient(conn, br, hubToken, res, info), nil
	}
}

// Connect attaches to the account hub, spawning `agentsbb-rc-hub serve` once
// and retrying attach within EnsureBudget when no hub is reachable.
func Connect(ctx context.Context, opts Options) (*Client, error) {
	opts = opts.withDefaults()
	if opts.AccountDir == "" || opts.AppKey == "" || opts.UserID == "" || opts.Token == "" {
		return nil, &DegradeError{Reason: ReasonInvalidConfig, Err: errors.New("missing account dir or credentials")}
	}
	client, err := Attach(ctx, opts)
	if err == nil {
		return client, nil
	}
	if shouldSkipEnsure(err) {
		return nil, err
	}
	hubPath, herr := resolveHubPath(opts.HubPath)
	if herr != nil {
		return nil, &DegradeError{Reason: ReasonHubUnavailable, Err: herr}
	}
	bridgePath, berr := resolveBridgePath(opts.BridgePath)
	if berr != nil {
		return nil, &DegradeError{Reason: ReasonHubUnavailable, Err: berr}
	}
	args := serveArgs(opts.AccountDir, bridgePath, opts.IdleTimeout)
	if opts.spawnHub != nil {
		herr = opts.spawnHub(hubPath, args)
	} else {
		herr = spawnDetached(hubPath, args)
	}
	if herr != nil {
		return nil, &DegradeError{Reason: ReasonHubUnavailable, Err: herr}
	}
	deadline := time.Now().Add(opts.EnsureBudget)
	lastErr := err
	for {
		if c, aerr := Attach(ctx, opts); aerr == nil {
			return c, nil
		} else {
			if shouldSkipEnsure(aerr) {
				return nil, aerr
			}
			lastErr = aerr
		}
		if !time.Now().Before(deadline) {
			return nil, &DegradeError{Reason: ReasonHubUnavailable, Err: fmt.Errorf("hub did not become ready within %s: %w", opts.EnsureBudget, lastErr)}
		}
		select {
		case <-ctx.Done():
			return nil, &DegradeError{Reason: ReasonHubUnavailable, Err: ctx.Err()}
		case <-time.After(EnsurePollInterval):
		}
	}
}

func shouldSkipEnsure(err error) bool {
	switch DegradeReason(err) {
	case ReasonProtocolMismatch, ReasonInvalidConfig:
		return true
	}
	var de *DegradeError
	return errors.As(err, &de) && de.skipEnsure
}

// serveArgs builds the detached serve command line. Credentials are passed
// only later over IPC (hello), never in argv.
func serveArgs(accountDir, bridgePath string, idleTimeout time.Duration) []string {
	args := []string{"serve", "--dir", accountDir, "--bridge-path", bridgePath}
	if idleTimeout > 0 {
		args = append(args, "--idle-timeout", idleTimeout.String())
	}
	return args
}

func resolveHubPath(explicit string) (string, error) {
	candidate := strings.TrimSpace(explicit)
	if candidate == "" {
		candidate = strings.TrimSpace(os.Getenv(EnvHubPath))
	}
	name := "agentsbb-rc-hub"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	if candidate != "" {
		if err := validateBinary(candidate); err != nil {
			return "", err
		}
		return candidate, nil
	}
	if exe, err := os.Executable(); err == nil {
		beside := filepath.Join(filepath.Dir(exe), name)
		if validateBinary(beside) == nil {
			return beside, nil
		}
	}
	if found, err := exec.LookPath("agentsbb-rc-hub"); err == nil {
		return found, nil
	}
	return "", errors.New("agentsbb-rc-hub binary not found (set AGENTSBB_RC_HUB_PATH or place it beside the executable)")
}

func resolveBridgePath(explicit string) (string, error) {
	candidate := strings.TrimSpace(explicit)
	if candidate == "" {
		candidate = strings.TrimSpace(os.Getenv(EnvBridgePath))
	}
	name := "agentsbb-rongcloud-bridge"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	if candidate != "" {
		if err := validateBinary(candidate); err != nil {
			return "", err
		}
		return candidate, nil
	}
	if exe, err := os.Executable(); err == nil {
		beside := filepath.Join(filepath.Dir(exe), name)
		if validateBinary(beside) == nil {
			return beside, nil
		}
	}
	if found, err := exec.LookPath("agentsbb-rongcloud-bridge"); err == nil {
		return found, nil
	}
	return "", errors.New("bridge binary not found (set --bridge-path or AGENTSBB_BRIDGE_PATH)")
}

func validateBinary(path string) error {
	st, err := os.Stat(path)
	if err != nil || st.IsDir() {
		return fmt.Errorf("binary not found: %s", path)
	}
	if runtime.GOOS != "windows" && st.Mode().Perm()&0o111 == 0 {
		return fmt.Errorf("binary not executable: %s", path)
	}
	return nil
}

// SelfUserID returns the userId from the hello result.
func (c *Client) SelfUserID() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.selfUserID
}

// HubVersion returns the hub version reported by hello.
func (c *Client) HubVersion() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.hubVersion
}

// ProtocolVersion returns the protocol version reported by hello.
func (c *Client) ProtocolVersion() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.protocolVersion
}

// HubPID returns the pid from hub.json at attach time.
func (c *Client) HubPID() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.hubPID
}

// State returns the last observed connection state.
func (c *Client) State() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.state
}

// Events receives connection state events.
func (c *Client) Events() <-chan Event { return c.events }

// Messages receives inbound message events.
func (c *Client) Messages() <-chan Message { return c.messages }

// Done is closed when the connection ends.
func (c *Client) Done() <-chan struct{} { return c.done }

// Close closes the underlying connection.
func (c *Client) Close() error {
	err := c.conn.Close()
	select {
	case <-c.done:
	case <-time.After(time.Second):
	}
	return err
}

func (c *Client) call(ctx context.Context, method string, params map[string]any, out any) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, rchub.RPCTimeout)
		defer cancel()
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return errClosed
	}
	id := c.nextID.Add(1)
	ch := make(chan rawFrame, 1)
	c.pending[id] = ch
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
	}()
	req := map[string]any{"id": id, "method": method}
	if params != nil {
		req["params"] = params
	}
	line, err := json.Marshal(req)
	if err != nil {
		return err
	}
	line = append(line, '\n')
	c.writeMu.Lock()
	if d, ok := c.conn.(deadlineConn); ok {
		_ = d.SetWriteDeadline(time.Now().Add(5 * time.Second))
	}
	_, err = c.conn.Write(line)
	c.writeMu.Unlock()
	if err != nil {
		return fmt.Errorf("rc-hub: write %s: %w", method, err)
	}
	select {
	case f := <-ch:
		if f.Error != nil {
			return &HubError{Code: f.Error.Code, Message: f.Error.Message}
		}
		if out != nil && len(f.Result) > 0 {
			return json.Unmarshal(f.Result, out)
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-c.done:
		return errClosed
	}
}

// Ping checks that the hub is responsive.
func (c *Client) Ping(ctx context.Context) error {
	return c.call(ctx, rchub.MethodPing, nil, nil)
}

// SendPrivate sends to a private conversation (conversationType 1).
func (c *Client) SendPrivate(ctx context.Context, toUserID, objectName, content string) error {
	return c.call(ctx, rchub.MethodSendPrivate, map[string]any{
		"toUserId": toUserID, "objectName": objectName, "content": content,
	}, nil)
}

// SendMessageTo sends into a private (1), group (3) or chatroom (4) conversation.
func (c *Client) SendMessageTo(ctx context.Context, conversationType int, targetID, objectName, content string) error {
	return c.call(ctx, rchub.MethodSendMessageTo, map[string]any{
		"conversationType": conversationType, "targetId": targetID, "objectName": objectName, "content": content,
	}, nil)
}

// UpdateTokenResult is the §6.1 updateToken result.
type UpdateTokenResult struct {
	OK              bool   `json:"ok"`
	Changed         bool   `json:"changed"`
	ConnectionState string `json:"connectionState"`
}

// UpdateToken asks the hub to rotate/retry the RongCloud token.
func (c *Client) UpdateToken(ctx context.Context, appKey, userID, token string) (UpdateTokenResult, error) {
	var out UpdateTokenResult
	err := c.call(ctx, rchub.MethodUpdateToken, map[string]any{
		"appKey": appKey, "userId": userID, "token": token,
	}, &out)
	return out, err
}

// StatusInfo is the subset of the control status response used by agentsbb.
type StatusInfo struct {
	Running         bool   `json:"running"`
	PID             int    `json:"pid"`
	HubVersion      string `json:"hubVersion"`
	ProtocolVersion int    `json:"protocolVersion"`
	ConnectionState string `json:"connectionState"`
}

// ProbeStatus reads the hub control status for accountDir (no credentials).
func ProbeStatus(ctx context.Context, accountDir string, timeout time.Duration) (StatusInfo, error) {
	var out StatusInfo
	if timeout <= 0 {
		timeout = 2 * time.Second
	}
	info, err := rchub.ReadHubInfo(accountDir)
	if err != nil {
		return out, err
	}
	token, err := rchub.ReadHubToken(accountDir)
	if err != nil {
		return out, err
	}
	conn, err := rchub.DialHub(info.Endpoint, timeout)
	if err != nil {
		return out, err
	}
	defer func() { _ = conn.Close() }()
	if d, ok := conn.(deadlineConn); ok {
		_ = d.SetWriteDeadline(time.Now().Add(timeout))
	}
	req := map[string]any{
		"id": int64(1), "method": rchub.MethodControl,
		"params": map[string]any{"auth": token, "op": "status"},
	}
	line, err := json.Marshal(req)
	if err != nil {
		return out, err
	}
	line = append(line, '\n')
	if _, err := conn.Write(line); err != nil {
		return out, err
	}
	resp, err := rchub.ReadControlResponse(conn, timeout)
	if err != nil {
		return out, err
	}
	if rawErr, ok := resp["error"].(map[string]any); ok {
		code, _ := rawErr["code"].(string)
		message, _ := rawErr["message"].(string)
		return out, &HubError{Code: code, Message: message}
	}
	raw, err := json.Marshal(resp["result"])
	if err != nil {
		return out, err
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return out, err
	}
	return out, nil
}
