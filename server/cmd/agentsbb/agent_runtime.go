package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/agents"
	deviceapi "github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/api"
	devartifacts "github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/artifacts"
	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/modelcatalog"
	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/permissions"
	devruntime "github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/runtime"
	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/state"
	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/stores"
)

type bridgeLoopTransport struct {
	bridge     loopBridge
	selfUserID string
	inbound    chan devruntime.InboundIMMessage
}

func (t *bridgeLoopTransport) pump() {
	defer close(t.inbound)
	for {
		select {
		case <-t.bridge.Done():
			return
		case msg, ok := <-t.bridge.Messages():
			if !ok {
				return
			}
			converted := devruntime.InboundIMMessage{
				ObjectName: msg.ObjectName, FromUserID: msg.FromUserID, ToUserID: msg.ToUserID,
				TargetID: msg.TargetID, ConversationType: msg.ConversationType,
				Content: msg.Content, MessageUID: msg.MessageUID,
			}
			select {
			case t.inbound <- converted:
			case <-t.bridge.Done():
				return
			}
		}
	}
}

func (t *bridgeLoopTransport) Messages() <-chan devruntime.InboundIMMessage { return t.inbound }
func (t *bridgeLoopTransport) SelfUserID() string                           { return t.selfUserID }

func (t *bridgeLoopTransport) SendMessage(ctx context.Context, toUserID, objectName, content string) error {
	return t.bridge.SendPrivate(ctx, toUserID, objectName, content)
}

func (t *bridgeLoopTransport) SendMessageTo(ctx context.Context, conversationType int, targetID, objectName, content string) error {
	return t.bridge.SendMessageTo(ctx, conversationType, targetID, objectName, content)
}

func validOpsSuffix(suffix string) bool {
	if suffix == "" {
		return false
	}
	for _, r := range suffix {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			continue
		}
		return false
	}
	return true
}

func findAgentExecutable(discovered []agents.AgentInfo, name string) string {
	for _, info := range discovered {
		if info.Name == name {
			return info.Path
		}
	}
	return ""
}

func runAgentRuntimeCommand(cmd *cobra.Command, agentName, model, opsSuffix, opsAgents string) error {
	creds, err := loadDeviceCredentials()
	if err != nil {
		return err
	}
	if creds == nil {
		return errors.New("no credentials; run agentsbb register or pair first")
	}
	if creds.CredentialID == "" || creds.DeviceSecret == "" {
		return errors.New("no machine device credential; run agentsbb pair on this device first")
	}

	bridgePath, _ := cmd.Root().PersistentFlags().GetString("bridge-path")
	hubPath, _ := cmd.Root().PersistentFlags().GetString("hub-path")

	appCtx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	serverURL := normalizeServer(creds.ServerURL)
	api := deviceapi.New(serverURL)
	logf := func(format string, args ...interface{}) {
		fmt.Fprintf(cmd.ErrOrStderr(), format+"\n", args...)
	}
	hubEnabled, hubWarn := rcHubSwitchFromEnv()
	if hubWarn != "" {
		logf("rc-hub: %s", hubWarn)
	}
	if hubEnabled {
		persistUnifiedAccount(*creds, logf)
	}
	bridge, selfUserID, err := openRuntimeBridge(appCtx, bridgeOpenConfig{
		creds: *creds, api: api, version: version, bridgePath: bridgePath, hubPath: hubPath,
		stderr: cmd.ErrOrStderr(), hubEnabled: hubEnabled, logf: logf,
	})
	if err != nil {
		return err
	}
	defer func() { _ = bridge.Close() }()
	transport := &bridgeLoopTransport{
		bridge: bridge, selfUserID: selfUserID, inbound: make(chan devruntime.InboundIMMessage, 128),
	}
	go transport.pump()
	return serveAgentRuntime(agentRuntimeConfig{
		creds: *creds, agentName: agentName, model: model, opsSuffix: opsSuffix, opsAgents: opsAgents,
		bridge: bridge, selfUserID: selfUserID, transport: transport,
		appCtx: appCtx, cancel: stop, stdout: cmd.OutOrStdout(), stderr: cmd.ErrOrStderr(), logf: logf,
	})
}

type agentRuntimeConfig struct {
	creds         state.StoredCredentials
	agentName     string
	model         string
	opsSuffix     string
	opsAgents     string
	bridge        loopBridge
	sendPrivate   func(ctx context.Context, toUserID, objectName, content string) error
	sendMessageTo func(ctx context.Context, conversationType int, targetID, objectName, content string) error
	selfUserID    string
	transport     devruntime.LoopTransport
	appCtx        context.Context
	cancel        context.CancelFunc
	stdout        io.Writer
	stderr        io.Writer
	logf          func(format string, args ...interface{})
	env           []string
}

func serveAgentRuntime(cfg agentRuntimeConfig) error {
	creds := cfg.creds
	agentName := cfg.agentName
	model := cfg.model
	opsSuffix := cfg.opsSuffix
	opsAgents := cfg.opsAgents
	bridge := cfg.bridge
	sendPrivate := cfg.sendPrivate
	if sendPrivate == nil && bridge != nil {
		sendPrivate = bridge.SendPrivate
	}
	sendMessageTo := cfg.sendMessageTo
	if sendMessageTo == nil && bridge != nil {
		sendMessageTo = bridge.SendMessageTo
	}
	selfUserID := cfg.selfUserID
	transport := cfg.transport
	stdout := cfg.stdout
	if stdout == nil {
		stdout = io.Discard
	}
	stderr := cfg.stderr
	if stderr == nil {
		stderr = io.Discard
	}
	logf := cfg.logf
	if logf == nil {
		logf = func(format string, args ...interface{}) {
			fmt.Fprintf(stderr, format+"\n", args...)
		}
	}
	if creds.CredentialID == "" || creds.DeviceSecret == "" {
		return errors.New("no machine device credential; run agentsbb pair on this device first")
	}
	api := deviceapi.New(normalizeServer(creds.ServerURL))

	discovered := agents.Discover(nil)
	execPath := ""
	execAgentName := agentName
	identity := agentName
	cwd := ""
	machineOps := false
	var opsBoundAgents []string
	if agentName == "superwagie" {
		// Virtual agent without a CLI: turns go to the local SuperWagie GUI HTTP
		// service (see agentrun.RunSuperWagieTurn).
		execAgentName = "superwagie"
		identity = "superwagie"
		execPath = ""
	} else if agentName == "ops" {
		execAgentName = "opencode"
		identity = "ops"
		opencode, err := ensureOpencodeInstalled(func(format string, args ...interface{}) {
			fmt.Fprintf(stderr, format+"\n", args...)
		})
		if err != nil {
			return err
		}
		execPath = opencode.Path
		base := filepath.Join(state.StateHome(), "ops")
		var workdirOpts opsWorkdirOptions
		if opsSuffix != "" {
			if !validOpsSuffix(opsSuffix) {
				return fmt.Errorf("invalid --ops-suffix %q: only [A-Za-z0-9_-] allowed", opsSuffix)
			}
			cwd = filepath.Join(base, opsSuffix)
			workdirOpts = opsWorkdirOptions{OpsFor: opsSuffix, AgentName: agentNameFromRcUser(opsSuffix)}
		} else {
			cwd = base
			machineOps = true
			for _, name := range strings.Split(opsAgents, ",") {
				if trimmed := strings.TrimSpace(name); trimmed != "" {
					opsBoundAgents = append(opsBoundAgents, trimmed)
				}
			}
			workdirOpts = opsWorkdirOptions{BoundAgents: opsBoundAgents}
		}
		if err := setupOpsWorkdir(cwd, workdirOpts); err != nil {
			return fmt.Errorf("setup ops workdir: %w", err)
		}
	} else {
		execPath = findAgentExecutable(discovered, agentName)
		if execPath == "" {
			return fmt.Errorf("agent CLI %s not found on PATH; run agentsbb agents", agentName)
		}
	}

	effectiveCwd := cwd
	if configured := permissions.WorkDirFor(permissions.LoadSnapshot(permissions.LoadOptions{}), creds.NodeID, agentName); configured != "" {
		effectiveCwd = configured
		if configured != cwd {
			logf("agent work dir: using configured directory %s", configured)
		}
	}

	stateNodeID := creds.NodeID
	if stateNodeID == "" {
		stateNodeID = selfUserID
	}
	processedPath := stores.DefaultProcessedUIDsPath(stateNodeID)
	answeredPath := stores.DefaultAnsweredTurnsPath(stateNodeID)
	var artifactUploadWarned sync.Once
	// Per-node state files. In unified-account mode selfUserID is the shared
	// user account for every agent on this machine, so keying these files by
	// selfUserID would make codex/opencode/ops overwrite each other's sessions
	// and model preferences.
	userModels := stores.NewFileUserModelStore(stores.DefaultUserModelsPath(stateNodeID))
	agentSessions := stores.NewFileAgentSessionStore(stores.DefaultAgentSessionsPath(stateNodeID))
	deviceModel := stores.NewFileAgentDefaultModelStore(stores.DefaultAgentDefaultModelPath(stateNodeID))
	answeredTurns := stores.NewAnsweredTurnStore(stores.AnsweredTurnStoreOpts{Path: answeredPath})
	modelLoader := modelcatalog.NewLoader(modelcatalog.Options{
		AgentName: execAgentName, ExecPath: execPath, Cwd: effectiveCwd,
		Logger: func(message string) { logf("%s", message) },
		ReadAgentDefaultModel: func() string {
			if value, ok := deviceModel.Get(); ok {
				return value
			}
			return ""
		},
	})

	peerMessenger := devruntime.NewPeerMessenger(devruntime.PeerMessengerDeps{
		Send: func(ctx context.Context, toUserID, content string) error {
			return sendPrivate(ctx, toUserID, "RC:TxtMsg", content)
		},
		LookupRoute: func(ctx context.Context, to string) (devruntime.PeerRoute, error) {
			r, err := api.ResolveAgentMessageRoute(ctx, creds.NodeID, creds.CredentialID, creds.DeviceSecret, to)
			if err != nil {
				return devruntime.PeerRoute{}, err
			}
			return devruntime.PeerRoute{
				NodeID: r.Target.NodeID, MachineID: r.Target.MachineID, Agent: r.Target.Agent,
				VirtualTargetID: r.Target.VirtualTargetID, TransportTargetID: r.Target.TransportTargetID,
				UnifiedAccount: r.Target.UnifiedAccount,
				PeerAuth:       r.PeerAuth, PeerAuthExpiresAt: r.PeerAuthExpiresAt,
			}, nil
		},
		AuthSecret: creds.DeviceSecret, AgentNodeID: creds.NodeID, MachineID: creds.MachineID,
		AgentIdentity: identity, AgentTargetID: creds.AgentTargetID, TransportUserID: selfUserID,
		Logf: logf,
	})
	dispatcher := devruntime.NewDispatcher(devruntime.DispatcherDeps{
		Send: func(ctx context.Context, toUserID, objectName, content string) error {
			return sendPrivate(ctx, toUserID, objectName, content)
		},
		SendStream: func(ctx context.Context, conversationType int, conversationID, objectName, content string) error {
			return sendMessageTo(ctx, conversationType, conversationID, objectName, content)
		},
		SelfUserID: selfUserID, NodeID: selfUserID,
		UnifiedAccount: creds.UnifiedAccount, MachineID: creds.MachineID,
		AgentTargetID: creds.AgentTargetID,
		AuthSecret:    creds.DeviceSecret,
		PeerMessenger: peerMessenger,
		AgentName:     execAgentName, AgentIdentity: identity,
		ExecPath: execPath, Cwd: effectiveCwd, RunModel: model,
		ReviseSourceDir: effectiveCwd,
		ArtifactDir:     effectiveCwd,
		Env:             cfg.env,
		UploadArtifact: func(ctx context.Context, artifact devartifacts.ProducedArtifact) (*devruntime.UploadedArtifact, error) {
			if creds.NodeID == "" || creds.CredentialID == "" || creds.DeviceSecret == "" {
				artifactUploadWarned.Do(func() {
					logf("artifact upload disabled: this node has no device credential (pair/register first); agent-produced files cannot be attached")
				})
				return nil, nil
			}
			data, err := os.ReadFile(artifact.Path)
			if err != nil {
				return nil, err
			}
			result, err := api.UploadNodeFile(ctx, creds.NodeID, creds.CredentialID, creds.DeviceSecret, artifact.Name, data)
			if err != nil {
				return nil, err
			}
			name := result.Filename
			if name == "" {
				name = artifact.Name
			}
			contentType := result.Type
			if contentType == "" {
				contentType = "application/octet-stream"
			}
			return &devruntime.UploadedArtifact{URL: result.URL, Name: name, Size: result.Size, Type: contentType}, nil
		},
		NodeVersion: version,
		MachineOps:  machineOps, OpsBoundAgents: opsBoundAgents,
		UserModels: userModels, AgentSessions: agentSessions,
		AgentDefaultModel: deviceModel, AnsweredTurns: answeredTurns,
		LoadModelCatalog: func(ctx context.Context, force bool) (interface{}, []interface{}, error) {
			catalog := modelLoader.Load(ctx, force)
			var defaultModel interface{}
			if catalog.DefaultModel != nil {
				defaultModel = *catalog.DefaultModel
			}
			providers := make([]interface{}, 0, len(catalog.Providers))
			for _, provider := range catalog.Providers {
				providers = append(providers, provider)
			}
			return defaultModel, providers, nil
		},
		PermissionNodeID: creds.NodeID,
		PermissionSnapshot: func() *permissions.Snapshot {
			return permissions.LoadSnapshot(permissions.LoadOptions{})
		},
		ProbeRuntime: func(action string) (string, string) {
			if agentName == "superwagie" {
				return "ready", "superwagie local HTTP service"
			}
			if action == "recover" && agentName == "ops" {
				if installed, err := ensureOpencodeInstalled(logf); err == nil {
					execPath = installed.Path
				}
			}
			if info, err := os.Stat(execPath); err == nil && !info.IsDir() {
				if action == "recover" {
					return "ready", "runtime ready"
				}
				return "ready", "runtime binary present"
			}
			return "not_found", "agent runtime not found on PATH"
		},
		Logf: logf,
	})
	loop := devruntime.NewLoop(devruntime.LoopOptions{
		Transport: transport, Dispatcher: dispatcher, ProcessedUIDsPath: processedPath, Logf: logf,
		UnifiedAccount: creds.UnifiedAccount, MachineID: creds.MachineID, AgentName: identity,
		AgentTargetID: creds.AgentTargetID,
	})
	ipcNodeID := creds.NodeID
	if ipcNodeID == "" {
		ipcNodeID = selfUserID
	}
	if cleanupIPC, err := devruntime.StartPeerIPC(cfg.appCtx, state.StateHome(), ipcNodeID, peerMessenger, logf); err != nil {
		logf("agent message ipc disabled: %v", err)
	} else {
		defer cleanupIPC()
	}

	heartbeatDone := make(chan struct{})
	go func() {
		defer close(heartbeatDone)
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-cfg.appCtx.Done():
				return
			case <-ticker.C:
				_ = api.Heartbeat(cfg.appCtx, creds.NodeID, creds.CredentialID, creds.DeviceSecret)
			}
		}
	}()

	fmt.Fprintln(stdout, "agentsbb run: connected and dispatching")
	runErr := loop.Run(cfg.appCtx)
	unexpectedClose := cfg.appCtx.Err() == nil
	if unexpectedClose && runErr == nil {
		runErr = errors.New("agentsbb run: RongCloud bridge closed unexpectedly")
	}
	if cfg.cancel != nil {
		cfg.cancel()
	}
	if !unexpectedClose {
		loop.Idle()
	}
	loop.Flush()
	answeredTurns.Flush()
	<-heartbeatDone
	return runErr
}
