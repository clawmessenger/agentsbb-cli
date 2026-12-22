package rchub

import (
	"bufio"
	"context"
	"crypto/subtle"
	"errors"
	"sort"
	"sync"
	"sync/atomic"
	"time"
)

// Credentials are the in-memory RongCloud credentials shared with the bridge.
// They are never persisted, logged or included in status/errors.
type Credentials struct {
	AppKey string
	UserID string
	Token  string
}

// BridgeEvent is a connection state change emitted by the bridge connection.
type BridgeEvent struct {
	State      string
	Reason     string
	Code       int
	HasCode    bool
	SelfUserID string
}

// BridgeMessage is one inbound message emitted by the bridge connection.
type BridgeMessage struct {
	ObjectName       string
	FromUserID       string
	ToUserID         string
	TargetID         string
	ConversationType int
	Content          string
	MessageUID       string
}

var (
	// ErrBridgeUnavailable is returned by a Bridge when the bridge process is
	// not running or not connected.
	ErrBridgeUnavailable = errors.New("rchub: bridge unavailable")
	// ErrBridgeTimeout is returned by a Bridge when an RPC did not complete in time.
	ErrBridgeTimeout = errors.New("rchub: bridge timeout")
)

// Bridge is the single shared bridge connection the hub drives. It is
// injected so the protocol engine stays pure logic and testable with a fake.
//
// Implementations must:
//   - serialize Connect calls and never keep two concurrent RongCloud
//     connections: Connect with a different token disconnects the existing
//     connection first;
//   - emit a connection event for every outcome (attempt failure, auth failure,
//     disconnect, reconnect, process exit);
//   - keep Events/Messages channels open for the hub's lifetime.
type Bridge interface {
	Connect(ctx context.Context, creds Credentials) error
	SendPrivate(ctx context.Context, toUserID, objectName, content string) error
	SendMessageTo(ctx context.Context, conversationType int, targetID, objectName, content string) error
	Events() <-chan BridgeEvent
	Messages() <-chan BridgeMessage
}

// Config configures a Hub. Zero values pick protocol defaults.
type Config struct {
	AccountKey       string
	HubToken         string
	HubVersion       string
	Endpoint         string
	Executable       string
	PID              int
	UserID           string
	StartedAt        time.Time
	Now              func() time.Time
	Logf             func(format string, args ...any)
	OnShutdown       func()
	HandshakeTimeout time.Duration
	RPCTimeout       time.Duration
	WriteTimeout     time.Duration
}

// counters are all monotonic since hub start.
//   - eventsDispatched: events (message + connection, including hello
//     snapshots/broadcasts) successfully queued to a client.
//   - eventsDroppedUnsubscribed: message events dropped because no
//     authenticated client subscribed to the objectName (or type is unknown).
//   - eventsDroppedSlow: events (or responses) dropped for slow clients; a
//     slow client is closed after best-effort slow_client.
//   - helloTokenKept/tokenAdopted: only the "existing token differs from
//     hello token" gating branches; first adoption increments neither.
type counters struct {
	eventsDispatched          atomic.Int64
	eventsDroppedUnsubscribed atomic.Int64
	eventsDroppedSlow         atomic.Int64
	rpcTotal                  atomic.Int64
	rpcErrors                 atomic.Int64
	bridgeRestarts            atomic.Int64
	authFailures              atomic.Int64
	helloTokenKept            atomic.Int64
	tokenAdopted              atomic.Int64
}

type bridgeOp struct {
	ctx       context.Context
	fn        func(context.Context) error
	done      chan error
	gen       int64
	isConnect bool
}

// Hub is the protocol engine + connection state machine for one accountKey.
type Hub struct {
	cfg    Config
	bridge Bridge

	mu                     sync.Mutex
	conns                  map[*clientConn]struct{}
	state                  string
	stateReason            string
	stateCode              int
	hasStateCode           bool
	stateAt                time.Time
	selfUserID             string
	hasToken               bool
	currentToken           string
	currentAppKey          string
	currentUserID          string
	tokenRefreshInProgress bool
	attemptToken           string
	attemptActive          bool
	draining               bool

	authMu           sync.Mutex
	authFailTimes    []time.Time
	authBlockedUntil time.Time

	counters counters

	bridgeOps  chan bridgeOp
	connectGen atomic.Int64

	done         chan struct{}
	closeOnce    sync.Once
	shutdownOnce sync.Once
}

// New creates a Hub and starts its bridge consumers/actor goroutines.
func New(cfg Config, bridge Bridge) *Hub {
	if cfg.HubVersion == "" {
		cfg.HubVersion = DefaultHubVersion
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.StartedAt.IsZero() {
		cfg.StartedAt = cfg.Now()
	}
	if cfg.HandshakeTimeout <= 0 {
		cfg.HandshakeTimeout = HandshakeTimeout
	}
	if cfg.RPCTimeout <= 0 {
		cfg.RPCTimeout = RPCTimeout
	}
	if cfg.WriteTimeout <= 0 {
		cfg.WriteTimeout = 5 * time.Second
	}
	if cfg.Logf == nil {
		cfg.Logf = func(string, ...any) {}
	}
	h := &Hub{
		cfg:       cfg,
		bridge:    bridge,
		conns:     make(map[*clientConn]struct{}),
		state:     StateConnecting,
		stateAt:   cfg.StartedAt,
		bridgeOps: make(chan bridgeOp, 64),
		done:      make(chan struct{}),
	}
	h.stateReason = ReasonStartup
	go h.bridgeActor()
	if bridge != nil {
		go h.consumeBridgeEvents()
		go h.consumeBridgeMessages()
	}
	return h
}

// Close stops hub goroutines and closes all open connections.
func (h *Hub) Close() {
	h.closeOnce.Do(func() {
		close(h.done)
		h.mu.Lock()
		conns := make([]*clientConn, 0, len(h.conns))
		for c := range h.conns {
			conns = append(conns, c)
		}
		h.mu.Unlock()
		for _, c := range conns {
			c.closeSilently()
		}
	})
}

// NoteBridgeRestart records one bridge process restart for status counters.
// It is called by the bridge supervisor (S2b) when it respawns the bridge.
func (h *Hub) NoteBridgeRestart() {
	h.counters.bridgeRestarts.Add(1)
}

func (h *Hub) logf(format string, args ...any) {
	h.cfg.Logf(format, args...)
}

// maskUserID keeps at most the last 4 characters of a user id for logs.
func maskUserID(userID string) string {
	runes := []rune(userID)
	if len(runes) <= 4 {
		return "****"
	}
	return "****" + string(runes[len(runes)-4:])
}

func (h *Hub) authBlocked() bool {
	now := h.cfg.Now()
	h.authMu.Lock()
	defer h.authMu.Unlock()
	if h.authBlockedUntil.IsZero() {
		return false
	}
	if now.Before(h.authBlockedUntil) {
		return true
	}
	h.authBlockedUntil = time.Time{}
	h.authFailTimes = nil
	return false
}

func (h *Hub) recordAuthFailure() {
	now := h.cfg.Now()
	h.counters.authFailures.Add(1)
	h.authMu.Lock()
	defer h.authMu.Unlock()
	if !h.authBlockedUntil.IsZero() && now.Before(h.authBlockedUntil) {
		return
	}
	cutoff := now.Add(-AuthFailureWindow)
	kept := h.authFailTimes[:0]
	for _, t := range h.authFailTimes {
		if t.After(cutoff) {
			kept = append(kept, t)
		}
	}
	kept = append(kept, now)
	if len(kept) >= AuthFailureMax {
		h.authBlockedUntil = now.Add(AuthBlockDuration)
		h.authFailTimes = nil
		h.logf("auth failure rate limit triggered")
		return
	}
	h.authFailTimes = kept
}

func (h *Hub) clearAuthFailures() {
	h.authMu.Lock()
	h.authFailTimes = nil
	h.authBlockedUntil = time.Time{}
	h.authMu.Unlock()
}

// Drain sets the hub into draining state (new hellos are rejected hub_busy).
func (h *Hub) Drain() {
	h.mu.Lock()
	h.draining = true
	h.mu.Unlock()
}

// Status returns the §8.3 status snapshot. It never contains credentials.
func (h *Hub) Status() Status {
	h.mu.Lock()
	defer h.mu.Unlock()
	clients := make([]ClientStatus, 0)
	for c := range h.conns {
		if !c.authenticated {
			continue
		}
		subs := make([]string, 0, len(c.subscriptions))
		subs = append(subs, c.subscriptions...)
		clients = append(clients, ClientStatus{
			Name:          c.name,
			Version:       c.version,
			PID:           c.pid,
			Subscriptions: subs,
		})
	}
	sort.Slice(clients, func(i, j int) bool {
		if clients[i].PID != clients[j].PID {
			return clients[i].PID < clients[j].PID
		}
		if clients[i].Name != clients[j].Name {
			return clients[i].Name < clients[j].Name
		}
		return clients[i].Version < clients[j].Version
	})
	userID := h.selfUserID
	if userID == "" {
		userID = h.currentUserID
	}
	if userID == "" {
		userID = h.cfg.UserID
	}
	return Status{
		Running:         true,
		PID:             h.cfg.PID,
		Endpoint:        h.cfg.Endpoint,
		Executable:      h.cfg.Executable,
		HubVersion:      h.cfg.HubVersion,
		ProtocolVersion: ProtocolVersion,
		UserID:          userID,
		ConnectionState: h.state,
		Clients:         clients,
		Counters: Counters{
			StartedAt:                 h.cfg.StartedAt.UTC().Format(time.RFC3339Nano),
			EventsDispatched:          h.counters.eventsDispatched.Load(),
			EventsDroppedUnsubscribed: h.counters.eventsDroppedUnsubscribed.Load(),
			EventsDroppedSlow:         h.counters.eventsDroppedSlow.Load(),
			RPCTotal:                  h.counters.rpcTotal.Load(),
			RPCErrors:                 h.counters.rpcErrors.Load(),
			BridgeRestarts:            h.counters.bridgeRestarts.Load(),
			AuthFailures:              h.counters.authFailures.Load(),
			HelloTokenKept:            h.counters.helloTokenKept.Load(),
			TokenAdopted:              h.counters.tokenAdopted.Load(),
		},
	}
}

// ServeConn serves one local IPC connection until it closes or the hub stops.
func (h *Hub) ServeConn(conn Conn) {
	c := newClientConn(h, conn)
	h.mu.Lock()
	h.conns[c] = struct{}{}
	h.mu.Unlock()
	go c.writeLoop()
	defer func() {
		c.closeSilently()
		h.mu.Lock()
		delete(h.conns, c)
		h.mu.Unlock()
	}()
	if d, ok := conn.(deadlineConn); ok {
		_ = d.SetReadDeadline(time.Now().Add(h.cfg.HandshakeTimeout))
	}
	br := bufio.NewReaderSize(conn, 32*1024)
	for {
		line, blank, oversized, err := ReadFrameLine(br, FrameMaxBytes)
		if err != nil {
			return
		}
		if oversized {
			h.closeWithError(c, nil, CodeFrameTooLarge)
			return
		}
		if blank {
			continue
		}
		if c.closed.Load() {
			return
		}
		frame, code := DecodeFrame(line)
		if code != "" {
			h.closeWithError(c, nil, code)
			return
		}
		h.dispatchFrame(c, frame)
		if c.closed.Load() {
			return
		}
	}
}

func (h *Hub) closeWithError(c *clientConn, id *int64, code string) {
	c.closeWithError(id, code)
}

func (h *Hub) closeWithErrorData(c *clientConn, id *int64, code string, data map[string]any) {
	// Only protocol_mismatch carries data; fall back to the generic close path
	// otherwise.
	if code != CodeProtocolMismatch || id == nil {
		c.closeWithError(id, code)
		return
	}
	c.closeOnce.Do(func() {
		if data2 := encodeError(id, code, data); len(data2) > 0 {
			select {
			case c.responses <- outFrame{data: data2}:
			default:
			}
		}
		c.closed.Store(true)
		close(c.closeSignal)
	})
}

func hasResponseShapeKeys(frame map[string]any) bool {
	if _, ok := frame["event"]; ok {
		return true
	}
	if _, ok := frame["result"]; ok {
		return true
	}
	if _, ok := frame["error"]; ok {
		return true
	}
	return false
}

func (h *Hub) rejectBadShape(c *clientConn, authenticated bool, id *int64) {
	if authenticated {
		h.respondError(c, id, CodeInvalidParams)
		return
	}
	h.closeWithError(c, id, CodeInvalidParams)
}

func (h *Hub) dispatchFrame(c *clientConn, frame map[string]any) {
	authenticated := c.authenticated
	if hasResponseShapeKeys(frame) {
		h.rejectBadShape(c, authenticated, nil)
		return
	}
	id, ok := positiveID(frame["id"])
	if !ok {
		h.rejectBadShape(c, authenticated, nil)
		return
	}
	method, ok := frame["method"].(string)
	if !ok || method == "" {
		h.rejectBadShape(c, authenticated, &id)
		return
	}
	if !c.reserveID(id) {
		// Duplicate in-flight id: invalid_params, never closes. Do not release
		// the original request's reservation.
		data := encodeError(&id, CodeInvalidParams, nil)
		if len(data) > 0 && !c.enqueueResponse(data, nil) {
			h.handleSlowClient(c)
		}
		return
	}

	if authenticated {
		switch method {
		case MethodHello:
			c.releaseID(id)
			h.closeWithError(c, &id, CodeDuplicateHello)
		case MethodControl:
			h.respondError(c, &id, CodeUnsupportedMethod)
		default:
			params, _, paramsOK := extractParams(frame)
			if !paramsOK {
				h.respondRPCError(c, &id, CodeInvalidParams)
				return
			}
			h.handleRPC(c, id, method, params)
		}
		return
	}

	switch method {
	case MethodHello:
		h.handleHello(c, id, frame)
	case MethodControl:
		h.handleControl(c, id, frame)
	default:
		c.releaseID(id)
		h.closeWithError(c, &id, CodeAuthRequired)
	}
}

func (h *Hub) respond(c *clientConn, id int64, result any) {
	c.releaseID(id)
	if c.closed.Load() {
		return
	}
	data := encodeResult(id, result)
	if !c.enqueueResponse(data, nil) {
		h.handleSlowClient(c)
	}
}

func (h *Hub) respondError(c *clientConn, id *int64, code string) {
	if id != nil {
		c.releaseID(*id)
	}
	if c.closed.Load() {
		return
	}
	var data []byte
	data = encodeError(id, code, nil)
	if !c.enqueueResponse(data, nil) {
		h.handleSlowClient(c)
	}
}

func (h *Hub) respondRPCError(c *clientConn, id *int64, code string) {
	h.counters.rpcErrors.Add(1)
	h.respondError(c, id, code)
}

func (h *Hub) handleSlowClient(c *clientConn) {
	h.counters.eventsDroppedSlow.Add(1)
	c.closeWithError(nil, CodeSlowClient)
}

// ---- hello ----

type helloParams struct {
	clientName    string
	clientVersion string
	clientPID     int64
	appKey        string
	userID        string
	token         string
	auth          string
	subscribe     []string // deduped, input order preserved
}

func parseHelloParams(params map[string]any) (helloParams, bool) {
	var hp helloParams
	client, ok := objectValue(params["client"])
	if !ok {
		return hp, false
	}
	name, ok1 := stringValue(client["name"])
	version, ok2 := stringValue(client["version"])
	pid, ok3 := intValue(client["pid"])
	if !ok1 || !ok2 || !ok3 ||
		runeCount(name) < 1 || runeCount(name) > ClientFieldMaxChars ||
		runeCount(version) < 1 || runeCount(version) > ClientFieldMaxChars ||
		pid < 1 {
		return hp, false
	}
	appKey, ok1 := stringValue(params["appKey"])
	userID, ok2 := stringValue(params["userId"])
	token, ok3 := stringValue(params["token"])
	auth, ok4 := stringValue(params["auth"])
	if !ok1 || !ok2 || !ok3 || !ok4 || appKey == "" || userID == "" || token == "" || auth == "" {
		return hp, false
	}
	var subscribe []string
	if raw, exists := params["subscribe"]; exists {
		arr, ok := raw.([]any)
		if !ok || len(arr) > SubscribeMaxItems {
			return hp, false
		}
		seen := make(map[string]bool, len(arr))
		for _, item := range arr {
			s, ok := stringValue(item)
			if !ok || runeCount(s) < 1 || runeCount(s) > SubscribeItemMaxChars {
				return hp, false
			}
			if !seen[s] {
				seen[s] = true
				subscribe = append(subscribe, s)
			}
		}
	}
	hp.clientName = name
	hp.clientVersion = version
	hp.clientPID = pid
	hp.appKey = appKey
	hp.userID = userID
	hp.token = token
	hp.auth = auth
	hp.subscribe = subscribe
	return hp, true
}

func (h *Hub) authenticatedClientsLocked() []*clientConn {
	clients := make([]*clientConn, 0, len(h.conns))
	for c := range h.conns {
		if c.authenticated {
			clients = append(clients, c)
		}
	}
	return clients
}

func (h *Hub) handleHello(c *clientConn, id int64, frame map[string]any) {
	defer c.releaseID(id)

	// Step 4: draining.
	h.mu.Lock()
	draining := h.draining
	h.mu.Unlock()
	if draining {
		h.closeWithError(c, &id, CodeHubBusy)
		return
	}
	// Step 5: auth failure rate limit.
	if h.authBlocked() {
		h.closeWithError(c, &id, CodeRateLimited)
		return
	}
	// Step 6: params + protocolVersion.
	params, _, ok := extractParams(frame)
	if !ok {
		h.closeWithError(c, &id, CodeInvalidParams)
		return
	}
	pv, ok := intValue(params["protocolVersion"])
	if !ok {
		h.closeWithError(c, &id, CodeInvalidParams)
		return
	}
	if pv != ProtocolVersion {
		h.closeWithErrorData(c, &id, CodeProtocolMismatch, map[string]any{
			"protocolVersion":          pv,
			"hubVersion":               h.cfg.HubVersion,
			"supportedProtocolVersion": ProtocolVersion,
		})
		return
	}
	// Step 7: remaining field shapes.
	hp, ok := parseHelloParams(params)
	if !ok {
		h.closeWithError(c, &id, CodeInvalidParams)
		return
	}
	// Step 8: account key.
	if AccountKey(hp.appKey, hp.userID) != h.cfg.AccountKey {
		h.recordAuthFailure()
		h.closeWithError(c, &id, CodeAccountMismatch)
		return
	}
	// Step 9: auth constant-time compare.
	if subtle.ConstantTimeCompare([]byte(hp.auth), []byte(h.cfg.HubToken)) != 1 {
		h.recordAuthFailure()
		h.closeWithError(c, &id, CodeUnauthorized)
		return
	}
	// Step 10: subscribe allowlist.
	for _, s := range hp.subscribe {
		if !IsAllowedSubscription(s) {
			h.closeWithError(c, &id, CodeInvalidParams)
			return
		}
	}

	// Steps 11–12: token gating then registration (serialized).
	now := h.cfg.Now()
	h.mu.Lock()
	if h.draining {
		h.mu.Unlock()
		h.closeWithError(c, &id, CodeHubBusy)
		return
	}
	if len(h.authenticatedClientsLocked()) >= ClientsMax {
		h.mu.Unlock()
		h.closeWithError(c, &id, CodeRateLimited)
		return
	}
	var connect *Credentials
	var broadcastTargets []*clientConn
	connState := h.state
	switch {
	case !h.hasToken:
		h.hasToken = true
		h.currentToken = hp.token
		h.currentAppKey = hp.appKey
		h.currentUserID = hp.userID
		creds := Credentials{AppKey: hp.appKey, UserID: hp.userID, Token: hp.token}
		connect = &creds
	case hp.token == h.currentToken:
		// continue with current token and state
	default:
		if h.state == StateConnected || h.state == StateConnecting {
			// Accept but keep the current token; no reconnect.
			h.counters.helloTokenKept.Add(1)
			connState = h.state
			h.logf("hello kept current token user=%s state=%s", maskUserID(hp.userID), h.state)
		} else {
			// auth_failed / disconnected: adopt the new token and trigger one
			// controlled reconnect.
			h.counters.tokenAdopted.Add(1)
			h.currentToken = hp.token
			h.currentAppKey = hp.appKey
			h.currentUserID = hp.userID
			h.state = StateConnecting
			h.stateReason = ReasonTokenRefresh
			h.hasStateCode = false
			h.stateCode = 0
			h.stateAt = now
			h.tokenRefreshInProgress = true
			h.attemptToken = hp.token
			h.attemptActive = true
			connState = StateConnecting
			creds := Credentials{AppKey: hp.appKey, UserID: hp.userID, Token: hp.token}
			connect = &creds
			broadcastTargets = h.authenticatedClientsLocked()
			h.logf("hello adopted new token user=%s", maskUserID(hp.userID))
		}
	}
	if h.selfUserID == "" {
		h.selfUserID = hp.userID
	}
	c.authenticated = true
	c.name = hp.clientName
	c.version = hp.clientVersion
	c.pid = hp.clientPID
	c.subscriptions = hp.subscribe
	c.subSet = make(map[string]bool, len(hp.subscribe))
	for _, s := range hp.subscribe {
		c.subSet[s] = true
	}
	snapshot := h.connectionParamsLocked()
	h.mu.Unlock()

	h.clearAuthFailures()
	if d, ok := c.conn.(deadlineConn); ok {
		_ = d.SetReadDeadline(time.Time{})
	}
	h.respond(c, id, map[string]any{
		"protocolVersion": ProtocolVersion,
		"hubVersion":      h.cfg.HubVersion,
		"userId":          hp.userID,
		"connectionState": connState,
	})
	h.sendEventBytes(c, encodeEvent(EventConnection, snapshot))
	if len(broadcastTargets) > 0 {
		h.broadcastEvent(broadcastTargets, EventConnection, snapshot)
	}
	if connect != nil {
		h.triggerConnect(*connect)
	}
}

// ---- control ----

func (h *Hub) handleControl(c *clientConn, id int64, frame map[string]any) {
	defer c.releaseID(id)
	if h.authBlocked() {
		h.closeWithError(c, &id, CodeRateLimited)
		return
	}
	params, _, ok := extractParams(frame)
	if !ok {
		h.closeWithError(c, &id, CodeInvalidParams)
		return
	}
	auth, ok1 := stringValue(params["auth"])
	op, ok2 := stringValue(params["op"])
	if !ok1 || !ok2 || auth == "" || op == "" {
		h.closeWithError(c, &id, CodeInvalidParams)
		return
	}
	if subtle.ConstantTimeCompare([]byte(auth), []byte(h.cfg.HubToken)) != 1 {
		h.recordAuthFailure()
		h.closeWithError(c, &id, CodeUnauthorized)
		return
	}
	h.clearAuthFailures()
	switch op {
	case ControlOpStatus:
		h.respond(c, id, h.Status())
	case ControlOpShutdown:
		h.beginShutdown(c, id)
	default:
		h.respondError(c, &id, CodeUnsupportedMethod)
	}
}

func (h *Hub) beginShutdown(c *clientConn, id int64) {
	h.mu.Lock()
	h.draining = true
	cb := h.cfg.OnShutdown
	h.mu.Unlock()

	ack := make(chan struct{})
	ok := c.enqueueResponse(encodeResult(id, map[string]any{"ok": true}), ack)
	c.releaseID(id)
	if c.closed.Load() {
		ok = false
	}
	go func() {
		if ok {
			select {
			case <-ack:
			case <-time.After(500 * time.Millisecond):
			}
		}
		h.invokeShutdown(cb)
	}()
}

func (h *Hub) invokeShutdown(cb func()) {
	h.shutdownOnce.Do(func() {
		if cb != nil {
			go cb()
		}
	})
}

// ---- RPC ----

func (h *Hub) handleRPC(c *clientConn, id int64, method string, params map[string]any) {
	h.counters.rpcTotal.Add(1)
	switch method {
	case MethodPing:
		h.respond(c, id, map[string]any{"ok": true})
	case MethodSendPrivate:
		h.handleSendRPC(c, id, true, params)
	case MethodSendMessageTo:
		h.handleSendRPC(c, id, false, params)
	case MethodUpdateToken:
		h.handleUpdateToken(c, id, params)
	default:
		h.respondRPCError(c, &id, CodeUnsupportedMethod)
	}
}

type sendRequest struct {
	private          bool
	toUserID         string
	conversationType int
	targetID         string
	objectName       string
	content          string
}

func (h *Hub) handleSendRPC(c *clientConn, id int64, private bool, params map[string]any) {
	if params == nil {
		h.respondRPCError(c, &id, CodeInvalidParams)
		return
	}
	var req sendRequest
	req.private = private
	objectName, okObj := stringValue(params["objectName"])
	content, okContent := stringValue(params["content"])
	if !okObj || !IsAllowedSubscription(objectName) || !okContent || !ValidJSONObjectContent(content, ContentMaxBytes) {
		h.respondRPCError(c, &id, CodeInvalidParams)
		return
	}
	req.objectName = objectName
	req.content = content
	if private {
		toUserID, ok := stringValue(params["toUserId"])
		if !ok || runeCount(toUserID) < 1 || runeCount(toUserID) > ToUserIDMaxChars {
			h.respondRPCError(c, &id, CodeInvalidParams)
			return
		}
		req.toUserID = toUserID
	} else {
		convType, ok0 := intValue(params["conversationType"])
		targetID, ok1 := stringValue(params["targetId"])
		if !ok0 || (convType != 1 && convType != 3 && convType != 4) ||
			!ok1 || runeCount(targetID) < 1 || runeCount(targetID) > TargetIDMaxChars {
			h.respondRPCError(c, &id, CodeInvalidParams)
			return
		}
		req.conversationType = int(convType)
		req.targetID = targetID
	}
	h.mu.Lock()
	state := h.state
	h.mu.Unlock()
	if state != StateConnected || h.bridge == nil {
		h.respondRPCError(c, &id, CodeBridgeUnavailable)
		return
	}
	go h.runBridgeSend(c, id, req)
}

func (h *Hub) runBridgeSend(c *clientConn, id int64, req sendRequest) {
	ctx, cancel := context.WithTimeout(context.Background(), h.cfg.RPCTimeout)
	defer cancel()
	method := MethodSendMessageTo
	if req.private {
		method = MethodSendPrivate
	}
	err := h.callBridge(bridgeOp{ctx: ctx, fn: func(ctx context.Context) error {
		if req.private {
			return h.bridge.SendPrivate(ctx, req.toUserID, req.objectName, req.content)
		}
		return h.bridge.SendMessageTo(ctx, req.conversationType, req.targetID, req.objectName, req.content)
	}})
	if err == nil {
		h.respond(c, id, map[string]any{"ok": true})
		return
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrBridgeTimeout) {
		h.respondRPCError(c, &id, CodeBridgeTimeout)
		return
	}
	if errors.Is(err, ErrBridgeUnavailable) {
		h.respondRPCError(c, &id, CodeBridgeUnavailable)
		return
	}
	h.logf("bridge send failed method=%s code=internal", method)
	h.respondRPCError(c, &id, CodeInternal)
}

func (h *Hub) handleUpdateToken(c *clientConn, id int64, params map[string]any) {
	if params == nil {
		h.respondRPCError(c, &id, CodeInvalidParams)
		return
	}
	appKey, ok1 := stringValue(params["appKey"])
	userID, ok2 := stringValue(params["userId"])
	token, ok3 := stringValue(params["token"])
	if !ok1 || !ok2 || !ok3 || appKey == "" || userID == "" || token == "" {
		h.respondRPCError(c, &id, CodeInvalidParams)
		return
	}
	now := h.cfg.Now()
	h.mu.Lock()
	state := h.state
	allowedState := state == StateAuthFailed || state == StateDisconnected ||
		(state == StateConnecting && h.tokenRefreshInProgress)
	if !allowedState {
		h.mu.Unlock()
		h.respondRPCError(c, &id, CodeInvalidParams)
		return
	}
	if (h.hasToken && (appKey != h.currentAppKey || userID != h.currentUserID)) ||
		AccountKey(appKey, userID) != h.cfg.AccountKey {
		h.mu.Unlock()
		h.respondRPCError(c, &id, CodeAccountMismatch)
		return
	}
	changed := token != h.currentToken
	startAttempt := false
	if !changed {
		if !(h.attemptActive && h.attemptToken == token) {
			startAttempt = true
		}
	} else {
		h.currentToken = token
		startAttempt = true
	}
	if !h.hasToken {
		h.hasToken = true
		h.currentAppKey = appKey
		h.currentUserID = userID
		h.currentToken = token
	}
	var broadcastParams map[string]any
	var targets []*clientConn
	if startAttempt {
		h.state = StateConnecting
		h.stateReason = ReasonTokenRefresh
		h.hasStateCode = false
		h.stateCode = 0
		h.stateAt = now
		h.tokenRefreshInProgress = true
		h.attemptToken = h.currentToken
		h.attemptActive = true
		broadcastParams = h.connectionParamsLocked()
		targets = h.authenticatedClientsLocked()
		h.logf("updateToken accepted changed=%v user=%s", changed, maskUserID(h.currentUserID))
	}
	creds := Credentials{AppKey: h.currentAppKey, UserID: h.currentUserID, Token: h.currentToken}
	resultState := h.state
	h.mu.Unlock()

	h.respond(c, id, map[string]any{
		"ok":              true,
		"changed":         changed,
		"connectionState": resultState,
	})
	if startAttempt {
		if len(targets) > 0 {
			h.broadcastEvent(targets, EventConnection, broadcastParams)
		}
		h.triggerConnect(creds)
	}
}

// ---- bridge plumbing ----

func (h *Hub) triggerConnect(creds Credentials) {
	if h.bridge == nil {
		return
	}
	gen := h.connectGen.Add(1)
	ctx, cancel := context.WithCancel(context.Background())
	op := bridgeOp{
		ctx:       ctx,
		isConnect: true,
		gen:       gen,
		fn:        func(ctx context.Context) error { return h.bridge.Connect(ctx, creds) },
	}
	go func() {
		defer cancel()
		if err := h.callBridge(op); err != nil && !errors.Is(err, context.Canceled) {
			h.logf("bridge connect attempt failed")
		}
	}()
}

func (h *Hub) bridgeActor() {
	for {
		select {
		case <-h.done:
			return
		case op := <-h.bridgeOps:
			// Queued ops that already exceeded their caller deadline must not
			// still run (e.g. a timed-out send must not be sent late).
			if err := op.ctx.Err(); err != nil {
				select {
				case op.done <- err:
				default:
				}
				continue
			}
			if op.isConnect && op.gen != h.connectGen.Load() {
				select {
				case op.done <- nil:
				default:
				}
				continue
			}
			err := op.fn(op.ctx)
			select {
			case op.done <- err:
			default:
			}
		}
	}
}

func (h *Hub) callBridge(op bridgeOp) error {
	if h.bridge == nil {
		return ErrBridgeUnavailable
	}
	op.done = make(chan error, 1)
	select {
	case h.bridgeOps <- op:
	case <-op.ctx.Done():
		return op.ctx.Err()
	case <-h.done:
		return ErrBridgeUnavailable
	}
	select {
	case err := <-op.done:
		return err
	case <-op.ctx.Done():
		return op.ctx.Err()
	case <-h.done:
		return ErrBridgeUnavailable
	}
}

func (h *Hub) consumeBridgeEvents() {
	ch := h.bridge.Events()
	for {
		select {
		case <-h.done:
			return
		case ev, ok := <-ch:
			if !ok {
				return
			}
			h.handleBridgeEvent(ev)
		}
	}
}

func (h *Hub) consumeBridgeMessages() {
	ch := h.bridge.Messages()
	for {
		select {
		case <-h.done:
			return
		case m, ok := <-ch:
			if !ok {
				return
			}
			h.handleBridgeMessage(m)
		}
	}
}

func (h *Hub) handleBridgeEvent(ev BridgeEvent) {
	switch ev.State {
	case StateConnected, StateConnecting, StateDisconnected, StateAuthFailed:
	default:
		return
	}
	now := h.cfg.Now()
	h.mu.Lock()
	h.state = ev.State
	// Empty reason clears the previous one so e.g. connected events match
	// fixtures (no reason); bridge implementations must pass explicit reasons
	// for connecting/disconnected/auth_failed/bridge_exit transitions.
	h.stateReason = ev.Reason
	if ev.HasCode {
		h.stateCode = ev.Code
		h.hasStateCode = true
	} else {
		h.stateCode = 0
		h.hasStateCode = false
	}
	if ev.State == StateConnected && ev.SelfUserID != "" {
		h.selfUserID = ev.SelfUserID
	}
	h.stateAt = now
	switch ev.State {
	case StateConnected:
		h.tokenRefreshInProgress = false
		h.attemptActive = false
	case StateConnecting:
		if !h.attemptActive && ev.Reason != ReasonTokenRefresh {
			h.tokenRefreshInProgress = false
		}
	case StateDisconnected, StateAuthFailed:
		h.tokenRefreshInProgress = false
		h.attemptActive = false
	}
	params := h.connectionParamsLocked()
	targets := h.authenticatedClientsLocked()
	h.mu.Unlock()
	if len(targets) > 0 {
		h.broadcastEvent(targets, EventConnection, params)
	}
	h.logf("bridge connection event state=%s reason=%s", ev.State, ev.Reason)
}

// connectionParamsLocked builds the connection event params from hub state.
// Caller holds h.mu.
func (h *Hub) connectionParamsLocked() map[string]any {
	params := map[string]any{
		"state": h.state,
		"at":    h.stateAt.UTC().Format(time.RFC3339Nano),
	}
	if h.stateReason != "" {
		params["reason"] = h.stateReason
	}
	if h.hasStateCode {
		params["code"] = h.stateCode
	}
	if h.state == StateConnected && h.selfUserID != "" {
		params["selfUserId"] = h.selfUserID
	}
	return params
}

func (h *Hub) handleBridgeMessage(m BridgeMessage) {
	if m.ObjectName == "" || m.FromUserID == "" || m.Content == "" {
		h.logf("dropped malformed bridge message")
		return
	}
	now := h.cfg.Now()
	params := map[string]any{
		"objectName":       m.ObjectName,
		"fromUserId":       m.FromUserID,
		"targetId":         m.TargetID,
		"conversationType": m.ConversationType,
		"content":          m.Content,
		"receivedAt":       now.UTC().Format(time.RFC3339Nano),
	}
	if m.ToUserID != "" {
		params["toUserId"] = m.ToUserID
	}
	if m.MessageUID != "" {
		params["messageUId"] = m.MessageUID
	}
	allowed := IsAllowedSubscription(m.ObjectName)
	h.mu.Lock()
	var targets []*clientConn
	if allowed {
		for c := range h.conns {
			if c.authenticated && c.subSet[m.ObjectName] {
				targets = append(targets, c)
			}
		}
	}
	h.mu.Unlock()
	if len(targets) == 0 {
		h.counters.eventsDroppedUnsubscribed.Add(1)
		return
	}
	data := encodeEvent(EventMessage, params)
	for _, c := range targets {
		h.sendEventBytes(c, data)
	}
}

func (h *Hub) broadcastEvent(targets []*clientConn, event string, params any) {
	if len(targets) == 0 {
		return
	}
	data := encodeEvent(event, params)
	for _, c := range targets {
		h.sendEventBytes(c, data)
	}
}

func (h *Hub) sendEventBytes(c *clientConn, data []byte) {
	if len(data) == 0 {
		return
	}
	if c.enqueueEvent(data) {
		h.counters.eventsDispatched.Add(1)
		return
	}
	h.counters.eventsDroppedSlow.Add(1)
	c.closeWithError(nil, CodeSlowClient)
}
