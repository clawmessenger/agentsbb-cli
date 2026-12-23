// Package supervisor owns the device child processes (one run --agent per
// bound RongCloud agent) and reconciles them with the server's desired run
// states polled from /api/claw/device/control.
package supervisor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/agentinfo"
	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/agentrun"
	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/agents"
	deviceapi "github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/api"
	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/permissions"
	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/state"
)

const (
	RestartBaseDelay     = time.Second
	RestartMaxDelay      = 60 * time.Second
	RestartBackoffAfter  = 5
	RestartSlowLaneDelay = 5 * time.Minute
	HealthyUptime        = 60 * time.Second
	// Keep permission changes close to real time: the control poll is what
	// delivers allowFs updates from the server to the device snapshot.
	DefaultControlPoll  = 3 * time.Second
	opsAgentName        = "ops"
	superWagieAgentName = "superwagie"
)

type API interface {
	FetchDeviceNodes(ctx context.Context, nodeID, credentialID, secret string) ([]deviceapi.AgentCredential, error)
	BindDeviceAgents(ctx context.Context, nodeID, credentialID, secret string, agents []string) error
	PreinstallDeviceAgents(ctx context.Context, nodeID, credentialID, secret string, agents []string) error
	FetchDeviceControl(ctx context.Context, nodeID, credentialID, secret string, report deviceapi.DeviceControlReport) (deviceapi.DeviceControlSnapshot, error)
	ReportDeviceUpgrade(ctx context.Context, nodeID, credentialID, secret string, report deviceapi.DeviceUpgradeReport) error
}

type Child interface {
	PID() int
	Wait() error
	Stop() error
}

// ExitCoder is implemented by children that can report the process exit code
// once Wait has returned. Children that do not implement it report -1 on error.
type ExitCoder interface {
	ExitCode() int
}

// ChildSpec is everything the supervisor passes to one run --agent child.
type ChildSpec struct {
	Agent     string
	Key       string
	RunArgs   []string
	Model     string
	OpsSuffix string
	OpsAgents string
	Creds     state.StoredCredentials
	Env       map[string]string
	Stdout    io.Writer
	Stderr    io.Writer
}

type SpawnFunc func(ctx context.Context, spec ChildSpec) (Child, error)

type Options struct {
	NodeID                 string
	CredentialID           string
	DeviceSecret           string
	ServerURL              string
	Version                string
	Platform               string
	Hostname               string
	InstallDir             string
	Workdir                string
	PermissionSnapshotPath string
	Model                  string
	UpgradeTarget          string
	UpgradeInflightPath    string
	UpgradeHTTPClient      *http.Client
	Relaunch               func(target string, waitPID int, model, workdir string) error
	AgentCliInfoProbe      *agentinfo.Probe
	API                    API
	Spawn                  SpawnFunc
	Discover               func() []agents.AgentInfo
	PollInterval           time.Duration
	Stdout                 io.Writer
	Stderr                 io.Writer
	OnStarted              func(agentKeys []string)
	OnAgentsChanged        func(agentKeys []string)
	OnStopped              func()
	// Keystore receives unified-account fields from node credentials so
	// terminal commands (doctor/status) can attach/probe without agent env.
	Keystore *state.Keystore

	// Test hooks; zero values fall back to the package constants above.
	restartBaseDelay     time.Duration
	restartSlowLaneDelay time.Duration
	healthyUptime        time.Duration
	upgradeIdle          time.Duration
	upgradeQuietPolls    int
	upgradeReportRetries int
}

type managedAgent struct {
	key            string
	agentType      string
	agent          deviceapi.AgentCredential
	runArgs        []string
	model          string
	opsSuffix      string
	opsAgents      string
	creds          state.StoredCredentials
	opsScope       string
	desired        string
	seenVersion    *int
	state          string
	restarts       int
	lastExitCode   *int
	child          Child
	startedAt      time.Time
	restartTimer   *time.Timer
	pendingRestart bool
	stopRequested  bool
}

type Supervisor struct {
	opts                Options
	mu                  sync.Mutex
	agents              map[string]*managedAgent
	order               []string
	bound               []string
	wg                  sync.WaitGroup
	stopping            bool
	stopOnce            sync.Once
	permissionSignature string
	lastActivityAt      int64
	shutdownCh          chan struct{}
	shutdownOnce        sync.Once
	upgradeMu           sync.Mutex
	upgrading           bool
	claimedGeneration   int
	waitingGeneration   int
	quietPolls          int
	pendingReports      map[int]pendingUpgradeReport
}

func New(opts Options) *Supervisor {
	if opts.PollInterval <= 0 {
		opts.PollInterval = DefaultControlPoll
	}
	if opts.Stdout == nil {
		opts.Stdout = io.Discard
	}
	if opts.Stderr == nil {
		opts.Stderr = io.Discard
	}
	if opts.Discover == nil {
		opts.Discover = func() []agents.AgentInfo { return agents.Discover(nil) }
	}
	if opts.restartBaseDelay <= 0 {
		opts.restartBaseDelay = RestartBaseDelay
	}
	if opts.restartSlowLaneDelay <= 0 {
		opts.restartSlowLaneDelay = RestartSlowLaneDelay
	}
	if opts.healthyUptime <= 0 {
		opts.healthyUptime = HealthyUptime
	}
	if opts.upgradeIdle <= 0 {
		opts.upgradeIdle = DefaultUpgradeIdle
	}
	if opts.upgradeQuietPolls <= 0 {
		opts.upgradeQuietPolls = DefaultUpgradeQuietPolls
	}
	if opts.upgradeReportRetries <= 0 {
		opts.upgradeReportRetries = DefaultUpgradeReportRetries
	}
	s := &Supervisor{
		opts: opts, agents: map[string]*managedAgent{},
		shutdownCh: make(chan struct{}), pendingReports: map[int]pendingUpgradeReport{},
	}
	s.markActivity()
	return s
}

// RestartDelay returns the backoff delay for the Nth consecutive restart.
func RestartDelay(restarts int) time.Duration {
	if restarts > RestartBackoffAfter {
		return RestartSlowLaneDelay
	}
	if restarts < 1 {
		restarts = 1
	}
	delay := RestartBaseDelay * (1 << (restarts - 1))
	if delay > RestartMaxDelay {
		return RestartMaxDelay
	}
	return delay
}

func (s *Supervisor) restartDelay(restarts int) time.Duration {
	if restarts > RestartBackoffAfter {
		return s.opts.restartSlowLaneDelay
	}
	if restarts < 1 {
		restarts = 1
	}
	delay := s.opts.restartBaseDelay * (1 << (restarts - 1))
	if delay > RestartMaxDelay && s.opts.restartBaseDelay == RestartBaseDelay {
		return RestartMaxDelay
	}
	return delay
}

func supervisedKey(agent deviceapi.AgentCredential) string {
	if agent.Agent == opsAgentName && agent.OpsFor != "" {
		return opsAgentName + "@" + agent.OpsFor
	}
	return agent.Agent
}

func controlKeyFor(supervisedKeyName string) string {
	if strings.HasPrefix(supervisedKeyName, opsAgentName+"@") {
		return opsAgentName
	}
	return supervisedKeyName
}

type controlIntent struct {
	state   string
	version int
}

func controlIntents(snapshot deviceapi.DeviceControlSnapshot) map[string]controlIntent {
	desired := make(map[string]controlIntent, len(snapshot.Agents))
	for _, item := range snapshot.Agents {
		if item.Agent == "" {
			continue
		}
		// Forward compatibility: ignore unknown actions such as a future
		// "drain" instead of treating them as running or stopped.
		if item.DesiredState != "running" && item.DesiredState != "stopped" {
			continue
		}
		desired[item.Agent] = controlIntent{state: item.DesiredState, version: item.Version}
	}
	return desired
}

func (s *Supervisor) controlReport(observed []deviceapi.ObservedAgentState) deviceapi.DeviceControlReport {
	return deviceapi.DeviceControlReport{
		Version: s.opts.Version, Platform: s.opts.Platform, Hostname: s.opts.Hostname,
		InstallDir: s.opts.InstallDir, Observed: observed,
	}
}

func (s *Supervisor) logf(format string, args ...interface{}) {
	fmt.Fprintf(s.opts.Stderr, format, args...)
}

func (s *Supervisor) Run(ctx context.Context) error {
	if s.opts.API == nil || s.opts.Spawn == nil {
		return errors.New("supervisor: API and Spawn are required")
	}
	// Best-effort auto-bind of the built-in ops agent so every device gets ops
	// capability; the server-side binding is idempotent.
	if err := s.opts.API.BindDeviceAgents(ctx, s.opts.NodeID, s.opts.CredentialID, s.opts.DeviceSecret, []string{opsAgentName}); err != nil {
		s.logf("ops auto-bind failed: %v\n", err)
	}
	// Preinstall the virtual superwagie agent so it appears in the C-side app
	// conversation list. Opt out with SUPERWAGIE_PREINSTALL=0; failures are
	// non-fatal and must never block the other agents.
	if strings.TrimSpace(os.Getenv("SUPERWAGIE_PREINSTALL")) != "0" {
		if err := s.opts.API.PreinstallDeviceAgents(ctx, s.opts.NodeID, s.opts.CredentialID, s.opts.DeviceSecret, []string{superWagieAgentName}); err != nil {
			s.logf("superwagie preinstall failed: %v\n", err)
		}
	}
	nodes, err := s.opts.API.FetchDeviceNodes(ctx, s.opts.NodeID, s.opts.CredentialID, s.opts.DeviceSecret)
	if err != nil {
		return err
	}
	s.persistUnifiedAccounts(nodes)
	if len(nodes) == 0 {
		return errors.New("no agents bound to this device; select and bind agents in the web binding dialog first")
	}

	found := make(map[string]bool)
	for _, info := range s.opts.Discover() {
		found[info.Name] = true
	}
	initialSnapshot, controlErr := s.opts.API.FetchDeviceControl(ctx, s.opts.NodeID, s.opts.CredentialID, s.opts.DeviceSecret, s.controlReport(nil))
	if controlErr != nil {
		s.logf("supervisor: initial control poll failed: %v\n", controlErr)
	}
	initialDesired := map[string]controlIntent{}
	if controlErr == nil {
		s.applyPermissionSnapshot(initialSnapshot)
		initialDesired = controlIntents(initialSnapshot)
	}

	seenBound := make(map[string]bool)
	opsBoundNames := make([]string, 0, len(nodes))
	for _, node := range nodes {
		if node.Agent == "" || seenBound[node.Agent] {
			continue
		}
		seenBound[node.Agent] = true
		s.bound = append(s.bound, node.Agent)
		if node.Agent != opsAgentName {
			opsBoundNames = append(opsBoundNames, node.Agent)
		}
	}

	for _, node := range nodes {
		if entry := s.newManagedAgentLocked(node, initialDesired, opsBoundNames, found); entry != nil {
			s.agents[entry.key] = entry
			s.order = append(s.order, entry.key)
		}
	}

	if len(s.agents) == 0 {
		return errors.New("none of the bound agent CLIs is available on this machine's PATH")
	}
	defer s.shutdown()

	runningCount := 0
	for _, key := range s.order {
		if s.agents[key].desired == "running" {
			runningCount++
		}
	}
	fmt.Fprintf(s.opts.Stdout, "agentsbb supervisor: %d of %d agent(s) online\n", runningCount, len(s.agents))

	s.mu.Lock()
	for _, key := range s.order {
		entry := s.agents[key]
		if entry.desired == "running" {
			s.launchLocked(entry)
		} else {
			s.logf("agent %s is stopped by the operator; leaving it down\n", entry.agentType)
		}
	}
	s.mu.Unlock()
	if s.opts.OnStarted != nil {
		s.opts.OnStarted(append([]string(nil), s.order...))
	}

	ticker := time.NewTicker(s.opts.PollInterval)
	defer ticker.Stop()
	go s.finishInflightUpgrade()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-s.shutdownCh:
			return nil
		case <-ticker.C:
			s.pollOnce(ctx)
		}
	}
}

// SnapshotEntry is the subset of managed-agent state needed for device
// observations. It is exported so the mapping can be unit-tested as a pure
// function.
type SnapshotEntry struct {
	Key          string
	State        string
	Desired      string
	Restarts     int
	LastExitCode *int
	SeenVersion  *int
}

// ObservedAgentStates maps supervisor runtime state to the observed receipt
// posted with every control poll.
func ObservedAgentStates(entries []SnapshotEntry, boundAgents []string) []deviceapi.ObservedAgentState {
	byAgent := make(map[string]deviceapi.ObservedAgentState)
	rank := func(state string) int {
		switch state {
		case "running":
			return 3
		case "starting":
			return 2
		default:
			return 1
		}
	}
	for _, entry := range entries {
		agentName := controlKeyFor(entry.Key)
		stateName := "stopped"
		errText := ""
		switch {
		case entry.State == "running":
			stateName = "running"
		case entry.State == "restarting":
			stateName = "starting"
		case entry.Desired == "running" && entry.Restarts > 0:
			stateName = "failed"
			errText = fmt.Sprintf("已连续失败 %d 次", entry.Restarts)
			if entry.LastExitCode != nil {
				errText += fmt.Sprintf("，最近退出码 %d", *entry.LastExitCode)
			}
		}
		version := 0
		if entry.SeenVersion != nil {
			version = *entry.SeenVersion
		}
		next := deviceapi.ObservedAgentState{Agent: agentName, State: stateName, Version: version, Error: errText}
		if prev, ok := byAgent[agentName]; !ok || rank(next.State) > rank(prev.State) {
			byAgent[agentName] = next
		}
	}
	for _, agentName := range boundAgents {
		if agentName == "" {
			continue
		}
		if _, ok := byAgent[agentName]; ok {
			continue
		}
		byAgent[agentName] = deviceapi.ObservedAgentState{
			Agent: agentName, State: "missing", Version: 0,
			Error: fmt.Sprintf("本机 PATH 上没有 %s 命令，supervisor 无法拉起", agentName),
		}
	}
	names := make([]string, 0, len(byAgent))
	for name := range byAgent {
		names = append(names, name)
	}
	sort.Strings(names)
	out := make([]deviceapi.ObservedAgentState, 0, len(names))
	for _, name := range names {
		out = append(out, byAgent[name])
	}
	return out
}

func (s *Supervisor) snapshotEntriesLocked() []SnapshotEntry {
	entries := make([]SnapshotEntry, 0, len(s.order))
	for _, key := range s.order {
		entry := s.agents[key]
		entries = append(entries, SnapshotEntry{
			Key: entry.key, State: entry.state, Desired: entry.desired, Restarts: entry.restarts,
			LastExitCode: entry.lastExitCode, SeenVersion: entry.seenVersion,
		})
	}
	return entries
}

func (s *Supervisor) pollOnce(ctx context.Context) {
	s.flushPendingReports()
	s.mu.Lock()
	boundCopy := append([]string(nil), s.bound...)
	observed := ObservedAgentStates(s.snapshotEntriesLocked(), boundCopy)
	s.mu.Unlock()
	if probe := s.opts.AgentCliInfoProbe; probe != nil {
		probe.Refresh(boundCopy, false)
		infoByAgent := probe.Snapshot()
		for i := range observed {
			if info, ok := infoByAgent[observed[i].Agent]; ok {
				observed[i].CLIPath = info.CLIPath
				observed[i].CLIVersion = info.CLIVersion
			}
		}
	}
	snapshot, err := s.opts.API.FetchDeviceControl(ctx, s.opts.NodeID, s.opts.CredentialID, s.opts.DeviceSecret, s.controlReport(observed))
	if err != nil {
		s.logf("supervisor: control poll failed: %v\n", err)
		return
	}
	s.applyPermissionSnapshot(snapshot)
	desired := controlIntents(snapshot)
	addedKeys := s.refreshBoundAgents(ctx, desired)
	s.mu.Lock()
	if s.stopping {
		s.mu.Unlock()
		return
	}
	s.applyControlStatesLocked(desired)
	allKeys := append([]string(nil), s.order...)
	s.mu.Unlock()
	if len(addedKeys) > 0 && s.opts.OnAgentsChanged != nil {
		s.opts.OnAgentsChanged(allKeys)
	}
	s.handleUpgradeIntent(snapshot.Upgrade)
}

func (s *Supervisor) applyPermissionSnapshot(control deviceapi.DeviceControlSnapshot) {
	next := permissions.FromControl(control, time.Now().UnixMilli())
	previous := permissions.LoadSnapshot(permissions.LoadOptions{Path: s.opts.PermissionSnapshotPath})
	merged := permissions.MergeSnapshot(previous, *next)
	signature := permissions.Signature(&merged)
	if signature == s.permissionSignature {
		return
	}
	if _, err := permissions.WriteSnapshot(merged, s.opts.PermissionSnapshotPath); err != nil {
		s.logf("supervisor: permission snapshot write failed: %v\n", err)
		return
	}
	s.permissionSignature = signature
	for _, entry := range merged.Agents {
		if entry.Agent == "" {
			continue
		}
		restriction := permissions.FsRestrictionFor(&merged, entry.NodeID, entry.Agent)
		if path := agentrun.SyncAgentPermissionConfig(entry.Agent, restriction.Restricted); path != "" {
			s.logf("supervisor: synced opencode config %s (fsRestricted=%v)\n", path, restriction.Restricted)
		}
	}
}

func (s *Supervisor) applyControlStatesLocked(desired map[string]controlIntent) {
	for _, key := range s.order {
		entry := s.agents[key]
		intent, ok := desired[controlKeyFor(key)]
		if !ok {
			continue
		}
		versionChanged := entry.seenVersion != nil && *entry.seenVersion != intent.version
		v := intent.version
		entry.seenVersion = &v
		if intent.state == "stopped" {
			s.stopAgentLocked(entry)
			continue
		}
		if versionChanged && entry.desired == "running" && entry.state == "running" {
			s.restartAgentLocked(entry)
			continue
		}
		s.startAgentLocked(entry)
	}
}

// newManagedAgentLocked builds the managed process description for one bound
// agent node. It returns nil when the node should not be supervised (unknown
// CLI or duplicate key). Caller must hold s.mu.
func (s *Supervisor) newManagedAgentLocked(
	node deviceapi.AgentCredential,
	desiredStates map[string]controlIntent,
	opsBoundNames []string,
	found map[string]bool,
) *managedAgent {
	if node.Agent == "" {
		return nil
	}
	if node.Agent != opsAgentName && node.Agent != superWagieAgentName && !found[node.Agent] {
		s.logf("agent CLI %s not found on PATH; skipping\n", node.Agent)
		return nil
	}
	key := supervisedKey(node)
	if _, exists := s.agents[key]; exists {
		return nil
	}
	runArgs := []string{"run", "--agent", node.Agent}
	runModel := s.opts.Model
	if s.opts.Model != "" {
		runArgs = append(runArgs, "--model", s.opts.Model)
	}
	opsScope := ""
	opsSuffix := ""
	opsAgents := ""
	if node.Agent == opsAgentName && node.OpsFor != "" {
		runArgs = append(runArgs, "--ops-suffix", node.OpsFor)
		opsScope = node.OpsFor
		opsSuffix = node.OpsFor
	}
	if node.Agent == opsAgentName && node.OpsFor == "" && len(opsBoundNames) > 0 {
		opsAgents = strings.Join(opsBoundNames, ",")
		runArgs = append(runArgs, "--ops-agents", opsAgents)
	}
	creds := state.StoredCredentials{
		NodeID: node.NodeID, Token: node.Token, CredentialID: node.CredentialID,
		DeviceSecret: node.DeviceSecret, ServerURL: s.opts.ServerURL,
		MachineID: node.MachineID, UnifiedAccount: node.UnifiedAccount,
		AgentTargetID: node.AgentTargetID, RongCloudUser: node.RongCloudUser,
	}
	desired := "running"
	var seenVersion *int
	if intent, ok := desiredStates[controlKeyFor(key)]; ok {
		desired = intent.state
		v := intent.version
		seenVersion = &v
	}
	entryState := "stopped"
	if desired == "running" {
		entryState = "running"
	}
	return &managedAgent{
		key: key, agentType: node.Agent, agent: node, runArgs: runArgs, creds: creds,
		model: runModel, opsSuffix: opsSuffix, opsAgents: opsAgents,
		opsScope: opsScope, desired: desired, seenVersion: seenVersion, state: entryState,
	}
}

// persistUnifiedAccounts merges the latest unified-account fields from node
// credentials into the keystore (never token/secret; no credentials logged).
func (s *Supervisor) persistUnifiedAccounts(nodes []deviceapi.AgentCredential) {
	if s.opts.Keystore == nil {
		return
	}
	for _, node := range nodes {
		if node.RongCloudUser == "" && !node.UnifiedAccount {
			continue
		}
		if err := s.opts.Keystore.MergeUnifiedAccount(node.UnifiedAccount, node.RongCloudUser, ""); err != nil {
			s.logf("supervisor: persist unified account fields failed: %v\n", err)
		}
	}
}

// refreshBoundAgents re-reads the device's bound agent list so bindings made
// after the supervisor started are picked up without a manual CLI restart.
// It only adds newly bound agents; existing processes are left untouched.
func (s *Supervisor) refreshBoundAgents(ctx context.Context, desired map[string]controlIntent) []string {
	nodes, err := s.opts.API.FetchDeviceNodes(ctx, s.opts.NodeID, s.opts.CredentialID, s.opts.DeviceSecret)
	if err != nil {
		s.logf("supervisor: refresh bound agents failed: %v\n", err)
		return nil
	}
	s.persistUnifiedAccounts(nodes)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopping {
		return nil
	}
	known := make(map[string]bool, len(s.bound))
	for _, name := range s.bound {
		known[name] = true
	}
	newNames := make(map[string]bool)
	for _, node := range nodes {
		if node.Agent == "" || known[node.Agent] {
			continue
		}
		known[node.Agent] = true
		newNames[node.Agent] = true
		s.bound = append(s.bound, node.Agent)
	}
	if len(newNames) == 0 {
		return nil
	}
	opsBoundNames := make([]string, 0, len(s.bound))
	for _, name := range s.bound {
		if name != opsAgentName {
			opsBoundNames = append(opsBoundNames, name)
		}
	}
	found := make(map[string]bool)
	for _, info := range s.opts.Discover() {
		found[info.Name] = true
	}
	addedKeys := make([]string, 0, len(newNames))
	for _, node := range nodes {
		if !newNames[node.Agent] {
			continue
		}
		entry := s.newManagedAgentLocked(node, desired, opsBoundNames, found)
		if entry == nil {
			continue
		}
		s.agents[entry.key] = entry
		s.order = append(s.order, entry.key)
		addedKeys = append(addedKeys, entry.key)
		s.logf("supervisor: newly bound agent %s detected; starting it\n", entry.key)
		if entry.desired == "running" {
			s.launchLocked(entry)
		} else {
			s.logf("agent %s is stopped by the operator; leaving it down\n", entry.agentType)
		}
	}
	return addedKeys
}

func (s *Supervisor) cancelTimerLocked(entry *managedAgent) {
	if entry.restartTimer != nil {
		entry.restartTimer.Stop()
		entry.restartTimer = nil
	}
}

func (s *Supervisor) stopAgentLocked(entry *managedAgent) {
	if entry.desired == "stopped" && entry.child == nil {
		s.cancelTimerLocked(entry)
		return
	}
	entry.desired = "stopped"
	s.cancelTimerLocked(entry)
	entry.state = "stopped"
	s.requestStopLocked(entry)
}

func (s *Supervisor) startAgentLocked(entry *managedAgent) {
	if entry.desired == "running" {
		return
	}
	entry.desired = "running"
	s.cancelTimerLocked(entry)
	entry.restarts = 0
	s.launchLocked(entry)
}

func (s *Supervisor) restartAgentLocked(entry *managedAgent) {
	entry.restarts = 0
	entry.desired = "running"
	s.cancelTimerLocked(entry)
	if entry.child == nil {
		s.launchLocked(entry)
		return
	}
	entry.pendingRestart = true
	s.requestStopLocked(entry)
}

func (s *Supervisor) requestStopLocked(entry *managedAgent) {
	if entry.child == nil || entry.stopRequested {
		return
	}
	entry.stopRequested = true
	child := entry.child
	_ = child.Stop()
}

func (s *Supervisor) scheduleTimerLocked(entry *managedAgent, delay time.Duration, resetBudget bool) {
	if entry.restartTimer != nil {
		entry.restartTimer.Stop()
	}
	var timer *time.Timer
	timer = time.AfterFunc(delay, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if entry.restartTimer != timer {
			return
		}
		entry.restartTimer = nil
		if s.stopping || entry.desired != "running" || entry.child != nil {
			return
		}
		if resetBudget {
			entry.restarts = 0
		}
		s.launchLocked(entry)
	})
	entry.restartTimer = timer
}

func (s *Supervisor) launchLocked(entry *managedAgent) {
	if s.stopping || entry.desired != "running" || entry.child != nil {
		return
	}
	env := map[string]string{
		"AGENTSBB_SUPERVISED": "1",
	}
	rawCreds, _ := json.Marshal(entry.creds)
	env["AGENTSBB_AGENT_CREDS"] = string(rawCreds)
	if entry.agentType == opsAgentName {
		env["AGENTSBB_OPS_AGENT"] = "1"
		if entry.opsScope != "" {
			env["AGENTSBB_OPS_SCOPE"] = entry.opsScope
		}
	}
	spec := ChildSpec{
		Agent: entry.agentType, Key: entry.key, RunArgs: append([]string(nil), entry.runArgs...),
		Model: entry.model, OpsSuffix: entry.opsSuffix, OpsAgents: entry.opsAgents,
		Creds: entry.creds, Env: env,
		Stdout: &prefixWriter{prefix: "[" + entry.key + "] ", w: s.opts.Stdout, onWrite: s.markActivity},
		Stderr: &prefixWriter{prefix: "[" + entry.key + "] ", w: s.opts.Stderr, onWrite: s.markActivity},
	}
	child, err := s.opts.Spawn(context.Background(), spec)
	if err != nil {
		entry.state = "restarting"
		entry.restarts++
		delay := s.restartDelay(entry.restarts)
		s.logf("supervisor: failed to start agent %s: %v; restarting in %s (attempt %d)\n", entry.key, err, delay, entry.restarts)
		s.scheduleTimerLocked(entry, delay, false)
		return
	}
	entry.child = child
	entry.stopRequested = false
	entry.state = "running"
	entry.startedAt = time.Now()
	s.markActivity()
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		waitErr := child.Wait()
		s.mu.Lock()
		defer s.mu.Unlock()
		if entry.child != child {
			return
		}
		entry.child = nil
		entry.stopRequested = false
		code := 0
		if waitErr != nil {
			code = -1
			if ec, ok := child.(ExitCoder); ok {
				code = ec.ExitCode()
			}
		}
		entry.lastExitCode = &code
		if s.stopping || entry.desired == "stopped" {
			entry.state = "stopped"
			return
		}
		if entry.pendingRestart {
			entry.pendingRestart = false
			entry.state = "stopped"
			s.scheduleTimerLocked(entry, s.opts.restartBaseDelay, true)
			return
		}
		uptime := time.Since(entry.startedAt)
		if uptime >= s.opts.healthyUptime {
			entry.restarts = 1
		} else {
			entry.restarts++
		}
		delay := s.restartDelay(entry.restarts)
		entry.state = "restarting"
		s.logf("agent %s exited (code=%d) after %s, restarting in %s (attempt %d)\n", entry.key, code, uptime.Round(time.Millisecond), delay, entry.restarts)
		s.scheduleTimerLocked(entry, delay, false)
	}()
}

func (s *Supervisor) shutdown() {
	s.stopOnce.Do(func() {
		s.mu.Lock()
		s.stopping = true
		toStop := make([]Child, 0, len(s.agents))
		for _, entry := range s.agents {
			s.cancelTimerLocked(entry)
			entry.pendingRestart = false
			entry.desired = "stopped"
			entry.state = "stopped"
			if entry.child != nil && !entry.stopRequested {
				entry.stopRequested = true
				toStop = append(toStop, entry.child)
			}
		}
		s.mu.Unlock()
		for _, child := range toStop {
			_ = child.Stop()
		}
		s.wg.Wait()
		if s.opts.OnStopped != nil {
			s.opts.OnStopped()
		}
	})
}

type prefixWriter struct {
	prefix  string
	w       io.Writer
	mu      sync.Mutex
	onWrite func()
}

func (p *prefixWriter) Write(data []byte) (int, error) {
	if p.onWrite != nil {
		p.onWrite()
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	_, err := p.w.Write(append([]byte(p.prefix), data...))
	return len(data), err
}
