// Package opsscope resolves the per-turn target agent for the machine-level
// ops assistant and persists the scope read by command guards.
package opsscope

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/state"
)

type Resolution struct {
	Target    string
	Ambiguous []string
}

func NormalizeAgentNames(agents []string) []string {
	seen := make(map[string]bool)
	out := make([]string, 0, len(agents))
	for _, raw := range agents {
		name := strings.TrimSpace(raw)
		if name == "" || name == "ops" || strings.Contains(name, "@") {
			continue
		}
		key := strings.ToLower(name)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, name)
	}
	return out
}

func isIdentifierChar(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_' || b == '.' || b == '-'
}

func containsMention(text, name string) bool {
	if text == "" || name == "" {
		return false
	}
	lowerText := strings.ToLower(text)
	lowerName := strings.ToLower(name)
	offset := 0
	for {
		idx := strings.Index(lowerText[offset:], lowerName)
		if idx < 0 {
			return false
		}
		start := offset + idx
		end := start + len(lowerName)
		prevOK := start == 0 || !isIdentifierChar(lowerText[start-1])
		nextOK := end == len(lowerText) || !isIdentifierChar(lowerText[end])
		if prevOK && nextOK {
			return true
		}
		offset = start + 1
	}
}

func normalizeEntryAgent(entry string, names []string) string {
	raw := strings.TrimSpace(entry)
	if raw == "" {
		return ""
	}
	key := strings.ToLower(raw)
	for _, name := range names {
		if strings.ToLower(name) == key {
			return name
		}
	}
	return ""
}

func Resolve(text string, agents []string, entryAgent string) Resolution {
	names := NormalizeAgentNames(agents)
	if len(names) == 0 {
		return Resolution{}
	}
	hits := make([]string, 0)
	for _, name := range names {
		if containsMention(text, name) {
			hits = append(hits, name)
		}
	}
	if len(hits) == 1 {
		return Resolution{Target: hits[0]}
	}
	if len(hits) > 1 {
		return Resolution{Ambiguous: hits}
	}
	if entry := normalizeEntryAgent(entryAgent, names); entry != "" {
		return Resolution{Target: entry}
	}
	return Resolution{}
}

func ScopeFile(home string) string {
	if strings.TrimSpace(home) == "" {
		home = state.StateHome()
	}
	return filepath.Join(home, "ops", "scope.json")
}

func ReadScopeSync(home string) string {
	data, err := os.ReadFile(ScopeFile(home))
	if err != nil {
		return ""
	}
	var parsed struct {
		Scope interface{} `json:"scope"`
	}
	if json.Unmarshal(data, &parsed) != nil {
		return ""
	}
	scope, ok := parsed.Scope.(string)
	if !ok {
		return ""
	}
	return strings.TrimSpace(scope)
}

func WriteScope(scope, home string) error {
	file := ScopeFile(home)
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return err
	}
	payload := struct {
		Scope     string `json:"scope"`
		UpdatedAt string `json:"updatedAt"`
	}{
		Scope:     strings.TrimSpace(scope),
		UpdatedAt: time.Now().UTC().Format("2006-01-02T15:04:05.000Z"),
	}
	data, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	tmp := file + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, file)
}

func Header(resolution Resolution, agents []string) string {
	names := NormalizeAgentNames(agents)
	list := "（未读到本机绑定列表）"
	if len(names) > 0 {
		list = strings.Join(names, "、")
	}
	if resolution.Target != "" {
		return "【运维对象】" + resolution.Target + "\n（本轮只允许操作 " + resolution.Target + "。其他智能体一律不碰，也不许做整机批量动作。）"
	}
	if len(resolution.Ambiguous) > 0 {
		return "【运维对象】未确定 —— 消息里同时提到了 " + strings.Join(resolution.Ambiguous, "、") + "\n" +
			"（不许猜。先问用户这一轮要操作哪一个，问清之前不执行任何操作。）"
	}
	return "【运维对象】未指定 —— 本机可选：" + list + "\n" +
		"（不许自行选择，也不许「都检查一遍」。先用一句话问用户要操作哪一个智能体，问清之前不执行任何操作。）"
}

func WithHeader(text, header string) string {
	return header + "\n\n" + text
}
