package permissions

import (
	"os"
	"path/filepath"
	"testing"

	deviceapi "github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/api"
)

func boolPtr(v bool) *bool { return &v }

func deviceControlFixture() deviceapi.DeviceControlSnapshot {
	return deviceapi.DeviceControlSnapshot{
		OwnerUserID: "owner-1", OwnerUserIDPresent: true,
		Agents: []deviceapi.AgentControlState{{
			Agent: "claude", NodeID: "node-1", AllowPrivate: boolPtr(false),
			AllowFs: boolPtr(true), BehaviorPrompt: "规则", Version: 1,
		}},
	}
}

func TestParseControlPermissionsAndMerge(t *testing.T) {
	raw := map[string]interface{}{
		"data": map[string]interface{}{
			"ownerUserId": "owner-1",
			"agents": []interface{}{
				map[string]interface{}{
					"agent": "claude", "nodeId": "node-1", "allowPrivate": false,
					"allowGroup": true, "allowFs": false, "behaviorPrompt": "规则", "version": float64(3),
				},
				map[string]interface{}{
					"agent": "codex", "node_id": "node-2", "allow_private": true, "allow_fs": true,
				},
				map[string]interface{}{},
			},
		},
	}
	snapshot := ParseControlPermissions(raw, 1000)
	if snapshot == nil || snapshot.OwnerUserID != "owner-1" || !snapshot.OwnerUserIDPresent || len(snapshot.Agents) != 2 {
		t.Fatalf("parsed snapshot = %+v", snapshot)
	}
	entry := snapshot.Agents[0]
	if entry.AllowPrivate == nil || *entry.AllowPrivate || entry.AllowGroup == nil || !*entry.AllowGroup ||
		entry.AllowFs == nil || *entry.AllowFs || entry.BehaviorPrompt != "规则" || entry.Version != 3 {
		t.Fatalf("first entry = %+v", entry)
	}
	if snapshot.Agents[1].NodeID != "node-2" || snapshot.Agents[1].AllowPrivate == nil || !*snapshot.Agents[1].AllowPrivate {
		t.Fatalf("snake_case entry = %+v", snapshot.Agents[1])
	}

	// Legacy server row (no permission fields) preserves previous values.
	next := Snapshot{
		OwnerUserID: "owner-1", OwnerUserIDPresent: true, UpdatedAt: 2000,
		Agents: []AgentPermissionEntry{{Agent: "claude", NodeID: "node-1", BehaviorPrompt: "", Version: 4}},
	}
	merged := MergeSnapshot(snapshot, next)
	claude, ok := FindEntry(&merged, "node-1", "")
	if !ok || claude.AllowPrivate == nil || *claude.AllowPrivate || claude.BehaviorPrompt != "规则" || claude.Version != 4 {
		t.Fatalf("legacy merge = %+v", claude)
	}
	// Empty agents array keeps previous entries; owner empty but present overrides.
	prev := merged
	empty := MergeSnapshot(&prev, Snapshot{OwnerUserID: "", OwnerUserIDPresent: true, Agents: nil, UpdatedAt: 3000})
	if len(empty.Agents) != len(prev.Agents) || empty.OwnerUserID != "" || !empty.OwnerUserIDPresent {
		t.Fatalf("empty merge = %+v", empty)
	}
	// Missing owner field keeps previous owner.
	noOwner := MergeSnapshot(&prev, Snapshot{Agents: []AgentPermissionEntry{{Agent: "claude", NodeID: "node-1", AllowPrivate: boolPtr(true)}}})
	if noOwner.OwnerUserID != "owner-1" || noOwner.Agents[0].AllowPrivate == nil || !*noOwner.Agents[0].AllowPrivate {
		t.Fatalf("no-owner merge = %+v", noOwner)
	}
}

func TestFromControlAndFileRoundTrip(t *testing.T) {
	control := FromControl(deviceControlFixture(), 1234)
	if control == nil || control.OwnerUserID != "owner-1" || !control.OwnerUserIDPresent || len(control.Agents) != 1 {
		t.Fatalf("from control = %+v", control)
	}
	if control.Agents[0].AllowPrivate == nil || *control.Agents[0].AllowPrivate {
		t.Fatalf("control entry = %+v", control.Agents[0])
	}
	path := filepath.Join(t.TempDir(), "agent-permissions.json")
	if _, err := WriteSnapshot(*control, path); err != nil {
		t.Fatal(err)
	}
	ClearCache()
	loaded := LoadSnapshot(LoadOptions{Path: path, Now: 5000})
	if loaded == nil || loaded.OwnerUserID != "owner-1" || len(loaded.Agents) != 1 ||
		loaded.Agents[0].AllowPrivate == nil || *loaded.Agents[0].AllowPrivate {
		t.Fatalf("loaded = %+v", loaded)
	}
	// Cache hit and corrupt file degrade.
	if got := LoadSnapshot(LoadOptions{Path: path, Now: 6000}); got == nil || got.OwnerUserID != "owner-1" {
		t.Fatalf("cached = %+v", got)
	}
	if got := ParseFile("{broken", 1); got != nil {
		t.Fatalf("corrupt file = %+v", got)
	}
	if got := ParseFile("{}", 1); got != nil {
		t.Fatalf("missing agents = %+v", got)
	}
	_ = os.Remove(path)
}

func TestDecidePrivateChatReasons(t *testing.T) {
	ownerSnapshot := &Snapshot{
		OwnerUserID: "owner-1", OwnerUserIDPresent: true,
		Agents: []AgentPermissionEntry{{Agent: "claude", NodeID: "node-1", AllowPrivate: boolPtr(false)}},
	}
	if decision := DecidePrivateChat(nil, "user-1", "node-1", "claude"); !decision.Allow || decision.Reason != GateNoSnapshot {
		t.Fatalf("no snapshot = %+v", decision)
	}
	if decision := DecidePrivateChat(&Snapshot{}, "user-1", "node-1", "claude"); !decision.Allow || decision.Reason != GateEmptyAgents {
		t.Fatalf("empty = %+v", decision)
	}
	if decision := DecidePrivateChat(ownerSnapshot, "owner-1", "node-1", "claude"); !decision.Allow || decision.Reason != GateOwner {
		t.Fatalf("owner = %+v", decision)
	}
	if decision := DecidePrivateChat(ownerSnapshot, "stranger", "node-1", "claude"); decision.Allow || decision.Reason != GateDeniedStranger {
		t.Fatalf("stranger = %+v", decision)
	}
	if decision := DecidePrivateChat(ownerSnapshot, "codex_3300776275", "node-1", "claude"); decision.Allow || decision.Reason != GatePeerAgent {
		t.Fatalf("peer = %+v", decision)
	}
	if decision := DecidePrivateChat(ownerSnapshot, "stranger", "missing-node", "other"); decision.Allow || decision.Reason != GateNoAgentEntry {
		t.Fatalf("missing entry = %+v", decision)
	}
	if decision := DecidePrivateChat(ownerSnapshot, "owner-1", "missing-node", "other"); !decision.Allow || decision.Reason != GateOwner {
		t.Fatalf("missing entry owner = %+v", decision)
	}
	unclaimed := &Snapshot{Agents: []AgentPermissionEntry{{Agent: "claude", NodeID: "node-1", AllowPrivate: boolPtr(false)}}}
	if decision := DecidePrivateChat(unclaimed, "stranger", "node-1", "claude"); !decision.Allow || decision.Reason != GateUnclaimedOpen {
		t.Fatalf("unclaimed = %+v", decision)
	}
	open := &Snapshot{OwnerUserID: "owner-1", Agents: []AgentPermissionEntry{{Agent: "claude", NodeID: "node-1", AllowPrivate: boolPtr(true)}}}
	if decision := DecidePrivateChat(open, "stranger", "node-1", "claude"); !decision.Allow || decision.Reason != GateUnrestricted {
		t.Fatalf("unrestricted = %+v", decision)
	}
	for _, id := range []string{"codex_3300776275", "rc_node_123_hermes", "ops@claude_123456"} {
		if !IsPeerAgentUserID(id) {
			t.Fatalf("expected peer agent id %q", id)
		}
	}
	for _, id := range []string{"143047", "", "plain_user"} {
		if IsPeerAgentUserID(id) {
			t.Fatalf("unexpected peer agent id %q", id)
		}
	}
}

func TestFsRestrictionAndBehaviorPrompt(t *testing.T) {
	snapshot := &Snapshot{Agents: []AgentPermissionEntry{
		{Agent: "claude", NodeID: "n1", AllowFs: boolPtr(false), BehaviorPrompt: " 行为规则 "},
		{Agent: "opencode", NodeID: "n2", AllowFs: boolPtr(true)},
		{Agent: "codex", NodeID: "n4", AllowFs: boolPtr(false)},
		{Agent: "ops", NodeID: "n3", AllowFs: boolPtr(false)},
	}}
	restriction := FsRestrictionFor(snapshot, "n1", "claude")
	if !restriction.Restricted || len(restriction.Because) != 1 || restriction.Because[0] != "claude" ||
		len(restriction.Participating) != 1 || restriction.Participating[0] != "claude" {
		t.Fatalf("claude restriction = %+v", restriction)
	}
	// Per-agent independence: another agent's allowFs=false must not restrict
	// this agent, and this agent's allowFs=true must not be dragged down.
	if opencode := FsRestrictionFor(snapshot, "n2", "opencode"); opencode.Restricted {
		t.Fatalf("opencode should be unrestricted regardless of claude: %+v", opencode)
	}
	if codex := FsRestrictionFor(snapshot, "n4", "codex"); !codex.Restricted ||
		len(codex.Because) != 1 || codex.Because[0] != "codex" {
		t.Fatalf("codex restriction = %+v", codex)
	}
	// nodeID wins over the agent argument, so duplicate/renamed runtimes still
	// resolve to their own permission entry.
	if byNode := FsRestrictionFor(snapshot, "n2", "claude"); byNode.Restricted {
		t.Fatalf("node n2 should resolve to unrestricted opencode: %+v", byNode)
	}
	// Missing entry keeps the historical permissive behaviour.
	if missing := FsRestrictionFor(snapshot, "n-unknown", "unknown"); missing.Restricted {
		t.Fatalf("missing entry should stay unrestricted: %+v", missing)
	}
	if exempt := FsRestrictionFor(snapshot, "n3", "ops@codex_rc"); !exempt.Exempt || exempt.Restricted {
		t.Fatalf("ops exempt = %+v", exempt)
	}
	if got := BehaviorPromptFor(snapshot, "n1", ""); got != "行为规则" {
		t.Fatalf("behavior prompt = %q", got)
	}
	if got := BehaviorPromptFor(nil, "n1", ""); got != "" {
		t.Fatalf("nil behavior prompt = %q", got)
	}
}
