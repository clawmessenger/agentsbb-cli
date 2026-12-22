// Package permissions holds the device-side binding permission snapshot shared
// by the supervisor poll loop and the per-agent runtime.
package permissions

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	deviceapi "github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/api"
	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/state"
)

const (
	PermissionFileEnv   = "AGENTSBB_AGENT_PERMISSIONS_FILE"
	legacyPermissionEnv = "CLAWMESSENGER_AGENT_PERMISSIONS_FILE"
	// PermissionCacheTTL is zero so every reader stats the snapshot file.
	// The file stamp (mtime + size) still avoids reparsing unchanged files,
	// while a permission toggle reaches the next turn immediately after the
	// supervisor writes the snapshot instead of waiting for a TTL to expire.
	PermissionCacheTTL  = 0
)

type AgentPermissionEntry struct {
	Agent           string `json:"agent"`
	NodeID          string `json:"nodeId"`
	AllowPrivate    *bool  `json:"allowPrivate,omitempty"`
	AllowGroup      *bool  `json:"allowGroup,omitempty"`
	AllowDiscussion *bool  `json:"allowDiscussion,omitempty"`
	AllowChatroom   *bool  `json:"allowChatroom,omitempty"`
	AllowFs         *bool  `json:"allowFs,omitempty"`
	BehaviorPrompt  string `json:"behaviorPrompt"`
	// WorkDir is the owner-configured absolute working directory for this
	// agent. nil means "not provided" (keep the prior value); an explicit
	// empty string clears it.
	WorkDir *string `json:"workDir,omitempty"`
	Version int     `json:"version"`
}

type Snapshot struct {
	OwnerUserID        string                 `json:"ownerUserId"`
	OwnerUserIDPresent bool                   `json:"ownerUserIdPresent,omitempty"`
	Agents             []AgentPermissionEntry `json:"agents"`
	UpdatedAt          int64                  `json:"updatedAt"`
}

func DefaultPath() string {
	if override := strings.TrimSpace(os.Getenv(PermissionFileEnv)); override != "" {
		return override
	}
	if override := strings.TrimSpace(os.Getenv(legacyPermissionEnv)); override != "" {
		return override
	}
	return filepath.Join(state.StateHome(), "agent-permissions.json")
}

func asString(value interface{}) string {
	text, _ := value.(string)
	return text
}

func asOptionalBool(value interface{}) *bool {
	flag, ok := value.(bool)
	if !ok {
		return nil
	}
	return &flag
}

func boolWithFallback(row map[string]interface{}, camel, snake string) *bool {
	if flag := asOptionalBool(row[camel]); flag != nil {
		return flag
	}
	return asOptionalBool(row[snake])
}

func asNumber(value interface{}) int {
	number, ok := value.(float64)
	if !ok {
		return 0
	}
	return int(number)
}

func optionalTrimmedString(row map[string]interface{}, camel, snake string) *string {
	camelValue, camelPresent := row[camel]
	snakeValue, snakePresent := row[snake]
	if !camelPresent && !snakePresent {
		return nil
	}
	text := asString(camelValue)
	if text == "" {
		text = asString(snakeValue)
	}
	trimmed := strings.TrimSpace(text)
	return &trimmed
}

func ParseControlPermissions(raw interface{}, now int64) *Snapshot {
	body, ok := raw.(map[string]interface{})
	if !ok || body == nil {
		return nil
	}
	data := body
	if nested, ok := body["data"].(map[string]interface{}); ok {
		data = nested
	}
	list, ok := data["agents"].([]interface{})
	if !ok {
		return nil
	}
	agents := make([]AgentPermissionEntry, 0, len(list))
	for _, item := range list {
		row, ok := item.(map[string]interface{})
		if !ok || row == nil {
			continue
		}
		agent := asString(row["agent"])
		nodeID := asString(row["nodeId"])
		if nodeID == "" {
			nodeID = asString(row["node_id"])
		}
		if agent == "" && nodeID == "" {
			continue
		}
		behavior := asString(row["behaviorPrompt"])
		if behavior == "" {
			behavior = asString(row["behavior_prompt"])
		}
		agents = append(agents, AgentPermissionEntry{
			Agent: agent, NodeID: nodeID,
			AllowPrivate:    boolWithFallback(row, "allowPrivate", "allow_private"),
			AllowGroup:      boolWithFallback(row, "allowGroup", "allow_group"),
			AllowDiscussion: boolWithFallback(row, "allowDiscussion", "allow_discussion"),
			AllowChatroom:   boolWithFallback(row, "allowChatroom", "allow_chatroom"),
			AllowFs:         boolWithFallback(row, "allowFs", "allow_fs"),
			BehaviorPrompt:  behavior,
			WorkDir:         optionalTrimmedString(row, "workDir", "work_dir"),
			Version:         asNumber(row["version"]),
		})
	}
	ownerRaw, presentKey := data["ownerUserId"]
	if !presentKey {
		ownerRaw = data["owner_user_id"]
	}
	owner, ownerIsString := ownerRaw.(string)
	return &Snapshot{
		OwnerUserID: owner, OwnerUserIDPresent: ownerIsString,
		Agents: agents, UpdatedAt: now,
	}
}

func FromControl(control deviceapi.DeviceControlSnapshot, now int64) *Snapshot {
	agents := make([]AgentPermissionEntry, 0, len(control.Agents))
	copyBool := func(value *bool) *bool {
		if value == nil {
			return nil
		}
		copied := *value
		return &copied
	}
	copyString := func(value *string) *string {
		if value == nil {
			return nil
		}
		copied := *value
		return &copied
	}
	for _, row := range control.Agents {
		if row.Agent == "" && row.NodeID == "" {
			continue
		}
		agents = append(agents, AgentPermissionEntry{
			Agent: row.Agent, NodeID: row.NodeID,
			AllowPrivate:    copyBool(row.AllowPrivate),
			AllowGroup:      copyBool(row.AllowGroup),
			AllowDiscussion: copyBool(row.AllowDiscussion),
			AllowChatroom:   copyBool(row.AllowChatroom),
			AllowFs:         copyBool(row.AllowFs),
			BehaviorPrompt:  row.BehaviorPrompt,
			WorkDir:         copyString(row.WorkDir),
			Version:         row.Version,
		})
	}
	return &Snapshot{
		OwnerUserID: control.OwnerUserID, OwnerUserIDPresent: control.OwnerUserIDPresent,
		Agents: agents, UpdatedAt: now,
	}
}

func ParseFile(text string, now int64) *Snapshot {
	var body map[string]json.RawMessage
	if json.Unmarshal([]byte(text), &body) != nil || body == nil {
		return nil
	}
	rawAgents, ok := body["agents"]
	if !ok {
		return nil
	}
	var list []AgentPermissionEntry
	if json.Unmarshal(rawAgents, &list) != nil {
		return nil
	}
	rawOwner, ownerPresentKey := body["ownerUserId"]
	owner := ""
	ownerPresent := false
	if ownerPresentKey && json.Unmarshal(rawOwner, &owner) == nil {
		ownerPresent = true
	}
	return &Snapshot{OwnerUserID: owner, OwnerUserIDPresent: ownerPresent, Agents: list, UpdatedAt: now}
}

type LoadOptions struct {
	Path string
	Now  int64
}

type cacheEntry struct {
	path     string
	stamp    string
	at       int64
	snapshot *Snapshot
}

var (
	cacheMu sync.Mutex
	cache   *cacheEntry
)

func ClearCache() {
	cacheMu.Lock()
	cache = nil
	cacheMu.Unlock()
}

func LoadSnapshot(opts LoadOptions) *Snapshot {
	path := opts.Path
	if path == "" {
		path = DefaultPath()
	}
	now := opts.Now
	if now == 0 {
		now = time.Now().UnixMilli()
	}
	cacheMu.Lock()
	defer cacheMu.Unlock()
	if cache != nil && cache.path == path && now >= cache.at && now-cache.at < PermissionCacheTTL {
		return cache.snapshot
	}
	stamp := ""
	var snapshot *Snapshot
	info, err := os.Stat(path)
	if err == nil {
		stamp = info.ModTime().Format(time.RFC3339Nano) + ":" + formatSize(info.Size())
		if cache != nil && cache.path == path && cache.stamp == stamp {
			cache.at = now
			return cache.snapshot
		}
		if data, readErr := os.ReadFile(path); readErr == nil {
			snapshot = ParseFile(string(data), now)
		}
	}
	cache = &cacheEntry{path: path, stamp: stamp, at: now, snapshot: snapshot}
	return snapshot
}

func formatSize(size int64) string {
	data, _ := json.Marshal(size)
	return string(data)
}

func WriteSnapshot(snapshot Snapshot, path string) (string, error) {
	if path == "" {
		path = DefaultPath()
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", err
	}
	data, err := json.MarshalIndent(snapshot, "", "  ")
	if err != nil {
		return "", err
	}
	data = append(data, '\n')
	if err := os.WriteFile(path, data, 0o644); err != nil {
		return "", err
	}
	cacheMu.Lock()
	cache = nil
	cacheMu.Unlock()
	return path, nil
}

func cloneEntry(entry AgentPermissionEntry) AgentPermissionEntry {
	copyBool := func(value *bool) *bool {
		if value == nil {
			return nil
		}
		copied := *value
		return &copied
	}
	entry.AllowPrivate = copyBool(entry.AllowPrivate)
	entry.AllowGroup = copyBool(entry.AllowGroup)
	entry.AllowDiscussion = copyBool(entry.AllowDiscussion)
	entry.AllowChatroom = copyBool(entry.AllowChatroom)
	entry.AllowFs = copyBool(entry.AllowFs)
	if entry.WorkDir != nil {
		copied := *entry.WorkDir
		entry.WorkDir = &copied
	}
	return entry
}

func FindEntry(snapshot *Snapshot, nodeID, agent string) (AgentPermissionEntry, bool) {
	if snapshot == nil {
		return AgentPermissionEntry{}, false
	}
	if nodeID = strings.TrimSpace(nodeID); nodeID != "" {
		for _, entry := range snapshot.Agents {
			if entry.NodeID != "" && entry.NodeID == nodeID {
				return cloneEntry(entry), true
			}
		}
	}
	if agent = strings.TrimSpace(agent); agent != "" {
		for _, entry := range snapshot.Agents {
			if entry.Agent != "" && entry.Agent == agent {
				return cloneEntry(entry), true
			}
		}
	}
	return AgentPermissionEntry{}, false
}

func MergeSnapshot(previous *Snapshot, next Snapshot) Snapshot {
	owner := ""
	if next.OwnerUserIDPresent || next.OwnerUserID != "" {
		owner = next.OwnerUserID
	} else if previous != nil {
		owner = previous.OwnerUserID
	}
	if previous == nil {
		merged := next
		merged.OwnerUserID = owner
		merged.OwnerUserIDPresent = true
		merged.Agents = make([]AgentPermissionEntry, len(next.Agents))
		for i, entry := range next.Agents {
			merged.Agents[i] = cloneEntry(entry)
		}
		return merged
	}
	if len(next.Agents) == 0 {
		agents := make([]AgentPermissionEntry, len(previous.Agents))
		for i, entry := range previous.Agents {
			agents[i] = cloneEntry(entry)
		}
		return Snapshot{OwnerUserID: owner, OwnerUserIDPresent: true, Agents: agents, UpdatedAt: next.UpdatedAt}
	}
	agents := make([]AgentPermissionEntry, 0, len(next.Agents))
	for _, entry := range next.Agents {
		prior, hasPrior := FindEntry(previous, entry.NodeID, entry.Agent)
		if !hasPrior {
			agents = append(agents, cloneEntry(entry))
			continue
		}
		legacy := entry.AllowPrivate == nil && entry.AllowGroup == nil && entry.AllowDiscussion == nil &&
			entry.AllowChatroom == nil && entry.AllowFs == nil
		merged := cloneEntry(entry)
		if legacy && entry.BehaviorPrompt == "" {
			merged.BehaviorPrompt = prior.BehaviorPrompt
		}
		if merged.AllowPrivate == nil {
			merged.AllowPrivate = prior.AllowPrivate
		}
		if merged.AllowGroup == nil {
			merged.AllowGroup = prior.AllowGroup
		}
		if merged.AllowDiscussion == nil {
			merged.AllowDiscussion = prior.AllowDiscussion
		}
		if merged.AllowChatroom == nil {
			merged.AllowChatroom = prior.AllowChatroom
		}
		if merged.AllowFs == nil {
			merged.AllowFs = prior.AllowFs
		}
		if merged.WorkDir == nil && prior.WorkDir != nil {
			copied := *prior.WorkDir
			merged.WorkDir = &copied
		}
		agents = append(agents, merged)
	}
	return Snapshot{OwnerUserID: owner, OwnerUserIDPresent: true, Agents: agents, UpdatedAt: next.UpdatedAt}
}

func Signature(snapshot *Snapshot) string {
	if snapshot == nil {
		return ""
	}
	cloned := *snapshot
	cloned.UpdatedAt = 0
	cloned.Agents = append([]AgentPermissionEntry(nil), snapshot.Agents...)
	sort.SliceStable(cloned.Agents, func(i, j int) bool {
		left := cloned.Agents[i].NodeID
		if left == "" {
			left = cloned.Agents[i].Agent
		}
		right := cloned.Agents[j].NodeID
		if right == "" {
			right = cloned.Agents[j].Agent
		}
		return left < right
	})
	data, _ := json.Marshal(cloned)
	return string(data)
}

const (
	GateUnrestricted   = "unrestricted"
	GateOwner          = "owner"
	GateDeniedStranger = "denied-stranger"
	GateUnclaimedOpen  = "unclaimed-fail-open"
	GateNoSnapshot     = "no-snapshot"
	GateNoAgentEntry   = "no-agent-entry"
	GateEmptyAgents    = "empty-agents"
	GatePeerAgent      = "peer-agent"
)

type PrivateGateDecision struct {
	Allow  bool
	Reason string
	Entry  *AgentPermissionEntry
}

var peerAgentPattern = regexp.MustCompile("^[A-Za-z][A-Za-z0-9@._-]*_[0-9]{6,}$")

func IsPeerAgentUserID(userID string) bool {
	id := strings.TrimSpace(userID)
	if id == "" {
		return false
	}
	if strings.HasPrefix(strings.ToLower(id), "rc_node_") {
		return true
	}
	return peerAgentPattern.MatchString(id)
}

func DecidePrivateChat(snapshot *Snapshot, fromUserID, nodeID, agent string) PrivateGateDecision {
	if IsPeerAgentUserID(fromUserID) {
		return PrivateGateDecision{Allow: false, Reason: GatePeerAgent}
	}
	if snapshot == nil {
		return PrivateGateDecision{Allow: true, Reason: GateNoSnapshot}
	}
	if len(snapshot.Agents) == 0 {
		return PrivateGateDecision{Allow: true, Reason: GateEmptyAgents}
	}
	entry, found := FindEntry(snapshot, nodeID, agent)
	if !found {
		owner := strings.TrimSpace(snapshot.OwnerUserID)
		if owner != "" && fromUserID == owner {
			return PrivateGateDecision{Allow: true, Reason: GateOwner}
		}
		return PrivateGateDecision{Allow: false, Reason: GateNoAgentEntry}
	}
	if entry.AllowPrivate == nil || *entry.AllowPrivate {
		return PrivateGateDecision{Allow: true, Reason: GateUnrestricted, Entry: &entry}
	}
	owner := strings.TrimSpace(snapshot.OwnerUserID)
	if owner == "" {
		return PrivateGateDecision{Allow: true, Reason: GateUnclaimedOpen, Entry: &entry}
	}
	if fromUserID != "" && fromUserID == owner {
		return PrivateGateDecision{Allow: true, Reason: GateOwner, Entry: &entry}
	}
	return PrivateGateDecision{Allow: false, Reason: GateDeniedStranger, Entry: &entry}
}

type FsRestriction struct {
	Restricted    bool
	Because       []string
	Participating []string
	Exempt        bool
}

func FsGateExempt(agent string) bool {
	name := strings.ToLower(strings.TrimSpace(agent))
	if name == "" {
		return false
	}
	return name == "ops" || strings.HasPrefix(name, "ops@")
}

// FsRestrictionFor reports whether the given agent may not read or write local
// files. Each agent owns its own allowFs bit: one agent's setting never
// restricts another agent on the same machine. Matching prefers nodeID so
// duplicate runtimes or renamed nodes still resolve to their own permission.
func FsRestrictionFor(snapshot *Snapshot, nodeID, agent string) FsRestriction {
	if snapshot == nil {
		return FsRestriction{}
	}
	if FsGateExempt(agent) {
		return FsRestriction{Exempt: true}
	}
	label := strings.TrimSpace(agent)
	if label == "" {
		label = strings.TrimSpace(nodeID)
	}
	if label == "" {
		label = "?"
	}
	entry, found := FindEntry(snapshot, nodeID, agent)
	if !found {
		return FsRestriction{Participating: []string{label}}
	}
	if entry.AllowFs != nil && !*entry.AllowFs {
		return FsRestriction{Restricted: true, Because: []string{label}, Participating: []string{label}}
	}
	return FsRestriction{Participating: []string{label}}
}

func BehaviorPromptFor(snapshot *Snapshot, nodeID, agent string) string {
	entry, ok := FindEntry(snapshot, nodeID, agent)
	if !ok {
		return ""
	}
	return strings.TrimSpace(entry.BehaviorPrompt)
}

// WorkDirFor returns the owner-configured working directory for this agent,
// or "" when none is configured.
func WorkDirFor(snapshot *Snapshot, nodeID, agent string) string {
	entry, ok := FindEntry(snapshot, nodeID, agent)
	if !ok || entry.WorkDir == nil {
		return ""
	}
	return strings.TrimSpace(*entry.WorkDir)
}
