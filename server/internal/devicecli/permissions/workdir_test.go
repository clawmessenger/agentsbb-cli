package permissions

import (
	"testing"

	deviceapi "github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/api"
)

func TestWorkDirParseMergeAndLookup(t *testing.T) {
	raw := map[string]interface{}{
		"data": map[string]interface{}{
			"agents": []interface{}{
				map[string]interface{}{"agent": "claude", "nodeId": "node-1", "workDir": "  /tmp/work  "},
				map[string]interface{}{"agent": "codex", "node_id": "node-2", "work_dir": "D:\\repo\\codex"},
				map[string]interface{}{"agent": "qwen", "nodeId": "node-3"},
			},
		},
	}
	snap := ParseControlPermissions(raw, 100)
	if snap == nil {
		t.Fatal("nil snapshot")
	}
	if got := WorkDirFor(snap, "node-1", ""); got != "/tmp/work" {
		t.Fatalf("claude workDir = %q", got)
	}
	if got := WorkDirFor(snap, "", "codex"); got != `D:\repo\codex` {
		t.Fatalf("codex workDir = %q", got)
	}
	if got := WorkDirFor(snap, "node-3", "qwen"); got != "" {
		t.Fatalf("qwen workDir = %q", got)
	}
	// Missing field preserves prior; explicit empty clears; explicit value updates.
	next := Snapshot{OwnerUserID: "owner", OwnerUserIDPresent: true, Agents: []AgentPermissionEntry{
		{Agent: "claude", NodeID: "node-1", Version: 2},
		{Agent: "codex", NodeID: "node-2", WorkDir: stringPtr(""), Version: 2},
		{Agent: "qwen", NodeID: "node-3", WorkDir: stringPtr("/repo/qwen"), Version: 2},
	}}
	merged := MergeSnapshot(snap, next)
	if got := WorkDirFor(&merged, "node-1", ""); got != "/tmp/work" {
		t.Fatalf("preserved workDir = %q", got)
	}
	if got := WorkDirFor(&merged, "node-2", ""); got != "" {
		t.Fatalf("cleared workDir = %q", got)
	}
	if got := WorkDirFor(&merged, "node-3", ""); got != "/repo/qwen" {
		t.Fatalf("updated workDir = %q", got)
	}
	// FromControl copies the pointer and preserves absence vs empty.
	dir := "/from/control"
	empty := ""
	control := FromControl(deviceapi.DeviceControlSnapshot{Agents: []deviceapi.AgentControlState{
		{Agent: "claude", NodeID: "node-1", WorkDir: &dir},
		{Agent: "codex", NodeID: "node-2", WorkDir: &empty},
		{Agent: "qwen", NodeID: "node-3"},
	}}, 200)
	if got := WorkDirFor(control, "node-1", ""); got != dir {
		t.Fatalf("from control workDir = %q", got)
	}
	if control.Agents[1].WorkDir == nil || *control.Agents[1].WorkDir != "" {
		t.Fatalf("empty workDir should be present-empty: %+v", control.Agents[1])
	}
	if control.Agents[2].WorkDir != nil {
		t.Fatalf("missing workDir should stay nil: %+v", control.Agents[2])
	}
	// File round trip keeps workDir.
	path := t.TempDir() + "/permissions.json"
	if _, err := WriteSnapshot(merged, path); err != nil {
		t.Fatalf("write snapshot: %v", err)
	}
	reloaded := LoadSnapshot(LoadOptions{Path: path})
	if got := WorkDirFor(reloaded, "node-3", ""); got != "/repo/qwen" {
		t.Fatalf("reloaded workDir = %q", got)
	}
}

func stringPtr(v string) *string { return &v }
