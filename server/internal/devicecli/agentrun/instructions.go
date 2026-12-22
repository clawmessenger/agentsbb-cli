package agentrun

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"unicode"

	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/state"
)

const (
	codexOutputStyleBegin = "<!-- agentsbb:output-style:begin -->"
	codexOutputStyleEnd   = "<!-- agentsbb:output-style:end -->"
	codexBehaviorBegin    = "<!-- agentsbb:behavior:begin -->"
	codexBehaviorEnd      = "<!-- agentsbb:behavior:end -->"
	legacyOutputBegin     = "<!-- clawmessenger:output-style:begin -->"
	legacyOutputEnd       = "<!-- clawmessenger:output-style:end -->"
	legacyBehaviorBegin   = "<!-- clawmessenger:behavior:begin -->"
	legacyBehaviorEnd     = "<!-- clawmessenger:behavior:end -->"

	LeanAgentSystemPrompt   = "你是角色推荐器：不要使用任何工具，不要分析或解释，直接输出用户要求的 JSON 对象。"
	TerseAgentSystemPrompt  = "你是这场对话中的一位参与者。直接给出你的观点与论证，不要客套、不要复述用户的话或上面的指令，不要先宣告你打算做什么。需要调用工具时直接调用。回答控制在 300 字以内，除非用户明确要求更长。"
	behaviorHeadingText     = "# 行为规范（由 AgentsBB 设备端维护，可整份删除）"
	codexBehaviorHeaderText = "## 行为规范（由 AgentsBB 设备端维护，可整段删除）"
)

var codexOutputStyleBody = strings.Join([]string{
	codexOutputStyleBegin,
	"## 输出风格（由 AgentsBB 设备端维护，可整段删除）",
	"",
	"- 正文只写成品内容。不要在正文里叙述你的执行过程、环境检查、工具选择或实现思路，",
	"  例如「我先核对字数」「这里没有安装 Python，我改用 PowerShell 直接按字符计数」。",
	"  这些属于思考，不是回答。",
	"- 遇到字数、格式之类的硬性要求，直接给出符合要求的结果，不要汇报你是如何凑够的。",
	"- 不要复述或总结本节内容。",
	codexOutputStyleEnd,
}, "\n")

var codexSlowPlugins = []string{"slack@openai-curated", "google-calendar@openai-curated"}

var codexEnabledTruePattern = regexp.MustCompile(`^(\s*enabled\s*=\s*)true(\s*)$`)

var instructionFileMu sync.Mutex

var fsDenyPermission = map[string]interface{}{
	"read": "deny", "edit": "deny", "glob": "deny", "grep": "deny",
	"list": "deny", "bash": "deny", "task": "deny",
	"external_directory": "deny", "webfetch": "deny", "websearch": "deny",
}

var fsDenyTools = map[string]interface{}{
	"read": false, "write": false, "edit": false, "patch": false,
	"bash": false, "glob": false, "grep": false, "list": false, "webfetch": false,
}

var interactiveToolNames = []string{"question", "ask_user"}

// ---- Codex AGENTS.md behavior block ---------------------------------------

func codexAgentsPath() string {
	if codexHome := strings.TrimSpace(os.Getenv("CODEX_HOME")); codexHome != "" {
		return filepath.Join(codexHome, "AGENTS.md")
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		home = "."
	}
	return filepath.Join(home, ".codex", "AGENTS.md")
}

func normalizeLegacyMarkers(base string) string {
	base = strings.ReplaceAll(base, legacyOutputBegin, codexOutputStyleBegin)
	base = strings.ReplaceAll(base, legacyOutputEnd, codexOutputStyleEnd)
	base = strings.ReplaceAll(base, legacyBehaviorBegin, codexBehaviorBegin)
	base = strings.ReplaceAll(base, legacyBehaviorEnd, codexBehaviorEnd)
	return base
}

func mergeMarkedBlock(base, beginMarker, endMarker, body string) string {
	begin := strings.Index(base, beginMarker)
	end := strings.Index(base, endMarker)
	if begin >= 0 && end > begin {
		tail := base[end+len(endMarker):]
		return base[:begin] + body + tail
	}
	trimmed := strings.TrimRightFunc(base, unicode.IsSpace)
	if trimmed != "" {
		return trimmed + "\n\n" + body + "\n"
	}
	return body + "\n"
}

func removeMarkedBlock(base, beginMarker, endMarker string) string {
	begin := strings.Index(base, beginMarker)
	end := strings.Index(base, endMarker)
	if begin < 0 || end <= begin {
		return base
	}
	head := strings.TrimRightFunc(base[:begin], unicode.IsSpace)
	tail := strings.TrimLeftFunc(base[end+len(endMarker):], unicode.IsSpace)
	if head != "" && tail != "" {
		return head + "\n\n" + tail
	}
	if head != "" {
		return head + "\n"
	}
	if tail != "" {
		return tail + "\n"
	}
	return ""
}

func mergeCodexBehaviorPrompt(existing, prompt string) string {
	base := normalizeLegacyMarkers(existing)
	text := strings.TrimSpace(prompt)
	if text == "" {
		return removeMarkedBlock(base, codexBehaviorBegin, codexBehaviorEnd)
	}
	body := codexBehaviorBegin + "\n" + codexBehaviorHeaderText + "\n\n" + text + "\n" + codexBehaviorEnd
	return mergeMarkedBlock(base, codexBehaviorBegin, codexBehaviorEnd, body)
}

// ensureCodexBehaviorPrompt keeps the managed block in $CODEX_HOME/AGENTS.md
// in sync with prompt. Empty prompt strips the block; failures are silent.
func ensureCodexBehaviorPrompt(prompt string) bool {
	instructionFileMu.Lock()
	defer instructionFileMu.Unlock()
	path := codexAgentsPath()
	existingBytes, err := os.ReadFile(path)
	existed := err == nil
	existing := ""
	if existed {
		existing = string(existingBytes)
	}
	merged := mergeCodexBehaviorPrompt(existing, prompt)
	if !existed && merged == "" {
		return false
	}
	if existed && existing == merged {
		return false
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return false
	}
	if err := os.WriteFile(path, []byte(merged), 0o644); err != nil {
		return false
	}
	return true
}

func mergeCodexOutputStyle(existing string) string {
	return mergeMarkedBlock(normalizeLegacyMarkers(existing), codexOutputStyleBegin, codexOutputStyleEnd, codexOutputStyleBody)
}

// ensureCodexOutputStyle keeps the managed output-style block in AGENTS.md.
func ensureCodexOutputStyle() bool {
	instructionFileMu.Lock()
	defer instructionFileMu.Unlock()
	path := codexAgentsPath()
	existingBytes, err := os.ReadFile(path)
	existing := ""
	if err == nil {
		existing = string(existingBytes)
	}
	merged := mergeCodexOutputStyle(existing)
	if err == nil && existing == merged {
		return false
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return false
	}
	if err := os.WriteFile(path, []byte(merged), 0o644); err != nil {
		return false
	}
	return true
}

// disableCodexPluginSections flips enabled=true to false for the named
// [plugins."<name>"] sections. Already-disabled/missing sections are untouched.
func disableCodexPluginSections(raw string, plugins []string) (string, bool) {
	targets := map[string]bool{}
	for _, plugin := range plugins {
		targets[`[plugins."`+plugin+`"]`] = true
	}
	lines := strings.SplitAfter(raw, "\n")
	changed := false
	inTarget := false
	for index, line := range lines {
		ending := ""
		body := line
		if strings.HasSuffix(body, "\n") {
			ending = "\n"
			body = body[:len(body)-1]
		}
		if strings.HasSuffix(body, "\r") {
			ending = "\r" + ending
			body = body[:len(body)-1]
		}
		trimmed := strings.TrimSpace(body)
		if strings.HasPrefix(trimmed, "[") {
			inTarget = targets[trimmed]
			continue
		}
		if !inTarget {
			continue
		}
		if match := codexEnabledTruePattern.FindStringSubmatch(body); match != nil {
			lines[index] = match[1] + "false" + match[2] + ending
			changed = true
		}
	}
	return strings.Join(lines, ""), changed
}

// ensureCodexFastStart disables known slow OAuth plugins in config.toml.
func ensureCodexFastStart() bool {
	instructionFileMu.Lock()
	defer instructionFileMu.Unlock()
	path := filepath.Join(filepath.Dir(codexAgentsPath()), "config.toml")
	raw, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	text, changed := disableCodexPluginSections(string(raw), codexSlowPlugins)
	if !changed {
		return false
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		return false
	}
	return true
}

// ensureQwenFastStart disables the managed auto-memory extractor unless the
// user explicitly configured the key.
func ensureQwenFastStart() bool {
	instructionFileMu.Lock()
	defer instructionFileMu.Unlock()
	path := ""
	if qwenHome := strings.TrimSpace(os.Getenv("QWEN_HOME")); qwenHome != "" {
		path = filepath.Join(qwenHome, "settings.json")
	} else {
		home, err := os.UserHomeDir()
		if err != nil || home == "" {
			return false
		}
		path = filepath.Join(home, ".qwen", "settings.json")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	var settings map[string]interface{}
	if err := json.Unmarshal(raw, &settings); err != nil || settings == nil {
		return false
	}
	memory := map[string]interface{}{}
	if existing, ok := settings["memory"].(map[string]interface{}); ok {
		if _, configured := existing["enableManagedAutoMemory"]; configured {
			return false
		}
		for key, value := range existing {
			memory[key] = value
		}
	}
	memory["enableManagedAutoMemory"] = false
	settings["memory"] = memory
	text, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		return false
	}
	if err := os.WriteFile(path, text, 0o644); err != nil {
		return false
	}
	return true
}

// ---- Opencode derived device config ---------------------------------------

type DeviceOpencodeConfigOpts struct {
	FsRestricted       bool
	Instructions       []string
	Lean               bool
	Terse              bool
	NoInteractiveTools bool
}

type deviceOpencodeConfigInput struct {
	AgentName      string
	BehaviorPrompt *string
	FsRestricted   bool
	Lean           bool
	Terse          bool
}

func stripJSONComments(text string) string {
	var out strings.Builder
	inString := false
	var quote byte
	for i := 0; i < len(text); i++ {
		c := text[i]
		if inString {
			out.WriteByte(c)
			if c == '\\' {
				if i+1 < len(text) {
					i++
					out.WriteByte(text[i])
				}
				continue
			}
			if c == quote {
				inString = false
			}
			continue
		}
		if c == '"' || c == '\'' {
			inString = true
			quote = c
			out.WriteByte(c)
			continue
		}
		if c == '/' && i+1 < len(text) && text[i+1] == '/' {
			for i < len(text) && text[i] != '\n' {
				i++
			}
			out.WriteByte('\n')
			continue
		}
		if c == '/' && i+1 < len(text) && text[i+1] == '*' {
			i += 2
			for i < len(text) && !(text[i] == '*' && i+1 < len(text) && text[i+1] == '/') {
				i++
			}
			if i < len(text) {
				i++
			}
			continue
		}
		out.WriteByte(c)
	}
	return out.String()
}

func asJSONMap(value interface{}) map[string]interface{} {
	if m, ok := value.(map[string]interface{}); ok {
		return m
	}
	return nil
}

func copyJSONMap(value interface{}) map[string]interface{} {
	out := map[string]interface{}{}
	if m := asJSONMap(value); m != nil {
		for k, v := range m {
			out[k] = v
		}
	}
	return out
}

func disableReasoningForSelectedModel(out map[string]interface{}, dropped *[]string) {
	route, _ := out["model"].(string)
	if route == "" || !strings.Contains(route, "/") {
		return
	}
	parts := strings.SplitN(route, "/", 2)
	providerID := parts[0]
	modelID := strings.SplitN(parts[1], "#", 2)[0]
	if providerID == "" || modelID == "" {
		return
	}
	if providersV2 := asJSONMap(out["providers"]); providersV2 != nil {
		if provider := asJSONMap(providersV2[providerID]); provider != nil {
			if models := asJSONMap(provider["models"]); models != nil {
				if model := asJSONMap(models[modelID]); model != nil {
					settings := copyJSONMap(model["settings"])
					settings["reasoningEffort"] = "none"
					model["settings"] = settings
					*dropped = append(*dropped, "reasoning:none@"+providerID+"/"+modelID)
				}
			}
		}
	}
	if providersV1 := asJSONMap(out["provider"]); providersV1 != nil {
		if provider := asJSONMap(providersV1[providerID]); provider != nil {
			if models := asJSONMap(provider["models"]); models != nil {
				if model := asJSONMap(models[modelID]); model != nil {
					options := copyJSONMap(model["options"])
					options["reasoningEffort"] = "none"
					model["options"] = options
				}
			}
		}
	}
}

// BuildDeviceOpencodeConfig derives the device-only opencode config: drops
// plugin/mcp, appends instructions, applies fs/tool restrictions and lean/terse
// system prompts. Returns ok=false when the source is not a JSON object.
func BuildDeviceOpencodeConfig(rawText string, opts DeviceOpencodeConfigOpts) (string, []string, bool) {
	raw := strings.TrimPrefix(rawText, "\uFEFF")
	cleaned := stripJSONComments(raw)
	var parsed interface{}
	if err := json.Unmarshal([]byte(cleaned), &parsed); err != nil {
		return "", nil, false
	}
	source := asJSONMap(parsed)
	if source == nil {
		return "", nil, false
	}
	out := map[string]interface{}{}
	for k, v := range source {
		out[k] = v
	}
	dropped := make([]string, 0)
	for _, key := range []string{"plugin", "mcp"} {
		if _, exists := out[key]; exists {
			delete(out, key)
			dropped = append(dropped, key)
		}
	}
	if smallModel, ok := out["small_model"].(string); ok {
		if model, ok := out["model"].(string); ok && smallModel != model {
			dropped = append(dropped, "small_model:"+smallModel)
			out["small_model"] = model
		}
	}
	if len(opts.Instructions) > 0 {
		existing := make([]string, 0)
		if items, ok := out["instructions"].([]interface{}); ok {
			for _, item := range items {
				if text, ok := item.(string); ok {
					existing = append(existing, text)
				}
			}
		}
		seen := map[string]bool{}
		merged := make([]string, 0, len(existing)+len(opts.Instructions))
		for _, item := range existing {
			if !seen[item] {
				seen[item] = true
				merged = append(merged, item)
			}
		}
		for _, item := range opts.Instructions {
			if !seen[item] {
				seen[item] = true
				merged = append(merged, item)
			}
		}
		out["instructions"] = merged
	}
	if opts.FsRestricted {
		permission := copyJSONMap(out["permission"])
		for k, v := range fsDenyPermission {
			permission[k] = v
		}
		out["permission"] = permission
		tools := copyJSONMap(out["tools"])
		for k, v := range fsDenyTools {
			tools[k] = v
		}
		out["tools"] = tools
	}
	systemPrompt := TerseAgentSystemPrompt
	if opts.Lean {
		systemPrompt = LeanAgentSystemPrompt
	}
	if opts.Lean || opts.Terse {
		agentsLegacy := copyJSONMap(out["agent"])
		buildLegacy := copyJSONMap(agentsLegacy["build"])
		buildLegacy["prompt"] = systemPrompt
		if opts.Lean {
			buildLegacy["tools"] = map[string]interface{}{"*": false}
		}
		agentsLegacy["build"] = buildLegacy
		out["agent"] = agentsLegacy

		agentsV2 := copyJSONMap(out["agents"])
		buildV2 := copyJSONMap(agentsV2["build"])
		buildV2["system"] = systemPrompt
		if opts.Lean {
			buildV2["permissions"] = []interface{}{map[string]interface{}{"action": "*", "resource": "*", "effect": "deny"}}
		}
		agentsV2["build"] = buildV2
		out["agents"] = agentsV2
		if opts.Lean {
			disableReasoningForSelectedModel(out, &dropped)
		}
	}
	if opts.NoInteractiveTools {
		agentsLegacy := copyJSONMap(out["agent"])
		buildLegacy := copyJSONMap(agentsLegacy["build"])
		legacyTools := copyJSONMap(buildLegacy["tools"])
		for _, name := range interactiveToolNames {
			legacyTools[name] = false
		}
		buildLegacy["tools"] = legacyTools
		agentsLegacy["build"] = buildLegacy
		out["agent"] = agentsLegacy

		agentsV2 := copyJSONMap(out["agents"])
		buildV2 := copyJSONMap(agentsV2["build"])
		kept := make([]interface{}, 0)
		if existing, ok := buildV2["permissions"].([]interface{}); ok {
			for _, rawRule := range existing {
				rule := asJSONMap(rawRule)
				if rule == nil {
					kept = append(kept, rawRule)
					continue
				}
				action, _ := rule["action"].(string)
				if action == "question" || action == "ask_user" {
					continue
				}
				kept = append(kept, rule)
			}
		}
		for _, action := range interactiveToolNames {
			kept = append(kept, map[string]interface{}{"action": action, "resource": "*", "effect": "deny"})
		}
		buildV2["permissions"] = kept
		agentsV2["build"] = buildV2
		out["agents"] = agentsV2
	}
	encoded, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return "", nil, false
	}
	return string(encoded), dropped, true
}

func sanitizeAgentID(agent string) string {
	raw := strings.TrimSpace(agent)
	if raw == "" {
		return "_"
	}
	var b strings.Builder
	for _, r := range raw {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	return b.String()
}

func opencodeBehaviorPath(agent string) string {
	return filepath.Join(state.StateHome(), "agent-behavior", sanitizeAgentID(agent)+".md")
}

func writeOpencodeBehaviorFile(agent, prompt string) string {
	path := opencodeBehaviorPath(agent)
	text := strings.TrimSpace(prompt)
	if text == "" {
		_ = os.Remove(path)
		return ""
	}
	body := behaviorHeadingText + "\n\n" + text + "\n"
	if existing, err := os.ReadFile(path); err == nil && string(existing) == body {
		return path
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return ""
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		return ""
	}
	return path
}

func deviceOpencodeConfigPath(agent string, lean, terse bool) string {
	suffix := ""
	if lean {
		suffix = "-lean"
	} else if terse {
		suffix = "-terse"
	}
	base := state.StateHome()
	if agent == "" {
		return filepath.Join(base, "opencode-device"+suffix+".json")
	}
	return filepath.Join(base, "opencode-device-"+sanitizeAgentID(agent)+suffix+".json")
}

// deviceOpencodeConfigXDGHome is the private XDG_CONFIG_HOME we hand to an
// OpenCode 2.x process so it loads the derived config at
// <home>/opencode/opencode.json. 2.x ignores OPENCODE_CONFIG entirely, so the
// legacy env var alone cannot enforce per-agent fs/tool permissions.
func deviceOpencodeConfigXDGHome(agent string, lean, terse bool) string {
	suffix := ""
	if lean {
		suffix = "-lean"
	} else if terse {
		suffix = "-terse"
	}
	return filepath.Join(state.StateHome(), "opencode-device-"+sanitizeAgentID(agent)+suffix+"-config")
}

func writeFileIfChanged(path, content string) bool {
	if existing, err := os.ReadFile(path); err == nil && string(existing) == content {
		return true
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return false
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		return false
	}
	return true
}

func envLookup(env []string, key string) string {
	value := ""
	for _, entry := range env {
		idx := strings.IndexByte(entry, '=')
		if idx <= 0 {
			continue
		}
		name := entry[:idx]
		match := name == key
		if runtime.GOOS == "windows" {
			match = strings.EqualFold(name, key)
		}
		if match {
			value = entry[idx+1:]
		}
	}
	return value
}

func setEnvValue(env []string, key, value string) []string {
	entry := key + "=" + value
	for i, existing := range env {
		idx := strings.IndexByte(existing, '=')
		if idx <= 0 {
			continue
		}
		name := existing[:idx]
		match := name == key
		if runtime.GOOS == "windows" {
			match = strings.EqualFold(name, key)
		}
		if match {
			result := append([]string(nil), env...)
			result[i] = entry
			return result
		}
	}
	return append(append([]string(nil), env...), entry)
}

func discoverOpencodeConfigPath(env []string) string {
	candidates := make([]string, 0, 5)
	if cfg := envLookup(env, "AGENTSBB_OPENCODE_CONFIG"); cfg != "" {
		candidates = append(candidates, cfg)
	} else if cfg := envLookup(env, "CLAWMESSENGER_OPENCODE_CONFIG"); cfg != "" {
		candidates = append(candidates, cfg)
	}
	if xdg := envLookup(env, "XDG_CONFIG_HOME"); xdg != "" {
		candidates = append(candidates, filepath.Join(xdg, "opencode", "opencode.json"))
		candidates = append(candidates, filepath.Join(xdg, "opencode", "opencode.jsonc"))
	}
	home, err := os.UserHomeDir()
	if err == nil && home != "" {
		candidates = append(candidates, filepath.Join(home, ".config", "opencode", "opencode.json"))
		candidates = append(candidates, filepath.Join(home, ".config", "opencode", "opencode.jsonc"))
	}
	for _, candidate := range candidates {
		if _, err := os.ReadFile(candidate); err == nil {
			return candidate
		}
	}
	return ""
}

func ensureDeviceOpencodeConfig(env []string, input deviceOpencodeConfigInput) string {
	instructionFileMu.Lock()
	defer instructionFileMu.Unlock()
	source := discoverOpencodeConfigPath(env)
	raw := []byte("{}")
	if source != "" {
		data, err := os.ReadFile(source)
		if err != nil {
			return ""
		}
		raw = data
	}
	behaviorPath := ""
	if input.BehaviorPrompt == nil {
		path := opencodeBehaviorPath(input.AgentName)
		if info, err := os.Stat(path); err == nil && !info.IsDir() {
			behaviorPath = path
		}
	} else {
		behaviorPath = writeOpencodeBehaviorFile(input.AgentName, *input.BehaviorPrompt)
	}
	opts := DeviceOpencodeConfigOpts{
		FsRestricted: input.FsRestricted, Lean: input.Lean, Terse: input.Terse,
		NoInteractiveTools: true,
	}
	if behaviorPath != "" {
		opts.Instructions = []string{behaviorPath}
	}
	built, _, ok := BuildDeviceOpencodeConfig(string(raw), opts)
	if !ok {
		return ""
	}
	target := deviceOpencodeConfigPath(input.AgentName, input.Lean, input.Terse)
	if !writeFileIfChanged(target, built) {
		return ""
	}
	// OpenCode 2.x only reads config from the configured XDG config dir (or
	// <workdir>/opencode.json) and ignores OPENCODE_CONFIG. Keep a per-agent
	// copy under its own XDG_CONFIG_HOME so the tool/fs gate reaches 2.x too.
	xdgConfig := filepath.Join(deviceOpencodeConfigXDGHome(input.AgentName, input.Lean, input.Terse), "opencode", "opencode.json")
	if !writeFileIfChanged(xdgConfig, built) {
		return ""
	}
	return target
}

// openClawFsDenyTools are the OpenClaw tools that can read, modify or execute
// against the local machine. They are denied when this agent's allowFs is off.
var openClawFsDenyTools = []string{"read", "write", "edit", "apply_patch", "exec", "process"}

// ensureOpenClawRestrictedConfig writes a derived OpenClaw config that disables
// local filesystem and shell tools. OpenClaw reads OPENCLAW_CONFIG_PATH, so the
// per-agent fs gate reaches it without touching the user's own config file.
func ensureOpenClawRestrictedConfig(env []string, agent string) string {
	source := envLookup(env, "OPENCLAW_CONFIG_PATH")
	if source == "" {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			source = filepath.Join(home, ".openclaw", "openclaw.json")
		}
	}
	base := map[string]interface{}{}
	if source != "" {
		data, err := os.ReadFile(source)
		if err != nil {
			if !os.IsNotExist(err) {
				return ""
			}
		} else {
			var parsed interface{}
			if json.Unmarshal(data, &parsed) != nil {
				return ""
			}
			if mapped := asJSONMap(parsed); mapped != nil {
				base = mapped
			}
		}
	}
	tools := copyJSONMap(base["tools"])
	execCfg := copyJSONMap(tools["exec"])
	execCfg["mode"] = "deny"
	tools["exec"] = execCfg
	deny := make([]interface{}, 0)
	seen := map[string]bool{}
	if existing, ok := tools["deny"].([]interface{}); ok {
		for _, raw := range existing {
			if name, ok := raw.(string); ok {
				seen[name] = true
			}
			deny = append(deny, raw)
		}
	}
	for _, name := range openClawFsDenyTools {
		if !seen[name] {
			deny = append(deny, name)
		}
	}
	tools["deny"] = deny
	base["tools"] = tools
	encoded, err := json.MarshalIndent(base, "", "  ")
	if err != nil {
		return ""
	}
	target := filepath.Join(state.StateHome(), "openclaw-device-"+sanitizeAgentID(agent)+".json")
	if !writeFileIfChanged(target, string(encoded)) {
		return ""
	}
	return target
}

// SyncAgentPermissionConfig recomputes the derived opencode config when the
// permission snapshot changes (supervisor poll path). BehaviorPrompt is left
// untouched: private-turn behavior files are managed at turn time.
func SyncAgentPermissionConfig(agentName string, fsRestricted bool) string {
	if agentName != "opencode" {
		return ""
	}
	env := os.Environ()
	fullRaw := envLookup(env, "AGENTSBB_OPENCODE_FULL_CONFIG")
	if fullRaw == "" {
		fullRaw = envLookup(env, "CLAWMESSENGER_OPENCODE_FULL_CONFIG")
	}
	if envFlagSet(fullRaw) ||
		envLookup(env, "OPENCODE_CONFIG") != "" ||
		envLookup(env, "AGENTSBB_OPENCODE_CONFIG") != "" ||
		envLookup(env, "CLAWMESSENGER_OPENCODE_CONFIG") != "" {
		return ""
	}
	return ensureDeviceOpencodeConfig(env, deviceOpencodeConfigInput{
		AgentName: agentName, FsRestricted: fsRestricted,
	})
}

// applyTurnInstructions performs the per-turn instruction-layer updates and
// returns the environment for the spawned agent (nil keeps inheritance).
func applyTurnInstructions(opts TurnOptions) []string {
	if opts.AgentName == "codex" {
		ensureCodexOutputStyle()
		ensureCodexFastStart()
		ensureCodexBehaviorPrompt(opts.BehaviorPrompt)
	}
	if opts.AgentName == "qwen" {
		ensureQwenFastStart()
	}
	identity := opts.AgentIdentity
	if identity == "" {
		identity = opts.AgentName
	}
	if opts.AgentName == "openclaw" && opts.FsRestricted {
		base := opts.Env
		if base == nil {
			base = os.Environ()
		} else {
			base = append([]string(nil), base...)
		}
		if path := ensureOpenClawRestrictedConfig(base, identity); path != "" {
			return setEnvValue(base, "OPENCLAW_CONFIG_PATH", path)
		}
	}
	wantDeviceConfig := identity == "ops" ||
		(identity == "opencode" && (opts.FsRestricted || opts.BehaviorPrompt != "")) ||
		((opts.Lean || opts.Terse) && identity == "opencode")
	if !wantDeviceConfig {
		if opts.Env != nil {
			return append([]string(nil), opts.Env...)
		}
		return nil
	}
	base := opts.Env
	if base == nil {
		base = os.Environ()
	} else {
		base = append([]string(nil), base...)
	}
	input := deviceOpencodeConfigInput{
		AgentName: identity, FsRestricted: opts.FsRestricted, Lean: opts.Lean, Terse: opts.Terse,
	}
	if identity != "ops" {
		prompt := opts.BehaviorPrompt
		input.BehaviorPrompt = &prompt
	}
	if configPath := ensureDeviceOpencodeConfig(base, input); configPath != "" {
		base = setEnvValue(base, "OPENCODE_CONFIG", configPath)
		base = setEnvValue(base, "XDG_CONFIG_HOME", deviceOpencodeConfigXDGHome(identity, opts.Lean, opts.Terse))
	}
	return base
}
