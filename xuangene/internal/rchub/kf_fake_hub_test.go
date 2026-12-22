package rchub

import (
	"bufio"
	"bytes"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"
)

// fakeHub is an in-memory rc-hub-protocol v1 peer over net.Pipe, aligned with
// the S1 frozen spec/fixtures (rc-hub-protocol.md, fixtures.json). It lives in
// _test.go only and is the test skeleton for X1/X2 client tests.

type fakeHubConfig struct {
	appKey          string
	userID          string
	accountKey      string
	hubVersion      string
	hubToken        string
	hasCurrentToken bool
	currentToken    string
	initialState    string
	initialReason   string
	initialCode     int
	draining        bool
	rateLimited     bool
}

func defaultFakeHubConfig() fakeHubConfig {
	return fakeHubConfig{
		appKey:          "test-appkey",
		userID:          "u_1001",
		accountKey:      "9faddc07c7df4573",
		hubVersion:      "2.0.0",
		hubToken:        "hub-secret-fixture",
		hasCurrentToken: true,
		currentToken:    "rc-token-A",
		initialState:    StateConnecting,
	}
}

func connectedFakeHubConfig() fakeHubConfig {
	cfg := defaultFakeHubConfig()
	cfg.initialState = StateConnected
	return cfg
}

type fakeHub struct {
	t   *testing.T
	cfg fakeHubConfig

	mu                     sync.Mutex
	token                  string
	hasCurrentToken        bool
	connection             ConnectionData
	tokenRefreshInProgress bool
	updateTokenConnects    int
	helloTokenKept         int
	tokenAdopted           int
	dropped                map[string]int
	clients                map[*fakeHubClient]struct{}
	conns                  []net.Conn
}

func newFakeHub(t *testing.T, cfg fakeHubConfig) *fakeHub {
	t.Helper()
	h := &fakeHub{
		t:               t,
		cfg:             cfg,
		token:           cfg.currentToken,
		hasCurrentToken: cfg.hasCurrentToken,
		connection:      ConnectionData{State: cfg.initialState, Reason: cfg.initialReason, Code: cfg.initialCode},
		dropped:         make(map[string]int),
		clients:         make(map[*fakeHubClient]struct{}),
	}
	t.Cleanup(func() {
		h.mu.Lock()
		clients := make([]*fakeHubClient, 0, len(h.clients))
		for c := range h.clients {
			clients = append(clients, c)
		}
		conns := append([]net.Conn(nil), h.conns...)
		h.mu.Unlock()
		for _, c := range clients {
			c.close()
		}
		for _, conn := range conns {
			_ = conn.Close()
		}
	})
	return h
}

func (h *fakeHub) connect() *fakeTestClient {
	h.t.Helper()
	server, client := net.Pipe()
	h.mu.Lock()
	h.conns = append(h.conns, server)
	h.mu.Unlock()
	go h.serve(server)
	tc := &fakeTestClient{t: h.t, conn: client, r: bufio.NewReader(client)}
	h.t.Cleanup(func() { _ = client.Close() })
	return tc
}

func (h *fakeHub) serve(conn net.Conn) {
	c := &fakeHubClient{conn: conn, out: make(chan any, 64), done: make(chan struct{}), subs: make(map[string]bool)}
	go c.writeLoop()
	h.mu.Lock()
	h.clients[c] = struct{}{}
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		delete(h.clients, c)
		h.mu.Unlock()
		c.close()
	}()

	br := bufio.NewReader(conn)
	authenticated := false
	for {
		if !authenticated {
			_ = conn.SetReadDeadline(time.Now().Add(HandshakeTimeout))
		} else {
			_ = conn.SetReadDeadline(time.Time{})
		}
		line, err := ReadFrame(br)
		if err != nil {
			switch {
			case errors.Is(err, ErrFrameTooLarge):
				c.writeAndClose(errorResponse(0, ErrCodeFrameTooLarge, "frame too large", nil))
			case errors.Is(err, ErrMalformedFrame):
				c.writeAndClose(errorResponse(0, ErrCodeInvalidParams, "invalid params", nil))
			}
			return
		}
		frame, err := DecodeFrame(line)
		if err != nil {
			if errors.Is(err, ErrFrameTooLarge) {
				c.writeAndClose(errorResponse(0, ErrCodeFrameTooLarge, "frame too large", nil))
				return
			}
			if !authenticated {
				c.writeAndClose(errorResponse(0, ErrCodeInvalidParams, "invalid params", nil))
				return
			}
			// RPC-stage frame/param errors answer invalid_params without closing.
			c.enqueue(errorResponse(0, ErrCodeInvalidParams, "invalid params", nil))
			continue
		}
		if frame.Kind != FrameRequest {
			if !authenticated {
				c.writeAndClose(errorResponse(0, ErrCodeInvalidParams, "invalid params", nil))
				return
			}
			c.enqueue(errorResponse(0, ErrCodeInvalidParams, "invalid params", nil))
			continue
		}
		req := frame.Request
		if !ValidRequestID(req.ID) {
			if !authenticated {
				c.writeAndClose(errorResponse(0, ErrCodeInvalidParams, "invalid params", nil))
				return
			}
			c.enqueue(errorResponse(0, ErrCodeInvalidParams, "invalid params", nil))
			continue
		}
		if !authenticated && req.Method == MethodControl {
			if closeConn := h.handleControl(c, req); closeConn {
				return
			}
			continue
		}
		if !authenticated {
			if req.Method != MethodHello {
				c.writeAndClose(errorResponse(req.ID, ErrCodeAuthRequired, "hello required first", nil))
				return
			}
			broadcastParams, ok := h.handleHello(c, req)
			if !ok {
				return
			}
			authenticated = true
			if broadcastParams != nil {
				h.broadcastOthers(c, broadcastParams)
			}
			continue
		}
		if req.Method == MethodHello {
			c.writeAndClose(errorResponse(req.ID, ErrCodeDuplicateHello, "already authenticated", nil))
			return
		}
		h.handleRequest(c, req)
	}
}

func runeLen(s string) int { return utf8.RuneCountInString(s) }

func (h *fakeHub) handleHello(c *fakeHubClient, req *Request) (json.RawMessage, bool) {
	fail := func(code, msg string) (json.RawMessage, bool) {
		c.writeAndClose(errorResponse(req.ID, code, msg, nil))
		return nil, false
	}
	if h.cfg.draining {
		return fail(ErrCodeHubBusy, "hub busy")
	}
	if h.cfg.rateLimited {
		return fail(ErrCodeRateLimited, "rate limited")
	}
	if !IsJSONObject(req.Params) {
		return fail(ErrCodeInvalidParams, "invalid params")
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(req.Params, &raw); err != nil {
		return fail(ErrCodeInvalidParams, "invalid params")
	}
	pvRaw, ok := raw["protocolVersion"]
	if !ok {
		return fail(ErrCodeInvalidParams, "invalid params")
	}
	var pv int64
	if err := json.Unmarshal(pvRaw, &pv); err != nil {
		return fail(ErrCodeInvalidParams, "invalid params")
	}
	if pv != int64(ProtocolVersion) {
		data, _ := json.Marshal(ProtocolMismatchData{
			ProtocolVersion:          pv,
			HubVersion:               h.cfg.hubVersion,
			SupportedProtocolVersion: ProtocolVersion,
		})
		c.writeAndClose(errorResponse(req.ID, ErrCodeProtocolMismatch, "protocol version mismatch", data))
		return nil, false
	}
	var p HelloParams
	if err := json.Unmarshal(req.Params, &p); err != nil {
		return fail(ErrCodeInvalidParams, "invalid params")
	}
	if runeLen(p.Client.Name) < 1 || runeLen(p.Client.Name) > MaxClientFieldChars ||
		runeLen(p.Client.Version) < 1 || runeLen(p.Client.Version) > MaxClientFieldChars ||
		p.Client.PID < 1 {
		return fail(ErrCodeInvalidParams, "invalid params")
	}
	if p.AppKey == "" || p.UserID == "" || p.Token == "" || p.Auth == "" {
		return fail(ErrCodeInvalidParams, "invalid params")
	}
	if subRaw, exists := raw["subscribe"]; exists {
		var v any
		if err := json.Unmarshal(subRaw, &v); err != nil {
			return fail(ErrCodeInvalidParams, "invalid params")
		}
		if _, ok := v.([]any); !ok {
			return fail(ErrCodeInvalidParams, "invalid params")
		}
	}
	if err := ValidateSubscribe(p.Subscribe); err != nil {
		return fail(ErrCodeInvalidParams, "invalid params")
	}
	key, err := AccountKey(p.AppKey, p.UserID)
	if err != nil {
		return fail(ErrCodeInvalidParams, "invalid params")
	}
	if key != h.cfg.accountKey {
		return fail(ErrCodeAccountMismatch, "account mismatch")
	}
	if subtle.ConstantTimeCompare([]byte(p.Auth), []byte(h.cfg.hubToken)) != 1 {
		return fail(ErrCodeUnauthorized, "unauthorized")
	}

	h.mu.Lock()
	prevState := h.connection.State
	stateChanged := false
	switch {
	case !h.hasCurrentToken:
		h.token = p.Token
		h.hasCurrentToken = true
	case p.Token != h.token:
		if prevState == StateAuthFailed || prevState == StateDisconnected {
			// State-gated token adoption: replace token and trigger one
			// controlled reconnect instead of rejecting hello.
			h.token = p.Token
			h.tokenAdopted++
			h.tokenRefreshInProgress = true
			h.connection = ConnectionData{State: StateConnecting, Reason: ReasonTokenRefresh}
			stateChanged = prevState != StateConnecting
		} else {
			// connected/connecting keeps the current token without reconnect.
			h.helloTokenKept++
		}
	}
	for _, name := range p.Subscribe {
		c.subs[name] = true
	}
	c.authenticated = true
	state := h.connection.State
	snapshot := h.snapshotLocked()
	h.mu.Unlock()

	result, _ := json.Marshal(HelloResult{
		ProtocolVersion: ProtocolVersion,
		HubVersion:      h.cfg.hubVersion,
		UserID:          h.cfg.userID,
		ConnectionState: state,
	})
	c.enqueue(Response{ID: req.ID, Result: result})
	params, _ := json.Marshal(snapshot)
	c.enqueue(Event{Event: EventConnection, Params: params})
	if stateChanged {
		return params, true
	}
	return nil, true
}

// handleControl handles unauthenticated control frames (hub CLI status/stop).
// It returns true when the connection must be closed.
func (h *fakeHub) handleControl(c *fakeHubClient, req *Request) bool {
	fail := func(code, msg string) bool {
		c.writeAndClose(errorResponse(req.ID, code, msg, nil))
		return true
	}
	var p struct {
		Auth string `json:"auth"`
		Op   string `json:"op"`
	}
	if !IsJSONObject(req.Params) || json.Unmarshal(req.Params, &p) != nil || p.Auth == "" || p.Op == "" {
		return fail(ErrCodeInvalidParams, "invalid params")
	}
	if h.cfg.rateLimited {
		return fail(ErrCodeRateLimited, "rate limited")
	}
	if subtle.ConstantTimeCompare([]byte(p.Auth), []byte(h.cfg.hubToken)) != 1 {
		return fail(ErrCodeUnauthorized, "unauthorized")
	}
	switch p.Op {
	case ControlOpStatus:
		h.mu.Lock()
		status := map[string]any{
			"running":         true,
			"hubVersion":      h.cfg.hubVersion,
			"protocolVersion": ProtocolVersion,
			"connectionState": h.connection.State,
			"counters": map[string]int{
				"helloTokenKept": h.helloTokenKept,
				"tokenAdopted":   h.tokenAdopted,
			},
		}
		h.mu.Unlock()
		data, _ := json.Marshal(status)
		c.enqueue(Response{ID: req.ID, Result: data})
		return false
	case ControlOpShutdown:
		c.writeAndClose(Response{ID: req.ID, Result: json.RawMessage(`{"ok":true}`)})
		return true
	default:
		c.enqueue(errorResponse(req.ID, ErrCodeUnsupportedMethod, "unsupported method", nil))
		return false
	}
}

func (h *fakeHub) broadcastOthers(c *fakeHubClient, params json.RawMessage) {
	h.mu.Lock()
	clients := h.authenticatedClientsLocked()
	h.mu.Unlock()
	for _, cl := range clients {
		if cl != c {
			cl.enqueue(Event{Event: EventConnection, Params: params})
		}
	}
}

func (h *fakeHub) handleRequest(c *fakeHubClient, req *Request) {
	switch req.Method {
	case MethodPing:
		result, _ := json.Marshal(OKResult{OK: true})
		c.enqueue(Response{ID: req.ID, Result: result})
	case MethodSendPrivate, MethodSendMessageTo:
		if code := h.validateSend(req); code != "" {
			c.enqueue(errorResponse(req.ID, code, "invalid params", nil))
			return
		}
		h.mu.Lock()
		state := h.connection.State
		h.mu.Unlock()
		if state != StateConnected {
			c.enqueue(errorResponse(req.ID, ErrCodeBridgeUnavailable, "bridge unavailable", nil))
			return
		}
		result, _ := json.Marshal(OKResult{OK: true})
		c.enqueue(Response{ID: req.ID, Result: result})
	case MethodUpdateToken:
		h.handleUpdateToken(c, req)
	default:
		c.enqueue(errorResponse(req.ID, ErrCodeUnsupportedMethod, "unsupported method", nil))
	}
}

func (h *fakeHub) validateSend(req *Request) string {
	params := req.Params
	if len(params) == 0 {
		params = json.RawMessage(`{}`)
	}
	if !IsJSONObject(params) {
		return ErrCodeInvalidParams
	}
	var common struct {
		ObjectName string `json:"objectName"`
		Content    string `json:"content"`
	}
	if err := json.Unmarshal(params, &common); err != nil {
		return ErrCodeInvalidParams
	}
	if !IsSubscribableObjectName(common.ObjectName) || ValidateContent(common.Content) != nil {
		return ErrCodeInvalidParams
	}
	if req.Method == MethodSendPrivate {
		var p struct {
			ToUserID string `json:"toUserId"`
		}
		if err := json.Unmarshal(params, &p); err != nil {
			return ErrCodeInvalidParams
		}
		if n := runeLen(p.ToUserID); n < 1 || n > MaxToUserIDChars {
			return ErrCodeInvalidParams
		}
		return ""
	}
	var p struct {
		ConversationType int    `json:"conversationType"`
		TargetID         string `json:"targetId"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return ErrCodeInvalidParams
	}
	if p.ConversationType != 1 && p.ConversationType != 3 && p.ConversationType != 4 {
		return ErrCodeInvalidParams
	}
	if n := runeLen(p.TargetID); n < 1 || n > MaxTargetIDChars {
		return ErrCodeInvalidParams
	}
	return ""
}

func (h *fakeHub) handleUpdateToken(c *fakeHubClient, req *Request) {
	params := req.Params
	if len(params) == 0 {
		params = json.RawMessage(`{}`)
	}
	var p UpdateTokenParams
	if !IsJSONObject(params) || json.Unmarshal(params, &p) != nil || p.AppKey == "" || p.UserID == "" || p.Token == "" {
		c.enqueue(errorResponse(req.ID, ErrCodeInvalidParams, "invalid params", nil))
		return
	}
	h.mu.Lock()
	state := h.connection.State
	inProgress := h.tokenRefreshInProgress
	allowed := state == StateAuthFailed || state == StateDisconnected ||
		(state == StateConnecting && inProgress)
	if !allowed {
		h.mu.Unlock()
		c.enqueue(errorResponse(req.ID, ErrCodeInvalidParams, "updateToken not allowed in current state", nil))
		return
	}
	key, err := AccountKey(p.AppKey, p.UserID)
	if err != nil || key != h.cfg.accountKey {
		h.mu.Unlock()
		c.enqueue(errorResponse(req.ID, ErrCodeAccountMismatch, "account mismatch", nil))
		return
	}
	if state == StateConnecting && inProgress && p.Token == h.token {
		// Same-token retry while an attempt is already in progress: idempotent.
		h.mu.Unlock()
		result, _ := json.Marshal(UpdateTokenResult{OK: true, Changed: false, ConnectionState: StateConnecting})
		c.enqueue(Response{ID: req.ID, Result: result})
		return
	}
	changed := p.Token != h.token
	h.token = p.Token
	h.hasCurrentToken = true
	prevState := h.connection.State
	h.tokenRefreshInProgress = true
	h.updateTokenConnects++
	h.connection = ConnectionData{State: StateConnecting, Reason: ReasonTokenRefresh}
	snapshot := h.snapshotLocked()
	clients := h.authenticatedClientsLocked()
	h.mu.Unlock()

	result, _ := json.Marshal(UpdateTokenResult{OK: true, Changed: changed, ConnectionState: StateConnecting})
	c.enqueue(Response{ID: req.ID, Result: result})
	if prevState != StateConnecting {
		eventParams, _ := json.Marshal(snapshot)
		for _, cl := range clients {
			cl.enqueue(Event{Event: EventConnection, Params: eventParams})
		}
	}
}

func (h *fakeHub) snapshotLocked() ConnectionData {
	d := h.connection
	d.At = time.Now().UTC().Format(time.RFC3339Nano)
	if d.State == StateConnected {
		d.SelfUserID = h.cfg.userID
	} else {
		d.SelfUserID = ""
	}
	return d
}

func (h *fakeHub) authenticatedClientsLocked() []*fakeHubClient {
	out := make([]*fakeHubClient, 0, len(h.clients))
	for c := range h.clients {
		if c.authenticated {
			out = append(out, c)
		}
	}
	return out
}

func (h *fakeHub) setConnectionState(state, reason string, code int) {
	h.mu.Lock()
	h.connection = ConnectionData{State: state, Reason: reason, Code: code}
	if state != StateConnecting {
		h.tokenRefreshInProgress = false
	}
	snapshot := h.snapshotLocked()
	clients := h.authenticatedClientsLocked()
	h.mu.Unlock()
	params, _ := json.Marshal(snapshot)
	for _, c := range clients {
		c.enqueue(Event{Event: EventConnection, Params: params})
	}
}

func (h *fakeHub) emitMessage(objectName string, data MessageData) {
	h.mu.Lock()
	if !IsSubscribableObjectName(objectName) {
		h.dropped[objectName]++
		h.mu.Unlock()
		return
	}
	var recipients []*fakeHubClient
	for c := range h.clients {
		if !c.authenticated {
			continue
		}
		if c.subs[objectName] {
			recipients = append(recipients, c)
		} else {
			h.dropped[objectName]++
		}
	}
	h.mu.Unlock()
	if data.ObjectName == "" {
		data.ObjectName = objectName
	}
	params, _ := json.Marshal(data)
	for _, c := range recipients {
		c.enqueue(Event{Event: EventMessage, Params: params})
	}
}

func (h *fakeHub) tokenSnapshot() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.token
}

func (h *fakeHub) updateTokenConnectCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.updateTokenConnects
}

func (h *fakeHub) helloTokenKeptCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.helloTokenKept
}

func (h *fakeHub) tokenAdoptedCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.tokenAdopted
}

func (h *fakeHub) droppedCount(objectName string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.dropped[objectName]
}

type fakeHubClient struct {
	conn net.Conn
	out  chan any
	done chan struct{}

	writeMu   sync.Mutex
	stateMu   sync.Mutex
	closed    bool
	closeOnce sync.Once

	// Guarded by fakeHub.mu.
	authenticated bool
	subs          map[string]bool
}

func (c *fakeHubClient) writeLoop() {
	for {
		select {
		case <-c.done:
			return
		case v := <-c.out:
			if err := c.write(v); err != nil {
				c.close()
				return
			}
		}
	}
}

func (c *fakeHubClient) write(v any) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	c.stateMu.Lock()
	closed := c.closed
	c.stateMu.Unlock()
	if closed {
		return net.ErrClosed
	}
	_ = c.conn.SetWriteDeadline(time.Now().Add(2 * time.Second))
	return WriteFrame(c.conn, v)
}

func (c *fakeHubClient) enqueue(v any) {
	c.stateMu.Lock()
	closed := c.closed
	c.stateMu.Unlock()
	if closed {
		return
	}
	select {
	case c.out <- v:
	case <-c.done:
	}
}

func (c *fakeHubClient) writeAndClose(v any) {
	_ = c.write(v)
	c.close()
}

func (c *fakeHubClient) close() {
	c.closeOnce.Do(func() {
		c.stateMu.Lock()
		c.closed = true
		c.stateMu.Unlock()
		close(c.done)
		_ = c.conn.Close()
	})
}

func errorResponse(id int64, code, message string, data json.RawMessage) Response {
	return Response{ID: id, Error: &Error{Code: code, Message: message, Data: data}}
}

type fakeTestClient struct {
	t    *testing.T
	conn net.Conn
	r    *bufio.Reader
}

func (tc *fakeTestClient) send(v any) {
	tc.t.Helper()
	if err := WriteFrame(tc.conn, v); err != nil {
		tc.t.Fatalf("write frame: %v", err)
	}
}

func (tc *fakeTestClient) sendRaw(data []byte) error {
	_ = tc.conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	_, err := tc.conn.Write(data)
	return err
}

func (tc *fakeTestClient) readFrame() DecodedFrame {
	tc.t.Helper()
	_ = tc.conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	for {
		line, err := ReadFrame(tc.r)
		if err != nil {
			tc.t.Fatalf("read frame: %v", err)
		}
		frame, err := DecodeFrame(line)
		if err != nil {
			tc.t.Fatalf("decode frame %q: %v", line, err)
		}
		return frame
	}
}

func (tc *fakeTestClient) readResponse(id int64) Response {
	tc.t.Helper()
	frame := tc.readFrame()
	if frame.Kind != FrameResponse || frame.Response == nil || frame.Response.ID != id {
		tc.t.Fatalf("expected response id %d, got %+v", id, frame)
	}
	return *frame.Response
}

func (tc *fakeTestClient) readError(id int64, code string) Error {
	tc.t.Helper()
	resp := tc.readResponse(id)
	if resp.Error == nil {
		tc.t.Fatalf("expected error %q, got result %s", code, resp.Result)
	}
	if resp.Error.Code != code {
		tc.t.Fatalf("error code = %q, want %q (message=%q)", resp.Error.Code, code, resp.Error.Message)
	}
	return *resp.Error
}

func (tc *fakeTestClient) readEvent(event string) json.RawMessage {
	tc.t.Helper()
	frame := tc.readFrame()
	if frame.Kind != FrameEvent || frame.Event == nil || frame.Event.Event != event {
		tc.t.Fatalf("expected event %q, got %+v", event, frame)
	}
	return frame.Event.Params
}

func (tc *fakeTestClient) expectClosed() {
	tc.t.Helper()
	_ = tc.conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	line, err := ReadFrame(tc.r)
	if err == nil {
		tc.t.Fatalf("expected closed connection, got frame %s", line)
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		tc.t.Fatalf("connection stayed open (read timeout)")
	}
}

func (tc *fakeTestClient) ping(id int64) Response {
	tc.t.Helper()
	tc.send(Request{ID: id, Method: MethodPing, Params: json.RawMessage(`{}`)})
	resp := tc.readResponse(id)
	if resp.Error != nil {
		tc.t.Fatalf("ping error: %+v", resp.Error)
	}
	var result OKResult
	if err := json.Unmarshal(resp.Result, &result); err != nil || !result.OK {
		tc.t.Fatalf("ping result = %s (%v), want {\"ok\":true}", resp.Result, err)
	}
	return resp
}

func mustJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return data
}

func helloRequest(t *testing.T, id int64, p HelloParams) Request {
	t.Helper()
	return Request{ID: id, Method: MethodHello, Params: mustJSON(t, p)}
}

func parseConnection(t *testing.T, raw json.RawMessage) ConnectionData {
	t.Helper()
	var c ConnectionData
	if err := json.Unmarshal(raw, &c); err != nil {
		t.Fatalf("unmarshal connection event: %v (raw=%s)", err, raw)
	}
	switch c.State {
	case StateConnected, StateConnecting, StateDisconnected, StateAuthFailed:
	default:
		t.Fatalf("connection state = %q", c.State)
	}
	if c.At == "" {
		t.Fatalf("connection event missing at: %s", raw)
	}
	if _, err := time.Parse(time.RFC3339Nano, c.At); err != nil {
		t.Fatalf("connection at %q is not RFC3339: %v", c.At, err)
	}
	if c.State == StateConnected && c.SelfUserID == "" {
		t.Fatalf("connected event missing selfUserId: %s", raw)
	}
	if c.State != StateConnected && c.SelfUserID != "" {
		t.Fatalf("non-connected event must not carry selfUserId: %s", raw)
	}
	return c
}

func (h *fakeHub) defaultHello() HelloParams {
	h.mu.Lock()
	token := h.token
	h.mu.Unlock()
	return HelloParams{
		ProtocolVersion: ProtocolVersion,
		Client:          ClientInfo{Name: "xuangene", Version: "2.0.0", PID: 23456},
		AppKey:          h.cfg.appKey,
		UserID:          h.cfg.userID,
		Token:           token,
		Auth:            h.cfg.hubToken,
	}
}

func (h *fakeHub) authenticate(tc *fakeTestClient, subscribe ...string) HelloResult {
	tc.t.Helper()
	params := h.defaultHello()
	params.Subscribe = subscribe
	tc.send(helloRequest(tc.t, 1, params))
	resp := tc.readResponse(1)
	if resp.Error != nil {
		tc.t.Fatalf("hello failed: %+v", resp.Error)
	}
	var result HelloResult
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		tc.t.Fatalf("unmarshal hello result: %v", err)
	}
	h.mu.Lock()
	wantState := h.connection.State
	h.mu.Unlock()
	if result.ProtocolVersion != ProtocolVersion || result.HubVersion != h.cfg.hubVersion ||
		result.UserID != h.cfg.userID || result.ConnectionState != wantState {
		tc.t.Fatalf("hello result = %+v (want state %q)", result, wantState)
	}
	snap := parseConnection(tc.t, tc.readEvent(EventConnection))
	if snap.State != wantState {
		tc.t.Fatalf("connection snapshot state = %q, want %q", snap.State, wantState)
	}
	if wantState == StateConnected && snap.SelfUserID != h.cfg.userID {
		tc.t.Fatalf("connection snapshot selfUserId = %q", snap.SelfUserID)
	}
	return result
}

func TestFakeHubHelloResultThenConnectionSnapshot(t *testing.T) {
	hub := newFakeHub(t, defaultFakeHubConfig())
	tc := hub.connect()
	tc.send(helloRequest(t, 1, hub.defaultHello()))
	resp := tc.readResponse(1)
	if resp.Error != nil {
		t.Fatalf("hello error: %+v", resp.Error)
	}
	var result HelloResult
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		t.Fatalf("unmarshal hello result: %v", err)
	}
	if result.ProtocolVersion != 1 || result.HubVersion != "2.0.0" || result.UserID != "u_1001" || result.ConnectionState != StateConnecting {
		t.Fatalf("hello result = %+v", result)
	}
	snap := parseConnection(t, tc.readEvent(EventConnection))
	if snap.State != StateConnecting || snap.SelfUserID != "" {
		t.Fatalf("initial snapshot = %+v", snap)
	}
	hub.setConnectionState(StateConnected, ReasonStartup, 0)
	snap = parseConnection(t, tc.readEvent(EventConnection))
	if snap.State != StateConnected || snap.SelfUserID != "u_1001" || snap.Reason != ReasonStartup {
		t.Fatalf("connected snapshot = %+v", snap)
	}
	tc.ping(2)
}

func TestFakeHubAdoptsFirstTokenWhenHubHasNone(t *testing.T) {
	cfg := defaultFakeHubConfig()
	cfg.hasCurrentToken = false
	cfg.currentToken = ""
	hub := newFakeHub(t, cfg)

	first := hub.connect()
	p := hub.defaultHello()
	p.Token = "rc-token-A"
	first.send(helloRequest(t, 1, p))
	if resp := first.readResponse(1); resp.Error != nil {
		t.Fatalf("first hello failed: %+v", resp.Error)
	}
	_ = first.readEvent(EventConnection)
	if got := hub.tokenSnapshot(); got != "rc-token-A" {
		t.Fatalf("adopted token = %q, want rc-token-A", got)
	}

	second := hub.connect()
	hub.authenticate(second) // uses current adopted token

	// A later client with a different token while connecting is accepted but
	// the current token is kept (no reconnect).
	third := hub.connect()
	other := hub.defaultHello()
	other.Token = "rc-token-B"
	third.send(helloRequest(t, 1, other))
	resp := third.readResponse(1)
	if resp.Error != nil {
		t.Fatalf("different-token hello while connecting error: %+v", resp.Error)
	}
	var result HelloResult
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		t.Fatalf("unmarshal hello result: %v", err)
	}
	if result.ConnectionState != StateConnecting {
		t.Fatalf("hello result state = %q", result.ConnectionState)
	}
	_ = parseConnection(t, third.readEvent(EventConnection))
	if got := hub.tokenSnapshot(); got != "rc-token-A" {
		t.Fatalf("token after kept hello = %q, want rc-token-A", got)
	}
	if hub.helloTokenKeptCount() != 1 || hub.tokenAdoptedCount() != 0 {
		t.Fatalf("counters kept=%d adopted=%d", hub.helloTokenKeptCount(), hub.tokenAdoptedCount())
	}
}

func TestFakeHubRejectsNegativeHelloAndBadFrames(t *testing.T) {
	cases := []struct {
		name     string
		cfg      func(*fakeHubConfig)
		mutate   func(*HelloParams)
		wantCode string
		wantPV   int64
	}{
		{"unauthorized", nil, func(p *HelloParams) { p.Auth = "wrong-secret" }, ErrCodeUnauthorized, 0},
		{"account mismatch", nil, func(p *HelloParams) { p.UserID = "u_9999" }, ErrCodeAccountMismatch, 0},
		{"missing token field", nil, func(p *HelloParams) { p.Token = "" }, ErrCodeInvalidParams, 0},
		{"protocol mismatch", nil, func(p *HelloParams) { p.ProtocolVersion = 2 }, ErrCodeProtocolMismatch, 2},
		{"protocol version zero", nil, func(p *HelloParams) { p.ProtocolVersion = 0 }, ErrCodeProtocolMismatch, 0},
		{"unknown subscribe item", nil, func(p *HelloParams) { p.Subscribe = []string{"bogus_type"} }, ErrCodeInvalidParams, 0},
		{"empty subscribe item", nil, func(p *HelloParams) { p.Subscribe = []string{""} }, ErrCodeInvalidParams, 0},
		{"missing client name", nil, func(p *HelloParams) { p.Client.Name = "" }, ErrCodeInvalidParams, 0},
		{"hub busy", func(c *fakeHubConfig) { c.draining = true }, nil, ErrCodeHubBusy, 0},
		{"rate limited", func(c *fakeHubConfig) { c.rateLimited = true }, nil, ErrCodeRateLimited, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := defaultFakeHubConfig()
			if tc.cfg != nil {
				tc.cfg(&cfg)
			}
			hub := newFakeHub(t, cfg)
			client := hub.connect()
			p := hub.defaultHello()
			if tc.mutate != nil {
				tc.mutate(&p)
			}
			client.send(helloRequest(t, 1, p))
			errObj := client.readError(1, tc.wantCode)
			if tc.wantCode == ErrCodeProtocolMismatch {
				var data ProtocolMismatchData
				if err := json.Unmarshal(errObj.Data, &data); err != nil {
					t.Fatalf("unmarshal protocol mismatch data: %v", err)
				}
				if data.ProtocolVersion != tc.wantPV || data.HubVersion != "2.0.0" || data.SupportedProtocolVersion != 1 {
					t.Fatalf("protocol mismatch data = %+v (want protocolVersion=%d)", data, tc.wantPV)
				}
			}
			client.expectClosed()
		})
	}

	t.Run("protocol version non-integer", func(t *testing.T) {
		hub := newFakeHub(t, defaultFakeHubConfig())
		client := hub.connect()
		p := hub.defaultHello()
		raw := mustJSON(t, p)
		// Replace the integer protocolVersion with a string.
		raw = bytes.Replace(raw, []byte(`"protocolVersion":1`), []byte(`"protocolVersion":"1"`), 1)
		client.send(Request{ID: 1, Method: MethodHello, Params: raw})
		client.readError(1, ErrCodeInvalidParams)
		client.expectClosed()
	})

	t.Run("auth_required", func(t *testing.T) {
		hub := newFakeHub(t, defaultFakeHubConfig())
		client := hub.connect()
		client.send(Request{ID: 1, Method: MethodPing, Params: json.RawMessage(`{}`)})
		client.readError(1, ErrCodeAuthRequired)
		client.expectClosed()
	})

	t.Run("invalid id zero closes handshake", func(t *testing.T) {
		hub := newFakeHub(t, defaultFakeHubConfig())
		client := hub.connect()
		client.send(helloRequest(t, 0, hub.defaultHello()))
		client.readError(0, ErrCodeInvalidParams)
		client.expectClosed()
	})

	t.Run("malformed json", func(t *testing.T) {
		hub := newFakeHub(t, defaultFakeHubConfig())
		client := hub.connect()
		if err := client.sendRaw([]byte("{not-json}\n")); err != nil {
			t.Fatalf("send raw: %v", err)
		}
		client.readError(0, ErrCodeInvalidParams)
		client.expectClosed()
	})

	t.Run("non-object frame", func(t *testing.T) {
		hub := newFakeHub(t, defaultFakeHubConfig())
		client := hub.connect()
		if err := client.sendRaw([]byte("[1,2,3]\n")); err != nil {
			t.Fatalf("send raw: %v", err)
		}
		client.readError(0, ErrCodeInvalidParams)
		client.expectClosed()
	})

	t.Run("frame too large", func(t *testing.T) {
		hub := newFakeHub(t, defaultFakeHubConfig())
		client := hub.connect()
		payload := append(bytes.Repeat([]byte("a"), MaxFrameBytes+1), '\n')
		go func() {
			_ = client.sendRaw(payload)
		}()
		client.readError(0, ErrCodeFrameTooLarge)
		client.expectClosed()
	})

	t.Run("duplicate hello", func(t *testing.T) {
		hub := newFakeHub(t, defaultFakeHubConfig())
		client := hub.connect()
		hub.authenticate(client)
		client.send(helloRequest(t, 2, hub.defaultHello()))
		client.readError(2, ErrCodeDuplicateHello)
		client.expectClosed()
	})

	t.Run("hello tolerates unknown fields", func(t *testing.T) {
		hub := newFakeHub(t, defaultFakeHubConfig())
		client := hub.connect()
		raw := mustJSON(t, hub.defaultHello())
		raw = append(raw[:len(raw)-1], []byte(`,"futureField":true}`)...)
		client.send(Request{ID: 1, Method: MethodHello, Params: raw})
		if resp := client.readResponse(1); resp.Error != nil {
			t.Fatalf("hello with extra field failed: %+v", resp.Error)
		}
		_ = client.readEvent(EventConnection)
	})
}

func TestFakeHubRPCValidationAndUnknownMethod(t *testing.T) {
	hub := newFakeHub(t, connectedFakeHubConfig())
	tc := hub.connect()
	hub.authenticate(tc)

	// Unknown method keeps the connection open.
	tc.send(Request{ID: 2, Method: "bogus", Params: json.RawMessage(`{}`)})
	tc.readError(2, ErrCodeUnsupportedMethod)
	tc.ping(3)

	// Invalid id is invalid_params without closing an authenticated RPC.
	tc.send(Request{ID: 0, Method: MethodPing, Params: json.RawMessage(`{}`)})
	tc.readError(0, ErrCodeInvalidParams)
	tc.ping(4)

	// Non-object/typed-invalid params are invalid_params without closing.
	tc.send(Request{ID: 5, Method: MethodPing, Params: json.RawMessage(`[]`)})
	tc.readError(0, ErrCodeInvalidParams)
	tc.ping(6)

	tc.send(Request{ID: 7, Method: MethodSendPrivate, Params: json.RawMessage(`{"toUserId":"u_2002","objectName":"xuangene_team","content":"{}"}`)})
	if resp := tc.readResponse(7); resp.Error != nil {
		t.Fatalf("sendPrivate error: %+v", resp.Error)
	}
	for _, bad := range []struct {
		method string
		params string
	}{
		{MethodSendPrivate, `{"toUserId":"u_2002","objectName":"xg_team","content":"{}"}`},
		{MethodSendPrivate, `{"toUserId":"u_2002","objectName":"RC:TxtMsg","content":"\"x\""}`},
		{MethodSendPrivate, `{"toUserId":"u_2002","objectName":"RC:TxtMsg","content":"[]"}`},
		{MethodSendPrivate, `{"toUserId":"","objectName":"RC:TxtMsg","content":"{}"}`},
		{MethodSendMessageTo, `{"conversationType":2,"targetId":"u_2002","objectName":"RC:TxtMsg","content":"{}"}`},
		{MethodSendMessageTo, `{"conversationType":3,"targetId":"","objectName":"card_message","content":"{}"}`},
	} {
		tc.send(Request{ID: 8, Method: bad.method, Params: json.RawMessage(bad.params)})
		tc.readError(8, ErrCodeInvalidParams)
	}
	oversize := strings.Repeat("a", MaxContentBytes+1)
	tc.send(Request{ID: 9, Method: MethodSendPrivate, Params: mustJSON(t, map[string]any{
		"toUserId": "u_2002", "objectName": ObjectNameText, "content": `{"p":"` + oversize + `"}`,
	})})
	tc.readError(9, ErrCodeInvalidParams)
	tc.send(Request{ID: 10, Method: MethodSendMessageTo, Params: json.RawMessage(`{"conversationType":3,"targetId":"g1","objectName":"card_message","content":"{}"}`)})
	if resp := tc.readResponse(10); resp.Error != nil {
		t.Fatalf("sendMessageTo error: %+v", resp.Error)
	}
	tc.ping(11)

	// Send while the bridge is not connected is bridge_unavailable.
	hub.setConnectionState(StateDisconnected, ReasonBridgeExit, 0)
	conn := parseConnection(t, tc.readEvent(EventConnection))
	if conn.State != StateDisconnected || conn.Reason != ReasonBridgeExit {
		t.Fatalf("disconnected event = %+v", conn)
	}
	tc.send(Request{ID: 12, Method: MethodSendPrivate, Params: json.RawMessage(`{"toUserId":"u_2002","objectName":"RC:TxtMsg","content":"{}"}`)})
	tc.readError(12, ErrCodeBridgeUnavailable)
	tc.ping(13)
}

func TestFakeHubSubscriptionFanoutIsolation(t *testing.T) {
	hub := newFakeHub(t, connectedFakeHubConfig())
	xg := hub.connect()
	hub.authenticate(xg, ObjectNameTeam)
	bbSubs := append([]string{ObjectNameText}, agentsbbCustomObjectNames[:]...)
	bb := hub.connect()
	hub.authenticate(bb, bbSubs...)
	empty := hub.connect()
	hub.authenticate(empty) // empty subscribe = connection events only

	teamData := MessageData{
		FromUserID: "u_2002", ToUserID: "u_1001", TargetID: "u_1002", ConversationType: 1,
		Content: `{"kind":"team","v":1}`, MessageUID: "MU-team", ReceivedAt: "2026-12-22T12:00:02Z",
	}
	hub.emitMessage(ObjectNameTeam, teamData)
	var got MessageData
	if err := json.Unmarshal(xg.readEvent(EventMessage), &got); err != nil {
		t.Fatalf("unmarshal xuangene message: %v", err)
	}
	if got.ObjectName != ObjectNameTeam || got.MessageUID != "MU-team" || got.Content != teamData.Content ||
		got.ToUserID != "u_1001" || got.ReceivedAt != teamData.ReceivedAt {
		t.Fatalf("xuangene message = %+v", got)
	}

	textData := MessageData{
		FromUserID: "u_2002", TargetID: "u_1001", ConversationType: 1,
		Content: `{"content":"hi"}`, MessageUID: "MU-text", ReceivedAt: "2026-12-22T12:00:03Z",
	}
	hub.emitMessage(ObjectNameText, textData)
	// bb receives the RC:TxtMsg first; a leaked xuangene_team event would have
	// been queued ahead of it.
	var bbGot MessageData
	if err := json.Unmarshal(bb.readEvent(EventMessage), &bbGot); err != nil {
		t.Fatalf("unmarshal agentsbb message: %v", err)
	}
	if bbGot.ObjectName != ObjectNameText || bbGot.MessageUID != "MU-text" {
		t.Fatalf("agentsbb message = %+v", bbGot)
	}
	// No extra message events are queued for any client.
	xg.ping(10)
	bb.ping(11)
	empty.ping(12)
	if hub.droppedCount(ObjectNameTeam) < 1 {
		t.Fatalf("xuangene_team drops = %d, want >= 1", hub.droppedCount(ObjectNameTeam))
	}

	hub.emitMessage("xg_team", MessageData{Content: `{}`, ReceivedAt: "2026-12-22T12:00:04Z"})
	if got := hub.droppedCount("xg_team"); got != 1 {
		t.Fatalf("unregistered drop count = %d, want 1", got)
	}
	xg.ping(20)

	hub.setConnectionState(StateDisconnected, ReasonBridgeExit, 0)
	for i, tc := range []*fakeTestClient{xg, bb, empty} {
		conn := parseConnection(t, tc.readEvent(EventConnection))
		if conn.State != StateDisconnected || conn.Reason != ReasonBridgeExit || conn.SelfUserID != "" {
			t.Fatalf("client %d connection event = %+v", i, conn)
		}
	}
}

func TestFakeHubMessageContentBytesPreserved(t *testing.T) {
	hub := newFakeHub(t, connectedFakeHubConfig())
	tc := hub.connect()
	hub.authenticate(tc, ObjectNameTeam)

	content := `{"kind":"team","v":1,"targetDaemonId":"daemon-1","workspaceId":"ws-1","runId":"run-1","targetAgentId":"agent-1","messageId":"msg-1","sentAt":"2026-12-22T12:00:00Z","note":"你好 😀 \"quoted\" \\ path"}`
	hub.emitMessage(ObjectNameTeam, MessageData{
		FromUserID: "u_2002", TargetID: "u_1001", ConversationType: 1,
		Content: content, MessageUID: "MU-1", ReceivedAt: "2026-12-22T12:00:01.123Z",
	})
	var got MessageData
	if err := json.Unmarshal(tc.readEvent(EventMessage), &got); err != nil {
		t.Fatalf("unmarshal message: %v", err)
	}
	if got.Content != content {
		t.Fatalf("content changed:\n got %q\nwant %q", got.Content, content)
	}
	env, err := ParseTeamEnvelopeContent(got.Content)
	if err != nil {
		t.Fatalf("ParseTeamEnvelopeContent: %v", err)
	}
	if !env.TargetsDaemon("daemon-1") || env.MessageID != "msg-1" {
		t.Fatalf("envelope = %+v", env)
	}
}

func updateTokenRequest(t *testing.T, id int64, appKey, userID, token string) Request {
	t.Helper()
	return Request{
		ID:     id,
		Method: MethodUpdateToken,
		Params: mustJSON(t, UpdateTokenParams{AppKey: appKey, UserID: userID, Token: token}),
	}
}

func TestFakeHubUpdateTokenRules(t *testing.T) {
	hub := newFakeHub(t, connectedFakeHubConfig())
	tc := hub.connect()
	hub.authenticate(tc)

	// Connected state: updateToken is rejected without closing.
	tc.send(updateTokenRequest(t, 2, "test-appkey", "u_1001", "rc-token-B"))
	tc.readError(2, ErrCodeInvalidParams)
	tc.ping(3)
	if hub.updateTokenConnectCount() != 0 || hub.tokenSnapshot() != "rc-token-A" {
		t.Fatalf("connected updateToken changed hub state")
	}

	// auth_failed opens the updateToken window.
	hub.setConnectionState(StateAuthFailed, ReasonAuthFailed, 20005)
	conn := parseConnection(t, tc.readEvent(EventConnection))
	if conn.State != StateAuthFailed || conn.Reason != ReasonAuthFailed || conn.Code != 20005 || conn.SelfUserID != "" {
		t.Fatalf("auth_failed connection event = %+v", conn)
	}

	// Empty token and mismatched account are rejected without changing state.
	tc.send(updateTokenRequest(t, 4, "test-appkey", "u_1001", ""))
	tc.readError(4, ErrCodeInvalidParams)
	tc.send(updateTokenRequest(t, 5, "test-appkey", "u_9999", "rc-token-B"))
	tc.readError(5, ErrCodeAccountMismatch)
	if hub.updateTokenConnectCount() != 0 || hub.tokenSnapshot() != "rc-token-A" {
		t.Fatalf("rejected updateToken changed hub state")
	}

	// New token: ok/changed=true/connecting, broadcast connecting snapshot,
	// token updated, one connect attempt.
	tc.send(updateTokenRequest(t, 6, "test-appkey", "u_1001", "rc-token-B"))
	resp := tc.readResponse(6)
	if resp.Error != nil {
		t.Fatalf("updateToken new token error: %+v", resp.Error)
	}
	var result UpdateTokenResult
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		t.Fatalf("unmarshal updateToken result: %v", err)
	}
	if !result.OK || !result.Changed || result.ConnectionState != StateConnecting {
		t.Fatalf("updateToken new-token result = %+v", result)
	}
	conn = parseConnection(t, tc.readEvent(EventConnection))
	if conn.State != StateConnecting || conn.SelfUserID != "" {
		t.Fatalf("connecting event after updateToken = %+v", conn)
	}
	if hub.tokenSnapshot() != "rc-token-B" || hub.updateTokenConnectCount() != 1 {
		t.Fatalf("hub token=%q connects=%d", hub.tokenSnapshot(), hub.updateTokenConnectCount())
	}

	// Same token while the refresh-triggered connect is in progress: idempotent,
	// changed=false/connecting, no extra connect attempt and no new event.
	tc.send(updateTokenRequest(t, 7, "test-appkey", "u_1001", "rc-token-B"))
	resp = tc.readResponse(7)
	if resp.Error != nil {
		t.Fatalf("idempotent updateToken error: %+v", resp.Error)
	}
	result = UpdateTokenResult{}
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		t.Fatalf("unmarshal result: %v", err)
	}
	if !result.OK || result.Changed || result.ConnectionState != StateConnecting {
		t.Fatalf("idempotent updateToken result = %+v", result)
	}
	if hub.updateTokenConnectCount() != 1 {
		t.Fatalf("idempotent updateToken initiated another connect: %d", hub.updateTokenConnectCount())
	}
	tc.ping(8)

	// New token again while connecting: last one wins, one new connect attempt.
	tc.send(updateTokenRequest(t, 9, "test-appkey", "u_1001", "rc-token-C"))
	resp = tc.readResponse(9)
	if resp.Error != nil {
		t.Fatalf("concurrent updateToken error: %+v", resp.Error)
	}
	result = UpdateTokenResult{}
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		t.Fatalf("unmarshal result: %v", err)
	}
	if !result.OK || !result.Changed || result.ConnectionState != StateConnecting {
		t.Fatalf("concurrent updateToken result = %+v", result)
	}
	if hub.tokenSnapshot() != "rc-token-C" || hub.updateTokenConnectCount() != 2 {
		t.Fatalf("hub token=%q connects=%d", hub.tokenSnapshot(), hub.updateTokenConnectCount())
	}
	tc.ping(10)

	// Connect succeeds; updateToken is rejected again while connected.
	hub.setConnectionState(StateConnected, ReasonTokenRefresh, 0)
	conn = parseConnection(t, tc.readEvent(EventConnection))
	if conn.State != StateConnected || conn.SelfUserID != "u_1001" {
		t.Fatalf("connected event = %+v", conn)
	}
	tc.send(updateTokenRequest(t, 11, "test-appkey", "u_1001", "rc-token-D"))
	tc.readError(11, ErrCodeInvalidParams)
	tc.ping(12)
}

func TestFakeHubUpdateTokenSameTokenRetryFromAuthFailedAndDisconnected(t *testing.T) {
	cfg := connectedFakeHubConfig()
	cfg.initialState = StateAuthFailed
	cfg.initialReason = ReasonAuthFailed
	cfg.initialCode = 20005
	hub := newFakeHub(t, cfg)
	tc := hub.connect()
	hub.authenticate(tc)

	// Same token after auth_failed initiates a controlled retry (changed=false,
	// connecting) and broadcasts the connecting state.
	tc.send(updateTokenRequest(t, 2, "test-appkey", "u_1001", "rc-token-A"))
	resp := tc.readResponse(2)
	if resp.Error != nil {
		t.Fatalf("same-token retry error: %+v", resp.Error)
	}
	var result UpdateTokenResult
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		t.Fatalf("unmarshal result: %v", err)
	}
	if !result.OK || result.Changed || result.ConnectionState != StateConnecting {
		t.Fatalf("same-token retry result = %+v", result)
	}
	conn := parseConnection(t, tc.readEvent(EventConnection))
	if conn.State != StateConnecting {
		t.Fatalf("connecting event = %+v", conn)
	}
	if hub.updateTokenConnectCount() != 1 || hub.tokenSnapshot() != "rc-token-A" {
		t.Fatalf("connects=%d token=%q", hub.updateTokenConnectCount(), hub.tokenSnapshot())
	}

	// Retry failed again (auth_failed) then disconnected also allows same-token
	// retry; each accepted call initiates one new connect attempt.
	hub.setConnectionState(StateAuthFailed, ReasonAuthFailed, 20005)
	_ = parseConnection(t, tc.readEvent(EventConnection))
	hub.setConnectionState(StateDisconnected, ReasonBridgeExit, 0)
	conn = parseConnection(t, tc.readEvent(EventConnection))
	if conn.State != StateDisconnected {
		t.Fatalf("disconnected event = %+v", conn)
	}
	tc.send(updateTokenRequest(t, 3, "test-appkey", "u_1001", "rc-token-A"))
	resp = tc.readResponse(3)
	if resp.Error != nil {
		t.Fatalf("disconnected updateToken error: %+v", resp.Error)
	}
	result = UpdateTokenResult{}
	_ = json.Unmarshal(resp.Result, &result)
	if !result.OK || result.Changed || result.ConnectionState != StateConnecting {
		t.Fatalf("disconnected updateToken result = %+v", result)
	}
	_ = parseConnection(t, tc.readEvent(EventConnection))
	if hub.updateTokenConnectCount() != 2 {
		t.Fatalf("connect count = %d, want 2", hub.updateTokenConnectCount())
	}
}

func TestFakeHubHelloTokenStateGating(t *testing.T) {
	cases := []struct {
		state       string
		wantState   string
		wantToken   string
		wantKept    int
		wantAdopted int
		expectEvent bool
	}{
		{StateConnected, StateConnected, "rc-token-A", 1, 0, true},
		{StateConnecting, StateConnecting, "rc-token-A", 1, 0, true},
		{StateAuthFailed, StateConnecting, "rc-token-B", 0, 1, true},
		{StateDisconnected, StateConnecting, "rc-token-B", 0, 1, true},
	}
	for _, tc := range cases {
		t.Run(tc.state, func(t *testing.T) {
			cfg := defaultFakeHubConfig()
			cfg.initialState = tc.state
			hub := newFakeHub(t, cfg)
			first := hub.connect()
			hub.authenticate(first)

			second := hub.connect()
			p := hub.defaultHello()
			p.Token = "rc-token-B"
			second.send(helloRequest(t, 2, p))
			resp := second.readResponse(2)
			if resp.Error != nil {
				t.Fatalf("hello with different token in %s: %+v", tc.state, resp.Error)
			}
			var result HelloResult
			if err := json.Unmarshal(resp.Result, &result); err != nil {
				t.Fatalf("unmarshal hello result: %v", err)
			}
			if result.ConnectionState != tc.wantState {
				t.Fatalf("hello connectionState = %q, want %q", result.ConnectionState, tc.wantState)
			}
			snap := parseConnection(t, second.readEvent(EventConnection))
			if snap.State != tc.wantState {
				t.Fatalf("hello snapshot state = %q, want %q", snap.State, tc.wantState)
			}
			if tc.wantAdopted == 1 && snap.Reason != ReasonTokenRefresh {
				t.Fatalf("adopted token snapshot reason = %q, want %q", snap.Reason, ReasonTokenRefresh)
			}
			if got := hub.tokenSnapshot(); got != tc.wantToken {
				t.Fatalf("hub token = %q, want %q", got, tc.wantToken)
			}
			if hub.helloTokenKeptCount() != tc.wantKept || hub.tokenAdoptedCount() != tc.wantAdopted {
				t.Fatalf("counters kept=%d adopted=%d, want %d/%d",
					hub.helloTokenKeptCount(), hub.tokenAdoptedCount(), tc.wantKept, tc.wantAdopted)
			}
			if tc.state == StateAuthFailed || tc.state == StateDisconnected {
				// State changed back to connecting: existing clients get a broadcast.
				broadcast := parseConnection(t, first.readEvent(EventConnection))
				if broadcast.State != StateConnecting || broadcast.Reason != ReasonTokenRefresh {
					t.Fatalf("existing client broadcast = %+v", broadcast)
				}
			}
		})
	}
}

func TestFakeHubControlChannel(t *testing.T) {
	hub := newFakeHub(t, defaultFakeHubConfig())
	tc := hub.connect()
	control := func(id int64, auth, op string) Request {
		return Request{ID: id, Method: MethodControl, Params: mustJSON(t, map[string]any{"auth": auth, "op": op})}
	}

	// Unknown op does not close; status can then be called on the same connection.
	tc.send(control(30, "hub-secret-fixture", "restart"))
	resp := tc.readResponse(30)
	if resp.Error == nil || resp.Error.Code != ErrCodeUnsupportedMethod {
		t.Fatalf("unknown control op response = %+v", resp)
	}
	tc.send(control(31, "hub-secret-fixture", "status"))
	resp = tc.readResponse(31)
	if resp.Error != nil {
		t.Fatalf("control status error: %+v", resp.Error)
	}
	var status struct {
		Running         bool           `json:"running"`
		ConnectionState string         `json:"connectionState"`
		Counters        map[string]int `json:"counters"`
	}
	if err := json.Unmarshal(resp.Result, &status); err != nil {
		t.Fatalf("unmarshal status: %v", err)
	}
	if !status.Running || status.ConnectionState != StateConnecting {
		t.Fatalf("status = %+v", status)
	}
	if _, ok := status.Counters["helloTokenKept"]; !ok {
		t.Fatalf("status counters missing helloTokenKept: %s", resp.Result)
	}
	if _, ok := status.Counters["tokenAdopted"]; !ok {
		t.Fatalf("status counters missing tokenAdopted: %s", resp.Result)
	}

	// Shutdown answers ok then closes.
	shutdown := hub.connect()
	shutdown.send(control(32, "hub-secret-fixture", "shutdown"))
	resp = shutdown.readResponse(32)
	if resp.Error != nil {
		t.Fatalf("shutdown error: %+v", resp.Error)
	}
	var ok OKResult
	if err := json.Unmarshal(resp.Result, &ok); err != nil || !ok.OK {
		t.Fatalf("shutdown result = %s (%v)", resp.Result, err)
	}
	shutdown.expectClosed()

	// Negative control cases: bad auth / missing auth / rate limited close the connection.
	neg := []struct {
		name     string
		cfg      func(*fakeHubConfig)
		params   json.RawMessage
		wantCode string
	}{
		{"bad auth", nil, mustJSON(t, map[string]any{"auth": "wrong-secret", "op": ControlOpStatus}), ErrCodeUnauthorized},
		{"missing auth", nil, mustJSON(t, map[string]any{"op": ControlOpStatus}), ErrCodeInvalidParams},
		{"rate limited", func(c *fakeHubConfig) { c.rateLimited = true }, mustJSON(t, map[string]any{"auth": "hub-secret-fixture", "op": ControlOpStatus}), ErrCodeRateLimited},
	}
	for _, nc := range neg {
		t.Run(nc.name, func(t *testing.T) {
			cfg := defaultFakeHubConfig()
			if nc.cfg != nil {
				nc.cfg(&cfg)
			}
			h := newFakeHub(t, cfg)
			c := h.connect()
			c.send(Request{ID: 33, Method: MethodControl, Params: nc.params})
			c.readError(33, nc.wantCode)
			c.expectClosed()
		})
	}

	// control on an authenticated connection: unsupported_method, stays open.
	authHub := newFakeHub(t, defaultFakeHubConfig())
	authClient := authHub.connect()
	authHub.authenticate(authClient)
	authClient.send(Request{ID: 34, Method: MethodControl, Params: mustJSON(t, map[string]any{"auth": "hub-secret-fixture", "op": ControlOpStatus})})
	authClient.readError(34, ErrCodeUnsupportedMethod)
	authClient.ping(35)
}
