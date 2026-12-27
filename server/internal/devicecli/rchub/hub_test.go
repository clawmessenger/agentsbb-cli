// S2a protocol engine tests: fixture-driven end-to-end cases over net.Pipe
// plus boundary/fault tests with an injectable fake bridge and clock.
package rchub

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

// ---- fakes ----

type tbClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *tbClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *tbClock) advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

type tbSendCall struct {
	Method           string
	ToUserID         string
	ConversationType int
	TargetID         string
	ObjectName       string
	Content          string
}

type tbFakeBridge struct {
	mu sync.Mutex

	connects         []Credentials
	connectActive    int
	connectMaxActive int
	connectDelay     time.Duration

	sends         []tbSendCall
	sendActive    int
	sendMaxActive int
	sendDelay     time.Duration
	sendIgnoreCtx bool
	sendErr       error

	events   chan BridgeEvent
	messages chan BridgeMessage
}

func newTbFakeBridge() *tbFakeBridge {
	return &tbFakeBridge{
		events:   make(chan BridgeEvent, 128),
		messages: make(chan BridgeMessage, 1024),
	}
}

func (b *tbFakeBridge) Connect(ctx context.Context, creds Credentials) error {
	b.mu.Lock()
	b.connects = append(b.connects, creds)
	b.connectActive++
	if b.connectActive > b.connectMaxActive {
		b.connectMaxActive = b.connectActive
	}
	delay := b.connectDelay
	b.mu.Unlock()
	if delay > 0 {
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			b.mu.Lock()
			b.connectActive--
			b.mu.Unlock()
			return ctx.Err()
		}
	}
	b.mu.Lock()
	b.connectActive--
	b.mu.Unlock()
	return nil
}

func (b *tbFakeBridge) recordSend(ctx context.Context, call tbSendCall) error {
	b.mu.Lock()
	b.sends = append(b.sends, call)
	b.sendActive++
	if b.sendActive > b.sendMaxActive {
		b.sendMaxActive = b.sendActive
	}
	delay := b.sendDelay
	err := b.sendErr
	ignoreCtx := b.sendIgnoreCtx
	b.mu.Unlock()
	if delay > 0 {
		if ignoreCtx {
			time.Sleep(delay)
		} else {
			select {
			case <-time.After(delay):
			case <-ctx.Done():
				b.mu.Lock()
				b.sendActive--
				b.mu.Unlock()
				return ctx.Err()
			}
		}
	}
	b.mu.Lock()
	b.sendActive--
	b.mu.Unlock()
	return err
}

func (b *tbFakeBridge) SendPrivate(ctx context.Context, toUserID, objectName, content string) error {
	return b.recordSend(ctx, tbSendCall{Method: MethodSendPrivate, ToUserID: toUserID, ObjectName: objectName, Content: content})
}

func (b *tbFakeBridge) SendMessageTo(ctx context.Context, conversationType int, targetID, objectName, content string) error {
	return b.recordSend(ctx, tbSendCall{Method: MethodSendMessageTo, ConversationType: conversationType, TargetID: targetID, ObjectName: objectName, Content: content})
}

func (b *tbFakeBridge) Events() <-chan BridgeEvent     { return b.events }
func (b *tbFakeBridge) Messages() <-chan BridgeMessage { return b.messages }

func (b *tbFakeBridge) connectCalls() []Credentials {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]Credentials(nil), b.connects...)
}

func (b *tbFakeBridge) sendCalls() []tbSendCall {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]tbSendCall(nil), b.sends...)
}

func (b *tbFakeBridge) maxConcurrency() (int, int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.connectMaxActive, b.sendMaxActive
}

// ---- hub + client helpers ----

const tbTestAccountKey = "9faddc07c7df4573"

type tbHubOpts struct {
	Bridge     *tbFakeBridge
	Logf       func(string, ...any)
	Mutate     func(*Config)
	OnShutdown func()
}

func tbNewHub(t *testing.T, opts tbHubOpts) (*Hub, *tbClock) {
	t.Helper()
	clk := &tbClock{t: time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)}
	cfg := Config{
		AccountKey: tbTestAccountKey,
		HubToken:   "hub-secret-fixture",
		HubVersion: "2.0.0",
		Endpoint:   `\\.\pipe\agentsbb-rc-hub-` + tbTestAccountKey,
		Executable: `C:\Program Files\agentsbb\agentsbb-rc-hub.exe`,
		PID:        4242,
		UserID:     "u_1001",
		StartedAt:  clk.t,
		Now:        clk.now,
		Logf:       opts.Logf,
		OnShutdown: opts.OnShutdown,
	}
	if opts.Mutate != nil {
		opts.Mutate(&cfg)
	}
	bridge := opts.Bridge
	if bridge == nil {
		bridge = newTbFakeBridge()
	}
	h := New(cfg, bridge)
	t.Cleanup(h.Close)
	return h, clk
}

type tbClient struct {
	t    *testing.T
	conn net.Conn
	br   *bufio.Reader
	hub  *Hub
}

func tbDial(t *testing.T, h *Hub) *tbClient {
	t.Helper()
	client, server := net.Pipe()
	go h.ServeConn(server)
	c := &tbClient{t: t, conn: client, br: bufio.NewReader(client), hub: h}
	t.Cleanup(func() { _ = client.Close() })
	return c
}

func (c *tbClient) writeRaw(line string) error {
	_ = c.conn.SetWriteDeadline(time.Now().Add(3 * time.Second))
	_, err := c.conn.Write([]byte(line + "\n"))
	return err
}

func (c *tbClient) send(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return c.writeRaw(string(b))
}

func (c *tbClient) readFrame() (map[string]any, error) {
	_ = c.conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	line, err := c.br.ReadBytes('\n')
	if err != nil {
		return nil, err
	}
	line = line[:len(line)-1]
	frame, code := DecodeFrame(line)
	if code != "" {
		return nil, fmt.Errorf("decode frame: %s", code)
	}
	return frame, nil
}

func (c *tbClient) readResponse() (map[string]any, []map[string]any, error) {
	var events []map[string]any
	for {
		f, err := c.readFrame()
		if err != nil {
			return nil, events, err
		}
		if _, ok := f["event"]; ok {
			events = append(events, f)
			continue
		}
		return f, events, nil
	}
}

func (c *tbClient) expectClosed() {
	c.t.Helper()
	_ = c.conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	if f, err := c.br.ReadBytes('\n'); err == nil {
		c.t.Fatalf("expected connection closed, read frame: %s", string(f))
	}
}

func tbHelloFrame(id int64, token string, subscribe []string) map[string]any {
	params := map[string]any{
		"protocolVersion": 1,
		"client":          map[string]any{"name": "agentsbb", "version": "2.0.0", "pid": 12345},
		"appKey":          "test-appkey",
		"userId":          "u_1001",
		"token":           token,
		"auth":            "hub-secret-fixture",
	}
	if subscribe != nil {
		params["subscribe"] = subscribe
	}
	return map[string]any{"id": id, "method": "hello", "params": params}
}

// tbHandshake authenticates c with hello and consumes the response + snapshot.
func tbHandshake(t *testing.T, c *tbClient, id int64, token string, subscribe []string) map[string]any {
	t.Helper()
	if err := c.send(tbHelloFrame(id, token, subscribe)); err != nil {
		t.Fatalf("send hello: %v", err)
	}
	resp, _, err := c.readResponse()
	if err != nil {
		t.Fatalf("read hello response: %v", err)
	}
	if _, hasErr := resp["error"]; hasErr {
		t.Fatalf("hello failed: %v", resp["error"])
	}
	ev, err := c.readFrame()
	if err != nil {
		t.Fatalf("read hello snapshot: %v", err)
	}
	if evName, _ := ev["event"].(string); evName != EventConnection {
		t.Fatalf("hello snapshot event=%v, want connection", ev["event"])
	}
	return resp
}

func tbSendAndRead(t *testing.T, c *tbClient, frame map[string]any) (map[string]any, []map[string]any) {
	t.Helper()
	if err := c.send(frame); err != nil {
		t.Fatalf("send frame: %v", err)
	}
	resp, events, err := c.readResponse()
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	return resp, events
}

func tbWaitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func tbNormalizeJSON(v any) any {
	switch x := v.(type) {
	case json.Number:
		if i, err := x.Int64(); err == nil {
			return i
		}
		if f, err := x.Float64(); err == nil {
			return f
		}
		return x.String()
	case float64:
		if x == float64(int64(x)) {
			return int64(x)
		}
		return x
	case int:
		return int64(x)
	case int32:
		return int64(x)
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, child := range x {
			out[k] = tbNormalizeJSON(child)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, child := range x {
			out[i] = tbNormalizeJSON(child)
		}
		return out
	default:
		return v
	}
}

func tbJSONEqual(a, b any) bool {
	return reflect.DeepEqual(tbNormalizeJSON(a), tbNormalizeJSON(b))
}

func tbErrorCode(t *testing.T, resp map[string]any) string {
	t.Helper()
	errObj, ok := resp["error"].(map[string]any)
	if !ok {
		t.Fatalf("response has no error: %v", resp)
	}
	code, _ := errObj["code"].(string)
	return code
}

func tbApplyHubCtx(h *Hub, ctx hubCtx) {
	h.mu.Lock()
	h.hasToken = ctx.HasCurrentToken
	h.currentToken = ctx.CurrentToken
	h.currentAppKey = "test-appkey"
	h.currentUserID = "u_1001"
	if ctx.State != "" {
		h.state = ctx.State
	}
	h.tokenRefreshInProgress = ctx.TokenRefreshInProgress
	if ctx.Draining {
		h.draining = true
	}
	h.mu.Unlock()
	if ctx.RateLimited {
		h.authMu.Lock()
		h.authBlockedUntil = h.cfg.Now().Add(AuthBlockDuration)
		h.authMu.Unlock()
	}
}

// tbPrepareAuthenticated dials a client already in the fixture's hub context.
func tbPrepareAuthenticated(t *testing.T, h *Hub, ctx hubCtx) *tbClient {
	t.Helper()
	c := tbDial(t, h)
	token := ctx.CurrentToken
	if token == "" {
		token = "rc-token-A"
	}
	tbHandshake(t, c, 900, token, []string{"RC:TxtMsg"})
	// Re-apply context state after the handshake so fixture assumptions hold.
	h.mu.Lock()
	if ctx.State != "" {
		h.state = ctx.State
	}
	h.hasToken = ctx.HasCurrentToken
	h.currentToken = ctx.CurrentToken
	h.currentAppKey = "test-appkey"
	h.currentUserID = "u_1001"
	h.tokenRefreshInProgress = ctx.TokenRefreshInProgress
	h.attemptActive = false
	h.attemptToken = ""
	h.mu.Unlock()
	return c
}

// ---- fixture-driven tests ----

func TestHubHelloFixtures(t *testing.T) {
	spec, fx, _ := loadContracts(t)
	_ = spec
	for _, tc := range fx.Hello {
		t.Run(tc.Name, func(t *testing.T) {
			fb := newTbFakeBridge()
			h, clk := tbNewHub(t, tbHubOpts{Bridge: fb, Mutate: func(cfg *Config) {
				if tc.Hub.AccountKey != "" {
					cfg.AccountKey = tc.Hub.AccountKey
				}
				if tc.Hub.HubVersion != "" {
					cfg.HubVersion = tc.Hub.HubVersion
				}
				if tc.Hub.HubToken != "" {
					cfg.HubToken = tc.Hub.HubToken
				}
			}})
			tbApplyHubCtx(h, tc.Hub)

			c := tbDial(t, h)
			if tc.Hub.AuthenticatedBefore {
				token := tc.Hub.CurrentToken
				if token == "" {
					token = "rc-token-A"
				}
				tbHandshake(t, c, 900, token, []string{"RC:TxtMsg"})
				h.mu.Lock()
				h.state = tc.Hub.State
				h.hasToken = tc.Hub.HasCurrentToken
				h.currentToken = tc.Hub.CurrentToken
				h.tokenRefreshInProgress = tc.Hub.TokenRefreshInProgress
				h.mu.Unlock()
			}

			frame, code := DecodeFrame(tc.Frame)
			if code != "" {
				t.Fatalf("fixture frame decode: %s", code)
			}
			if err := c.send(frame); err != nil {
				t.Fatalf("send: %v", err)
			}
			resp, _, err := c.readResponse()
			if err != nil {
				t.Fatalf("read response: %v", err)
			}
			mustNoSecrets(t, tc.Name, resp)

			if tc.Expect.OK {
				result, ok := resp["result"].(map[string]any)
				if !ok {
					t.Fatalf("expected result, got %v", resp)
				}
				for k, want := range tc.Expect.Result {
					if !tbJSONEqual(result[k], want) {
						t.Fatalf("result[%s]=%v, want %v", k, result[k], want)
					}
				}
				// Snapshot event must follow the hello response.
				ev, err := c.readFrame()
				if err != nil {
					t.Fatalf("read snapshot: %v", err)
				}
				if ev["event"] != EventConnection {
					t.Fatalf("expected connection snapshot, got %v", ev)
				}
				snap := ev["params"].(map[string]any)
				if snap["state"] != result["connectionState"] {
					t.Fatalf("snapshot state=%v, response state=%v", snap["state"], result["connectionState"])
				}
				switch tc.Name {
				case "token-diff-connected-kept", "token-diff-connecting-kept":
					if h.counters.helloTokenKept.Load() != 1 {
						t.Fatalf("helloTokenKept=%d, want 1", h.counters.helloTokenKept.Load())
					}
					if h.counters.tokenAdopted.Load() != 0 {
						t.Fatalf("tokenAdopted=%d, want 0", h.counters.tokenAdopted.Load())
					}
					if got := h.Status().Counters; got.HelloTokenKept != 1 {
						t.Fatalf("status helloTokenKept=%d", got.HelloTokenKept)
					}
				case "token-diff-auth-failed-adopt", "token-diff-disconnected-adopt":
					if h.counters.tokenAdopted.Load() != 1 {
						t.Fatalf("tokenAdopted=%d, want 1", h.counters.tokenAdopted.Load())
					}
					tbWaitFor(t, "bridge connect with adopted token", func() bool {
						calls := fb.connectCalls()
						return len(calls) == 1 && calls[0].Token == "rc-token-B"
					})
					h.mu.Lock()
					st := h.state
					token := h.currentToken
					h.mu.Unlock()
					if st != StateConnecting || token != "rc-token-B" {
						t.Fatalf("state=%s token=%s", st, token)
					}
				case "ok-empty-subscribe-omitted":
					tbWaitFor(t, "bridge connect on first hello", func() bool {
						return len(fb.connectCalls()) == 1
					})
				}
				return
			}

			gotCode := tbErrorCode(t, resp)
			if gotCode != tc.Expect.Error {
				t.Fatalf("error=%q, want %q", gotCode, tc.Expect.Error)
			}
			if len(tc.Expect.Data) > 0 {
				errObj := resp["error"].(map[string]any)
				if !tbJSONEqual(errObj["data"], tc.Expect.Data) {
					t.Fatalf("error.data=%v, want %v", errObj["data"], tc.Expect.Data)
				}
			}
			if tc.Hub.RateLimited && gotCode == CodeRateLimited {
				// expected; blocked state set by clock
				_ = clk
			}
			if tc.Expect.Close {
				c.expectClosed()
			}
			switch gotCode {
			case CodeUnauthorized, CodeAccountMismatch:
				if h.counters.authFailures.Load() < 1 {
					t.Fatalf("authFailures=%d, want >=1", h.counters.authFailures.Load())
				}
			}
		})
	}
}

func TestHubRPCFixtures(t *testing.T) {
	spec, fx, _ := loadContracts(t)
	for _, tc := range fx.RPC {
		t.Run(tc.Name, func(t *testing.T) {
			fb := newTbFakeBridge()
			h, _ := tbNewHub(t, tbHubOpts{Bridge: fb, Mutate: func(cfg *Config) {
				if tc.Hub.AccountKey != "" {
					cfg.AccountKey = tc.Hub.AccountKey
				}
				if tc.Hub.HubToken != "" {
					cfg.HubToken = tc.Hub.HubToken
				}
				if tc.Hub.HubVersion != "" {
					cfg.HubVersion = tc.Hub.HubVersion
				}
			}})
			tbApplyHubCtx(h, tc.Hub)

			var c *tbClient
			if tc.Hub.AuthenticatedBefore {
				c = tbPrepareAuthenticated(t, h, tc.Hub)
			} else {
				c = tbDial(t, h)
			}
			frame, code := DecodeFrame(tc.Frame)
			if code != "" {
				t.Fatalf("fixture frame decode: %s", code)
			}
			if tc.Synthetic != nil {
				if tc.Synthetic.Kind != "content_over_max" {
					t.Fatalf("unknown synthetic kind %q", tc.Synthetic.Kind)
				}
				params := frame["params"].(map[string]any)
				params["content"] = `{"p":"` + strings.Repeat("a", int(spec.Limits["contentMaxBytes"])) + `"}`
			}
			if err := c.send(frame); err != nil {
				t.Fatalf("send: %v", err)
			}
			resp, _, err := c.readResponse()
			if err != nil {
				t.Fatalf("read response: %v", err)
			}
			mustNoSecrets(t, tc.Name, resp)

			if tc.Expect.OK {
				result, ok := resp["result"].(map[string]any)
				if !ok {
					t.Fatalf("expected result, got %v", resp)
				}
				for k, want := range tc.Expect.Result {
					if !tbJSONEqual(result[k], want) {
						t.Fatalf("result[%s]=%v, want %v", k, result[k], want)
					}
				}
				if tc.Name == MethodSendPrivate+"-ok" || tc.Name == "sendMessageTo-ok" {
					tbWaitFor(t, "bridge send call", func() bool {
						return len(fb.sendCalls()) == 1
					})
				}
				if strings.HasPrefix(tc.Name, "updateToken-") && tc.Name != "updateToken-concurrent-refresh-last-wins" {
					tbWaitFor(t, "bridge connect after updateToken", func() bool {
						return len(fb.connectCalls()) >= 1
					})
				}
				if tc.Name == "updateToken-concurrent-refresh-last-wins" {
					tbWaitFor(t, "bridge connect with rc-token-C", func() bool {
						calls := fb.connectCalls()
						return len(calls) >= 1 && calls[len(calls)-1].Token == "rc-token-C"
					})
				}
				return
			}
			gotCode := tbErrorCode(t, resp)
			if gotCode != tc.Expect.Error {
				t.Fatalf("error=%q, want %q", gotCode, tc.Expect.Error)
			}
			if tc.Expect.Close {
				c.expectClosed()
			}
		})
	}
}

func TestHubControlFixtures(t *testing.T) {
	spec, fx, _ := loadContracts(t)
	for _, tc := range fx.Control {
		t.Run(tc.Name, func(t *testing.T) {
			fb := newTbFakeBridge()
			shutdown := make(chan struct{}, 1)
			h, _ := tbNewHub(t, tbHubOpts{
				Bridge:     fb,
				OnShutdown: func() { shutdown <- struct{}{} },
				Mutate: func(cfg *Config) {
					cfg.HubToken = tc.Hub.HubToken
					cfg.Endpoint = fx.HubMeta.PipePrefix + fx.Vectors[0].AccountKey
					cfg.Executable = `C:\Program Files\agentsbb\agentsbb-rc-hub.exe`
				},
			})
			h.mu.Lock()
			if tc.Hub.State != "" {
				h.state = tc.Hub.State
			}
			h.mu.Unlock()
			if tc.Hub.RateLimited {
				h.authMu.Lock()
				h.authBlockedUntil = h.cfg.Now().Add(AuthBlockDuration)
				h.authMu.Unlock()
			}

			c := tbDial(t, h)
			if tc.Hub.AuthenticatedBefore {
				// Establish an authenticated connection first.
				h.mu.Lock()
				h.hasToken = true
				h.currentToken = "rc-token-A"
				h.currentAppKey = "test-appkey"
				h.currentUserID = "u_1001"
				h.mu.Unlock()
				tbHandshake(t, c, 900, "rc-token-A", nil)
			}

			frame, code := DecodeFrame(tc.Frame)
			if code != "" {
				t.Fatalf("fixture frame decode: %s", code)
			}
			if err := c.send(frame); err != nil {
				t.Fatalf("send: %v", err)
			}
			resp, _, err := c.readResponse()
			if err != nil {
				t.Fatalf("read response: %v", err)
			}
			mustNoSecrets(t, tc.Name, resp)

			if tc.Expect.OK {
				result, ok := resp["result"].(map[string]any)
				if !ok {
					t.Fatalf("expected result, got %v", resp)
				}
				if tc.Name == "status-ok" {
					validateStatusShape(t, result, spec, fx)
				}
				if tc.Name == "shutdown-ok" {
					select {
					case <-shutdown:
					case <-time.After(2 * time.Second):
						t.Fatal("OnShutdown not invoked")
					}
					// Draining: new hello gets hub_busy.
					c2 := tbDial(t, h)
					if err := c2.send(tbHelloFrame(1, "rc-token-A", nil)); err != nil {
						t.Fatalf("send hello: %v", err)
					}
					r2, _, err := c2.readResponse()
					if err != nil {
						t.Fatalf("read busy: %v", err)
					}
					if code := tbErrorCode(t, r2); code != CodeHubBusy {
						t.Fatalf("hello during drain=%s, want hub_busy", code)
					}
				}
				return
			}
			gotCode := tbErrorCode(t, resp)
			if gotCode != tc.Expect.Error {
				t.Fatalf("error=%q, want %q", gotCode, tc.Expect.Error)
			}
			if tc.Expect.Close {
				c.expectClosed()
			}
			if tc.Name == "unknown-op" {
				// Connection stays open after unsupported_method.
				if err := c.send(map[string]any{"id": 99, "method": "control", "params": map[string]any{"auth": tc.Hub.HubToken, "op": "status"}}); err != nil {
					t.Fatalf("send after unknown-op: %v", err)
				}
				r2, _, err := c.readResponse()
				if err != nil || r2["result"] == nil {
					t.Fatalf("expected still-open control: %v %v", r2, err)
				}
			}
		})
	}
}

func TestHubRawFrameFixtures(t *testing.T) {
	spec, fx, _ := loadContracts(t)
	maxBytes := int(spec.Limits["frameMaxBytes"])
	for _, tc := range fx.RawFrames {
		t.Run(tc.Name, func(t *testing.T) {
			h, _ := tbNewHub(t, tbHubOpts{})
			c := tbDial(t, h)
			var raw string
			if tc.Synthetic != nil {
				if tc.Synthetic.Kind != "bytes_over_max" {
					t.Fatalf("unknown synthetic kind %q", tc.Synthetic.Kind)
				}
				raw = strings.Repeat("a", maxBytes+1)
			} else {
				raw = tc.Raw
			}
			werr := c.writeRaw(raw)
			resp, _, rerr := c.readResponse()
			if rerr != nil {
				t.Fatalf("read error response: %v (write err=%v)", rerr, werr)
			}
			gotCode := tbErrorCode(t, resp)
			if gotCode != tc.Expect.Error {
				t.Fatalf("error=%q, want %q", gotCode, tc.Expect.Error)
			}
			if _, hasID := resp["id"]; hasID {
				t.Fatalf("unassociated frame error must omit id: %v", resp)
			}
			c.expectClosed()
		})
	}
}

// ---- boundary / fault tests ----

func TestHubHelloTokenGatingAndBridgeStart(t *testing.T) {
	fb := newTbFakeBridge()
	h, _ := tbNewHub(t, tbHubOpts{Bridge: fb})

	c1 := tbDial(t, h)
	tbHandshake(t, c1, 1, "rc-token-A", []string{"RC:TxtMsg"})
	tbWaitFor(t, "initial bridge connect", func() bool { return len(fb.connectCalls()) == 1 })
	if got := fb.connectCalls()[0]; got.Token != "rc-token-A" || got.AppKey != "test-appkey" || got.UserID != "u_1001" {
		t.Fatalf("connect creds=%+v", got)
	}

	// Bridge reports connected -> broadcast to c1.
	fb.events <- BridgeEvent{State: StateConnected, SelfUserID: "u_1001"}
	ev, err := c1.readFrame()
	if err != nil {
		t.Fatalf("read connection event: %v", err)
	}
	if ev["event"] != EventConnection {
		t.Fatalf("event=%v", ev["event"])
	}
	params := ev["params"].(map[string]any)
	if params["state"] != StateConnected || params["selfUserId"] != "u_1001" {
		t.Fatalf("connection params=%v", params)
	}
	if _, hasReason := params["reason"]; hasReason {
		t.Fatalf("empty bridge reason must clear stateReason: %v", params)
	}

	// Second client with a different token while connected: keep current token.
	c2 := tbDial(t, h)
	resp := tbHandshake(t, c2, 2, "rc-token-B", nil)
	result := resp["result"].(map[string]any)
	if result["connectionState"] != StateConnected {
		t.Fatalf("connectionState=%v", result["connectionState"])
	}
	h.mu.Lock()
	token := h.currentToken
	h.mu.Unlock()
	if token != "rc-token-A" {
		t.Fatalf("current token=%q, want kept rc-token-A", token)
	}
	if len(fb.connectCalls()) != 1 {
		t.Fatalf("kept-token hello must not reconnect; connects=%d", len(fb.connectCalls()))
	}
	if h.counters.helloTokenKept.Load() != 1 || h.counters.tokenAdopted.Load() != 0 {
		t.Fatalf("counters kept=%d adopted=%d", h.counters.helloTokenKept.Load(), h.counters.tokenAdopted.Load())
	}

	// Bridge auth_failed: adopting a new token triggers one controlled reconnect.
	fb.events <- BridgeEvent{State: StateAuthFailed, Reason: ReasonAuthFailed, Code: 20005, HasCode: true}
	if _, err := c1.readFrame(); err != nil {
		t.Fatalf("read auth_failed event: %v", err)
	}
	if _, err := c2.readFrame(); err != nil { // c2 never subscribed to message; connection is always broadcast
		t.Fatalf("read auth_failed event c2: %v", err)
	}
	c3 := tbDial(t, h)
	resp3 := tbHandshake(t, c3, 3, "rc-token-B", nil)
	r3 := resp3["result"].(map[string]any)
	if r3["connectionState"] != StateConnecting {
		t.Fatalf("adopt hello state=%v, want connecting", r3["connectionState"])
	}
	// Existing clients receive the broadcast connection event for the adopted token.
	for _, cl := range []*tbClient{c1, c2} {
		ev, err := cl.readFrame()
		if err != nil {
			t.Fatalf("read adoption broadcast: %v", err)
		}
		p := ev["params"].(map[string]any)
		if ev["event"] != EventConnection || p["state"] != StateConnecting || p["reason"] != ReasonTokenRefresh {
			t.Fatalf("adoption broadcast=%v", ev)
		}
	}
	tbWaitFor(t, "reconnect with adopted token", func() bool {
		calls := fb.connectCalls()
		return len(calls) == 2 && calls[1].Token == "rc-token-B"
	})
	h.mu.Lock()
	state := h.state
	token = h.currentToken
	h.mu.Unlock()
	if state != StateConnecting || token != "rc-token-B" {
		t.Fatalf("state=%s token=%s", state, token)
	}
	if h.counters.tokenAdopted.Load() != 1 {
		t.Fatalf("tokenAdopted=%d", h.counters.tokenAdopted.Load())
	}
}

func TestHubUpdateTokenSemantics(t *testing.T) {
	fb := newTbFakeBridge()
	h, _ := tbNewHub(t, tbHubOpts{Bridge: fb})

	c := tbDial(t, h)
	tbHandshake(t, c, 1, "rc-token-A", []string{"RC:TxtMsg"})
	tbWaitFor(t, "initial connect", func() bool { return len(fb.connectCalls()) == 1 })

	// connected: updateToken is rejected without closing.
	fb.events <- BridgeEvent{State: StateConnected, SelfUserID: "u_1001"}
	if _, err := c.readFrame(); err != nil {
		t.Fatalf("read connected event: %v", err)
	}
	resp, _ := tbSendAndRead(t, c, map[string]any{"id": 2, "method": MethodUpdateToken, "params": map[string]any{
		"appKey": "test-appkey", "userId": "u_1001", "token": "rc-token-B",
	}})
	if code := tbErrorCode(t, resp); code != CodeInvalidParams {
		t.Fatalf("connected updateToken=%s, want invalid_params", code)
	}

	// Bridge auth_failed → same token retry once (connect called), idempotent while in flight.
	fb.events <- BridgeEvent{State: StateAuthFailed, Reason: ReasonAuthFailed, Code: 20005, HasCode: true}
	if _, err := c.readFrame(); err != nil {
		t.Fatalf("read auth_failed: %v", err)
	}
	fb.mu.Lock()
	fb.connectDelay = 100 * time.Millisecond
	fb.mu.Unlock()
	resp, _ = tbSendAndRead(t, c, map[string]any{"id": 3, "method": MethodUpdateToken, "params": map[string]any{
		"appKey": "test-appkey", "userId": "u_1001", "token": "rc-token-A",
	}})
	r := resp["result"].(map[string]any)
	if r["changed"] != false || r["connectionState"] != StateConnecting {
		t.Fatalf("same-token retry result=%v", r)
	}
	// While the attempt is in flight, a second same-token call is idempotent.
	resp, _ = tbSendAndRead(t, c, map[string]any{"id": 4, "method": MethodUpdateToken, "params": map[string]any{
		"appKey": "test-appkey", "userId": "u_1001", "token": "rc-token-A",
	}})
	r = resp["result"].(map[string]any)
	if r["changed"] != false || r["connectionState"] != StateConnecting {
		t.Fatalf("idempotent result=%v", r)
	}
	tbWaitFor(t, "same-token retry connect", func() bool { return len(fb.connectCalls()) == 2 })
	// wait for connect to finish before concurrent test
	time.Sleep(150 * time.Millisecond)
	if len(fb.connectCalls()) != 2 {
		t.Fatalf("idempotent same-token call must not trigger extra connect; calls=%d", len(fb.connectCalls()))
	}

	// Concurrent different tokens: serialized, last wins, no overlapping connects.
	fb.events <- BridgeEvent{State: StateDisconnected, Reason: ReasonDisconnect}
	if _, err := c.readFrame(); err != nil {
		t.Fatalf("read disconnected: %v", err)
	}
	fb.mu.Lock()
	fb.connectDelay = 120 * time.Millisecond
	fb.mu.Unlock()
	c2 := tbDial(t, h)
	tbHandshake(t, c2, 1, "rc-token-A", nil)
	// c2 is authenticated in disconnected state (same token, no reconnect).
	if err := c.send(map[string]any{"id": 5, "method": MethodUpdateToken, "params": map[string]any{
		"appKey": "test-appkey", "userId": "u_1001", "token": "rc-token-B",
	}}); err != nil {
		t.Fatalf("send updateToken B: %v", err)
	}
	// Wait until the hub has accepted B and its connect is in flight, so C
	// deterministically arrives after B (separate connections race otherwise).
	tbWaitFor(t, "connect B started", func() bool {
		calls := fb.connectCalls()
		return len(calls) >= 3 && calls[len(calls)-1].Token == "rc-token-B"
	})
	if err := c2.send(map[string]any{"id": 2, "method": MethodUpdateToken, "params": map[string]any{
		"appKey": "test-appkey", "userId": "u_1001", "token": "rc-token-C",
	}}); err != nil {
		t.Fatalf("send updateToken C: %v", err)
	}
	// Drain responses/events until both responses seen.
	seen := map[int64]map[string]any{}
	readUntil := func(cl *tbClient) {
		resp, _, err := cl.readResponse()
		if err != nil {
			t.Fatalf("read updateToken resp: %v", err)
		}
		if rid, ok := intField(resp["id"]); ok {
			seen[rid] = resp
		}
	}
	readUntil(c)
	readUntil(c2)
	if seen[5]["result"].(map[string]any)["changed"] != true || seen[2]["result"].(map[string]any)["changed"] != true {
		t.Fatalf("unexpected results: %v", seen)
	}
	tbWaitFor(t, "final connect rc-token-C", func() bool {
		calls := fb.connectCalls()
		return len(calls) >= 1 && calls[len(calls)-1].Token == "rc-token-C"
	})
	time.Sleep(200 * time.Millisecond)
	if maxC, maxS := fb.maxConcurrency(); maxC > 1 || maxS > 1 {
		t.Fatalf("bridge calls not serialized: connects max=%d sends max=%d", maxC, maxS)
	}
	h.mu.Lock()
	finalToken := h.currentToken
	h.mu.Unlock()
	if finalToken != "rc-token-C" {
		t.Fatalf("final token=%q, want rc-token-C (last wins)", finalToken)
	}
}

func TestHubSendSerializationTimeoutAndErrors(t *testing.T) {
	fb := newTbFakeBridge()
	h, _ := tbNewHub(t, tbHubOpts{
		Bridge: fb,
		Mutate: func(cfg *Config) { cfg.RPCTimeout = 150 * time.Millisecond },
	})
	c := tbDial(t, h)
	tbHandshake(t, c, 1, "rc-token-A", []string{"RC:TxtMsg"})
	tbWaitFor(t, "initial connect", func() bool { return len(fb.connectCalls()) == 1 })
	fb.events <- BridgeEvent{State: StateConnected, SelfUserID: "u_1001"}
	if _, err := c.readFrame(); err != nil {
		t.Fatalf("read connected: %v", err)
	}

	// Slow bridge response → bridge_timeout; message must not leak content/token.
	fb.mu.Lock()
	fb.sendDelay = 300 * time.Millisecond
	fb.mu.Unlock()
	resp, _ := tbSendAndRead(t, c, map[string]any{"id": 2, "method": MethodSendPrivate, "params": map[string]any{
		"toUserId": "u_2002", "objectName": "RC:TxtMsg", "content": `{"content":"secret-body"}`,
	}})
	if code := tbErrorCode(t, resp); code != CodeBridgeTimeout {
		t.Fatalf("timeout error=%s, want bridge_timeout", code)
	}
	mustNoSecrets(t, "timeout", resp)
	if enc, _ := json.Marshal(resp); strings.Contains(string(enc), "secret-body") {
		t.Fatalf("error response leaked content: %s", enc)
	}
	fb.mu.Lock()
	fb.sendDelay = 0
	fb.sendErr = fmt.Errorf("bridge failed with rc-token-A and secret-body")
	fb.mu.Unlock()
	resp, _ = tbSendAndRead(t, c, map[string]any{"id": 3, "method": MethodSendPrivate, "params": map[string]any{
		"toUserId": "u_2002", "objectName": "RC:TxtMsg", "content": `{"content":"secret-body"}`,
	}})
	if code := tbErrorCode(t, resp); code != CodeInternal {
		t.Fatalf("bridge error=%s, want internal", code)
	}
	enc, _ := json.Marshal(resp)
	if strings.Contains(string(enc), "secret-body") || strings.Contains(string(enc), "rc-token-A") {
		t.Fatalf("internal error leaked secret: %s", enc)
	}

	// Serialized sends across two clients.
	fb.mu.Lock()
	fb.sendErr = nil
	fb.sendDelay = 30 * time.Millisecond
	fb.mu.Unlock()
	c2 := tbDial(t, h)
	tbHandshake(t, c2, 1, "rc-token-A", nil)
	for i := 0; i < 3; i++ {
		if err := c.send(map[string]any{"id": int64(10 + i), "method": MethodPing, "params": map[string]any{}}); err != nil {
			t.Fatalf("ping: %v", err)
		}
		if _, _, err := c.readResponse(); err != nil {
			t.Fatalf("ping resp: %v", err)
		}
	}
	sendOne := func(cl *tbClient, id int64) {
		if err := cl.send(map[string]any{"id": id, "method": MethodSendMessageTo, "params": map[string]any{
			"conversationType": 1, "targetId": "u_2002", "objectName": "card_message", "content": `{"t":1}`,
		}}); err != nil {
			t.Fatalf("send: %v", err)
		}
	}
	sendOne(c, 20)
	resp, _, err := c.readResponse()
	if err != nil {
		t.Fatalf("read resp 20: %v", err)
	}
	if rid, ok := intField(resp["id"]); !ok || rid != 20 || resp["result"] == nil {
		t.Fatalf("resp 20: %v", resp)
	}
	sendOne(c2, 21)
	resp, _, err = c2.readResponse()
	if err != nil {
		t.Fatalf("read resp 21: %v", err)
	}
	if rid, ok := intField(resp["id"]); !ok || rid != 21 || resp["result"] == nil {
		t.Fatalf("resp 21: %v", resp)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && len(fb.sendCalls()) < 4 {
		time.Sleep(5 * time.Millisecond)
	}
	if maxC, maxS := fb.maxConcurrency(); maxC > 1 || maxS > 1 {
		t.Fatalf("concurrent bridge calls: connect=%d send=%d", maxC, maxS)
	}

	// Non-connected state → bridge_unavailable without touching the bridge.
	fb.events <- BridgeEvent{State: StateDisconnected, Reason: ReasonBridgeExit}
	for i, cl := range []*tbClient{c, c2} {
		f, err := cl.readFrame()
		if err != nil {
			t.Fatalf("read disconnected event c%d: %v", i+1, err)
		}
		ev := f["event"]
		params, _ := f["params"].(map[string]any)
		if ev != EventConnection || params == nil || params["state"] != StateDisconnected {
			t.Fatalf("c%d frame=%v, want disconnected connection event", i+1, f)
		}
	}
	resp, _ = tbSendAndRead(t, c, map[string]any{"id": 30, "method": MethodSendPrivate, "params": map[string]any{
		"toUserId": "u_2002", "objectName": "RC:TxtMsg", "content": `{"content":"hi"}`,
	}})
	if code := tbErrorCode(t, resp); code != CodeBridgeUnavailable {
		t.Fatalf("not connected error=%s, want bridge_unavailable", code)
	}
}

func TestHubFanoutFilteringAndConnectionBroadcast(t *testing.T) {
	fb := newTbFakeBridge()
	h, _ := tbNewHub(t, tbHubOpts{Bridge: fb})
	// Use a fixed clock for deterministic receivedAt checks.
	clk := &tbClock{t: time.Date(2026, 12, 22, 12, 0, 1, 0, time.UTC)}
	h.cfg.Now = clk.now

	txt := tbDial(t, h)
	tbHandshake(t, txt, 1, "rc-token-A", []string{"RC:TxtMsg", "RC:TxtMsg"})
	noSub := tbDial(t, h)
	tbHandshake(t, noSub, 1, "rc-token-A", nil)
	team := tbDial(t, h)
	tbHandshake(t, team, 1, "rc-token-A", []string{"card_message"})

	// Duplicate subscription is deduped in status.
	st := h.Status()
	if len(st.Clients) != 3 {
		t.Fatalf("clients=%d", len(st.Clients))
	}
	for _, cl := range st.Clients {
		if cl.PID == 12345 && len(cl.Subscriptions) > 1 {
			t.Fatalf("subscriptions not deduped: %v", cl.Subscriptions)
		}
	}
	baseDispatched := h.counters.eventsDispatched.Load() // 3 hello snapshots

	rawContent := `{"content":"hi","nested":{"a":1}}`
	fb.messages <- BridgeMessage{
		ObjectName: "RC:TxtMsg", FromUserID: "u_2002", ToUserID: "u_1001",
		TargetID: "u_2002", ConversationType: 1, Content: rawContent, MessageUID: "MU-1",
	}
	ev, err := txt.readFrame()
	if err != nil {
		t.Fatalf("txt read message: %v", err)
	}
	if ev["event"] != EventMessage {
		t.Fatalf("expected message event, got %v", ev)
	}
	params := ev["params"].(map[string]any)
	if params["content"] != rawContent || params["objectName"] != "RC:TxtMsg" || params["messageUId"] != "MU-1" ||
		params["toUserId"] != "u_1001" || params["fromUserId"] != "u_2002" {
		t.Fatalf("message params=%v", params)
	}
	ts, _ := params["receivedAt"].(string)
	if _, err := time.Parse(time.RFC3339Nano, ts); err != nil {
		t.Fatalf("receivedAt=%q: %v", ts, err)
	}
	if ts != clk.now().UTC().Format(time.RFC3339Nano) {
		t.Fatalf("receivedAt=%q, want fixed clock time", ts)
	}

	// Unsubscribed clients must not receive it; counters reflect drop + dispatch.
	_ = noSub.conn.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
	if f, err := noSub.br.ReadBytes('\n'); err == nil {
		t.Fatalf("noSub received unexpected frame: %s", f)
	}
	_ = team.conn.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
	if f, err := team.br.ReadBytes('\n'); err == nil {
		t.Fatalf("team client received RC:TxtMsg: %s", f)
	}
	// Reset deadlines so later reads work.
	_ = noSub.conn.SetReadDeadline(time.Time{})
	_ = team.conn.SetReadDeadline(time.Time{})

	// Custom card message reaches only the card_message subscriber.
	fb.messages <- BridgeMessage{ObjectName: "card_message", FromUserID: "u_3003", TargetID: "t1", ConversationType: 3, Content: `{"kind":"card"}`}
	ev2, err := team.readFrame()
	if err != nil {
		t.Fatalf("team read: %v", err)
	}
	if ev2["params"].(map[string]any)["objectName"] != "card_message" {
		t.Fatalf("team event=%v", ev2)
	}
	if _, hasTo := ev2["params"].(map[string]any)["toUserId"]; hasTo {
		t.Fatalf("empty toUserId must be omitted: %v", ev2["params"])
	}

	// Unregistered type is dropped and counted, never fanned out.
	fb.messages <- BridgeMessage{ObjectName: "bogus_type", FromUserID: "u_2002", TargetID: "x", ConversationType: 1, Content: "{}"}
	tbWaitFor(t, "dropped counter", func() bool {
		return h.counters.eventsDroppedUnsubscribed.Load() >= 1
	})
	if got := h.counters.eventsDispatched.Load(); got != baseDispatched+2 {
		t.Fatalf("eventsDispatched=%d, want %d", got, baseDispatched+2)
	}

	// Connection events broadcast to all authenticated clients regardless of subscription.
	fb.events <- BridgeEvent{State: StateDisconnected, Reason: ReasonDisconnect}
	for _, cl := range []*tbClient{txt, noSub, team} {
		ev, err := cl.readFrame()
		if err != nil {
			t.Fatalf("read connection broadcast: %v", err)
		}
		if ev["event"] != EventConnection {
			t.Fatalf("expected connection event, got %v", ev)
		}
		p := ev["params"].(map[string]any)
		if p["state"] != StateDisconnected || p["reason"] != ReasonDisconnect {
			t.Fatalf("connection params=%v", p)
		}
	}

	// Unregistered malformed bridge message is dropped and not fanned out.
	fb.messages <- BridgeMessage{ObjectName: "", FromUserID: "u_1", Content: "{}"}
	time.Sleep(30 * time.Millisecond)
	if got := h.counters.eventsDispatched.Load(); got != baseDispatched+5 {
		t.Fatalf("malformed bridge message must not dispatch: dispatched=%d, want %d", got, baseDispatched+5)
	}
}

func TestHubSlowClientDoesNotBlockOthers(t *testing.T) {
	fb := newTbFakeBridge()
	h, _ := tbNewHub(t, tbHubOpts{
		Bridge: fb,
		Mutate: func(cfg *Config) { cfg.WriteTimeout = 100 * time.Millisecond },
	})
	slow := tbDial(t, h)
	tbHandshake(t, slow, 1, "rc-token-A", []string{"card_message"})
	fast := tbDial(t, h)
	tbHandshake(t, fast, 1, "rc-token-A", []string{"RC:TxtMsg"})

	// Start a reader for fast; slow never reads so its writer blocks and its
	// event queue fills past EventQueueMax.
	fastGot := make(chan int, 2000)
	go func() {
		for {
			f, err := fast.readFrame()
			if err != nil {
				return
			}
			if f["event"] == EventMessage {
				fastGot <- 1
			}
		}
	}()
	// Fill only the slow client's subscription so fast stays untouched while
	// the slow client overflows and is dropped.
	total := EventQueueMax + 20
	for i := 0; i < total; i++ {
		fb.messages <- BridgeMessage{ObjectName: "card_message", FromUserID: "u_2002", TargetID: "u_2002", ConversationType: 1, Content: `{"content":"hi"}`}
	}
	tbWaitFor(t, "slow client dropped", func() bool {
		return h.counters.eventsDroppedSlow.Load() > 0
	})
	// fast client keeps receiving despite the slow client being dropped.
	const fastTotal = 5
	for i := 0; i < fastTotal; i++ {
		fb.messages <- BridgeMessage{ObjectName: "RC:TxtMsg", FromUserID: "u_2002", TargetID: "u_2002", ConversationType: 1, Content: `{"content":"hi"}`}
	}
	got := 0
	deadline := time.After(2 * time.Second)
	for got < fastTotal {
		select {
		case <-fastGot:
			got++
		case <-deadline:
			t.Fatalf("fast client received %d/%d messages", got, fastTotal)
		}
	}
	// slow client connection must close with slow_client (best effort after write timeout).
	_ = slow.conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	closed := false
	for !closed {
		f, err := slow.readFrame()
		if err != nil {
			closed = true
			break
		}
		if _, hasErr := f["error"]; hasErr {
			if code := tbErrorCode(t, f); code == CodeSlowClient {
				closed = true
				break
			}
		}
	}
	if h.counters.eventsDroppedSlow.Load() < 1 {
		t.Fatalf("eventsDroppedSlow=%d", h.counters.eventsDroppedSlow.Load())
	}
	// slow must no longer be in status.clients
	tbWaitFor(t, "slow client removed", func() bool {
		return len(h.Status().Clients) == 1
	})
}

func TestHubAuthFailureRateLimit(t *testing.T) {
	h, clk := tbNewHub(t, tbHubOpts{})
	sendBad := func(kind string, id int64) string {
		c := tbDial(t, h)
		var frame map[string]any
		if kind == "hello" {
			frame = tbHelloFrame(id, "rc-token-A", nil)
			frame["params"].(map[string]any)["auth"] = "wrong-secret"
		} else {
			frame = map[string]any{"id": id, "method": "control", "params": map[string]any{"auth": "wrong-secret", "op": "status"}}
		}
		if err := c.send(frame); err != nil {
			t.Fatalf("send bad %s: %v", kind, err)
		}
		resp, _, err := c.readResponse()
		if err != nil {
			t.Fatalf("read bad resp: %v", err)
		}
		return tbErrorCode(t, resp)
	}
	// 3 hello failures + 1 control failure share the limiter; then success control clears it.
	for i := 0; i < 3; i++ {
		if code := sendBad("hello", int64(10+i)); code != CodeUnauthorized {
			t.Fatalf("fail %d code=%s", i, code)
		}
	}
	if code := sendBad("control", 20); code != CodeUnauthorized {
		t.Fatalf("control fail code=%s", code)
	}
	// Successful control auth clears the failure window.
	{
		c := tbDial(t, h)
		if err := c.send(map[string]any{"id": 21, "method": "control", "params": map[string]any{"auth": "hub-secret-fixture", "op": "status"}}); err != nil {
			t.Fatalf("send control: %v", err)
		}
		resp, _, err := c.readResponse()
		if err != nil || resp["result"] == nil {
			t.Fatalf("control status failed: %v %v", resp, err)
		}
	}
	// 4 more failures do not trip the limit (cleared).
	for i := 0; i < 4; i++ {
		if code := sendBad("hello", int64(30+i)); code != CodeUnauthorized {
			t.Fatalf("post-clear fail %d code=%s", i, code)
		}
	}
	// 5th failure trips the limit; subsequent hello/control get rate_limited without auth check.
	if code := sendBad("hello", 40); code != CodeUnauthorized {
		t.Fatalf("5th fail code=%s", code)
	}
	if code := sendBad("hello", 41); code != CodeRateLimited {
		t.Fatalf("6th hello code=%s, want rate_limited", code)
	}
	if code := sendBad("control", 42); code != CodeRateLimited {
		t.Fatalf("control while limited code=%s, want rate_limited", code)
	}
	// Existing authenticated clients are unaffected while limited.
	clk.advance(61 * time.Second)
	// After the 60s block expires, another bad attempt is unauthorized again.
	if code := sendBad("hello", 43); code != CodeUnauthorized {
		t.Fatalf("after expiry code=%s, want unauthorized", code)
	}

	// Sliding window: failures older than 60s do not count toward the limit.
	clk2Hub, clk2 := tbNewHub(t, tbHubOpts{})
	_ = h
	sendBad2 := func(id int64) string {
		c := tbDial(t, clk2Hub)
		frame := tbHelloFrame(id, "rc-token-A", nil)
		frame["params"].(map[string]any)["auth"] = "wrong-secret"
		if err := c.send(frame); err != nil {
			t.Fatalf("send: %v", err)
		}
		resp, _, err := c.readResponse()
		if err != nil {
			t.Fatalf("read: %v", err)
		}
		return tbErrorCode(t, resp)
	}
	for i := 0; i < 4; i++ {
		if code := sendBad2(int64(100 + i)); code != CodeUnauthorized {
			t.Fatalf("window fail %d code=%s", i, code)
		}
	}
	clk2.advance(61 * time.Second)
	for i := 0; i < 4; i++ {
		if code := sendBad2(int64(200 + i)); code != CodeUnauthorized {
			t.Fatalf("new window fail %d code=%s", i, code)
		}
	}
	// 5th failure within the new window trips the limiter itself (unauthorized);
	// the next request is rate_limited.
	if code := sendBad2(300); code != CodeUnauthorized {
		t.Fatalf("5th failure within window code=%s, want unauthorized", code)
	}
	if code := sendBad2(301); code != CodeRateLimited {
		t.Fatalf("6th request within window code=%s, want rate_limited", code)
	}
}

func TestHubDuplicateInflightID(t *testing.T) {
	fb := newTbFakeBridge()
	h, _ := tbNewHub(t, tbHubOpts{Bridge: fb})
	c := tbDial(t, h)
	tbHandshake(t, c, 1, "rc-token-A", []string{"RC:TxtMsg"})
	tbWaitFor(t, "initial connect", func() bool { return len(fb.connectCalls()) == 1 })
	fb.events <- BridgeEvent{State: StateConnected, SelfUserID: "u_1001"}
	if _, err := c.readFrame(); err != nil {
		t.Fatalf("read connected: %v", err)
	}
	fb.mu.Lock()
	fb.sendDelay = 200 * time.Millisecond
	fb.mu.Unlock()
	// First request id 5 is in flight on the bridge.
	if err := c.send(map[string]any{"id": 5, "method": MethodSendPrivate, "params": map[string]any{
		"toUserId": "u_2002", "objectName": "RC:TxtMsg", "content": `{"content":"hi"}`,
	}}); err != nil {
		t.Fatalf("send first: %v", err)
	}
	time.Sleep(20 * time.Millisecond)
	// Second request with the same id must fail invalid_params without closing.
	resp, _ := tbSendAndRead(t, c, map[string]any{"id": 5, "method": MethodPing, "params": map[string]any{}})
	if code := tbErrorCode(t, resp); code != CodeInvalidParams {
		t.Fatalf("duplicate id code=%s, want invalid_params", code)
	}
	// First eventually succeeds.
	resp2, _, err := c.readResponse()
	if err != nil {
		t.Fatalf("read first response: %v", err)
	}
	if resp2["result"] == nil {
		t.Fatalf("first request should succeed: %v", resp2)
	}
}

func TestHubMaxClients(t *testing.T) {
	h, _ := tbNewHub(t, tbHubOpts{})
	clients := make([]*tbClient, 0, ClientsMax)
	for i := 0; i < ClientsMax; i++ {
		c := tbDial(t, h)
		tbHandshake(t, c, int64(i+1), "rc-token-A", nil)
		clients = append(clients, c)
	}
	extra := tbDial(t, h)
	if err := extra.send(tbHelloFrame(1, "rc-token-A", nil)); err != nil {
		t.Fatalf("send extra hello: %v", err)
	}
	resp, _, err := extra.readResponse()
	if err != nil {
		t.Fatalf("read extra hello: %v", err)
	}
	if code := tbErrorCode(t, resp); code != CodeRateLimited {
		t.Fatalf("65th client code=%s, want rate_limited", code)
	}
	extra.expectClosed()
	_ = clients
}

func TestHubHandshakeTimeout(t *testing.T) {
	h, _ := tbNewHub(t, tbHubOpts{Mutate: func(cfg *Config) { cfg.HandshakeTimeout = 80 * time.Millisecond }})
	c := tbDial(t, h)
	_ = c.conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	start := time.Now()
	if _, err := c.br.ReadBytes('\n'); err == nil {
		t.Fatal("expected server to close idle unauthenticated connection")
	}
	if time.Since(start) > time.Second {
		t.Fatalf("handshake timeout too slow: %v", time.Since(start))
	}
}

func TestHubStatusAndLogsHaveNoSecrets(t *testing.T) {
	var logMu sync.Mutex
	var logs []string
	fb := newTbFakeBridge()
	h, _ := tbNewHub(t, tbHubOpts{
		Bridge: fb,
		Logf: func(format string, args ...any) {
			logMu.Lock()
			logs = append(logs, fmt.Sprintf(format, args...))
			logMu.Unlock()
		},
	})
	c := tbDial(t, h)
	tbHandshake(t, c, 1, "rc-token-secret-A", []string{"RC:TxtMsg"})
	fb.events <- BridgeEvent{State: StateAuthFailed, Reason: ReasonAuthFailed, Code: 20005, HasCode: true}
	if _, err := c.readFrame(); err != nil {
		t.Fatalf("read event: %v", err)
	}
	resp, _ := tbSendAndRead(t, c, map[string]any{"id": 2, "method": MethodUpdateToken, "params": map[string]any{
		"appKey": "test-appkey", "userId": "u_1001", "token": "rc-token-secret-B",
	}})
	if resp["result"] == nil {
		t.Fatalf("updateToken failed: %v", resp)
	}
	// Wrong auth triggers failure log as well.
	bad := tbDial(t, h)
	if err := bad.send(map[string]any{"id": 1, "method": "control", "params": map[string]any{"auth": "wrong-auth-secret", "op": "status"}}); err != nil {
		t.Fatalf("send bad control: %v", err)
	}
	if _, _, err := bad.readResponse(); err != nil {
		t.Fatalf("read bad control: %v", err)
	}

	statusJSON, err := json.Marshal(h.Status())
	if err != nil {
		t.Fatalf("marshal status: %v", err)
	}
	mustNoSecretsAny(t, "status", string(statusJSON))
	for _, secret := range []string{"rc-token-secret-A", "rc-token-secret-B", "hub-secret-fixture", "wrong-auth-secret", "test-appkey"} {
		if strings.Contains(string(statusJSON), secret) {
			t.Fatalf("status leaked %q: %s", secret, statusJSON)
		}
	}
	logMu.Lock()
	allLogs := strings.Join(logs, "\n")
	logMu.Unlock()
	for _, secret := range []string{"rc-token-secret-A", "rc-token-secret-B", "hub-secret-fixture", "wrong-auth-secret", "test-appkey", "u_1001"} {
		if strings.Contains(allLogs, secret) {
			t.Fatalf("logs leaked %q:\n%s", secret, allLogs)
		}
	}
	if !strings.Contains(allLogs, "****1001") && len(logs) > 0 {
		t.Fatalf("expected masked user id in logs:\n%s", allLogs)
	}
}

func mustNoSecretsAny(t *testing.T, name, raw string) {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	mustNoSecrets(t, name, v)
}

func TestHubFrameSizeBoundary(t *testing.T) {
	tbFrameOfSize := func(size int) string {
		prefix := `{"id":1,"method":"ping","params":{},"pad":"`
		suffix := `"}`
		if size < len(prefix)+len(suffix) {
			t.Fatalf("size too small: %d", size)
		}
		return prefix + strings.Repeat("a", size-len(prefix)-len(suffix)) + suffix
	}
	cases := []struct {
		name     string
		size     int
		crlf     bool
		wantCode string
	}{
		{"exact-max-lf", FrameMaxBytes, false, ""},
		{"exact-max-crlf", FrameMaxBytes, true, ""},
		{"over-max-lf", FrameMaxBytes + 1, false, CodeFrameTooLarge},
		{"over-max-crlf", FrameMaxBytes + 1, true, CodeFrameTooLarge},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, _ := tbNewHub(t, tbHubOpts{})
			c := tbDial(t, h)
			tbHandshake(t, c, 1, "rc-token-A", nil)
			line := tbFrameOfSize(tc.size)
			if tc.crlf {
				line += "\r"
			}
			_ = c.conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
			if _, err := c.conn.Write([]byte(line + "\n")); err != nil {
				t.Fatalf("write: %v", err)
			}
			resp, _, err := c.readResponse()
			if err != nil {
				t.Fatalf("read response: %v", err)
			}
			if tc.wantCode == "" {
				if resp["result"] == nil {
					t.Fatalf("expected ping result, got %v", resp)
				}
				return
			}
			if code := tbErrorCode(t, resp); code != tc.wantCode {
				t.Fatalf("error=%s, want %s", code, tc.wantCode)
			}
			c.expectClosed()
		})
	}
}

func TestHubExpiredQueuedBridgeOpIsSkipped(t *testing.T) {
	fb := newTbFakeBridge()
	fb.mu.Lock()
	fb.sendDelay = 150 * time.Millisecond // ignores ctx on purpose (blocks the actor)
	fb.sendIgnoreCtx = true
	fb.mu.Unlock()
	h, _ := tbNewHub(t, tbHubOpts{
		Bridge: fb,
		Mutate: func(cfg *Config) { cfg.RPCTimeout = 60 * time.Millisecond },
	})
	c := tbDial(t, h)
	tbHandshake(t, c, 1, "rc-token-A", []string{"RC:TxtMsg"})
	tbWaitFor(t, "initial connect", func() bool { return len(fb.connectCalls()) == 1 })
	fb.events <- BridgeEvent{State: StateConnected, SelfUserID: "u_1001"}
	if _, err := c.readFrame(); err != nil {
		t.Fatalf("read connected: %v", err)
	}
	send := func(id int64) {
		if err := c.send(map[string]any{"id": id, "method": MethodSendPrivate, "params": map[string]any{
			"toUserId": "u_2002", "objectName": "RC:TxtMsg", "content": `{"content":"hi"}`,
		}}); err != nil {
			t.Fatalf("send: %v", err)
		}
	}
	send(2) // occupies the actor past its 60ms deadline
	send(3) // queued behind it; expires before the actor gets to it
	for i := 0; i < 2; i++ {
		resp, _, err := c.readResponse()
		if err != nil {
			t.Fatalf("read response %d: %v", i, err)
		}
		if code := tbErrorCode(t, resp); code != CodeBridgeTimeout {
			t.Fatalf("response %d error=%s, want bridge_timeout", i, code)
		}
	}
	time.Sleep(200 * time.Millisecond)
	if calls := fb.sendCalls(); len(calls) != 1 {
		t.Fatalf("expired queued send was executed: sends=%d, want 1", len(calls))
	}
}

func TestHubControlStatusReflectsClientsAndCounters(t *testing.T) {
	fb := newTbFakeBridge()
	h, _ := tbNewHub(t, tbHubOpts{Bridge: fb})
	c := tbDial(t, h)
	tbHandshake(t, c, 1, "rc-token-A", []string{"RC:TxtMsg", "card_message"})
	h.NoteBridgeRestart()
	fb.events <- BridgeEvent{State: StateConnected, SelfUserID: "u_1001"}
	if _, err := c.readFrame(); err != nil {
		t.Fatalf("read event: %v", err)
	}

	ctl := tbDial(t, h)
	if err := ctl.send(map[string]any{"id": 30, "method": "control", "params": map[string]any{"auth": "hub-secret-fixture", "op": "status"}}); err != nil {
		t.Fatalf("send control: %v", err)
	}
	resp, _, err := ctl.readResponse()
	if err != nil {
		t.Fatalf("read control: %v", err)
	}
	result := resp["result"].(map[string]any)
	st := tbNormalizeJSON(result).(map[string]any)
	if st["running"] != true || st["connectionState"] != StateConnected || st["userId"] != "u_1001" || st["hubVersion"] != "2.0.0" {
		t.Fatalf("status=%v", st)
	}
	clients := st["clients"].([]any)
	if len(clients) != 1 {
		t.Fatalf("clients=%v", clients)
	}
	cl := clients[0].(map[string]any)
	if cl["name"] != "agentsbb" || cl["pid"] != int64(12345) {
		t.Fatalf("client=%v", cl)
	}
	subs := cl["subscriptions"].([]any)
	if len(subs) != 2 || subs[0] != "RC:TxtMsg" || subs[1] != "card_message" {
		t.Fatalf("subscriptions=%v", subs)
	}
	counters := st["counters"].(map[string]any)
	if counters["bridgeRestarts"] != int64(1) {
		t.Fatalf("bridgeRestarts=%v", counters["bridgeRestarts"])
	}
}
