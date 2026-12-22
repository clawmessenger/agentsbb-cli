package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"sync"
	"time"

	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/rchub"
	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/rongcloudbridge"
)

// bridgeSupervisor implements rchub.Bridge on top of the RongCloud sidecar
// process. The hub serializes all bridge ops through its actor, so Connect /
// Send* are never concurrent; only event forwarding and crash recovery run in
// background goroutines.
type bridgeSupervisor struct {
	ctx        context.Context
	cancel     context.CancelFunc
	bridgePath string
	logf       func(string, ...any)
	onRestart  func()

	events   chan rchub.BridgeEvent
	messages chan rchub.BridgeMessage

	mu      sync.Mutex
	proc    *rongcloudbridge.Bridge
	creds   rchub.Credentials
	hasCred bool
	closed  bool

	connectTimeout time.Duration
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

// Connect ensures the sidecar process is running and logs it in with creds.
func (s *bridgeSupervisor) Connect(ctx context.Context, creds rchub.Credentials) error {
	s.mu.Lock()
	s.creds = creds
	s.hasCred = true
	proc, err := s.ensureProcLocked(s.connectTimeout)
	s.mu.Unlock()
	if err != nil {
		s.emit(rchub.BridgeEvent{State: rchub.StateDisconnected, Reason: rchub.ReasonBridgeExit})
		return rchub.ErrBridgeUnavailable
	}
	_, err = proc.ConnectWithCustomTypes(ctx, creds.AppKey, creds.Token, s.customTypes())
	if err != nil {
		if errors.Is(err, rongcloudbridge.ErrClosed) || errors.Is(err, context.Canceled) {
			return rchub.ErrBridgeUnavailable
		}
		ev := classifyConnectError(err)
		s.emit(ev)
		return nil
	}
	return nil
}

func (s *bridgeSupervisor) SendPrivate(ctx context.Context, toUserID, objectName, content string) error {
	proc := s.currentProc()
	if proc == nil {
		return rchub.ErrBridgeUnavailable
	}
	err := proc.SendPrivate(ctx, toUserID, objectName, content)
	return mapBridgeErr(err)
}

func (s *bridgeSupervisor) SendMessageTo(ctx context.Context, conversationType int, targetID, objectName, content string) error {
	proc := s.currentProc()
	if proc == nil {
		return rchub.ErrBridgeUnavailable
	}
	err := proc.SendMessageTo(ctx, conversationType, targetID, objectName, content)
	return mapBridgeErr(err)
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

func (s *bridgeSupervisor) currentProc() *rongcloudbridge.Bridge {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	return s.proc
}

// ensureProcLocked starts the sidecar if needed. Callers hold s.mu.
func (s *bridgeSupervisor) ensureProcLocked(readyTimeout time.Duration) (*rongcloudbridge.Bridge, error) {
	if s.closed {
		return nil, rongcloudbridge.ErrClosed
	}
	if s.proc != nil {
		select {
		case <-s.proc.Done():
			s.proc = nil
		default:
			return s.proc, nil
		}
	}
	proc, err := rongcloudbridge.Start(s.ctx, rongcloudbridge.Options{
		BinaryPath: s.bridgePath,
		Stderr:     stderrLogger{logf: s.logf},
	})
	if err != nil {
		s.logf("bridge start failed: %v", err)
		return nil, err
	}
	readyCtx, cancel := context.WithTimeout(s.ctx, readyTimeout)
	err = proc.WaitReady(readyCtx)
	cancel()
	if err != nil {
		s.logf("bridge not ready: %v", err)
		_ = proc.Close()
		return nil, err
	}
	s.proc = proc
	if s.onRestart != nil {
		s.onRestart()
	}
	go s.forwardEvents(proc)
	go s.forwardMessages(proc)
	go s.watchProcess(proc)
	return proc, nil
}

func (s *bridgeSupervisor) forwardEvents(proc *rongcloudbridge.Bridge) {
	for ev := range proc.Events() {
		if !s.isCurrent(proc) {
			continue
		}
		switch ev.Event {
		case "connection":
			out := rchub.BridgeEvent{SelfUserID: ev.SelfUserID}
			switch ev.State {
			case rchub.StateConnected:
				out.State = rchub.StateConnected
			case rchub.StateDisconnected:
				if ev.HasCode && isAuthCode(ev.Code) {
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
				continue
			}
			if ev.HasCode {
				out.Code = ev.Code
				out.HasCode = true
			}
			s.emit(out)
		}
	}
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

// watchProcess reports a bridge exit and respawns the sidecar with backoff
// (0.5s -> 30s + jitter, 2 minute cap) while a recent token exists.
func (s *bridgeSupervisor) watchProcess(proc *rongcloudbridge.Bridge) {
	<-proc.Done()
	s.mu.Lock()
	isCurrent := s.proc == proc && !s.closed
	if isCurrent {
		s.proc = nil
	}
	closed := s.closed
	hasCred := s.hasCred
	s.mu.Unlock()
	if !isCurrent || closed {
		return
	}
	s.emit(rchub.BridgeEvent{State: rchub.StateDisconnected, Reason: rchub.ReasonBridgeExit})
	if !hasCred {
		return
	}
	go s.reconnectLoop()
}

func (s *bridgeSupervisor) reconnectLoop() {
	backoff := 500 * time.Millisecond
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-time.After(backoff):
		}
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			return
		}
		creds, hasCred := s.creds, s.hasCred
		proc, err := s.ensureProcLocked(s.connectTimeout)
		s.mu.Unlock()
		if err == nil {
			s.emit(rchub.BridgeEvent{State: rchub.StateConnecting, Reason: rchub.ReasonTokenRefresh})
			ctx, cancel := context.WithTimeout(s.ctx, s.connectTimeout)
			_, cerr := proc.ConnectWithCustomTypes(ctx, creds.AppKey, creds.Token, s.customTypes())
			cancel()
			if cerr == nil {
				return
			}
			ev := classifyConnectError(cerr)
			s.emit(ev)
			if ev.State == rchub.StateAuthFailed {
				return
			}
		}
		if !hasCred {
			return
		}
		backoff *= 2
		if backoff > 2*time.Minute {
			backoff = 2 * time.Minute
		}
		if backoff > 30*time.Second {
			backoff = 30 * time.Second
		}
	}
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
	s.proc = nil
	s.mu.Unlock()
	s.cancel()
	if proc != nil {
		_ = proc.Close()
	}
}

var imlibConnectErr = regexp.MustCompile(`imlib connect failed:\s*(-?\d+)\s*(.*)`)

// isAuthCode reports whether a RongCloud code means the token itself was
// rejected (rather than a transient transport failure).
func isAuthCode(code int) bool {
	switch code {
	case 20005, 31003, 30003:
		return true
	}
	return false
}

// classifyConnectError maps a sidecar connect failure to a connection event.
// Token rejection is auth_failed; anything else is a disconnected retry.
func classifyConnectError(err error) rchub.BridgeEvent {
	msg := err.Error()
	ev := rchub.BridgeEvent{State: rchub.StateDisconnected, Reason: rchub.ReasonReconnect}
	if m := imlibConnectErr.FindStringSubmatch(msg); m != nil {
		if code, perr := strconv.Atoi(m[1]); perr == nil {
			ev.Code = code
			ev.HasCode = true
			if isAuthCode(code) {
				ev.State = rchub.StateAuthFailed
				ev.Reason = rchub.ReasonAuthFailed
				return ev
			}
		}
	}
	lower := fmt.Sprint(msg)
	if regexp.MustCompile(`(?i)(invalid|expired|unauthorized).*token|token.*(invalid|expired|rejected|unauthorized)`).MatchString(lower) {
		ev.State = rchub.StateAuthFailed
		ev.Reason = rchub.ReasonAuthFailed
	}
	return ev
}

var _ io.Writer = stderrLogger{}
