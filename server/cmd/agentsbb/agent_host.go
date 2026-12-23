package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"sync"

	deviceapi "github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/api"
	devruntime "github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/runtime"
	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/state"
	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/supervisor"
)

// sharedBridgeHost owns the single RongCloud connection used by every
// in-process agent worker on this machine. One bridge sidecar process is
// started lazily on the first worker and fanned out to each worker's loop;
// the loops still do their own envelope routing/filtering exactly like
// separate agent processes did.
type sharedBridgeHost struct {
	ctx        context.Context
	version    string
	bridgePath string
	hubPath    string
	stderr     io.Writer
	logf       func(format string, args ...interface{})
	open       func(ctx context.Context, creds state.StoredCredentials) (loopBridge, string, error)

	mu         sync.Mutex
	bridge     loopBridge
	selfUserID string
	subs       map[*sharedSubscription]struct{}
	closed     bool
}

func newSharedBridgeHost(ctx context.Context, version, bridgePath, hubPath string, stderr io.Writer, logf func(format string, args ...interface{})) *sharedBridgeHost {
	if stderr == nil {
		stderr = io.Discard
	}
	if logf == nil {
		logf = func(string, ...interface{}) {}
	}
	h := &sharedBridgeHost{
		ctx: ctx, version: version, bridgePath: bridgePath, hubPath: hubPath,
		stderr: stderr, logf: logf, subs: map[*sharedSubscription]struct{}{},
	}
	h.open = func(ctx context.Context, creds state.StoredCredentials) (loopBridge, string, error) {
		api := deviceapi.New(normalizeServer(creds.ServerURL))
		hubEnabled, hubWarn := rcHubSwitchFromEnv()
		if hubWarn != "" {
			h.logf("rc-hub: %s", hubWarn)
		}
		if hubEnabled {
			persistUnifiedAccount(creds, h.logf)
		}
		return openRuntimeBridge(ctx, bridgeOpenConfig{
			creds: creds, api: api, version: h.version, bridgePath: h.bridgePath, hubPath: h.hubPath,
			stderr: h.stderr, hubEnabled: hubEnabled, lossless: true, logf: h.logf,
		})
	}
	return h
}

func (h *sharedBridgeHost) startLocked(creds state.StoredCredentials) error {
	if h.closed {
		return errors.New("shared bridge host is closed")
	}
	if h.ctx.Err() != nil {
		return h.ctx.Err()
	}
	bridge, selfUserID, err := h.open(h.ctx, creds)
	if err != nil {
		return err
	}
	h.bridge = bridge
	h.selfUserID = selfUserID
	go h.fanout(bridge)
	return nil
}

func (h *sharedBridgeHost) subscribe(creds state.StoredCredentials, agentName string) (*sharedSubscription, loopBridge, string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return nil, nil, "", errors.New("shared bridge host is closed")
	}
	if h.bridge == nil {
		if err := h.startLocked(creds); err != nil {
			return nil, nil, "", err
		}
	}
	sub := &sharedSubscription{
		hub: h, bridge: h.bridge, selfUserID: h.selfUserID,
		machineID: creds.MachineID, agentName: agentName,
		inbound: make(chan devruntime.InboundIMMessage, 128),
		done:    make(chan struct{}),
		notify:  make(chan struct{}, 1),
	}
	h.subs[sub] = struct{}{}
	go sub.pump()
	return sub, h.bridge, h.selfUserID, nil
}

func (h *sharedBridgeHost) fanout(bridge loopBridge) {
	defer h.bridgeGone(bridge)
	msgs := bridge.Messages()
	for {
		select {
		case <-h.ctx.Done():
			return
		case <-bridge.Done():
			return
		case msg, ok := <-msgs:
			if !ok {
				return
			}
			converted := devruntime.InboundIMMessage{
				ObjectName: msg.ObjectName, FromUserID: msg.FromUserID, ToUserID: msg.ToUserID,
				TargetID: msg.TargetID, ConversationType: msg.ConversationType,
				Content: msg.Content, MessageUID: msg.MessageUID,
			}
			h.routeInbound(converted, bridge)
		}
	}
}

// routeInbound mirrors the unified Loop's pre-queue filter centrally so one
// shared RongCloud connection does not make every agent worker decode and
// log the same broadcast traffic (especially Web command chatter). Messages
// that no unified Loop would handle are dropped here; commands addressed to
// one machine+agent go only to that worker.
func (h *sharedBridgeHost) routeInbound(msg devruntime.InboundIMMessage, bridge loopBridge) {
	switch msg.ObjectName {
	case "RC:TxtMsg":
		h.broadcast(msg, bridge)
	case "command", "chat_stop", "card_action":
		var meta struct {
			MachineID string `json:"machineId"`
			Agent     string `json:"agent"`
		}
		if json.Unmarshal([]byte(msg.Content), &meta) != nil {
			return
		}
		machineID := strings.TrimSpace(meta.MachineID)
		agentName := strings.TrimSpace(meta.Agent)
		if machineID == "" && agentName == "" {
			return
		}
		h.broadcastTo(msg, bridge, machineID, agentName)
	default:
		// Unified Loop drops chat_stream / RC:SRSMsg / card frames / file
		// frames on the agent side; they are UI/protocol output only.
	}
}

func (h *sharedBridgeHost) broadcast(msg devruntime.InboundIMMessage, bridge loopBridge) {
	h.mu.Lock()
	if h.bridge != bridge {
		h.mu.Unlock()
		return
	}
	subs := make([]*sharedSubscription, 0, len(h.subs))
	for sub := range h.subs {
		subs = append(subs, sub)
	}
	h.mu.Unlock()
	for _, sub := range subs {
		sub.enqueue(msg)
	}
}

func (h *sharedBridgeHost) broadcastTo(msg devruntime.InboundIMMessage, bridge loopBridge, machineID, agentName string) {
	h.mu.Lock()
	if h.bridge != bridge {
		h.mu.Unlock()
		return
	}
	subs := make([]*sharedSubscription, 0, len(h.subs))
	for sub := range h.subs {
		if machineID != "" && !strings.EqualFold(sub.machineID, machineID) {
			continue
		}
		if agentName != "" && !strings.EqualFold(sub.agentName, agentName) {
			continue
		}
		subs = append(subs, sub)
	}
	h.mu.Unlock()
	for _, sub := range subs {
		sub.enqueue(msg)
	}
}

func (h *sharedBridgeHost) bridgeGone(bridge loopBridge) {
	h.mu.Lock()
	if h.bridge != bridge {
		h.mu.Unlock()
		return
	}
	h.bridge = nil
	h.selfUserID = ""
	subs := make([]*sharedSubscription, 0, len(h.subs))
	for sub := range h.subs {
		subs = append(subs, sub)
	}
	h.subs = map[*sharedSubscription]struct{}{}
	h.mu.Unlock()
	for _, sub := range subs {
		sub.Abort()
	}
}

func (h *sharedBridgeHost) remove(sub *sharedSubscription) {
	h.mu.Lock()
	delete(h.subs, sub)
	h.mu.Unlock()
}

func (h *sharedBridgeHost) close() {
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return
	}
	h.closed = true
	bridge := h.bridge
	h.bridge = nil
	h.mu.Unlock()
	if bridge != nil {
		_ = bridge.Close()
	}
}

type sharedSubscription struct {
	hub         *sharedBridgeHost
	bridge      loopBridge
	selfUserID  string
	machineID   string
	agentName   string
	inbound     chan devruntime.InboundIMMessage
	done        chan struct{}
	notify      chan struct{}
	closeOnce   sync.Once
	inboundOnce sync.Once
	mu          sync.Mutex
	queue       []devruntime.InboundIMMessage
	closed      bool
}

func (s *sharedSubscription) Messages() <-chan devruntime.InboundIMMessage { return s.inbound }
func (s *sharedSubscription) SelfUserID() string                           { return s.selfUserID }

func (s *sharedSubscription) SendMessage(ctx context.Context, toUserID, objectName, content string) error {
	if err := s.bridge.SendPrivate(ctx, toUserID, objectName, content); err != nil {
		return err
	}
	// A single RongCloud connection does not echo its own outbound message
	// back into the same connection's inbound stream. Other local agent
	// workers used to have their own connections and did receive it; mirror
	// that delivery locally (Web/external devices still get the real
	// RongCloud copy) so same-account agent traffic reaches its peer worker.
	if s.hub != nil && s.selfUserID != "" && objectName == "RC:TxtMsg" && strings.EqualFold(strings.TrimSpace(toUserID), s.selfUserID) {
		s.hub.deliverLocal(s, devruntime.InboundIMMessage{
			ObjectName: objectName, FromUserID: s.selfUserID, ToUserID: toUserID,
			TargetID: toUserID, ConversationType: 1, Content: content,
		})
	}
	return nil
}

func (s *sharedSubscription) SendMessageTo(ctx context.Context, conversationType int, targetID, objectName, content string) error {
	if err := s.bridge.SendMessageTo(ctx, conversationType, targetID, objectName, content); err != nil {
		return err
	}
	if s.hub == nil || s.selfUserID == "" || objectName != "RC:TxtMsg" {
		return nil
	}
	if conversationType == 1 && !strings.EqualFold(strings.TrimSpace(targetID), s.selfUserID) {
		return nil
	}
	s.hub.deliverLocal(s, devruntime.InboundIMMessage{
		ObjectName: objectName, FromUserID: s.selfUserID, ToUserID: targetID,
		TargetID: targetID, ConversationType: conversationType, Content: content,
	})
	return nil
}

// deliverLocal mirrors one outbound RongCloud message to the other local
// agent workers (never back to the sender worker, matching the old model
// where each agent had its own connection).
func (h *sharedBridgeHost) deliverLocal(from *sharedSubscription, msg devruntime.InboundIMMessage) {
	h.mu.Lock()
	if h.bridge == nil {
		h.mu.Unlock()
		return
	}
	subs := make([]*sharedSubscription, 0, len(h.subs))
	for sub := range h.subs {
		if sub != from {
			subs = append(subs, sub)
		}
	}
	h.mu.Unlock()
	for _, sub := range subs {
		sub.enqueue(msg)
	}
}

func (s *sharedSubscription) enqueue(msg devruntime.InboundIMMessage) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.queue = append(s.queue, msg)
	s.mu.Unlock()
	select {
	case s.notify <- struct{}{}:
	default:
	}
}

func (s *sharedSubscription) pump() {
	defer s.closeInbound()
	for {
		s.mu.Lock()
		if s.closed {
			s.queue = nil
			s.mu.Unlock()
			return
		}
		if len(s.queue) == 0 {
			s.queue = nil
			s.mu.Unlock()
			select {
			case <-s.notify:
			case <-s.done:
				return
			}
			continue
		}
		msg := s.queue[0]
		s.queue[0] = devruntime.InboundIMMessage{}
		s.queue = s.queue[1:]
		s.mu.Unlock()
		select {
		case s.inbound <- msg:
		case <-s.done:
			return
		}
	}
}

func (s *sharedSubscription) Close() {
	s.closeOnce.Do(func() {
		s.mu.Lock()
		s.closed = true
		s.queue = nil
		s.mu.Unlock()
		close(s.done)
		if s.hub != nil {
			s.hub.remove(s)
		}
	})
}

// Abort is called by the bridge fanout when the shared connection dies.
// Closing done wakes the pump and the worker loop without blocking the
// bridge reader on a slow or stopped worker.
func (s *sharedSubscription) Abort() {
	s.closeOnce.Do(func() {
		s.mu.Lock()
		s.closed = true
		s.queue = nil
		s.mu.Unlock()
		close(s.done)
		if s.hub != nil {
			s.hub.remove(s)
		}
	})
}

func (s *sharedSubscription) closeInbound() {
	s.inboundOnce.Do(func() {
		close(s.inbound)
	})
}

type inProcessChild struct {
	pid      int
	cancel   context.CancelFunc
	done     chan struct{}
	mu       sync.Mutex
	err      error
	stopOnce sync.Once
}

func (c *inProcessChild) PID() int { return c.pid }

func (c *inProcessChild) Wait() error {
	<-c.done
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

func (c *inProcessChild) ExitCode() int {
	<-c.done
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err != nil {
		return 1
	}
	return 0
}

func (c *inProcessChild) Stop() error {
	c.stopOnce.Do(func() {
		if c.cancel != nil {
			c.cancel()
		}
	})
	return nil
}

type hybridAgentSpawner struct {
	parentCtx   context.Context
	hub         *sharedBridgeHost
	execSpawner supervisor.SpawnFunc
}

func newHybridAgentSpawner(parentCtx context.Context, exe, version, bridgePath, hubPath string, stderr io.Writer, logf func(format string, args ...interface{})) *hybridAgentSpawner {
	return &hybridAgentSpawner{
		parentCtx:   parentCtx,
		hub:         newSharedBridgeHost(parentCtx, version, bridgePath, hubPath, stderr, logf),
		execSpawner: supervisor.ExecSpawner(exe),
	}
}

func inProcessAgentsDisabled() bool {
	switch strings.ToLower(strings.TrimSpace(envCompat("INPROCESS_AGENTS"))) {
	case "0", "false", "no", "off":
		return true
	}
	return false
}

func (s *hybridAgentSpawner) Spawn(ctx context.Context, spec supervisor.ChildSpec) (supervisor.Child, error) {
	if inProcessAgentsDisabled() || !spec.Creds.UnifiedAccount || strings.TrimSpace(spec.Creds.RongCloudUser) == "" {
		return s.execSpawner(ctx, spec)
	}
	sub, bridge, selfUserID, err := s.hub.subscribe(spec.Creds, spec.Agent)
	if err != nil {
		return nil, err
	}
	workerCtx, cancel := context.WithCancel(s.parentCtx)
	child := &inProcessChild{pid: os.Getpid(), cancel: cancel, done: make(chan struct{})}
	env := mergeWorkerEnv(spec.Env)
	logf := func(format string, args ...interface{}) {
		fmt.Fprintf(spec.Stderr, format+"\n", args...)
	}
	go func() {
		defer close(child.done)
		defer cancel()
		defer sub.Close()
		err := serveAgentRuntime(agentRuntimeConfig{
			creds: spec.Creds, agentName: spec.Agent, model: spec.Model,
			opsSuffix: spec.OpsSuffix, opsAgents: spec.OpsAgents,
			bridge: bridge, selfUserID: selfUserID, transport: sub,
			sendPrivate: sub.SendMessage, sendMessageTo: sub.SendMessageTo,
			appCtx: workerCtx, cancel: cancel,
			stdout: spec.Stdout, stderr: spec.Stderr, logf: logf, env: env,
		})
		child.mu.Lock()
		child.err = err
		child.mu.Unlock()
	}()
	return child, nil
}

func (s *hybridAgentSpawner) Close() {
	s.hub.close()
}

func mergeWorkerEnv(overrides map[string]string) []string {
	overrideKeys := make(map[string]bool, len(overrides))
	for key := range overrides {
		overrideKeys[key] = true
	}
	env := make([]string, 0, len(os.Environ())+len(overrides))
	for _, item := range os.Environ() {
		key := item
		if idx := strings.IndexByte(item, '='); idx >= 0 {
			key = item[:idx]
		}
		if !overrideKeys[key] {
			env = append(env, item)
		}
	}
	keys := make([]string, 0, len(overrides))
	for key := range overrides {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		env = append(env, key+"="+overrides[key])
	}
	return env
}
