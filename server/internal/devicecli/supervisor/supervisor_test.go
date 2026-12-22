package supervisor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/agents"
	deviceapi "github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/api"
	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/permissions"
	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/state"
)

func TestPersistUnifiedAccountsWritesKeystore(t *testing.T) {
	dir := t.TempDir()
	ks := &state.Keystore{Path: filepath.Join(dir, "credentials.json")}
	if err := ks.Save(state.StoredCredentials{
		NodeID: "node-1", Token: "tok", CredentialID: "cred-1", DeviceSecret: "sec",
		ServerURL: "https://example.invalid",
	}); err != nil {
		t.Fatal(err)
	}
	s := &Supervisor{opts: Options{Keystore: ks, Stderr: &safeBuffer{}}}
	s.persistUnifiedAccounts([]deviceapi.AgentCredential{{
		Agent: "claude", RongCloudUser: "u_1001", UnifiedAccount: true,
	}})
	creds, err := ks.Load()
	if err != nil || creds == nil {
		t.Fatalf("load: %v %v", creds, err)
	}
	if !creds.UnifiedAccount || creds.RongCloudUser != "u_1001" {
		t.Fatalf("supervisor did not persist unified fields: %+v", creds)
	}
	if creds.Token != "tok" || creds.CredentialID != "cred-1" || creds.DeviceSecret != "sec" {
		t.Fatalf("supervisor persist touched secrets: %+v", creds)
	}
}

type safeBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *safeBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *safeBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

type fakeChild struct {
	pid       int
	done      chan struct{}
	once      sync.Once
	exitErr   error
	stopCalls atomic.Int32
}

func newFakeChild(pid int) *fakeChild {
	return &fakeChild{pid: pid, done: make(chan struct{})}
}

func (c *fakeChild) PID() int { return c.pid }

func (c *fakeChild) Wait() error {
	<-c.done
	return c.exitErr
}

func (c *fakeChild) finish(err error) {
	c.once.Do(func() {
		c.exitErr = err
		close(c.done)
	})
}

func (c *fakeChild) Stop() error {
	c.stopCalls.Add(1)
	c.finish(nil)
	return nil
}

type fakeAPI struct {
	mu              sync.Mutex
	bindCalls       [][]string
	preinstallCalls [][]string
	nodes           []deviceapi.AgentCredential
	snapshot        deviceapi.DeviceControlSnapshot
	pollErr         error
	reports         []deviceapi.DeviceControlReport
	upgrades        []deviceapi.DeviceUpgradeReport
	upgradeErr      error
	pollCount       int
}

func (f *fakeAPI) BindDeviceAgents(_ context.Context, _, _, _ string, list []string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.bindCalls = append(f.bindCalls, append([]string(nil), list...))
	return nil
}

func (f *fakeAPI) PreinstallDeviceAgents(_ context.Context, _, _, _ string, list []string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.preinstallCalls = append(f.preinstallCalls, append([]string(nil), list...))
	return nil
}

func (f *fakeAPI) FetchDeviceNodes(_ context.Context, _, _, _ string) ([]deviceapi.AgentCredential, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]deviceapi.AgentCredential(nil), f.nodes...), nil
}

func (f *fakeAPI) FetchDeviceControl(_ context.Context, _, _, _ string, report deviceapi.DeviceControlReport) (deviceapi.DeviceControlSnapshot, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	report.Observed = append([]deviceapi.ObservedAgentState(nil), report.Observed...)
	f.reports = append(f.reports, report)
	f.pollCount++
	if f.pollErr != nil {
		return deviceapi.DeviceControlSnapshot{}, f.pollErr
	}
	return deviceapi.DeviceControlSnapshot{
		Agents:             append([]deviceapi.AgentControlState(nil), f.snapshot.Agents...),
		OwnerUserID:        f.snapshot.OwnerUserID,
		OwnerUserIDPresent: f.snapshot.OwnerUserIDPresent,
		Upgrade:            f.snapshot.Upgrade,
	}, nil
}

func (f *fakeAPI) setSnapshot(snapshot deviceapi.DeviceControlSnapshot) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.snapshot = deviceapi.DeviceControlSnapshot{
		Agents:             append([]deviceapi.AgentControlState(nil), snapshot.Agents...),
		OwnerUserID:        snapshot.OwnerUserID,
		OwnerUserIDPresent: snapshot.OwnerUserIDPresent,
		Upgrade:            snapshot.Upgrade,
	}
}

func (f *fakeAPI) setPollErr(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pollErr = err
}

func (f *fakeAPI) ReportDeviceUpgrade(_ context.Context, _, _, _ string, report deviceapi.DeviceUpgradeReport) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.upgrades = append(f.upgrades, report)
	return f.upgradeErr
}

func (f *fakeAPI) upgradeReports() []deviceapi.DeviceUpgradeReport {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]deviceapi.DeviceUpgradeReport(nil), f.upgrades...)
}

func (f *fakeAPI) polls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.pollCount
}

func (f *fakeAPI) lastReport() deviceapi.DeviceControlReport {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.reports) == 0 {
		return deviceapi.DeviceControlReport{}
	}
	return f.reports[len(f.reports)-1]
}

type spawnRecord struct {
	spec  ChildSpec
	child *fakeChild
}

type fakeSpawner struct {
	mu      sync.Mutex
	records []*spawnRecord
	nextPID int
}

func (f *fakeSpawner) spawn(_ context.Context, spec ChildSpec) (Child, error) {
	copied := spec
	copied.RunArgs = append([]string(nil), spec.RunArgs...)
	copied.Env = make(map[string]string, len(spec.Env))
	for k, v := range spec.Env {
		copied.Env[k] = v
	}
	f.mu.Lock()
	f.nextPID++
	child := newFakeChild(1000 + f.nextPID)
	f.records = append(f.records, &spawnRecord{spec: copied, child: child})
	f.mu.Unlock()
	return child, nil
}

func (f *fakeSpawner) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.records)
}

func (f *fakeSpawner) forKey(key string) []*spawnRecord {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []*spawnRecord
	for _, rec := range f.records {
		if rec.spec.Key == key {
			out = append(out, rec)
		}
	}
	return out
}

type harness struct {
	t       *testing.T
	sup     *Supervisor
	api     *fakeAPI
	spawner *fakeSpawner
	stdout  *safeBuffer
	stderr  *safeBuffer
	started chan []string
	stopped chan struct{}
	done    chan error
	cancel  context.CancelFunc
}

func newHarness(t *testing.T, nodes []deviceapi.AgentCredential, snapshot deviceapi.DeviceControlSnapshot, mutate func(*Options)) *harness {
	t.Helper()
	api := &fakeAPI{nodes: append([]deviceapi.AgentCredential(nil), nodes...)}
	api.setSnapshot(snapshot)
	spawner := &fakeSpawner{}
	stdout := &safeBuffer{}
	stderr := &safeBuffer{}
	discovered := make([]agents.AgentInfo, 0)
	seen := map[string]bool{}
	for _, node := range nodes {
		if node.Agent == "" || node.Agent == opsAgentName || seen[node.Agent] {
			continue
		}
		seen[node.Agent] = true
		discovered = append(discovered, agents.AgentInfo{Name: node.Agent, Path: "/bin/" + node.Agent})
	}
	opts := Options{
		NodeID: "node_machine", CredentialID: "cred_machine", DeviceSecret: "secret_machine",
		ServerURL: "https://srv.test", Version: "1.3.70", Platform: "linux-x64", Hostname: "host-a",
		InstallDir: "/opt/agentsbb", PermissionSnapshotPath: filepath.Join(t.TempDir(), "agent-permissions.json"),
		API: api, Spawn: spawner.spawn,
		Discover:             func() []agents.AgentInfo { return discovered },
		PollInterval:         10 * time.Millisecond,
		Stdout:               stdout,
		Stderr:               stderr,
		restartBaseDelay:     10 * time.Millisecond,
		restartSlowLaneDelay: 40 * time.Millisecond,
		healthyUptime:        30 * time.Millisecond,
	}
	if mutate != nil {
		mutate(&opts)
	}
	sup := New(opts)
	return &harness{
		t: t, sup: sup, api: api, spawner: spawner, stdout: stdout, stderr: stderr,
		started: make(chan []string, 1), stopped: make(chan struct{}, 1), done: make(chan error, 1),
	}
}

func (h *harness) start() []string {
	h.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	h.cancel = cancel
	go func() { h.done <- h.sup.Run(ctx) }()
	select {
	case keys := <-h.started:
		return keys
	case err := <-h.done:
		h.t.Fatalf("supervisor exited before start: %v", err)
	case <-time.After(2 * time.Second):
		h.t.Fatal("timed out waiting for supervisor start")
	}
	return nil
}

func (h *harness) stop() {
	h.t.Helper()
	if h.cancel == nil {
		return
	}
	h.cancel()
	select {
	case err := <-h.done:
		if err != nil {
			h.t.Fatalf("supervisor exited with error: %v", err)
		}
	case <-time.After(2 * time.Second):
		h.t.Fatal("timed out waiting for supervisor shutdown")
	}
	select {
	case <-h.stopped:
	case <-time.After(time.Second):
		h.t.Fatal("timed out waiting for onStopped")
	}
	h.cancel = nil
}

func waitFor(t *testing.T, timeout time.Duration, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", desc)
}

func ptrInt(v int) *int { return &v }

func TestRestartDelay(t *testing.T) {
	want := []time.Duration{
		1 * time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second,
		16 * time.Second, 5 * time.Minute, 5 * time.Minute,
	}
	for i, expected := range want {
		if got := RestartDelay(i + 1); got != expected {
			t.Fatalf("RestartDelay(%d) = %s, want %s", i+1, got, expected)
		}
	}
}

func TestObservedAgentStates(t *testing.T) {
	entries := []SnapshotEntry{
		{Key: "claude", State: "running", Desired: "running", SeenVersion: ptrInt(7)},
		{Key: "codex", State: "restarting", Desired: "running", Restarts: 2, LastExitCode: ptrInt(1)},
		{Key: "qwen", State: "stopped", Desired: "running", Restarts: 3, LastExitCode: ptrInt(2)},
		{Key: "hermes", State: "stopped", Desired: "stopped", Restarts: 4},
		{Key: "ops@claude_1", State: "running", Desired: "running", SeenVersion: ptrInt(5)},
		{Key: "ops@codex_1", State: "stopped", Desired: "stopped"},
	}
	got := ObservedAgentStates(entries, []string{"claude", "codex", "qwen", "missing-cli"})
	byAgent := make(map[string]deviceapi.ObservedAgentState, len(got))
	for _, item := range got {
		if _, dup := byAgent[item.Agent]; dup {
			t.Fatalf("duplicate observed agent %q", item.Agent)
		}
		byAgent[item.Agent] = item
	}
	if byAgent["claude"].State != "running" || byAgent["claude"].Version != 7 {
		t.Fatalf("claude state = %+v", byAgent["claude"])
	}
	if byAgent["codex"].State != "starting" {
		t.Fatalf("codex state = %+v", byAgent["codex"])
	}
	if byAgent["qwen"].State != "failed" || !strings.Contains(byAgent["qwen"].Error, "连续失败 3 次") || !strings.Contains(byAgent["qwen"].Error, "退出码 2") {
		t.Fatalf("qwen state = %+v", byAgent["qwen"])
	}
	if byAgent["hermes"].State != "stopped" {
		t.Fatalf("hermes state = %+v", byAgent["hermes"])
	}
	if byAgent["ops"].State != "running" || byAgent["ops"].Version != 5 {
		t.Fatalf("ops merged state = %+v", byAgent["ops"])
	}
	if byAgent["missing-cli"].State != "missing" || !strings.Contains(byAgent["missing-cli"].Error, "PATH") {
		t.Fatalf("missing state = %+v", byAgent["missing-cli"])
	}
}

func TestRunSpawnsBoundAgentsAndPerAgentOps(t *testing.T) {
	nodes := []deviceapi.AgentCredential{
		{Agent: "claude", NodeID: "node_claude", Token: "tok_claude", CredentialID: "cred_machine", DeviceSecret: "secret_machine"},
		{Agent: "missing", NodeID: "node_missing", Token: "tok_missing", CredentialID: "cred_machine", DeviceSecret: "secret_machine"},
		{Agent: "ops", NodeID: "node_ops", Token: "tok_ops", CredentialID: "cred_machine", DeviceSecret: "secret_machine"},
		{Agent: "ops", NodeID: "node_ops_claude", Token: "tok_ops_claude", CredentialID: "cred_machine", DeviceSecret: "secret_machine", OpsFor: "claude_rc1"},
	}
	started := make(chan []string, 1)
	stopped := make(chan struct{}, 1)
	h := newHarness(t, nodes, deviceapi.DeviceControlSnapshot{}, func(opts *Options) {
		opts.Model = "test-model"
		opts.Discover = func() []agents.AgentInfo {
			return []agents.AgentInfo{{Name: "claude", Path: "/bin/claude"}}
		}
		opts.OnStarted = func(keys []string) { started <- keys }
		opts.OnStopped = func() { stopped <- struct{}{} }
	})
	h.started, h.stopped = started, stopped
	defer h.stop()
	keys := h.start()
	if strings.Join(keys, ",") != "claude,ops,ops@claude_rc1" {
		t.Fatalf("started keys = %v", keys)
	}
	waitFor(t, time.Second, "three spawned agents", func() bool { return h.spawner.count() == 3 })

	h.api.mu.Lock()
	binds := append([][]string(nil), h.api.bindCalls...)
	h.api.mu.Unlock()
	if len(binds) != 1 || strings.Join(binds[0], ",") != "ops" {
		t.Fatalf("ops auto-bind calls = %v", binds)
	}
	h.api.mu.Lock()
	initialReport := h.api.reports[0]
	h.api.mu.Unlock()
	if len(initialReport.Observed) != 0 {
		t.Fatalf("initial control report unexpectedly carried observed: %+v", initialReport.Observed)
	}

	claude := h.spawner.forKey("claude")
	ops := h.spawner.forKey("ops")
	opsClaude := h.spawner.forKey("ops@claude_rc1")
	if len(claude) != 1 || len(ops) != 1 || len(opsClaude) != 1 {
		t.Fatalf("spawn counts claude=%d ops=%d ops@=%d", len(claude), len(ops), len(opsClaude))
	}
	if got := strings.Join(claude[0].spec.RunArgs, " "); got != "run --agent claude --model test-model" {
		t.Fatalf("claude args = %q", got)
	}
	if got := strings.Join(ops[0].spec.RunArgs, " "); got != "run --agent ops --model test-model --ops-agents claude,missing" {
		t.Fatalf("ops args = %q", got)
	}
	if got := strings.Join(opsClaude[0].spec.RunArgs, " "); got != "run --agent ops --model test-model --ops-suffix claude_rc1" {
		t.Fatalf("ops@ args = %q", got)
	}
	for _, rec := range []*spawnRecord{claude[0], ops[0], opsClaude[0]} {
		if rec.spec.Env["AGENTSBB_SUPERVISED"] != "1" {
			t.Fatalf("%s missing supervised env: %v", rec.spec.Key, rec.spec.Env)
		}
		var creds struct {
			NodeID       string `json:"nodeId"`
			Token        string `json:"token"`
			CredentialID string `json:"credentialId"`
			DeviceSecret string `json:"deviceSecret"`
			ServerURL    string `json:"serverUrl"`
		}
		if err := json.Unmarshal([]byte(rec.spec.Env["AGENTSBB_AGENT_CREDS"]), &creds); err != nil {
			t.Fatalf("decode creds for %s: %v", rec.spec.Key, err)
		}
		if creds.CredentialID != "cred_machine" || creds.DeviceSecret != "secret_machine" || creds.ServerURL != "https://srv.test" {
			t.Fatalf("creds for %s = %+v", rec.spec.Key, creds)
		}
		if rec.spec.Key == "claude" && creds.NodeID != "node_claude" {
			t.Fatalf("claude node = %q", creds.NodeID)
		}
		if rec.spec.Key == "ops@claude_rc1" && creds.NodeID != "node_ops_claude" {
			t.Fatalf("ops@ node = %q", creds.NodeID)
		}
	}
	if _, ok := claude[0].spec.Env["AGENTSBB_OPS_AGENT"]; ok {
		t.Fatalf("claude unexpectedly carries ops env")
	}
	if ops[0].spec.Env["AGENTSBB_OPS_AGENT"] != "1" || opsClaude[0].spec.Env["AGENTSBB_OPS_AGENT"] != "1" {
		t.Fatalf("ops env missing AGENTSBB_OPS_AGENT")
	}
	if _, ok := ops[0].spec.Env["AGENTSBB_OPS_SCOPE"]; ok {
		t.Fatalf("machine ops unexpectedly carries scope")
	}
	if opsClaude[0].spec.Env["AGENTSBB_OPS_SCOPE"] != "claude_rc1" {
		t.Fatalf("ops@ scope = %q", opsClaude[0].spec.Env["AGENTSBB_OPS_SCOPE"])
	}
	if !strings.Contains(h.stdout.String(), "agentsbb supervisor: 3 of 3 agent(s) online") {
		t.Fatalf("stdout = %q", h.stdout.String())
	}
	if !strings.Contains(h.stderr.String(), "agent CLI missing not found on PATH; skipping") {
		t.Fatalf("stderr = %q", h.stderr.String())
	}

	waitFor(t, time.Second, "control poll with observed states", func() bool {
		return h.api.polls() >= 2
	})
	observed := h.api.lastReport().Observed
	byAgent := map[string]deviceapi.ObservedAgentState{}
	for _, item := range observed {
		byAgent[item.Agent] = item
	}
	if byAgent["missing"].State != "missing" {
		t.Fatalf("observed missing = %+v (all=%+v)", byAgent["missing"], observed)
	}
	if byAgent["claude"].State != "running" || byAgent["ops"].State != "running" {
		t.Fatalf("observed running = %+v", observed)
	}
	h.stop()
	for _, rec := range []*spawnRecord{claude[0], ops[0], opsClaude[0]} {
		if rec.child.stopCalls.Load() == 0 {
			t.Fatalf("child %s was not stopped on shutdown", rec.spec.Key)
		}
	}
}

func TestSupervisorPreinstallsAndSpawnsVirtualSuperWagie(t *testing.T) {
	t.Setenv("SUPERWAGIE_PREINSTALL", "1")
	nodes := []deviceapi.AgentCredential{
		{Agent: "superwagie", NodeID: "node_sw", Token: "tok_sw", CredentialID: "cred_machine", DeviceSecret: "secret_machine"},
	}
	started := make(chan []string, 1)
	stopped := make(chan struct{}, 1)
	h := newHarness(t, nodes, deviceapi.DeviceControlSnapshot{}, func(opts *Options) {
		opts.Discover = func() []agents.AgentInfo { return nil }
		opts.OnStarted = func(keys []string) { started <- keys }
		opts.OnStopped = func() { stopped <- struct{}{} }
	})
	h.started, h.stopped = started, stopped
	defer h.stop()
	keys := h.start()
	if strings.Join(keys, ",") != "superwagie" {
		t.Fatalf("started keys = %v", keys)
	}
	waitFor(t, time.Second, "superwagie spawn", func() bool { return h.spawner.count() == 1 })
	spawned := h.spawner.forKey("superwagie")
	if len(spawned) != 1 || strings.Join(spawned[0].spec.RunArgs, " ") != "run --agent superwagie" {
		t.Fatalf("superwagie spawn = %+v", spawned)
	}
	h.api.mu.Lock()
	preinstalls := append([][]string(nil), h.api.preinstallCalls...)
	h.api.mu.Unlock()
	if len(preinstalls) != 1 || strings.Join(preinstalls[0], ",") != "superwagie" {
		t.Fatalf("preinstall calls = %v", preinstalls)
	}
}

func TestInitialStoppedAgentStaysDown(t *testing.T) {
	nodes := []deviceapi.AgentCredential{
		{Agent: "ops", NodeID: "node_ops", CredentialID: "cred_machine", DeviceSecret: "secret_machine"},
	}
	snapshot := deviceapi.DeviceControlSnapshot{Agents: []deviceapi.AgentControlState{
		{Agent: "ops", DesiredState: "stopped", Version: 4},
	}}
	started := make(chan []string, 1)
	stopped := make(chan struct{}, 1)
	h := newHarness(t, nodes, snapshot, func(opts *Options) {
		opts.OnStarted = func(keys []string) { started <- keys }
		opts.OnStopped = func() { stopped <- struct{}{} }
	})
	h.started, h.stopped = started, stopped
	defer h.stop()
	h.start()
	time.Sleep(60 * time.Millisecond)
	if h.spawner.count() != 0 {
		t.Fatalf("expected no spawns for initially stopped agent, got %d", h.spawner.count())
	}
	if !strings.Contains(h.stderr.String(), "stopped by the operator; leaving it down") {
		t.Fatalf("stderr = %q", h.stderr.String())
	}
	h.stop()
}

func TestOperatorControlStartStopAndFailedPoll(t *testing.T) {
	nodes := []deviceapi.AgentCredential{
		{Agent: "claude", NodeID: "node_claude", CredentialID: "cred_machine", DeviceSecret: "secret_machine"},
	}
	snapshot := deviceapi.DeviceControlSnapshot{Agents: []deviceapi.AgentControlState{
		{Agent: "claude", DesiredState: "running", Version: 1},
	}}
	started := make(chan []string, 1)
	stopped := make(chan struct{}, 1)
	h := newHarness(t, nodes, snapshot, func(opts *Options) {
		opts.OnStarted = func(keys []string) { started <- keys }
		opts.OnStopped = func() { stopped <- struct{}{} }
	})
	h.started, h.stopped = started, stopped
	defer h.stop()
	h.start()
	waitFor(t, time.Second, "first spawn", func() bool { return h.spawner.count() == 1 })
	first := h.spawner.forKey("claude")[0]

	h.api.setPollErr(errors.New("server down"))
	h.api.setSnapshot(deviceapi.DeviceControlSnapshot{Agents: []deviceapi.AgentControlState{
		{Agent: "claude", DesiredState: "stopped", Version: 2},
	}})
	pollsBefore := h.api.polls()
	waitFor(t, time.Second, "several failing polls", func() bool { return h.api.polls() >= pollsBefore+3 })
	if first.child.stopCalls.Load() != 0 || h.spawner.count() != 1 {
		t.Fatalf("failed poll affected running child: stops=%d spawns=%d", first.child.stopCalls.Load(), h.spawner.count())
	}

	h.api.setPollErr(nil)
	waitFor(t, time.Second, "operator stop", func() bool { return first.child.stopCalls.Load() > 0 })
	time.Sleep(40 * time.Millisecond)
	if h.spawner.count() != 1 {
		t.Fatalf("stopped agent was respawned: spawns=%d", h.spawner.count())
	}

	h.api.setSnapshot(deviceapi.DeviceControlSnapshot{Agents: []deviceapi.AgentControlState{
		{Agent: "claude", DesiredState: "running", Version: 3},
	}})
	waitFor(t, time.Second, "operator start respawn", func() bool { return h.spawner.count() == 2 })
	second := h.spawner.forKey("claude")[1]
	if second.child.PID() == first.child.PID() {
		t.Fatalf("expected a fresh child after start")
	}

	h.api.setSnapshot(deviceapi.DeviceControlSnapshot{Agents: []deviceapi.AgentControlState{
		{Agent: "claude", DesiredState: "drain", Version: 4},
	}})
	time.Sleep(60 * time.Millisecond)
	if second.child.stopCalls.Load() != 0 || h.spawner.count() != 2 {
		t.Fatalf("unknown action affected child: stops=%d spawns=%d", second.child.stopCalls.Load(), h.spawner.count())
	}
	h.stop()
	if second.child.stopCalls.Load() == 0 {
		t.Fatalf("second child not stopped on shutdown")
	}
}

func TestVersionChangeRestartsOnlyChangedAgent(t *testing.T) {
	nodes := []deviceapi.AgentCredential{
		{Agent: "claude", NodeID: "node_claude", CredentialID: "cred_machine", DeviceSecret: "secret_machine"},
		{Agent: "codex", NodeID: "node_codex", CredentialID: "cred_machine", DeviceSecret: "secret_machine"},
	}
	snapshot := deviceapi.DeviceControlSnapshot{Agents: []deviceapi.AgentControlState{
		{Agent: "claude", DesiredState: "running", Version: 1},
		{Agent: "codex", DesiredState: "running", Version: 1},
	}}
	started := make(chan []string, 1)
	stopped := make(chan struct{}, 1)
	h := newHarness(t, nodes, snapshot, func(opts *Options) {
		opts.OnStarted = func(keys []string) { started <- keys }
		opts.OnStopped = func() { stopped <- struct{}{} }
	})
	h.started, h.stopped = started, stopped
	defer h.stop()
	h.start()
	waitFor(t, time.Second, "two initial spawns", func() bool { return h.spawner.count() == 2 })
	claude1 := h.spawner.forKey("claude")[0]
	codex1 := h.spawner.forKey("codex")[0]

	h.api.setSnapshot(deviceapi.DeviceControlSnapshot{Agents: []deviceapi.AgentControlState{
		{Agent: "claude", DesiredState: "running", Version: 2},
		{Agent: "codex", DesiredState: "running", Version: 1},
	}})
	waitFor(t, time.Second, "claude restart", func() bool { return len(h.spawner.forKey("claude")) == 2 })
	if claude1.child.stopCalls.Load() == 0 {
		t.Fatalf("old claude child was not stopped for restart")
	}
	if codex1.child.stopCalls.Load() != 0 || len(h.spawner.forKey("codex")) != 1 {
		t.Fatalf("codex was affected by claude restart: stops=%d spawns=%d", codex1.child.stopCalls.Load(), len(h.spawner.forKey("codex")))
	}
	h.stop()
}

func TestCrashBackoffAndHealthyReset(t *testing.T) {
	nodes := []deviceapi.AgentCredential{
		{Agent: "claude", NodeID: "node_claude", CredentialID: "cred_machine", DeviceSecret: "secret_machine"},
	}
	snapshot := deviceapi.DeviceControlSnapshot{Agents: []deviceapi.AgentControlState{
		{Agent: "claude", DesiredState: "running", Version: 1},
	}}
	started := make(chan []string, 1)
	stopped := make(chan struct{}, 1)
	h := newHarness(t, nodes, snapshot, func(opts *Options) {
		opts.PollInterval = time.Hour
		opts.OnStarted = func(keys []string) { started <- keys }
		opts.OnStopped = func() { stopped <- struct{}{} }
	})
	h.started, h.stopped = started, stopped
	defer h.stop()
	h.start()
	waitFor(t, time.Second, "first spawn", func() bool { return h.spawner.count() == 1 })
	first := h.spawner.forKey("claude")[0]
	first.child.finish(errors.New("boom"))
	waitFor(t, time.Second, "second spawn after crash", func() bool { return h.spawner.count() == 2 })
	if !strings.Contains(h.stderr.String(), "attempt 1") {
		t.Fatalf("stderr missing first crash log: %q", h.stderr.String())
	}
	second := h.spawner.forKey("claude")[1]
	time.Sleep(45 * time.Millisecond)
	second.child.finish(errors.New("boom2"))
	waitFor(t, time.Second, "third spawn after healthy crash", func() bool { return h.spawner.count() == 3 })
	if got := h.restarts("claude"); got != 1 {
		t.Fatalf("restarts after healthy crash = %d, want reset to 1", got)
	}
	third := h.spawner.forKey("claude")[2]
	third.child.finish(errors.New("boom3"))
	waitFor(t, time.Second, "fourth spawn after quick crash", func() bool { return h.spawner.count() == 4 })
	if got := h.restarts("claude"); got != 2 {
		t.Fatalf("restarts after consecutive crash = %d, want 2", got)
	}
	h.stop()
}

func (h *harness) restarts(key string) int {
	h.sup.mu.Lock()
	defer h.sup.mu.Unlock()
	if entry := h.sup.agents[key]; entry != nil {
		return entry.restarts
	}
	return -1
}

func TestRunErrorsWithoutBoundOrAvailableAgents(t *testing.T) {
	api := &fakeAPI{}
	sup := New(Options{
		API: api, Spawn: (&fakeSpawner{}).spawn,
		Discover: func() []agents.AgentInfo { return nil },
	})
	if err := sup.Run(context.Background()); err == nil || !strings.Contains(err.Error(), "no agents bound") {
		t.Fatalf("empty nodes error = %v", err)
	}
	api.nodes = []deviceapi.AgentCredential{{Agent: "claude", NodeID: "n1", CredentialID: "c1", DeviceSecret: "s1"}}
	api.setSnapshot(deviceapi.DeviceControlSnapshot{})
	if err := sup.Run(context.Background()); err == nil || !strings.Contains(err.Error(), "none of the bound agent CLIs") {
		t.Fatalf("missing CLI error = %v", err)
	}
}

func TestRunPersistsAndMergesPermissionSnapshot(t *testing.T) {
	allowPrivate := false
	allowFs := false
	nodes := []deviceapi.AgentCredential{
		{Agent: "claude", NodeID: "node-1", CredentialID: "cred_machine", DeviceSecret: "secret_machine"},
	}
	snapshot := deviceapi.DeviceControlSnapshot{
		OwnerUserID: "owner-1", OwnerUserIDPresent: true,
		Agents: []deviceapi.AgentControlState{{
			Agent: "claude", NodeID: "node-1", DesiredState: "running", Version: 1,
			AllowPrivate: &allowPrivate, AllowFs: &allowFs, BehaviorPrompt: "规则",
		}},
	}
	started := make(chan []string, 1)
	stopped := make(chan struct{}, 1)
	h := newHarness(t, nodes, snapshot, func(opts *Options) {
		opts.OnStarted = func(keys []string) { started <- keys }
		opts.OnStopped = func() { stopped <- struct{}{} }
	})
	h.started, h.stopped = started, stopped
	defer h.stop()
	h.start()
	path := h.sup.opts.PermissionSnapshotPath
	readSnapshot := func() *permissions.Snapshot {
		data, err := os.ReadFile(path)
		if err != nil {
			return nil
		}
		return permissions.ParseFile(string(data), 0)
	}
	waitFor(t, time.Second, "initial permission snapshot", func() bool {
		snap := readSnapshot()
		if snap == nil || snap.OwnerUserID != "owner-1" || len(snap.Agents) != 1 {
			return false
		}
		entry := snap.Agents[0]
		return entry.AllowPrivate != nil && !*entry.AllowPrivate && entry.AllowFs != nil && !*entry.AllowFs &&
			entry.BehaviorPrompt == "规则"
	})

	// A later poll omitting allowFs keeps the prior false value while updating
	// allowPrivate and behaviorPrompt.
	h.api.setSnapshot(deviceapi.DeviceControlSnapshot{
		OwnerUserID: "", OwnerUserIDPresent: true,
		Agents: []deviceapi.AgentControlState{{
			Agent: "claude", NodeID: "node-1", DesiredState: "running", Version: 2,
			AllowPrivate: boolRef(true),
		}},
	})
	waitFor(t, time.Second, "merged permission snapshot", func() bool {
		snap := readSnapshot()
		if snap == nil || len(snap.Agents) != 1 {
			return false
		}
		entry := snap.Agents[0]
		return snap.OwnerUserID == "" && entry.AllowPrivate != nil && *entry.AllowPrivate &&
			entry.AllowFs != nil && !*entry.AllowFs && entry.Version == 2
	})
}

func boolRef(v bool) *bool { return &v }

func TestRunAddsNewlyBoundAgentWithoutRestart(t *testing.T) {
	nodes := []deviceapi.AgentCredential{
		{Agent: "claude", NodeID: "node_claude", Token: "tok_claude", CredentialID: "cred", DeviceSecret: "secret"},
	}
	started := make(chan []string, 1)
	changed := make(chan []string, 2)
	stopped := make(chan struct{}, 1)
	h := newHarness(t, nodes, deviceapi.DeviceControlSnapshot{}, func(opts *Options) {
		opts.Discover = func() []agents.AgentInfo {
			return []agents.AgentInfo{
				{Name: "claude", Path: "/bin/claude"},
				{Name: "codex", Path: "/bin/codex"},
			}
		}
		opts.OnStarted = func(keys []string) { started <- keys }
		opts.OnAgentsChanged = func(keys []string) { changed <- keys }
		opts.OnStopped = func() { stopped <- struct{}{} }
	})
	h.started, h.stopped = started, stopped
	defer h.stop()
	if keys := h.start(); strings.Join(keys, ",") != "claude" {
		t.Fatalf("initial started keys = %v", keys)
	}
	waitFor(t, time.Second, "initial claude spawn", func() bool { return h.spawner.count() == 1 })

	// Bind a new agent on the server after supervisor startup: next control poll
	// must discover it and launch it without restarting the supervisor.
	h.api.mu.Lock()
	h.api.nodes = append(h.api.nodes, deviceapi.AgentCredential{
		Agent: "codex", NodeID: "node_codex", Token: "tok_codex", CredentialID: "cred", DeviceSecret: "secret",
	})
	h.api.mu.Unlock()

	waitFor(t, time.Second, "new codex spawn", func() bool {
		return len(h.spawner.forKey("codex")) == 1 && h.spawner.count() == 2
	})
	if recs := h.spawner.forKey("codex"); len(recs) != 1 || strings.Join(recs[0].spec.RunArgs, " ") != "run --agent codex" {
		t.Fatalf("codex spawn records = %+v", recs)
	}
	select {
	case keys := <-changed:
		if strings.Join(keys, ",") != "claude,codex" {
			t.Fatalf("changed keys = %v, want [claude codex]", keys)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for OnAgentsChanged")
	}
	select {
	case <-changed:
		t.Fatal("OnAgentsChanged fired more than once for the same new binding")
	case <-time.After(40 * time.Millisecond):
	}
}
