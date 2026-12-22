package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"regexp"
	"runtime"
	"strconv"
	"sync"
	"time"

	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/rchub"
	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/rongcloudbridge"
)

const (
	// managedBridgeEnv tells the sidecar that the hub owns connection
	// lifecycle and backoff: the sidecar reports disconnects as events and
	// never schedules its own reconnect. Standalone sidecar behavior is
	// unchanged when the variable is unset.
	managedBridgeEnv = "AGENTSBB_BRIDGE_MANAGED=1"

	// bridgeBackoffBase..bridgeBackoffMaxExp: 0.5s exponential doubling up to
	// 30s (attempts 1..7), 60s from attempt 8, 120s cap from attempt 9; the
	// 60s/120s tiers are warned per attempt (protocol §14.2 errata, merged).
	bridgeBackoffBase        = 500 * time.Millisecond
	bridgeBackoffMaxExp      = 30 * time.Second
	bridgeBackoffSteady      = 60 * time.Second
	bridgeBackoffSteadyAfter = 8
	bridgeBackoffMax         = 2 * time.Minute
)

// RongCloud SDK error codes treated as token rejection. The code table has no
// authoritative source yet; S4 POC with a real invalid token must confirm and
// narrow this set (see protocol §14.2).
var authErrorCodes = map[int]bool{
	20005: true,
	31003: true,
	30003: true,
}

var errSuperseded = errors.New("rchub: connect superseded")

// bridgeSupervisor implements rchub.Bridge on top of the RongCloud sidecar
// process. All sidecar RPCs (connect, send, disconnect) are serialized by opSem
// so the hub actor and the supervisor's own single reconnect worker can never
// issue two concurrent RPCs. The supervisor owns process lifecycle, backoff
// with jitter, and process-tree cleanup.
type bridgeSupervisor struct {
	ctx        context.Context
	cancel     context.CancelFunc
	bridgePath string
	logf       func(string, ...any)
	onRestart  func()

	events   chan rchub.BridgeEvent
	messages chan rchub.BridgeMessage

	connectTimeout time.Duration
	// jitter returns a factor in [0.8, 1.2]; nil uses math/rand.
	jitter func() float64

	// opSem (capacity 1) serializes every sidecar RPC; it is a channel so
	// Close can give up waiting when a bridge RPC is hung.
	opSem chan struct{}

	mu         sync.Mutex
	proc       *rongcloudbridge.Bridge
	tree       rchub.ProcessTree
	started    bool // at least one bridge process was started before
	creds      rchub.Credentials
	hasCred    bool
	credGen    uint64
	connGen    uint64 // generation of the last successful connect
	connCred   *rchub.Credentials
	authFailed bool
	closed     bool

	reconnecting       bool
	suppressDisconnect bool
	wake               chan struct{}
}

func newBridgeSupervisor(parent context.Context, bridgePath string, logf func(string, ...any), onRestart func()) *bridgeSupervisor {
	ctx, cancel := context.WithCancel(parent)
	return &bridgeSupervisor{
		ctx:            ctx,
		cancel:         cancel,
		bridgePath:     bridgePath,
		logf:           logf,
		onRestart:      onRestart,
		events:         make(chan rchub.BridgeEvent, 64),
		messages:       make(chan rchub.BridgeMessage, 256),
		connectTimeout: 15 * time.Second,
		opSem:          make(chan struct{}, 1),
		wake:           make(chan struct{}, 1),
	}
}

func (s *bridgeSupervisor) lockOp()   { s.opSem <- struct{}{} }
func (s *bridgeSupervisor) unlockOp() { <-s.opSem }

func (s *bridgeSupervisor) signalWake() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *bridgeSupervisor) Events() <-chan rchub.BridgeEvent     { return s.events }
func (s *bridgeSupervisor) Messages() <-chan rchub.BridgeMessage { return s.messages }

func (s *bridgeSupervisor) customTypes() [][3]interface{} {
	out := make([][3]interface{}, 0, len(rchub.BridgeCustomTypes))
	for _, ct := range rchub.BridgeCustomTypes {
		out = append(out, [3]interface{}{ct.Name, ct.Persisted, ct.Counted})
	}
	return out
}

func backoffWarn(attempt int) bool { return attempt >= bridgeBackoffSteadyAfter }

func (s *bridgeSupervisor) jitterFactor() float64 {
	if s.jitter != nil {
		f := s.jitter()
		if f < 0.8 {
			return 0.8
		}
		if f > 1.2 {
			return 1.2
		}
		return f
	}
	return 0.8 + rand.Float64()*0.4
}

// backoffDelay implements protocol §8.2/§14.2: 0.5s exponential doubling with
// ±20% jitter up to 30s (attempts 1..7: 0.5/1/2/4/8/16/30s), then 60s once
// (attempt 8) and 120s cap (attempt 9+) with a log line, reset on success.
func (s *bridgeSupervisor) backoffDelay(attempt int) time.Duration {
	if attempt < 1 {
		attempt = 1
	}
	var base time.Duration
	switch {
	case attempt < bridgeBackoffSteadyAfter:
		base = bridgeBackoffBase << (attempt - 1)
		if base > bridgeBackoffMaxExp {
			base = bridgeBackoffMaxExp
		}
	case attempt == bridgeBackoffSteadyAfter:
		base = bridgeBackoffSteady
	default:
		base = bridgeBackoffMax
	}
	if attempt >= bridgeBackoffSteadyAfter+1 {
		// 120s tier has no jitter (protocol §14.2).
		return bridgeBackoffMax
	}
	d := time.Duration(float64(base) * s.jitterFactor())
	if d > bridgeBackoffMax {
		d = bridgeBackoffMax
	}
	if d < 0 {
		d = base
	}
	return d
}

// Connect is called by the hub actor. It is serialized with all other sidecar
// RPCs and bounded by connectTimeout even when the caller ctx has no deadline.
func (s *bridgeSupervisor) Connect(ctx context.Context, creds rchub.Credentials) error {
	ctx, cancel := context.WithTimeout(ctx, s.connectTimeout)
	defer cancel()
	s.mu.Lock()
	s.creds = creds
	s.hasCred = true
	s.credGen++
	s.authFailed = false
	gen := s.credGen
	s.mu.Unlock()
	err := s.connectWithGen(ctx, gen, creds)
	s.ensureReconnectLoop()
	s.signalWake()
	return err
}

func (s *bridgeSupervisor) connectWithGen(ctx context.Context, gen uint64, creds rchub.Credentials) error {
	s.lockOp()
	defer s.unlockOp()
	s.mu.Lock()
	if s.closed || s.credGen != gen {
		s.mu.Unlock()
		return errSuperseded
	}
	if s.connGen == gen {
		s.mu.Unlock()
		return nil
	}
	prev := s.connCred
	s.mu.Unlock()

	proc, isRestart, err := s.ensureProc()
	if err != nil {
		s.logf("bridge start failed: %v", err)
		s.emit(rchub.BridgeEvent{State: rchub.StateDisconnected, Reason: rchub.ReasonBridgeExit})
		return rchub.ErrBridgeUnavailable
	}
	if isRestart && s.onRestart != nil {
		s.onRestart()
	}
	needDisconnect := prev != nil && *prev != creds
	if needDisconnect {
		s.setSuppressDisconnect(true)
		dctx, dcancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = proc.Disconnect(dctx)
		dcancel()
		s.mu.Lock()
		s.connCred = nil
		s.mu.Unlock()
	}
	_, err = proc.ConnectWithCustomTypes(ctx, creds.AppKey, creds.Token, s.customTypes())
	if needDisconnect {
		s.setSuppressDisconnect(false)
	}
	if err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			s.emit(rchub.BridgeEvent{State: rchub.StateDisconnected, Reason: rchub.ReasonReconnect})
			return rchub.ErrBridgeTimeout
		}
		if errors.Is(err, rongcloudbridge.ErrClosed) || errors.Is(err, context.Canceled) {
			return rchub.ErrBridgeUnavailable
		}
		ev := classifyConnectError(err)
		if ev.State == rchub.StateAuthFailed {
			s.mu.Lock()
			s.authFailed = true
			s.connGen = 0
			s.mu.Unlock()
		}
		s.emit(ev)
		return err
	}
	s.mu.Lock()
	s.connCred = &creds
	s.connGen = gen
	s.authFailed = false
	s.mu.Unlock()
	return nil
}

func (s *bridgeSupervisor) SendPrivate(ctx context.Context, toUserID, objectName, content string) error {
	return s.send(ctx, func(proc *rongcloudbridge.Bridge) error {
		return proc.SendPrivate(ctx, toUserID, objectName, content)
	})
}

func (s *bridgeSupervisor) SendMessageTo(ctx context.Context, conversationType int, targetID, objectName, content string) error {
	return s.send(ctx, func(proc *rongcloudbridge.Bridge) error {
		return proc.SendMessageTo(ctx, conversationType, targetID, objectName, content)
	})
}

func (s *bridgeSupervisor) send(ctx context.Context, fn func(*rongcloudbridge.Bridge) error) error {
	s.lockOp()
	defer s.unlockOp()
	s.mu.Lock()
	if s.closed || s.proc == nil {
		s.mu.Unlock()
		return rchub.ErrBridgeUnavailable
	}
	proc := s.proc
	s.mu.Unlock()
	return mapBridgeErr(fn(proc))
}

func mapBridgeErr(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, rongcloudbridge.ErrClosed) {
		return rchub.ErrBridgeUnavailable
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return rchub.ErrBridgeTimeout
	}
	return err
}

// ensureProc starts the sidecar if needed. Callers hold opSem.
func (s *bridgeSupervisor) ensureProc() (*rongcloudbridge.Bridge, bool, error) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil, false, rongcloudbridge.ErrClosed
	}
	if s.proc != nil {
		select {
		case <-s.proc.Done():
			s.mu.Unlock()
		default:
			proc := s.proc
			s.mu.Unlock()
			return proc, false, nil
		}
	}
	isRestart := s.started
	s.mu.Unlock()

	// LockOSThread keeps the Pdeathsig creator thread alive across Start.
	runtime.LockOSThread()
	proc, err := rongcloudbridge.Start(s.ctx, rongcloudbridge.Options{
		BinaryPath:  s.bridgePath,
		Stderr:      stderrLogger{logf: s.logf},
		SysProcAttr: rchub.DetachedProcessAttr(),
		Env:         []string{managedBridgeEnv},
	})
	runtime.UnlockOSThread()
	if err != nil {
		return nil, false, err
	}
	tree, terr := rchub.NewProcessTree(proc.PID())
	if terr != nil {
		s.logf("bridge process tree setup failed: %v", terr)
		_ = proc.Close()
		return nil, false, terr
	}
	readyCtx, cancel := context.WithTimeout(s.ctx, s.connectTimeout)
	err = proc.WaitReady(readyCtx)
	cancel()
	if err != nil {
		s.logf("bridge not ready: %v", err)
		_ = proc.Close()
		_ = tree.Kill()
		_ = tree.Close()
		return nil, false, err
	}
	s.mu.Lock()
	if s.closed || s.proc != nil {
		s.mu.Unlock()
		_ = proc.Close()
		_ = tree.Kill()
		_ = tree.Close()
		return nil, false, errSuperseded
	}
	s.proc = proc
	s.tree = tree
	s.started = true
	s.mu.Unlock()
	go s.forwardEvents(proc)
	go s.forwardMessages(proc)
	go s.watchProcess(proc)
	return proc, isRestart, nil
}

// ensureReconnectLoop starts the single background reconnect worker. The
// worker keeps running for the supervisor lifetime and wakes on signalWake.
func (s *bridgeSupervisor) ensureReconnectLoop() {
	s.mu.Lock()
	if s.reconnecting || s.closed || !s.hasCred {
		s.mu.Unlock()
		return
	}
	s.reconnecting = true
	s.mu.Unlock()
	go s.reconnectLoop()
}

func (s *bridgeSupervisor) reconnectLoop() {
	defer func() {
		s.mu.Lock()
		s.reconnecting = false
		s.mu.Unlock()
	}()
	attempt := 0
	for {
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			return
		}
		hasCred := s.hasCred
		gen := s.credGen
		credGen := gen
		connected := gen != 0 && s.connGen == credGen
		auth := s.authFailed
		creds := s.creds
		s.mu.Unlock()
		if !hasCred || connected || auth {
			attempt = 0
			select {
			case <-s.ctx.Done():
				return
			case <-s.wake:
				continue
			}
		}
		attempt++
		delay := s.backoffDelay(attempt)
		if backoffWarn(attempt) {
			s.logf("bridge reconnect attempt=%d backoff=%s", attempt, delay)
		}
		timer := time.NewTimer(delay)
		select {
		case <-s.ctx.Done():
			timer.Stop()
			return
		case <-s.wake:
			timer.Stop()
			attempt = 0
			continue
		case <-timer.C:
		}
		s.mu.Lock()
		if s.closed || s.credGen != gen || s.authFailed || (s.connGen == gen && gen != 0) {
			s.mu.Unlock()
			attempt = 0
			continue
		}
		s.mu.Unlock()
		s.emit(rchub.BridgeEvent{State: rchub.StateConnecting, Reason: rchub.ReasonReconnect})
		ctx, cancel := context.WithTimeout(s.ctx, s.connectTimeout)
		err := s.connectWithGen(ctx, gen, creds)
		cancel()
		if err == nil || errors.Is(err, errSuperseded) {
			attempt = 0
			continue
		}
		if ev := classifyConnectError(err); ev.State == rchub.StateAuthFailed {
			attempt = 0
			continue
		}
		select {
		case <-s.ctx.Done():
			return
		default:
		}
	}
}

func (s *bridgeSupervisor) forwardEvents(proc *rongcloudbridge.Bridge) {
	for ev := range proc.Events() {
		if !s.isCurrent(proc) {
			continue
		}
		switch ev.Event {
		case "connection":
			s.handleConnectionEvent(ev)
		}
	}
}

func (s *bridgeSupervisor) handleConnectionEvent(ev rongcloudbridge.Event) {
	out := rchub.BridgeEvent{SelfUserID: ev.SelfUserID}
	switch ev.State {
	case rchub.StateConnected:
		out.State = rchub.StateConnected
	case rchub.StateDisconnected:
		s.mu.Lock()
		suppressed := s.suppressDisconnect || s.closed
		s.mu.Unlock()
		if suppressed {
			return
		}
		if ev.HasCode && authErrorCodes[ev.Code] {
			out.State = rchub.StateAuthFailed
			out.Reason = rchub.ReasonAuthFailed
		} else {
			out.State = rchub.StateDisconnected
			out.Reason = rchub.ReasonReconnect
		}
	case rchub.StateConnecting:
		out.State = rchub.StateConnecting
		out.Reason = rchub.ReasonReconnect
	default:
		return
	}
	if ev.HasCode {
		out.Code = ev.Code
		out.HasCode = true
	}
	s.mu.Lock()
	switch out.State {
	case rchub.StateConnected:
		s.connGen = s.credGen
		s.authFailed = false
	case rchub.StateAuthFailed:
		s.connGen = 0
		s.authFailed = true
	case rchub.StateDisconnected:
		s.connGen = 0
	}
	s.mu.Unlock()
	s.emit(out)
	s.ensureReconnectLoop()
	s.signalWake()
}

func (s *bridgeSupervisor) forwardMessages(proc *rongcloudbridge.Bridge) {
	for m := range proc.Messages() {
		if !s.isCurrent(proc) {
			continue
		}
		out := rchub.BridgeMessage{
			ObjectName:       m.ObjectName,
			FromUserID:       m.FromUserID,
			ToUserID:         m.ToUserID,
			TargetID:         m.TargetID,
			ConversationType: m.ConversationType,
			Content:          m.Content,
			MessageUID:       m.MessageUID,
		}
		select {
		case s.messages <- out:
		case <-s.ctx.Done():
			return
		}
	}
}

// watchProcess reports a bridge exit and triggers a single reconnect loop.
func (s *bridgeSupervisor) watchProcess(proc *rongcloudbridge.Bridge) {
	<-proc.Done()
	s.mu.Lock()
	isCurrent := s.proc == proc && !s.closed
	if isCurrent {
		s.proc = nil
		if s.tree != nil {
			_ = s.tree.Kill()
			_ = s.tree.Close()
			s.tree = nil
		}
		s.connCred = nil
		s.connGen = 0
	}
	closed := s.closed
	hasCred := s.hasCred
	s.mu.Unlock()
	if !isCurrent || closed {
		return
	}
	s.emit(rchub.BridgeEvent{State: rchub.StateDisconnected, Reason: rchub.ReasonBridgeExit})
	if hasCred {
		s.ensureReconnectLoop()
		s.signalWake()
	}
}

func (s *bridgeSupervisor) setSuppressDisconnect(v bool) {
	s.mu.Lock()
	s.suppressDisconnect = v
	s.mu.Unlock()
}

func (s *bridgeSupervisor) isCurrent(proc *rongcloudbridge.Bridge) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.proc == proc
}

func (s *bridgeSupervisor) emit(ev rchub.BridgeEvent) {
	select {
	case s.events <- ev:
	case <-s.ctx.Done():
	}
}

// Close disconnects and stops the bridge process tree.
func (s *bridgeSupervisor) Close() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	proc := s.proc
	tree := s.tree
	s.proc = nil
	s.tree = nil
	s.mu.Unlock()
	s.cancel()
	// Serialize the disconnect with any in-flight sidecar RPC. If an RPC is
	// hung, skip graceful disconnect and kill the process tree instead.
	acquired := false
	select {
	case s.opSem <- struct{}{}:
		acquired = true
	case <-time.After(time.Second):
	}
	if proc != nil && acquired {
		dctx, dcancel := context.WithTimeout(context.Background(), time.Second)
		_ = proc.Disconnect(dctx)
		dcancel()
	}
	if acquired {
		<-s.opSem
	}
	if tree != nil {
		_ = tree.Kill()
	}
	if proc != nil {
		_ = proc.Close()
	}
	if tree != nil {
		_ = tree.Close()
	}
}

var imlibConnectErr = regexp.MustCompile(`imlib (?:connect|reconnect) failed:\s*(-?\d+)\s*(.*)`)

// Token-rejection text fallback, only used when no structured code is parsed.
var authTextFallback = regexp.MustCompile(`(?i)token[^\n]{0,32}(invalid|expired|rejected|unauthorized)`)

// classifyConnectError maps a sidecar connect failure to a connection event.
// Structured codes are authoritative; the text regex is a fallback only when
// no code could be parsed. Unknown non-zero codes are treated as transient
// disconnected/reconnect.
func classifyConnectError(err error) rchub.BridgeEvent {
	msg := err.Error()
	ev := rchub.BridgeEvent{State: rchub.StateDisconnected, Reason: rchub.ReasonReconnect}
	if m := imlibConnectErr.FindStringSubmatch(msg); m != nil {
		if code, perr := strconv.Atoi(m[1]); perr == nil {
			ev.Code = code
			ev.HasCode = true
			if authErrorCodes[code] {
				ev.State = rchub.StateAuthFailed
				ev.Reason = rchub.ReasonAuthFailed
			}
			return ev
		}
	}
	if authTextFallback.MatchString(msg) {
		ev.State = rchub.StateAuthFailed
		ev.Reason = rchub.ReasonAuthFailed
	}
	return ev
}

var _ io.Writer = stderrLogger{}
var _ = fmt.Sprint
