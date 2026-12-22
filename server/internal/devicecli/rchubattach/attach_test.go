package rchubattach

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/rchub"
)

func TestParseSwitchAndSubscriptions(t *testing.T) {
	cases := []struct {
		raw     string
		enabled bool
		warn    bool
	}{
		{"1", true, false},
		{"0", false, false},
		{"", false, false},
		{" 1 ", true, false},
		{"on", false, true},
		{"true", false, true},
		{"2", false, true},
	}
	for _, tc := range cases {
		enabled, warn := ParseSwitch(tc.raw)
		if enabled != tc.enabled || (warn != "") != tc.warn {
			t.Fatalf("ParseSwitch(%q) = (%v, %q), want enabled=%v warn=%v", tc.raw, enabled, warn, tc.enabled, tc.warn)
		}
	}
	subs := AgentsBBSubscriptions()
	if len(subs) != 10 {
		t.Fatalf("agentsbb subscriptions = %v, want 10", subs)
	}
	for _, s := range subs {
		if s == "xuangene_team" {
			t.Fatalf("agentsbb must not subscribe xuangene_team: %v", subs)
		}
		if !rchub.IsAllowedSubscription(s) {
			t.Fatalf("subscription %q not in allowlist", s)
		}
	}
}

type fakeSend struct {
	method           string
	toUserID         string
	targetID         string
	objectName       string
	content          string
	conversationType int
}

type fakeHubBridge struct {
	mu       sync.Mutex
	connects []rchub.Credentials
	sends    []fakeSend
	events   chan rchub.BridgeEvent
	messages chan rchub.BridgeMessage
}

func newFakeHubBridge() *fakeHubBridge {
	return &fakeHubBridge{
		events:   make(chan rchub.BridgeEvent, 64),
		messages: make(chan rchub.BridgeMessage, 64),
	}
}

func (b *fakeHubBridge) Connect(_ context.Context, creds rchub.Credentials) error {
	b.mu.Lock()
	b.connects = append(b.connects, creds)
	b.mu.Unlock()
	if creds.Token == "bad-token" {
		b.events <- rchub.BridgeEvent{State: rchub.StateAuthFailed, Reason: rchub.ReasonAuthFailed, Code: 20005, HasCode: true}
		return nil
	}
	b.events <- rchub.BridgeEvent{State: rchub.StateConnected, Reason: rchub.ReasonStartup, SelfUserID: creds.UserID}
	return nil
}

func (b *fakeHubBridge) SendPrivate(_ context.Context, toUserID, objectName, content string) error {
	b.mu.Lock()
	b.sends = append(b.sends, fakeSend{method: rchub.MethodSendPrivate, toUserID: toUserID, objectName: objectName, content: content})
	b.mu.Unlock()
	return nil
}

func (b *fakeHubBridge) SendMessageTo(_ context.Context, conversationType int, targetID, objectName, content string) error {
	b.mu.Lock()
	b.sends = append(b.sends, fakeSend{method: rchub.MethodSendMessageTo, conversationType: conversationType, targetID: targetID, objectName: objectName, content: content})
	b.mu.Unlock()
	return nil
}

func (b *fakeHubBridge) Events() <-chan rchub.BridgeEvent     { return b.events }
func (b *fakeHubBridge) Messages() <-chan rchub.BridgeMessage { return b.messages }

func (b *fakeHubBridge) connectCalls() []rchub.Credentials {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]rchub.Credentials(nil), b.connects...)
}

func (b *fakeHubBridge) sendCalls() []fakeSend {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]fakeSend(nil), b.sends...)
}

const (
	testAppKey     = "attach-test-appkey"
	testUserID     = "u_1001"
	testHubToken   = "hub-token-1"
	testAccountKey = "9faddc07c7df4573"
)

func startTestHub(t *testing.T, hubToken string, bridge *fakeHubBridge, mutateInfo func(*rchub.HubInfo)) (string, *rchub.Hub) {
	t.Helper()
	accountKey := rchub.AccountKey(testAppKey, testUserID)
	dir := filepath.Join(t.TempDir(), accountKey)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := rchub.PrepareAccountDir(dir); err != nil {
		t.Fatalf("prepare account dir: %v", err)
	}
	if err := rchub.WriteHubToken(dir, hubToken); err != nil {
		t.Fatal(err)
	}
	endpoint, err := rchub.ResolveEndpoint(dir, accountKey)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := rchub.ListenHub(endpoint)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	info := rchub.HubInfo{
		ProtocolVersion: rchub.ProtocolVersion,
		HubVersion:      "2.0.0",
		PID:             os.Getpid(),
		Endpoint:        endpoint,
		StartedAt:       time.Now().UTC().Format(time.RFC3339Nano),
		AccountKey:      accountKey,
	}
	if mutateInfo != nil {
		mutateInfo(&info)
	}
	if err := rchub.WriteHubInfo(dir, info); err != nil {
		t.Fatal(err)
	}
	hub := rchub.New(rchub.Config{
		AccountKey: accountKey,
		HubToken:   hubToken,
		HubVersion: "2.0.0",
		Endpoint:   endpoint,
		Executable: "test",
		PID:        os.Getpid(),
		UserID:     testUserID,
		StartedAt:  time.Now(),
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
	return dir, hub
}

func testOptions(dir string) Options {
	return Options{
		AccountDir:    dir,
		AppKey:        testAppKey,
		UserID:        testUserID,
		Token:         "good-token",
		ClientName:    "agentsbb",
		ClientVersion: "2.0.0",
		ClientPID:     os.Getpid(),
		Subscriptions: AgentsBBSubscriptions(),
	}
}

func waitClientEvent(t *testing.T, c *Client, want string) Event {
	t.Helper()
	timeout := time.After(5 * time.Second)
	for {
		select {
		case ev := <-c.Events():
			if ev.State == want {
				return ev
			}
		case <-timeout:
			t.Fatalf("timed out waiting for connection event state=%q", want)
		}
	}
}

// startHelloErrorHub listens on a real hub endpoint and answers every hello
// with the given protocol error frame.
func startHelloErrorHub(t *testing.T, code string) (string, func()) {
	t.Helper()
	accountKey := rchub.AccountKey(testAppKey, testUserID)
	dir := filepath.Join(t.TempDir(), accountKey)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := rchub.PrepareAccountDir(dir); err != nil {
		t.Fatal(err)
	}
	if err := rchub.WriteHubToken(dir, testHubToken); err != nil {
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
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c rchub.Conn) {
				defer func() { _ = c.Close() }()
				br := bufio.NewReader(c)
				if _, _, _, err := rchub.ReadFrameLine(br, rchub.FrameMaxBytes); err != nil {
					return
				}
				_, _ = fmt.Fprintf(c, "{\"id\":1,\"error\":{\"code\":%q,\"message\":\"test\"}}\n", code)
			}(conn)
		}
	}()
	return dir, func() { _ = ln.Close() }
}

func TestHelloBusinessErrorsSkipEnsure(t *testing.T) {
	cases := []struct {
		code   string
		reason string
	}{
		{rchub.CodeProtocolMismatch, ReasonProtocolMismatch},
		{rchub.CodeAccountMismatch, ReasonInvalidConfig},
		{rchub.CodeInvalidParams, ReasonInvalidConfig},
		{rchub.CodeUnauthorized, ReasonHubUnavailable},
		{rchub.CodeRateLimited, ReasonHubUnavailable},
		{rchub.CodeHubBusy, ReasonHubUnavailable},
	}
	for _, tc := range cases {
		dir, stop := startHelloErrorHub(t, tc.code)
		spawns := 0
		opts := testOptions(dir)
		opts.spawnHub = func(string, []string) error {
			spawns++
			return nil
		}
		_, err := Connect(context.Background(), opts)
		got := DegradeReason(err)
		stop()
		if got != tc.reason {
			t.Fatalf("code=%s reason=%q, want %q (err=%v)", tc.code, got, tc.reason, err)
		}
		if spawns != 0 {
			t.Fatalf("code=%s spawned hub %d times, want 0", tc.code, spawns)
		}
	}
}

func startHelloErrorListener(t *testing.T, endpoint, code string) func() {
	t.Helper()
	ln, err := rchub.ListenHub(endpoint)
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c rchub.Conn) {
				defer func() { _ = c.Close() }()
				br := bufio.NewReader(c)
				if _, _, _, err := rchub.ReadFrameLine(br, rchub.FrameMaxBytes); err != nil {
					return
				}
				_, _ = fmt.Fprintf(c, "{\"id\":1,\"error\":{\"code\":%q,\"message\":\"test\"}}\n", code)
			}(conn)
		}
	}()
	return func() { _ = ln.Close() }
}

func TestEnsurePollingShortCircuitsHelloError(t *testing.T) {
	accountKey := rchub.AccountKey(testAppKey, testUserID)
	dir := filepath.Join(t.TempDir(), accountKey)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := rchub.PrepareAccountDir(dir); err != nil {
		t.Fatal(err)
	}
	if err := rchub.WriteHubToken(dir, testHubToken); err != nil {
		t.Fatal(err)
	}
	endpoint, err := rchub.ResolveEndpoint(dir, accountKey)
	if err != nil {
		t.Fatal(err)
	}
	if err := rchub.WriteHubInfo(dir, rchub.HubInfo{
		ProtocolVersion: rchub.ProtocolVersion, HubVersion: "2.0.0", PID: os.Getpid(),
		Endpoint: endpoint, StartedAt: time.Now().UTC().Format(time.RFC3339Nano), AccountKey: accountKey,
	}); err != nil {
		t.Fatal(err)
	}
	spawns := 0
	var stop func()
	opts := testOptions(dir)
	exe, _ := os.Executable()
	opts.HubPath = exe
	opts.BridgePath = exe
	opts.spawnHub = func(string, []string) error {
		spawns++
		stop = startHelloErrorListener(t, endpoint, rchub.CodeRateLimited)
		return nil
	}
	started := time.Now()
	_, err = Connect(context.Background(), opts)
	elapsed := time.Since(started)
	if stop != nil {
		stop()
	}
	if DegradeReason(err) != ReasonHubUnavailable {
		t.Fatalf("reason=%q, want hub_unavailable (err=%v)", DegradeReason(err), err)
	}
	if spawns != 1 {
		t.Fatalf("spawns=%d, want 1", spawns)
	}
	if elapsed > 5*time.Second {
		t.Fatalf("polling did not short-circuit on hello error: took %s", elapsed)
	}
}

func TestResolveRejectsNonExecutableOnUnix(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("executable bit is POSIX-only")
	}
	path := filepath.Join(t.TempDir(), "tool")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := resolveHubPath(path); err == nil {
		t.Fatal("resolveHubPath accepted non-executable file")
	}
	if _, err := resolveBridgePath(path); err == nil {
		t.Fatal("resolveBridgePath accepted non-executable file")
	}
	if err := os.Chmod(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if got, err := resolveHubPath(path); err != nil || got != path {
		t.Fatalf("resolveHubPath executable = (%q, %v)", got, err)
	}
}

func TestAttachHelloSendAndMessage(t *testing.T) {
	bridge := newFakeHubBridge()
	dir, _ := startTestHub(t, testHubToken, bridge, nil)
	ctx := context.Background()
	client, err := Attach(ctx, testOptions(dir))
	if err != nil {
		t.Fatalf("attach: %v", err)
	}
	defer func() { _ = client.Close() }()

	if got := client.SelfUserID(); got != testUserID {
		t.Fatalf("selfUserID=%q, want %q", got, testUserID)
	}
	if got := client.HubVersion(); got != "2.0.0" {
		t.Fatalf("hubVersion=%q, want 2.0.0", got)
	}
	waitClientEvent(t, client, rchub.StateConnected)

	if err := client.Ping(ctx); err != nil {
		t.Fatalf("ping: %v", err)
	}
	if err := client.SendPrivate(ctx, "u_2002", "RC:TxtMsg", `{"content":"hi"}`); err != nil {
		t.Fatalf("sendPrivate: %v", err)
	}
	if err := client.SendMessageTo(ctx, 3, "g-1", "command", `{"cmd":"x"}`); err != nil {
		t.Fatalf("sendMessageTo: %v", err)
	}
	bridge.messages <- rchub.BridgeMessage{
		ObjectName: "RC:TxtMsg", FromUserID: "u_2002", ToUserID: testUserID, TargetID: "u_2002",
		ConversationType: 1, Content: `{"content":"hi"}`, MessageUID: "MU-1",
	}
	select {
	case msg := <-client.Messages():
		if msg.ObjectName != "RC:TxtMsg" || msg.FromUserID != "u_2002" || msg.MessageUID != "MU-1" || msg.Content != `{"content":"hi"}` {
			t.Fatalf("message = %+v", msg)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for message event")
	}
	sends := bridge.sendCalls()
	if len(sends) != 2 {
		t.Fatalf("bridge sends = %+v, want 2", sends)
	}
	if sends[0].method != rchub.MethodSendPrivate || sends[0].toUserID != "u_2002" {
		t.Fatalf("send[0] = %+v", sends[0])
	}
	if sends[1].method != rchub.MethodSendMessageTo || sends[1].conversationType != 3 || sends[1].targetID != "g-1" || sends[1].objectName != "command" {
		t.Fatalf("send[1] = %+v", sends[1])
	}
}

func TestAttachAuthFailedAndUpdateToken(t *testing.T) {
	bridge := newFakeHubBridge()
	dir, _ := startTestHub(t, testHubToken, bridge, nil)
	ctx := context.Background()
	opts := testOptions(dir)
	opts.Token = "bad-token"
	client, err := Attach(ctx, opts)
	if err != nil {
		t.Fatalf("attach: %v", err)
	}
	defer func() { _ = client.Close() }()

	ev := waitClientEvent(t, client, rchub.StateAuthFailed)
	if ev.Reason != rchub.ReasonAuthFailed || !ev.HasCode || ev.Code != 20005 {
		t.Fatalf("auth_failed event = %+v", ev)
	}
	res, err := client.UpdateToken(ctx, testAppKey, testUserID, "good-token")
	if err != nil {
		t.Fatalf("updateToken: %v", err)
	}
	if !res.Changed || res.ConnectionState != rchub.StateConnecting {
		t.Fatalf("updateToken result = %+v", res)
	}
	waitClientEvent(t, client, rchub.StateConnected)
	connects := bridge.connectCalls()
	if len(connects) != 2 || connects[1].Token != "good-token" {
		t.Fatalf("bridge connects = %+v, want bad-token then good-token", connects)
	}
	if _, err := client.UpdateToken(ctx, testAppKey, testUserID, "good-token"); !IsHubError(err, rchub.CodeInvalidParams) {
		t.Fatalf("updateToken while connected = %v, want invalid_params", err)
	}
}

func TestAttachUnauthorizedRereadsTokenOnce(t *testing.T) {
	bridge := newFakeHubBridge()
	dir, _ := startTestHub(t, testHubToken, bridge, nil)
	if err := rchub.WriteHubToken(dir, "stale-token"); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	// Without a token rotation the second attempt still fails and degrades.
	if _, err := Attach(ctx, testOptions(dir)); DegradeReason(err) != ReasonHubUnavailable {
		t.Fatalf("attach with stale token = %v, want degrade hub_unavailable", err)
	}
	// Restart the hub token fixture as if a new hub rotated the token: the
	// retry must re-read hub.token after the first unauthorized response.
	opts := testOptions(dir)
	opts.afterUnauthorized = func() {
		_ = rchub.WriteHubToken(dir, testHubToken)
	}
	client, err := Attach(ctx, opts)
	if err != nil {
		t.Fatalf("attach after token re-read: %v", err)
	}
	_ = client.Close()
}

func TestAttachProtocolMismatchFromHubInfo(t *testing.T) {
	bridge := newFakeHubBridge()
	dir, _ := startTestHub(t, testHubToken, bridge, func(info *rchub.HubInfo) {
		info.ProtocolVersion = 2
	})
	if _, err := Attach(context.Background(), testOptions(dir)); DegradeReason(err) != ReasonProtocolMismatch {
		t.Fatalf("attach = %v, want degrade protocol_mismatch", err)
	}
}

func TestEnsureSpawnsServeWithoutCredentialsInArgv(t *testing.T) {
	accountKey := rchub.AccountKey(testAppKey, testUserID)
	dir := filepath.Join(t.TempDir(), accountKey)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := rchub.PrepareAccountDir(dir); err != nil {
		t.Fatal(err)
	}
	bridge := newFakeHubBridge()
	hubPath := filepath.Join(t.TempDir(), "agentsbb-rc-hub")
	bridgePath := filepath.Join(t.TempDir(), "fake-bridge")
	for _, p := range []string{hubPath, bridgePath} {
		if err := os.WriteFile(p, []byte("x"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	opts := testOptions(dir)
	opts.HubPath = hubPath
	opts.BridgePath = bridgePath
	opts.EnsureBudget = 3 * time.Second
	var gotArgs []string
	opts.spawnHub = func(path string, args []string) error {
		if path != hubPath {
			t.Fatalf("spawned hub path=%q, want %q", path, hubPath)
		}
		gotArgs = append([]string(nil), args...)
		// Simulate the detached hub becoming ready shortly after spawn.
		_, _ = startTestHubInDir(t, dir, testHubToken, bridge)
		return nil
	}
	client, err := Connect(context.Background(), opts)
	if err != nil {
		t.Fatalf("connect with ensure: %v", err)
	}
	defer func() { _ = client.Close() }()
	if len(gotArgs) < 5 || gotArgs[0] != "serve" || gotArgs[1] != "--dir" || gotArgs[2] != dir || gotArgs[3] != "--bridge-path" || gotArgs[4] != bridgePath {
		t.Fatalf("serve args = %v", gotArgs)
	}
	joined := strings.Join(gotArgs, " ")
	for _, secret := range []string{testAppKey, testUserID, "good-token"} {
		if strings.Contains(joined, secret) {
			t.Fatalf("serve argv leaked credentials: %v", gotArgs)
		}
	}
}

func startTestHubInDir(t *testing.T, dir, hubToken string, bridge *fakeHubBridge) (string, *rchub.Hub) {
	t.Helper()
	accountKey := filepath.Base(dir)
	if err := rchub.WriteHubToken(dir, hubToken); err != nil {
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
		ProtocolVersion: rchub.ProtocolVersion,
		HubVersion:      "2.0.0",
		PID:             os.Getpid(),
		Endpoint:        endpoint,
		StartedAt:       time.Now().UTC().Format(time.RFC3339Nano),
		AccountKey:      accountKey,
	}); err != nil {
		t.Fatal(err)
	}
	hub := rchub.New(rchub.Config{
		AccountKey: accountKey, HubToken: hubToken, HubVersion: "2.0.0",
		Endpoint: endpoint, Executable: "test", PID: os.Getpid(), UserID: testUserID, StartedAt: time.Now(),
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
	return dir, hub
}

func TestEnsureFailsDegradesHubUnavailable(t *testing.T) {
	accountKey := rchub.AccountKey(testAppKey, testUserID)
	dir := filepath.Join(t.TempDir(), accountKey)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := rchub.PrepareAccountDir(dir); err != nil {
		t.Fatal(err)
	}
	hubPath := filepath.Join(t.TempDir(), "agentsbb-rc-hub")
	for _, p := range []string{hubPath} {
		if err := os.WriteFile(p, []byte("x"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	opts := testOptions(dir)
	opts.HubPath = hubPath
	opts.BridgePath = filepath.Join(t.TempDir(), "missing-bridge")
	opts.EnsureBudget = time.Second
	_, err := Connect(context.Background(), opts)
	if DegradeReason(err) != ReasonHubUnavailable {
		t.Fatalf("connect = %v, want degrade hub_unavailable", err)
	}
	var de *DegradeError
	if !errors.As(err, &de) {
		t.Fatalf("error %v is not DegradeError", err)
	}
}

func TestProbeStatus(t *testing.T) {
	bridge := newFakeHubBridge()
	dir, _ := startTestHub(t, testHubToken, bridge, nil)
	st, err := ProbeStatus(context.Background(), dir, 2*time.Second)
	if err != nil {
		t.Fatalf("probe status: %v", err)
	}
	if !st.Running || st.HubVersion != "2.0.0" || st.ProtocolVersion != rchub.ProtocolVersion || st.PID != os.Getpid() {
		t.Fatalf("status = %+v", st)
	}
	if _, err := ProbeStatus(context.Background(), filepath.Join(t.TempDir(), "missing"), 200*time.Millisecond); err == nil {
		t.Fatal("probe missing dir returned nil error")
	}
}
