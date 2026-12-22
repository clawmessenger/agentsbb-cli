package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	deviceapi "github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/api"
	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/daemon"
	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/rchub"
	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/rchubattach"
	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/rongcloudbridge"
	devruntime "github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/runtime"
	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/state"
)

// loopBridge is the transport surface runtime/loop.go and the dispatcher use.
// Both the legacy per-process sidecar (*rongcloudbridge.Bridge) and the shared
// rc-hub client (hubBridge) satisfy it.
type loopBridge interface {
	Connect(ctx context.Context, appKey, token string) (string, error)
	SelfUserID() string
	Messages() <-chan rongcloudbridge.Message
	SendPrivate(ctx context.Context, toUserID, objectName, content string) error
	SendMessageTo(ctx context.Context, conversationType int, targetID, objectName, content string) error
	Close() error
	Done() <-chan struct{}
}

type bridgeOpenConfig struct {
	creds      state.StoredCredentials
	api        devruntime.ConnectAPI
	version    string
	bridgePath string
	hubPath    string
	stderr     io.Writer
	hubEnabled bool
	logf       func(format string, args ...interface{})
}

// rcHubSwitchFromEnv reads AGENTSBB_RC_HUB (POC default: off).
func rcHubSwitchFromEnv() (enabled bool, warning string) {
	raw, ok := os.LookupEnv(rchubattach.EnvSwitch)
	if !ok {
		return false, ""
	}
	return rchubattach.ParseSwitch(raw)
}

// openRuntimeBridge picks the rc-hub attach path when enabled and healthy,
// otherwise falls back to the legacy per-process sidecar. It also runs the
// existing ConnectTransport token resolution/refresh semantics on the chosen
// bridge.
func openRuntimeBridge(appCtx context.Context, cfg bridgeOpenConfig) (loopBridge, string, error) {
	if cfg.hubEnabled {
		hb, err := tryHubBridge(cfg)
		if err == nil {
			self, cerr := connectTransportWithBridge(appCtx, hb, cfg)
			if cerr == nil {
				return hb, self, nil
			}
			_ = hb.Close()
			reason := rchubattach.ReasonTokenRejected
			if r := rchubattach.DegradeReason(cerr); r != "" {
				reason = r
			}
			cfg.logf("rc-hub degraded reason=%s: %v; falling back to per-process sidecar", reason, cerr)
		} else {
			reason := rchubattach.DegradeReason(err)
			if reason == "" {
				reason = rchubattach.ReasonHubUnavailable
			}
			cfg.logf("rc-hub degraded reason=%s: %v; falling back to per-process sidecar", reason, err)
		}
	}
	legacy, err := startLegacyBridge(cfg)
	if err != nil {
		return nil, "", err
	}
	self, err := connectTransportWithBridge(appCtx, legacy, cfg)
	if err != nil {
		_ = legacy.Close()
		return nil, "", err
	}
	return legacy, self, nil
}

func tryHubBridge(cfg bridgeOpenConfig) (*hubBridge, error) {
	if !cfg.creds.UnifiedAccount {
		return nil, &rchubattach.DegradeError{Reason: rchubattach.ReasonUnifiedAccountFalse, Err: errors.New("rc-hub attach requires unifiedAccount=true")}
	}
	if strings.TrimSpace(cfg.creds.RongCloudUser) == "" {
		return nil, &rchubattach.DegradeError{Reason: rchubattach.ReasonInvalidConfig, Err: errors.New("missing rongCloudUser for rc-hub hello")}
	}
	resolvedBridge, err := rongcloudbridge.ResolveBinaryPath(cfg.bridgePath)
	if err != nil {
		return nil, &rchubattach.DegradeError{Reason: rchubattach.ReasonHubUnavailable, Err: err}
	}
	return newHubBridge(cfg, resolvedBridge), nil
}

func connectTransportWithBridge(ctx context.Context, b loopBridge, cfg bridgeOpenConfig) (string, error) {
	connector, ok := b.(devruntime.Connector)
	if !ok {
		return "", errors.New("bridge does not implement ConnectTransport Connector")
	}
	if err := devruntime.ConnectTransport(ctx, devruntime.ConnectTransportOptions{
		Connector: connector, API: cfg.api, Creds: cfg.creds,
		Logf: func(format string, args ...interface{}) { cfg.logf("supervisor: "+format, args...) },
	}); err != nil {
		return "", err
	}
	self := b.SelfUserID()
	if self == "" {
		return "", errors.New("rongcloud connect returned empty self user id")
	}
	return self, nil
}

func startLegacyBridge(cfg bridgeOpenConfig) (*rongcloudbridge.Bridge, error) {
	bridge, err := rongcloudbridge.Start(context.Background(), rongcloudbridge.Options{
		BinaryPath: cfg.bridgePath, Stderr: cfg.stderr,
	})
	if err != nil {
		return nil, err
	}
	readyCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	err = bridge.WaitReady(readyCtx)
	cancel()
	if err != nil {
		_ = bridge.Close()
		return nil, fmt.Errorf("rongcloud bridge did not become ready: %w", err)
	}
	return bridge, nil
}

// ---- hubBridge: rc-hub client adapter ----

type hubBridge struct {
	version    string
	bridgePath string
	hubPath    string
	creds      state.StoredCredentials
	api        devruntime.ConnectAPI
	logf       func(format string, args ...interface{})

	mu              sync.Mutex
	client          *rchubattach.Client
	selfUserID      string
	appKey          string
	userID          string
	token           string
	attemptedTokens map[string]bool
	reconnecting    bool
	fatalErr        error

	refreshMu sync.Mutex

	messages chan rongcloudbridge.Message
	done     chan struct{}
	doneOnce sync.Once
	closed   atomic.Bool
}

func newHubBridge(cfg bridgeOpenConfig, resolvedBridgePath string) *hubBridge {
	return &hubBridge{
		version:         cfg.version,
		bridgePath:      resolvedBridgePath,
		hubPath:         cfg.hubPath,
		creds:           cfg.creds,
		api:             cfg.api,
		logf:            cfg.logf,
		attemptedTokens: make(map[string]bool),
		messages:        make(chan rongcloudbridge.Message, 128),
		done:            make(chan struct{}),
	}
}

func (h *hubBridge) attachOptions(appKey, userID, token string) rchubattach.Options {
	accountKey := rchub.AccountKey(appKey, userID)
	accountDir := rchub.AccountDir(rchub.ResolveHubRootDir(""), accountKey)
	return rchubattach.Options{
		AccountDir:    accountDir,
		AppKey:        appKey,
		UserID:        userID,
		Token:         token,
		ClientName:    "agentsbb",
		ClientVersion: h.version,
		ClientPID:     os.Getpid(),
		Subscriptions: rchubattach.AgentsBBSubscriptions(),
		HubPath:       h.hubPath,
		BridgePath:    h.bridgePath,
		Logf:          h.logf,
	}
}

// Connect implements devruntime.Connector for the hub path: attach/ensure,
// then wait for the terminal connection state. On auth_failed with the same
// token it retries once via updateToken (protocol §6.1).
func (h *hubBridge) Connect(ctx context.Context, appKey, token string) (string, error) {
	userID := h.creds.RongCloudUser
	h.mu.Lock()
	fatal := h.fatalErr
	h.mu.Unlock()
	if fatal != nil {
		return "", fatal
	}
	opts := h.attachOptions(appKey, userID, token)
	client, err := rchubattach.Connect(ctx, opts)
	if err != nil {
		if r := rchubattach.DegradeReason(err); r == rchubattach.ReasonHubUnavailable || r == rchubattach.ReasonProtocolMismatch || r == rchubattach.ReasonInvalidConfig {
			h.mu.Lock()
			h.fatalErr = err
			h.mu.Unlock()
		}
		return "", err
	}
	established, err := h.waitConnected(ctx, client, appKey, userID, token)
	if err != nil {
		_ = client.Close()
		return "", err
	}
	h.mu.Lock()
	h.client = established
	h.appKey = appKey
	h.userID = userID
	h.token = token
	h.selfUserID = established.SelfUserID()
	h.mu.Unlock()
	h.startClient(established)
	return established.SelfUserID(), nil
}

// waitConnected returns a client that reached connected, retrying once with
// updateToken when the hello snapshot is auth_failed for the same token.
func (h *hubBridge) waitConnected(ctx context.Context, client *rchubattach.Client, appKey, userID, token string) (*rchubattach.Client, error) {
	ev, err := waitConnectionTerminal(ctx, client, 10*time.Second)
	if err != nil {
		return nil, err
	}
	if ev.State == rchub.StateConnected {
		return client, nil
	}
	if ev.State != rchub.StateAuthFailed {
		return nil, fmt.Errorf("rc-hub: unexpected connection state %q", ev.State)
	}
	h.mu.Lock()
	already := h.attemptedTokens[token]
	if !already {
		h.attemptedTokens[token] = true
	}
	h.mu.Unlock()
	if already {
		return nil, &rchubattach.DegradeError{Reason: rchubattach.ReasonTokenRejected, Err: errors.New("auth_failed after same-token retry")}
	}
	callCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	_, uerr := client.UpdateToken(callCtx, appKey, userID, token)
	cancel()
	if uerr != nil {
		return nil, uerr
	}
	ev2, err := waitConnectionTerminal(ctx, client, 10*time.Second)
	if err != nil {
		return nil, err
	}
	if ev2.State == rchub.StateConnected {
		return client, nil
	}
	return nil, &rchubattach.DegradeError{Reason: rchubattach.ReasonTokenRejected, Err: fmt.Errorf("auth_failed after same-token retry (state=%s)", ev2.State)}
}

func waitConnectionTerminal(ctx context.Context, client *rchubattach.Client, timeout time.Duration) (rchubattach.Event, error) {
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for {
		select {
		case ev := <-client.Events():
			if ev.State == rchub.StateConnected || ev.State == rchub.StateAuthFailed {
				return ev, nil
			}
		case <-client.Done():
			return rchubattach.Event{}, errors.New("rc-hub connection closed during attach")
		case <-ctx.Done():
			return rchubattach.Event{}, ctx.Err()
		case <-timer.C:
			return rchubattach.Event{}, errors.New("rc-hub connection did not become ready")
		}
	}
}

func (h *hubBridge) startClient(client *rchubattach.Client) {
	go h.pumpMessages(client)
	go h.watchClient(client)
}

func (h *hubBridge) pumpMessages(client *rchubattach.Client) {
	for {
		select {
		case msg := <-client.Messages():
			out := rongcloudbridge.Message{
				ObjectName: msg.ObjectName, FromUserID: msg.FromUserID, ToUserID: msg.ToUserID,
				TargetID: msg.TargetID, ConversationType: msg.ConversationType,
				Content: msg.Content, MessageUID: msg.MessageUID,
			}
			select {
			case h.messages <- out:
			case <-client.Done():
				return
			case <-h.done:
				return
			}
		case <-client.Done():
			return
		case <-h.done:
			return
		}
	}
}

func (h *hubBridge) watchClient(client *rchubattach.Client) {
	for {
		select {
		case ev := <-client.Events():
			h.handleConnectionEvent(client, ev)
		case <-client.Done():
			h.onClientDone(client)
			return
		case <-h.done:
			return
		}
	}
}

func (h *hubBridge) handleConnectionEvent(client *rchubattach.Client, ev rchubattach.Event) {
	switch ev.State {
	case rchub.StateConnected:
		if ev.SelfUserID != "" {
			h.mu.Lock()
			h.selfUserID = ev.SelfUserID
			h.mu.Unlock()
		}
		h.mu.Lock()
		h.attemptedTokens = make(map[string]bool)
		h.mu.Unlock()
	case rchub.StateAuthFailed:
		go h.refreshTokenAfterAuthFailed(client)
	}
}

// refreshTokenAfterAuthFailed follows the agentsbb ConnectTransport semantics
// on the event path: unified accounts retry the same token once; otherwise
// RefreshToken is called. A token already tried is refused (token_rejected)
// so a bad token cannot loop.
func (h *hubBridge) refreshTokenAfterAuthFailed(client *rchubattach.Client) {
	h.refreshMu.Lock()
	defer h.refreshMu.Unlock()
	if h.closed.Load() {
		return
	}
	h.mu.Lock()
	appKey, userID, token := h.appKey, h.userID, h.token
	h.mu.Unlock()
	candidate := token
	if !h.creds.UnifiedAccount {
		refreshed, err := h.api.RefreshToken(context.Background(), h.creds.NodeID)
		if err != nil {
			h.logf("rc-hub: token refresh failed: %v", err)
			return
		}
		candidate = refreshed
	}
	h.mu.Lock()
	already := h.attemptedTokens[candidate]
	if !already {
		h.attemptedTokens[candidate] = true
	}
	h.mu.Unlock()
	if already {
		h.logf("rc-hub degraded reason=%s: auth_failed after retrying the same token; no further refresh", rchubattach.ReasonTokenRejected)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := client.UpdateToken(ctx, appKey, userID, candidate); err != nil {
		h.logf("rc-hub: updateToken failed: %v", err)
		return
	}
	h.mu.Lock()
	h.token = candidate
	h.mu.Unlock()
}

func (h *hubBridge) onClientDone(client *rchubattach.Client) {
	h.mu.Lock()
	if h.closed.Load() || h.client != client || h.reconnecting {
		h.mu.Unlock()
		return
	}
	h.reconnecting = true
	appKey, userID, token := h.appKey, h.userID, h.token
	h.mu.Unlock()
	h.logf("rc-hub: connection lost; starting reconnect")
	go h.reconnectLoop(appKey, userID, token)
}

func (h *hubBridge) reconnectLoop(appKey, userID, token string) {
	attempt := 0
	for {
		if h.closed.Load() {
			return
		}
		attempt++
		delay := rcHubReconnectDelay(attempt)
		h.logf("rc-hub: reconnecting in %s (attempt %d)", delay, attempt)
		select {
		case <-h.done:
			return
		case <-time.After(delay):
		}
		if h.closed.Load() {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		client, err := rchubattach.Connect(ctx, h.attachOptions(appKey, userID, token))
		if err == nil {
			client, err = h.waitConnected(ctx, client, appKey, userID, token)
		}
		cancel()
		if err == nil {
			h.mu.Lock()
			if h.closed.Load() {
				h.mu.Unlock()
				_ = client.Close()
				return
			}
			h.client = client
			h.selfUserID = client.SelfUserID()
			h.reconnecting = false
			h.mu.Unlock()
			h.logf("rc-hub: reattached after %d attempt(s)", attempt)
			h.startClient(client)
			return
		}
		reason := rchubattach.DegradeReason(err)
		if reason == rchubattach.ReasonProtocolMismatch || reason == rchubattach.ReasonInvalidConfig || reason == rchubattach.ReasonTokenRejected {
			h.logf("rc-hub degraded reason=%s during reconnect: %v; closing transport", reason, err)
			h.closeDone()
			return
		}
		h.logf("rc-hub: reconnect attempt %d failed: %v", attempt, err)
	}
}

// rcHubReconnectDelay: 0.5s doubling to 30s with ±20% jitter; from the 5th
// consecutive fast failure it becomes a steady 60s to avoid fork storms.
func rcHubReconnectDelay(attempt int) time.Duration {
	const (
		base = 500 * time.Millisecond
		max  = 30 * time.Second
		slow = 60 * time.Second
	)
	if attempt <= 0 {
		attempt = 1
	}
	if attempt >= 5 {
		return slow
	}
	d := base << (attempt - 1)
	if d > max {
		d = max
	}
	jitter := 0.8 + 0.4*rand.Float64()
	return time.Duration(float64(d) * jitter)
}

func (h *hubBridge) SelfUserID() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.selfUserID
}

func (h *hubBridge) Messages() <-chan rongcloudbridge.Message { return h.messages }
func (h *hubBridge) Done() <-chan struct{}                    { return h.done }

func (h *hubBridge) SendPrivate(ctx context.Context, toUserID, objectName, content string) error {
	h.mu.Lock()
	client := h.client
	h.mu.Unlock()
	if client == nil {
		return errors.New("rc-hub: not attached")
	}
	return client.SendPrivate(ctx, toUserID, objectName, content)
}

func (h *hubBridge) SendMessageTo(ctx context.Context, conversationType int, targetID, objectName, content string) error {
	h.mu.Lock()
	client := h.client
	h.mu.Unlock()
	if client == nil {
		return errors.New("rc-hub: not attached")
	}
	return client.SendMessageTo(ctx, conversationType, targetID, objectName, content)
}

func (h *hubBridge) closeDone() {
	h.doneOnce.Do(func() { close(h.done) })
}

func (h *hubBridge) Close() error {
	h.closed.Store(true)
	h.closeDone()
	h.mu.Lock()
	client := h.client
	h.client = nil
	h.mu.Unlock()
	if client != nil {
		_ = client.Close()
	}
	return nil
}

// ---- status / doctor snapshot ----

// rcHubStatus mirrors xuangene's additive rc_hub JSON shape (§8.4).
type rcHubStatus struct {
	Enabled         bool   `json:"enabled"`
	Attached        bool   `json:"attached"`
	PID             int    `json:"pid"`
	HubVersion      string `json:"hubVersion"`
	ProtocolVersion int    `json:"protocolVersion"`
	ConnectionState string `json:"connectionState"`
	DegradeReason   string `json:"degradeReason"`
}

// probeRCHubStatus builds the diagnostic snapshot used by `doctor` and
// `status --output json`. It never exposes credentials (only hub metadata).
func probeRCHubStatus(ctx context.Context, creds *state.StoredCredentials) (rcHubStatus, string) {
	enabled, warning := rcHubSwitchFromEnv()
	if !enabled {
		return rcHubStatus{Enabled: false, DegradeReason: rchubattach.ReasonDisabled}, warning
	}
	st := rcHubStatus{Enabled: true}
	if creds == nil {
		st.DegradeReason = rchubattach.ReasonNoCredentials
		return st, warning
	}
	if !creds.UnifiedAccount {
		st.DegradeReason = rchubattach.ReasonUnifiedAccountFalse
		return st, warning
	}
	if strings.TrimSpace(creds.RongCloudUser) == "" {
		st.DegradeReason = rchubattach.ReasonInvalidConfig
		return st, warning
	}
	appKey := strings.TrimSpace(creds.AppKey)
	if appKey == "" {
		apiCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		value, err := newProbeAPI(creds).GetConfig(apiCtx)
		cancel()
		if err != nil || value == "" {
			st.DegradeReason = rchubattach.ReasonInvalidConfig
			return st, warning
		}
		appKey = value
	}
	accountKey := rchub.AccountKey(appKey, creds.RongCloudUser)
	accountDir := rchub.AccountDir(rchub.ResolveHubRootDir(""), accountKey)
	info, err := rchubattach.ProbeStatus(ctx, accountDir, 2*time.Second)
	if err != nil {
		st.DegradeReason = rchubattach.ReasonHubUnavailable
		return st, warning
	}
	st.Attached = true
	st.PID = info.PID
	st.HubVersion = info.HubVersion
	st.ProtocolVersion = info.ProtocolVersion
	st.ConnectionState = info.ConnectionState
	if info.ConnectionState == rchub.StateAuthFailed {
		st.DegradeReason = rchubattach.ReasonTokenRejected
	}
	return st, warning
}

func formatRCHubStatus(st rcHubStatus) string {
	return fmt.Sprintf("enabled=%t attached=%t pid=%d hubVersion=%s protocolVersion=%d connectionState=%s degradeReason=%s",
		st.Enabled, st.Attached, st.PID, st.HubVersion, st.ProtocolVersion, st.ConnectionState, st.DegradeReason)
}

func newProbeAPI(creds *state.StoredCredentials) *deviceapi.Client {
	return deviceapi.New(normalizeServer(creds.ServerURL))
}

// statusDaemonJSON mirrors the legacy daemon status text fields in JSON.
type statusDaemonJSON struct {
	Running   bool     `json:"running"`
	Stale     bool     `json:"stale"`
	PID       int      `json:"pid"`
	StartedAt int64    `json:"startedAt,omitempty"`
	UptimeMs  int64    `json:"uptimeMs,omitempty"`
	Agents    []string `json:"agents"`
	Model     string   `json:"model,omitempty"`
	ExecPath  string   `json:"execPath,omitempty"`
	Cwd       string   `json:"cwd,omitempty"`
	Logs      []string `json:"logs"`
	Autostart string   `json:"autostart,omitempty"`
	Note      string   `json:"note,omitempty"`
	OrphanPID int      `json:"orphanPid,omitempty"`
}

// statusJSONPayload is the additive JSON form of `agentsbb status`; it never
// includes token/appKey values or message content.
type statusJSONPayload struct {
	Node   string           `json:"node,omitempty"`
	Server string           `json:"server,omitempty"`
	Token  string           `json:"token"`
	Daemon statusDaemonJSON `json:"daemon"`
	RCHub  rcHubStatus      `json:"rc_hub"`
}

func buildStatusJSON(creds *state.StoredCredentials, report daemon.StatusReport, rcHub rcHubStatus) ([]byte, error) {
	payload := statusJSONPayload{
		Token: "missing",
		Daemon: statusDaemonJSON{
			Running: report.Running, Stale: report.Stale, PID: report.PID,
			StartedAt: report.StartedAt, UptimeMs: report.UptimeMs,
			Agents: report.Agents, Model: report.Model, ExecPath: report.ExecPath,
			Cwd: report.Cwd, Logs: report.Logs, Autostart: report.Autostart,
			Note: report.Note, OrphanPID: report.OrphanPID,
		},
		RCHub: rcHub,
	}
	if payload.Daemon.Agents == nil {
		payload.Daemon.Agents = []string{}
	}
	if payload.Daemon.Logs == nil {
		payload.Daemon.Logs = []string{}
	}
	if creds != nil {
		payload.Node = creds.NodeID
		payload.Server = creds.ServerURL
		if creds.Token != "" {
			payload.Token = "present"
		}
	}
	return json.Marshal(payload)
}
