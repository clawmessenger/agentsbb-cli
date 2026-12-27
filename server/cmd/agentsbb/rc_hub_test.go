package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	deviceapi "github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/api"
	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/daemon"
	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/rchub"
	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/rchubattach"
	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/rongcloudbridge"
	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/state"
)

func TestRCHubSwitchAndReconnectBackoff(t *testing.T) {
	t.Setenv(rchubattach.EnvSwitch, "1")
	if enabled, warn := rcHubSwitchFromEnv(); !enabled || warn != "" {
		t.Fatalf("switch=1 -> (%v, %q)", enabled, warn)
	}
	t.Setenv(rchubattach.EnvSwitch, "0")
	if enabled, warn := rcHubSwitchFromEnv(); enabled || warn != "" {
		t.Fatalf("switch=0 -> (%v, %q)", enabled, warn)
	}
	t.Setenv(rchubattach.EnvSwitch, "bogus")
	if enabled, warn := rcHubSwitchFromEnv(); enabled || warn == "" {
		t.Fatalf("switch=bogus -> (%v, %q), want disabled+warning", enabled, warn)
	}
	old, had := os.LookupEnv(rchubattach.EnvSwitch)
	_ = os.Unsetenv(rchubattach.EnvSwitch)
	t.Cleanup(func() {
		if had {
			_ = os.Setenv(rchubattach.EnvSwitch, old)
		}
	})
	if enabled, warn := rcHubSwitchFromEnv(); enabled || warn != "" {
		t.Fatalf("switch unset -> (%v, %q), want POC default off without warning", enabled, warn)
	}

	// 鎼?.1.6: attempts 1..7 exponential 0.5..30s 鍗?0% (capped 30s).
	bands := []struct {
		attempt int
		lo, hi  time.Duration
	}{
		{1, 400 * time.Millisecond, 600 * time.Millisecond},
		{2, 800 * time.Millisecond, 1200 * time.Millisecond},
		{3, 1600 * time.Millisecond, 2400 * time.Millisecond},
		{4, 3200 * time.Millisecond, 4800 * time.Millisecond},
		{5, 6400 * time.Millisecond, 9600 * time.Millisecond},
		{6, 12800 * time.Millisecond, 19200 * time.Millisecond},
		{7, 24 * time.Second, 30 * time.Second},
	}
	for _, b := range bands {
		var minGot, maxGot time.Duration
		for i := 0; i < 200; i++ {
			got := rcHubReconnectDelay(b.attempt, 0)
			if got < b.lo || got > b.hi {
				t.Fatalf("delay(attempt=%d)=%s, want [%s, %s]", b.attempt, got, b.lo, b.hi)
			}
			if minGot == 0 || got < minGot {
				minGot = got
			}
			if got > maxGot {
				maxGot = got
			}
		}
		if minGot == maxGot {
			t.Fatalf("delay(attempt=%d) jitter produced constant %s", b.attempt, minGot)
		}
	}
	// attempt >=8 is steady 60s without jitter.
	for _, attempt := range []int{8, 9, 12} {
		for i := 0; i < 20; i++ {
			if got := rcHubReconnectDelay(attempt, 0); got != 60*time.Second {
				t.Fatalf("delay(attempt=%d)=%s, want 60s steady", attempt, got)
			}
		}
	}
	// fastFail >=5 forces 60s steady even on early attempts.
	for _, attempt := range []int{1, 4, 7} {
		if got := rcHubReconnectDelay(attempt, 5); got != 60*time.Second {
			t.Fatalf("delay(attempt=%d, fastFail=5)=%s, want 60s", attempt, got)
		}
	}
	if nextRCHubFastFail(0, 4*time.Second) != 1 || nextRCHubFastFail(4, 4999*time.Millisecond) != 5 {
		t.Fatal("fast failure counter did not increment under 5s")
	}
	if nextRCHubFastFail(4, 5*time.Second) != 0 {
		t.Fatal("non-fast failure did not reset fastFail")
	}
	// A fresh reconnect after success starts again at 0.5s with fastFail=0.
	if got := rcHubReconnectDelay(1, 0); got > 600*time.Millisecond {
		t.Fatalf("post-success reset delay=%s, want <=600ms", got)
	}
}

func TestRCHubStatusDegradeAndJSONNoSecrets(t *testing.T) {
	ctx := context.Background()
	creds := &state.StoredCredentials{
		NodeID: "node-1", ServerURL: "https://example.invalid", Token: "secret-token-value",
		AppKey: "secret-appkey-value", RongCloudUser: "u_1001", UnifiedAccount: true,
	}

	t.Setenv(rchubattach.EnvSwitch, "0")
	st, warn := probeRCHubStatus(ctx, creds)
	if st.Enabled || st.DegradeReason != rchubattach.ReasonDisabled || warn != "" {
		t.Fatalf("disabled status = %+v warn=%q", st, warn)
	}
	payload, err := buildStatusJSON(creds, daemon.Status(daemon.DefaultPaths()), st)
	if err != nil {
		t.Fatal(err)
	}
	raw := string(payload)
	for _, secret := range []string{"secret-token-value", "secret-appkey-value"} {
		if strings.Contains(raw, secret) {
			t.Fatalf("status JSON leaked %q: %s", secret, raw)
		}
	}
	var decoded struct {
		Token  string      `json:"token"`
		RCHub  rcHubStatus `json:"rc_hub"`
		Daemon struct {
			Agents []string `json:"agents"`
		} `json:"daemon"`
	}
	if err := json.Unmarshal(payload, &decoded); err != nil {
		t.Fatalf("status JSON decode: %v\n%s", err, raw)
	}
	if decoded.Token != "present" || decoded.RCHub.Enabled || decoded.RCHub.DegradeReason != rchubattach.ReasonDisabled || decoded.Daemon.Agents == nil {
		t.Fatalf("decoded status = %+v", decoded)
	}

	t.Setenv(rchubattach.EnvSwitch, "1")
	if st, _ := probeRCHubStatus(ctx, nil); st.Enabled != true || st.DegradeReason != rchubattach.ReasonNoCredentials {
		t.Fatalf("nil creds status = %+v", st)
	}
	nonUnified := *creds
	nonUnified.UnifiedAccount = false
	if st, _ := probeRCHubStatus(ctx, &nonUnified); st.DegradeReason != rchubattach.ReasonUnifiedAccountFalse {
		t.Fatalf("non-unified status = %+v", st)
	}
	noRCUser := *creds
	noRCUser.RongCloudUser = ""
	if st, _ := probeRCHubStatus(ctx, &noRCUser); st.DegradeReason != rchubattach.ReasonInvalidConfig {
		t.Fatalf("missing rongCloudUser status = %+v", st)
	}
	t.Setenv(rchubattach.EnvSwitch, "invalid")
	st, warn = probeRCHubStatus(ctx, creds)
	if st.Enabled || st.DegradeReason != rchubattach.ReasonDisabled || warn == "" {
		t.Fatalf("invalid switch status = %+v warn=%q", st, warn)
	}
}

type stubRCHubBridge struct {
	events   chan rchub.BridgeEvent
	messages chan rchub.BridgeMessage
	mu       sync.Mutex
	connects int
}

func (b *stubRCHubBridge) Connect(context.Context, rchub.Credentials) error {
	b.mu.Lock()
	b.connects++
	b.mu.Unlock()
	return nil
}

func (b *stubRCHubBridge) connectCount() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.connects
}
func (b *stubRCHubBridge) SendPrivate(context.Context, string, string, string) error {
	return nil
}
func (b *stubRCHubBridge) SendMessageTo(context.Context, int, string, string, string) error {
	return nil
}
func (b *stubRCHubBridge) Events() <-chan rchub.BridgeEvent     { return b.events }
func (b *stubRCHubBridge) Messages() <-chan rchub.BridgeMessage { return b.messages }

func TestProbeRCHubStatusWithInProcessHub(t *testing.T) {
	hubRoot := t.TempDir()
	t.Setenv("RC_HUB_DIR", hubRoot)
	t.Setenv(rchubattach.EnvSwitch, "1")
	creds := &state.StoredCredentials{
		AppKey: "test-appkey", RongCloudUser: "u_1001", UnifiedAccount: true, Token: "tok-secret",
	}
	accountKey := rchub.AccountKey(creds.AppKey, creds.RongCloudUser)
	dir := rchub.AccountDir(hubRoot, accountKey)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := rchub.PrepareAccountDir(dir); err != nil {
		t.Fatal(err)
	}
	if err := rchub.WriteHubToken(dir, "hub-token"); err != nil {
		t.Fatal(err)
	}
	endpoint, err := rchub.ResolveEndpoint(dir, accountKey)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := rchub.ListenHub(endpoint)
	if err != nil {
		t.Fatal(err)
	}
	if err := rchub.WriteHubInfo(dir, rchub.HubInfo{
		ProtocolVersion: rchub.ProtocolVersion, HubVersion: "2.0.0", PID: os.Getpid(),
		Endpoint: endpoint, StartedAt: time.Now().UTC().Format(time.RFC3339Nano), AccountKey: accountKey,
	}); err != nil {
		t.Fatal(err)
	}
	bridge := &stubRCHubBridge{events: make(chan rchub.BridgeEvent, 4), messages: make(chan rchub.BridgeMessage, 4)}
	hub := rchub.New(rchub.Config{
		AccountKey: accountKey, HubToken: "hub-token", HubVersion: "2.0.0", Endpoint: endpoint,
		Executable: "test", PID: os.Getpid(), UserID: creds.RongCloudUser, StartedAt: time.Now(),
	}, bridge)
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go hub.ServeConn(conn)
		}
	}()
	t.Cleanup(func() {
		hub.Close()
		_ = ln.Close()
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	st, warn := probeRCHubStatus(ctx, creds)
	if warn != "" {
		t.Fatalf("unexpected warning %q", warn)
	}
	if !st.Enabled || !st.Attached || st.PID != os.Getpid() || st.HubVersion != "2.0.0" || st.ProtocolVersion != 1 || st.ConnectionState != rchub.StateConnecting || st.DegradeReason != "" {
		t.Fatalf("status = %+v", st)
	}
	payload, err := buildStatusJSON(creds, daemon.Status(daemon.DefaultPaths()), st)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(payload), "tok-secret") || strings.Contains(string(payload), creds.AppKey) {
		t.Fatalf("status JSON leaked credentials: %s", payload)
	}
	var decoded map[string]any
	if err := json.Unmarshal(payload, &decoded); err != nil {
		t.Fatalf("decode: %v", err)
	}
	rcHub, ok := decoded["rc_hub"].(map[string]any)
	if !ok || rcHub["attached"] != true || rcHub["pid"].(float64) != float64(os.Getpid()) || rcHub["degradeReason"] != "" {
		t.Fatalf("rc_hub = %#v", decoded["rc_hub"])
	}

	// auth_failed with no other degrade reason maps to token_rejected (§8.4).
	bridge.events <- rchub.BridgeEvent{State: rchub.StateAuthFailed, Reason: rchub.ReasonAuthFailed, Code: 20005, HasCode: true}
	deadline := time.Now().Add(3 * time.Second)
	for {
		st, warn = probeRCHubStatus(ctx, creds)
		if st.ConnectionState == rchub.StateAuthFailed {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("connectionState never became auth_failed: %+v", st)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if warn != "" || st.DegradeReason != rchubattach.ReasonTokenRejected || !st.Attached {
		t.Fatalf("auth_failed status = %+v warn=%q", st, warn)
	}
}

func TestRCHubAttachAlreadyConnectedAndAuthFailedTwice(t *testing.T) {
	hubRoot := t.TempDir()
	t.Setenv("RC_HUB_DIR", hubRoot)
	t.Setenv(rchubattach.EnvSwitch, "1")
	creds := state.StoredCredentials{
		NodeID: "u_1001", RongCloudUser: "u_1001", UnifiedAccount: true,
		AppKey: "test-appkey", Token: "good-token", ServerURL: "http://127.0.0.1:1",
	}
	accountKey := rchub.AccountKey(creds.AppKey, creds.RongCloudUser)
	dir := rchub.AccountDir(hubRoot, accountKey)
	home := t.TempDir()
	t.Setenv("AGENTSBB_HOME", home)
	ks := &state.Keystore{Path: filepath.Join(home, "credentials.json")}
	if err := ks.Save(state.StoredCredentials{
		NodeID: "u_1001", Token: "good-token", ServerURL: "http://127.0.0.1:1",
		UnifiedAccount: true, RongCloudUser: "u_1001",
	}); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := rchub.PrepareAccountDir(dir); err != nil {
		t.Fatal(err)
	}
	if err := rchub.WriteHubToken(dir, "hub-token"); err != nil {
		t.Fatal(err)
	}
	endpoint, err := rchub.ResolveEndpoint(dir, accountKey)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := rchub.ListenHub(endpoint)
	if err != nil {
		t.Fatal(err)
	}
	if err := rchub.WriteHubInfo(dir, rchub.HubInfo{
		ProtocolVersion: rchub.ProtocolVersion, HubVersion: "2.0.0", PID: os.Getpid(),
		Endpoint: endpoint, StartedAt: time.Now().UTC().Format(time.RFC3339Nano), AccountKey: accountKey,
	}); err != nil {
		t.Fatal(err)
	}
	bridge := &stubRCHubBridge{events: make(chan rchub.BridgeEvent, 8), messages: make(chan rchub.BridgeMessage, 8)}
	hub := rchub.New(rchub.Config{
		AccountKey: accountKey, HubToken: "hub-token", HubVersion: "2.0.0", Endpoint: endpoint,
		Executable: "test", PID: os.Getpid(), UserID: creds.RongCloudUser, StartedAt: time.Now(),
	}, bridge)
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go hub.ServeConn(conn)
		}
	}()
	t.Cleanup(func() {
		hub.Close()
		_ = ln.Close()
	})

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	// The hub is already connected before the client attaches.
	bridge.events <- rchub.BridgeEvent{State: rchub.StateConnected, SelfUserID: "u_1001"}
	deadline := time.Now().Add(3 * time.Second)
	for {
		st, _ := probeRCHubStatus(ctx, &creds)
		if st.ConnectionState == rchub.StateConnected {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("hub never reached connected: %+v", st)
		}
		time.Sleep(20 * time.Millisecond)
	}

	var logBuf bytes.Buffer
	var logMu sync.Mutex
	cfg := bridgeOpenConfig{
		creds: creds, api: deviceapi.New("http://127.0.0.1:1"), version: "2.0.0",
		bridgePath: "fake-bridge", stderr: io.Discard, hubEnabled: true,
		logf: func(format string, args ...interface{}) {
			logMu.Lock()
			defer logMu.Unlock()
			t.Logf(format, args...)
			logBuf.WriteString(fmt.Sprintf(format, args...))
			logBuf.WriteString("\n")
		},
	}
	rawBridge, self, err := openRuntimeBridge(ctx, cfg)
	if err != nil {
		t.Fatalf("openRuntimeBridge on already-connected hub: %v", err)
	}
	defer func() { _ = rawBridge.Close() }()
	hb, ok := rawBridge.(*hubBridge)
	if !ok {
		t.Fatalf("bridge type = %T, want *hubBridge", rawBridge)
	}
	if self != "u_1001" {
		t.Fatalf("selfUserID=%q, want u_1001", self)
	}
	if stored, err := ks.Load(); err != nil || stored == nil || stored.AppKey != "test-appkey" {
		t.Fatalf("Connect did not persist appKey: %+v, %v", stored, err)
	}
	// Let the hub's hello-triggered first bridge connect settle before counting.
	settle := time.Now().Add(500 * time.Millisecond)
	for bridge.connectCount() == 0 && time.Now().Before(settle) {
		time.Sleep(20 * time.Millisecond)
	}
	time.Sleep(100 * time.Millisecond)
	baseConnects := bridge.connectCount()

	// First auth_failed: single same-token updateToken retry.
	bridge.events <- rchub.BridgeEvent{State: rchub.StateAuthFailed, Reason: rchub.ReasonAuthFailed, Code: 20005, HasCode: true}
	deadline = time.Now().Add(3 * time.Second)
	for bridge.connectCount() <= baseConnects {
		if time.Now().After(deadline) {
			t.Fatal("first auth_failed did not trigger updateToken reconnect")
		}
		time.Sleep(20 * time.Millisecond)
	}
	// Second + third auth_failed: mark tokenRejected once, no further updateToken.
	bridge.events <- rchub.BridgeEvent{State: rchub.StateAuthFailed, Reason: rchub.ReasonAuthFailed, Code: 20005, HasCode: true}
	deadline = time.Now().Add(3 * time.Second)
	for {
		if err := rawBridge.SendPrivate(ctx, "u_2002", "RC:TxtMsg", `{"content":"hi"}`); err != nil {
			if strings.Contains(err.Error(), "token rejected") {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("session did not enter tokenRejected state")
		}
		time.Sleep(20 * time.Millisecond)
	}
	bridge.events <- rchub.BridgeEvent{State: rchub.StateAuthFailed, Reason: rchub.ReasonAuthFailed, Code: 20005, HasCode: true}
	time.Sleep(150 * time.Millisecond)
	if got := bridge.connectCount(); got != baseConnects+1 {
		t.Fatalf("bridge reconnect count=%d, want %d (no second updateToken)", got, baseConnects+1)
	}
	logMu.Lock()
	logs := logBuf.String()
	logMu.Unlock()
	if strings.Count(logs, rchubattach.ReasonTokenRejected) != 1 {
		t.Fatalf("token_rejected logged %d times, want once: %s", strings.Count(logs, rchubattach.ReasonTokenRejected), logs)
	}
	if err := rawBridge.SendMessageTo(ctx, 3, "g-1", "RC:TxtMsg", `{"content":"hi"}`); err == nil || !strings.Contains(err.Error(), "token rejected") {
		t.Fatalf("SendMessageTo after tokenRejected = %v", err)
	}
	select {
	case <-hb.Done():
		t.Fatal("hubBridge Done closed on runtime token_rejected (want transport kept)")
	default:
	}
	st, _ := probeRCHubStatus(ctx, &creds)
	if st.ConnectionState != rchub.StateAuthFailed || st.DegradeReason != rchubattach.ReasonTokenRejected {
		t.Fatalf("status after tokenRejected = %+v", st)
	}

	// Recovery 1: tokenRejected clears when the hub broadcasts connected.
	bridge.events <- rchub.BridgeEvent{State: rchub.StateConnected, SelfUserID: "u_1001"}
	deadline = time.Now().Add(3 * time.Second)
	for {
		if hb.tokenRejected.Load() {
			if time.Now().After(deadline) {
				t.Fatal("tokenRejected was not cleared on connected event")
			}
			time.Sleep(20 * time.Millisecond)
			continue
		}
		if err := rawBridge.SendPrivate(ctx, "u_2002", "RC:TxtMsg", `{"content":"hi"}`); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("SendPrivate did not recover after connected event")
		}
		time.Sleep(20 * time.Millisecond)
	}

	// Recovery 2: one auth_failed (attemptedTokens set) -> disconnect -> reattach
	// success -> the next auth_failed still gets its single updateToken retry.
	countBefore := bridge.connectCount()
	bridge.events <- rchub.BridgeEvent{State: rchub.StateAuthFailed, Reason: rchub.ReasonAuthFailed, Code: 20005, HasCode: true}
	deadline = time.Now().Add(3 * time.Second)
	for bridge.connectCount() <= countBefore {
		if time.Now().After(deadline) {
			t.Fatal("auth_failed retry did not run before disconnect")
		}
		time.Sleep(20 * time.Millisecond)
	}
	hb.mu.Lock()
	oldClient := hb.client
	hb.mu.Unlock()
	if oldClient == nil {
		t.Fatal("missing attached client before disconnect")
	}
	_ = oldClient.Close()
	bridge.events <- rchub.BridgeEvent{State: rchub.StateConnected, SelfUserID: "u_1001"}
	deadline = time.Now().Add(5 * time.Second)
	for {
		hb.mu.Lock()
		current := hb.client
		reconnecting := hb.reconnecting
		hb.mu.Unlock()
		if current != nil && current != oldClient && !reconnecting {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("hubBridge did not reattach after client disconnect")
		}
		time.Sleep(20 * time.Millisecond)
	}
	countBefore = bridge.connectCount()
	bridge.events <- rchub.BridgeEvent{State: rchub.StateAuthFailed, Reason: rchub.ReasonAuthFailed, Code: 20005, HasCode: true}
	deadline = time.Now().Add(3 * time.Second)
	for bridge.connectCount() <= countBefore {
		if hb.tokenRejected.Load() {
			t.Fatal("post-reattach auth_failed went straight to tokenRejected")
		}
		if time.Now().After(deadline) {
			t.Fatal("post-reattach auth_failed did not trigger updateToken retry")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if hb.tokenRejected.Load() {
		t.Fatal("tokenRejected set on first post-reattach auth_failed")
	}
}

func TestRCHubWaitConnectedSkipsStaleAuthFailed(t *testing.T) {
	hubRoot := t.TempDir()
	t.Setenv("RC_HUB_DIR", hubRoot)
	t.Setenv("AGENTSBB_HOME", t.TempDir())
	t.Setenv(rchubattach.EnvSwitch, "1")
	creds := state.StoredCredentials{
		NodeID: "u_1001", RongCloudUser: "u_1001", UnifiedAccount: true,
		AppKey: "test-appkey", Token: "good-token", ServerURL: "http://127.0.0.1:1",
	}
	accountKey := rchub.AccountKey(creds.AppKey, creds.RongCloudUser)
	dir := rchub.AccountDir(hubRoot, accountKey)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := rchub.PrepareAccountDir(dir); err != nil {
		t.Fatal(err)
	}
	if err := rchub.WriteHubToken(dir, "hub-token"); err != nil {
		t.Fatal(err)
	}
	endpoint, err := rchub.ResolveEndpoint(dir, accountKey)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := rchub.ListenHub(endpoint)
	if err != nil {
		t.Fatal(err)
	}
	if err := rchub.WriteHubInfo(dir, rchub.HubInfo{
		ProtocolVersion: rchub.ProtocolVersion, HubVersion: "2.0.0", PID: os.Getpid(),
		Endpoint: endpoint, StartedAt: time.Now().UTC().Format(time.RFC3339Nano), AccountKey: accountKey,
	}); err != nil {
		t.Fatal(err)
	}
	bridge := &stubRCHubBridge{events: make(chan rchub.BridgeEvent, 8), messages: make(chan rchub.BridgeMessage, 8)}
	hub := rchub.New(rchub.Config{
		AccountKey: accountKey, HubToken: "hub-token", HubVersion: "2.0.0", Endpoint: endpoint,
		Executable: "test", PID: os.Getpid(), UserID: creds.RongCloudUser, StartedAt: time.Now(),
	}, bridge)
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go hub.ServeConn(conn)
		}
	}()
	t.Cleanup(func() {
		hub.Close()
		_ = ln.Close()
	})
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	// Hub is already auth_failed before attach; hello queues a stale auth_failed snapshot.
	bridge.events <- rchub.BridgeEvent{State: rchub.StateAuthFailed, Reason: rchub.ReasonAuthFailed, Code: 20005, HasCode: true}
	deadline := time.Now().Add(3 * time.Second)
	for {
		st, _ := probeRCHubStatus(ctx, &creds)
		if st.ConnectionState == rchub.StateAuthFailed {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("hub never reached auth_failed: %+v", st)
		}
		time.Sleep(20 * time.Millisecond)
	}
	// After updateToken triggers a bridge reconnect, emit connected.
	go func() {
		waitUntil := time.Now().Add(4 * time.Second)
		for bridge.connectCount() == 0 && time.Now().Before(waitUntil) {
			time.Sleep(20 * time.Millisecond)
		}
		time.Sleep(100 * time.Millisecond)
		bridge.events <- rchub.BridgeEvent{State: rchub.StateConnected, SelfUserID: "u_1001"}
	}()
	cfg := bridgeOpenConfig{
		creds: creds, api: deviceapi.New("http://127.0.0.1:1"), version: "2.0.0",
		bridgePath: "fake-bridge", stderr: io.Discard, hubEnabled: true, logf: t.Logf,
	}
	rawBridge, self, err := openRuntimeBridge(ctx, cfg)
	if err != nil {
		t.Fatalf("openRuntimeBridge after auth_failed recovery: %v", err)
	}
	defer func() { _ = rawBridge.Close() }()
	if self != "u_1001" {
		t.Fatalf("selfUserID=%q, want u_1001", self)
	}
	if _, ok := rawBridge.(*hubBridge); !ok {
		t.Fatalf("bridge type = %T, want *hubBridge", rawBridge)
	}
}

func TestProbeAppKeyFallbackCache(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"appKey":"fetched-appkey"}`)
	}))
	defer srv.Close()
	home := t.TempDir()
	t.Setenv("AGENTSBB_HOME", home)
	t.Setenv(rchubattach.EnvSwitch, "1")
	t.Setenv("RC_HUB_DIR", t.TempDir())
	ks := &state.Keystore{Path: filepath.Join(home, "credentials.json")}
	if err := ks.Save(state.StoredCredentials{
		NodeID: "node-1", Token: "tok", ServerURL: srv.URL,
		UnifiedAccount: true, RongCloudUser: "u_1001",
	}); err != nil {
		t.Fatal(err)
	}
	creds := &state.StoredCredentials{
		ServerURL: srv.URL, UnifiedAccount: true, RongCloudUser: "u_1001", Token: "tok",
	}
	ctx := context.Background()
	for i := 0; i < 2; i++ {
		st, _ := probeRCHubStatus(ctx, creds)
		if st.DegradeReason != rchubattach.ReasonHubUnavailable {
			t.Fatalf("status[%d] = %+v, want hub_unavailable after config lookup", i, st)
		}
	}
	if got := hits.Load(); got != 1 {
		t.Fatalf("GetConfig hits = %d, want 1 (cached)", got)
	}
	// The fetched appKey is persisted; a new process (no in-memory cache) uses it.
	loaded, err := ks.Load()
	if err != nil || loaded == nil || loaded.AppKey != "fetched-appkey" {
		t.Fatalf("keystore after probe = %+v, %v", loaded, err)
	}
	rcHubAppKeyCache.Lock()
	delete(rcHubAppKeyCache.entries, normalizeServer(srv.URL))
	rcHubAppKeyCache.Unlock()
	st, _ := probeRCHubStatus(ctx, loaded)
	if st.DegradeReason != rchubattach.ReasonHubUnavailable {
		t.Fatalf("offline probe with stored appKey = %+v", st)
	}
	if got := hits.Load(); got != 1 {
		t.Fatalf("GetConfig hits after persisted appKey = %d, want 1", got)
	}
}

// fakeBridgeSource is a minimal stdio JSON-lines sidecar used by the S3b
// real-hub integration tests.
const fakeBridgeSource = `package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
)

func emit(v map[string]interface{}) {
	b, _ := json.Marshal(v)
	fmt.Println(string(b))
}

func appendFile(path, line string) {
	if path == "" {
		return
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.WriteString(line + "\n")
}

func main() {
	if ef := os.Getenv("FAKE_BRIDGE_ENV_FILE"); ef != "" {
		_ = os.WriteFile(ef, []byte(os.Getenv("AGENTSBB_BRIDGE_MANAGED")), 0o600)
	}
	emit(map[string]interface{}{"type": "event", "event": "ready", "data": map[string]interface{}{"version": "test"}})
	sc := bufio.NewScanner(os.Stdin)
	sc.Buffer(make([]byte, 1024*1024), 4*1024*1024)
	for sc.Scan() {
		var m map[string]interface{}
		if json.Unmarshal(sc.Bytes(), &m) != nil {
			continue
		}
		id, _ := m["id"].(string)
		method, _ := m["method"].(string)
		params, _ := m["params"].(map[string]interface{})
		ok := map[string]interface{}{"type": "response", "id": id, "ok": true, "result": map[string]interface{}{"ok": true}}
		switch method {
		case "ping":
			emit(ok)
		case "connect":
			token, _ := params["token"].(string)
			cts, _ := params["customTypes"].([]interface{})
			hasFileMessage := false
			for _, ct := range cts {
				if arr, ok := ct.([]interface{}); ok && len(arr) == 3 && arr[0] == "file_message" && arr[1] == true && arr[2] == true {
					hasFileMessage = true
				}
			}
			appendFile(os.Getenv("FAKE_BRIDGE_LOG"), fmt.Sprintf("connect token=%s cts=%d file=%v", token, len(cts), hasFileMessage))
			if token == "bad-token" {
				emit(map[string]interface{}{"type": "response", "id": id, "ok": false, "error": map[string]interface{}{"code": "bridge_error", "message": "imlib connect failed: 20005 token invalid"}})
				continue
			}
			ok["result"] = map[string]interface{}{"selfUserId": "u_1001"}
			emit(ok)
			emit(map[string]interface{}{"type": "event", "event": "connection", "data": map[string]interface{}{"state": "connected", "selfUserId": "u_1001"}})
		case "sendMessage":
			appendFile(os.Getenv("FAKE_BRIDGE_LOG"), fmt.Sprintf("sendMessage %v %v", params["toUserId"], params["objectName"]))
			emit(ok)
			emit(map[string]interface{}{"type": "event", "event": "message", "data": map[string]interface{}{
				"objectName": "RC:TxtMsg", "fromUserId": "u_2002", "toUserId": "u_1001", "targetId": "u_2002",
				"conversationType": 1, "content": "{\"content\":\"hi\"}", "messageUId": "m1",
			}})
		case "sendMessageTo":
			appendFile(os.Getenv("FAKE_BRIDGE_LOG"), fmt.Sprintf("sendMessageTo %v %v %v", params["conversationType"], params["targetId"], params["objectName"]))
			emit(ok)
		case "disconnect":
			emit(ok)
			emit(map[string]interface{}{"type": "event", "event": "connection", "data": map[string]interface{}{"state": "disconnected"}})
		default:
			emit(map[string]interface{}{"type": "response", "id": id, "ok": false, "error": map[string]interface{}{"code": "bridge_error", "message": "unsupported method"}})
		}
	}
}
`

func buildFakeBridgeBinary(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module fakebridge\n\ngo 1.20\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte(fakeBridgeSource), 0o600); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "fake-bridge")
	if runtime.GOOS == "windows" {
		out += ".exe"
	}
	cmd := exec.Command("go", "build", "-o", out, ".")
	cmd.Dir = dir
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build fake bridge: %v\n%s", err, b)
	}
	return out
}

func buildRCHubBinary(t *testing.T) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "agentsbb-rc-hub")
	if runtime.GOOS == "windows" {
		out += ".exe"
	}
	cmd := exec.Command("go", "build", "-o", out, "./cmd/agentsbb-rc-hub")
	cmd.Dir = filepath.Join("..", "..")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build rc-hub: %v\n%s", err, b)
	}
	return out
}

func waitFileContains(t *testing.T, path, substr string, within time.Duration) string {
	t.Helper()
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		data, err := os.ReadFile(path)
		if err == nil && strings.Contains(string(data), substr) {
			return string(data)
		}
		time.Sleep(30 * time.Millisecond)
	}
	data, _ := os.ReadFile(path)
	t.Fatalf("timed out waiting for %q in %s (content=%q)", substr, path, string(data))
	return ""
}

func stopRCHub(t *testing.T, hubBin, accountDir string) {
	t.Helper()
	cmd := exec.Command(hubBin, "stop", "--dir", accountDir)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Logf("stop hub: %v (%s)", err, out)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(filepath.Join(accountDir, rchub.HubJSONName)); os.IsNotExist(err) {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Logf("hub.json still present after stop in %s", accountDir)
}

func TestRCHubAttachRealHubWithFakeBridge(t *testing.T) {
	hubBin := buildRCHubBinary(t)
	bridgeBin := buildFakeBridgeBinary(t)
	hubRoot := t.TempDir()
	t.Setenv("AGENTSBB_HOME", t.TempDir())
	envFile := filepath.Join(t.TempDir(), "managed-env.txt")
	logFile := filepath.Join(t.TempDir(), "bridge.log")
	t.Setenv("RC_HUB_DIR", hubRoot)
	t.Setenv(rchubattach.EnvSwitch, "1")
	t.Setenv(rchubattach.EnvHubPath, hubBin)
	t.Setenv("FAKE_BRIDGE_ENV_FILE", envFile)
	t.Setenv("FAKE_BRIDGE_LOG", logFile)

	creds := state.StoredCredentials{
		NodeID: "u_1001", RongCloudUser: "u_1001", UnifiedAccount: true,
		AppKey: "test-appkey", Token: "good-token", ServerURL: "http://127.0.0.1:1",
	}
	cfg := bridgeOpenConfig{
		creds: creds, api: deviceapi.New("http://127.0.0.1:1"), version: "2.0.0",
		bridgePath: bridgeBin, stderr: io.Discard, hubEnabled: true, logf: t.Logf,
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	bridge, self, err := openRuntimeBridge(ctx, cfg)
	if err != nil {
		t.Fatalf("openRuntimeBridge(hub): %v", err)
	}
	defer func() { _ = bridge.Close() }()
	if _, ok := bridge.(*hubBridge); !ok {
		t.Fatalf("bridge type = %T, want *hubBridge", bridge)
	}
	if self != "u_1001" {
		t.Fatalf("selfUserID=%q, want u_1001", self)
	}
	accountDir := rchub.AccountDir(hubRoot, rchub.AccountKey("test-appkey", "u_1001"))
	t.Cleanup(func() { stopRCHub(t, hubBin, accountDir) })
	if _, err := os.Stat(filepath.Join(accountDir, rchub.HubJSONName)); err != nil {
		t.Fatalf("hub.json not created: %v", err)
	}
	if got := waitFileContains(t, envFile, "1", 5*time.Second); strings.TrimSpace(got) != "1" {
		t.Fatalf("hub bridge AGENTSBB_BRIDGE_MANAGED=%q, want 1", got)
	}
	waitFileContains(t, logFile, "connect token=good-token cts=9 file=true", 5*time.Second)

	sendCtx, sendCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer sendCancel()
	if err := bridge.SendPrivate(sendCtx, "u_2002", "RC:TxtMsg", `{"content":"hi"}`); err != nil {
		t.Fatalf("SendPrivate via hub: %v", err)
	}
	waitFileContains(t, logFile, "sendMessage u_2002 RC:TxtMsg", 5*time.Second)
	select {
	case msg := <-bridge.Messages():
		if msg.ObjectName != "RC:TxtMsg" || msg.FromUserID != "u_2002" || msg.Content != `{"content":"hi"}` || msg.MessageUID != "m1" {
			t.Fatalf("inbound via hub = %+v", msg)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for inbound message via hub")
	}
}

func TestRCHubAuthFailedDegradesAndFallsBack(t *testing.T) {
	hubBin := buildRCHubBinary(t)
	bridgeBin := buildFakeBridgeBinary(t)
	hubRoot := t.TempDir()
	t.Setenv("AGENTSBB_HOME", t.TempDir())
	logFile := filepath.Join(t.TempDir(), "bridge.log")
	t.Setenv("RC_HUB_DIR", hubRoot)
	t.Setenv(rchubattach.EnvSwitch, "1")
	t.Setenv(rchubattach.EnvHubPath, hubBin)
	t.Setenv("FAKE_BRIDGE_LOG", logFile)

	creds := state.StoredCredentials{
		NodeID: "u_1001", RongCloudUser: "u_1001", UnifiedAccount: true,
		AppKey: "test-appkey", Token: "bad-token", ServerURL: "http://127.0.0.1:1",
	}
	var logBuf bytes.Buffer
	var mu sync.Mutex
	cfg := bridgeOpenConfig{
		creds: creds, api: deviceapi.New("http://127.0.0.1:1"), version: "2.0.0",
		bridgePath: bridgeBin, stderr: io.Discard, hubEnabled: true, logf: func(format string, args ...interface{}) {
			mu.Lock()
			defer mu.Unlock()
			t.Logf(format, args...)
			logBuf.WriteString(fmt.Sprintf(format, args...))
			logBuf.WriteString("\n")
		},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	bridge, _, err := openRuntimeBridge(ctx, cfg)
	accountDir := rchub.AccountDir(hubRoot, rchub.AccountKey("test-appkey", "u_1001"))
	t.Cleanup(func() { stopRCHub(t, hubBin, accountDir) })
	if bridge != nil {
		_ = bridge.Close()
	}
	if err == nil {
		t.Fatal("openRuntimeBridge with bad token succeeded, want error after degrade+fallback")
	}
	mu.Lock()
	logs := logBuf.String()
	mu.Unlock()
	if !strings.Contains(logs, rchubattach.ReasonTokenRejected) {
		t.Fatalf("logs missing token_rejected degrade: %s", logs)
	}
	if !strings.Contains(logs, "falling back to per-process sidecar") {
		t.Fatalf("logs missing fallback notice: %s", logs)
	}
}

func TestLegacyPathWhenSwitchDisabled(t *testing.T) {
	bridgeBin := buildFakeBridgeBinary(t)
	hubRoot := t.TempDir()
	t.Setenv("AGENTSBB_HOME", t.TempDir())
	envFile := filepath.Join(t.TempDir(), "managed-env.txt")
	logFile := filepath.Join(t.TempDir(), "bridge.log")
	t.Setenv("RC_HUB_DIR", hubRoot)
	t.Setenv(rchubattach.EnvSwitch, "0")
	t.Setenv("FAKE_BRIDGE_ENV_FILE", envFile)
	t.Setenv("FAKE_BRIDGE_LOG", logFile)

	creds := state.StoredCredentials{
		NodeID: "u_1001", RongCloudUser: "u_1001", UnifiedAccount: true,
		AppKey: "test-appkey", Token: "good-token", ServerURL: "http://127.0.0.1:1",
	}
	cfg := bridgeOpenConfig{
		creds: creds, api: deviceapi.New("http://127.0.0.1:1"), version: "2.0.0",
		bridgePath: bridgeBin, stderr: io.Discard, hubEnabled: false, logf: t.Logf,
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	bridge, self, err := openRuntimeBridge(ctx, cfg)
	if err != nil {
		t.Fatalf("openRuntimeBridge(legacy): %v", err)
	}
	defer func() { _ = bridge.Close() }()
	if _, ok := bridge.(*rongcloudbridge.Bridge); !ok {
		t.Fatalf("bridge type = %T, want *rongcloudbridge.Bridge", bridge)
	}
	if self != "u_1001" {
		t.Fatalf("selfUserID=%q, want u_1001", self)
	}
	if data, err := os.ReadFile(envFile); err == nil && strings.TrimSpace(string(data)) == "1" {
		t.Fatalf("legacy sidecar got AGENTSBB_BRIDGE_MANAGED=1, want unset")
	}
	if entries, err := os.ReadDir(hubRoot); err == nil && len(entries) > 0 {
		t.Fatalf("legacy path created hub dirs: %v", entries)
	}
	waitFileContains(t, logFile, "connect token=good-token cts=0 file=false", 5*time.Second)
	sendCtx, sendCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer sendCancel()
	if err := bridge.SendPrivate(sendCtx, "u_2002", "RC:TxtMsg", `{"content":"hi"}`); err != nil {
		t.Fatalf("legacy SendPrivate: %v", err)
	}
}
