package agentrun

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCodexBehaviorPromptLifecycle(t *testing.T) {
	codexHome := t.TempDir()
	stateHome := t.TempDir()
	t.Setenv("CODEX_HOME", codexHome)
	t.Setenv("AGENTSBB_HOME", stateHome)
	path := filepath.Join(codexHome, "AGENTS.md")

	if ensureCodexBehaviorPrompt("") {
		t.Fatal("missing file with empty prompt should be a no-op")
	}
	if _, err := os.Stat(path); err == nil {
		t.Fatal("empty prompt should not create AGENTS.md")
	}
	if !ensureCodexBehaviorPrompt("规则A") {
		t.Fatal("expected initial write")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), codexBehaviorBegin) || !strings.Contains(string(data), "规则A") ||
		!strings.Contains(string(data), "## 行为规范（由 AgentsBB 设备端维护，可整段删除）") {
		t.Fatalf("behavior block = %q", data)
	}
	if ensureCodexBehaviorPrompt("规则A") {
		t.Fatal("identical prompt should not rewrite")
	}

	// Replace in place while keeping user content on both sides.
	existing := "用户前言\n\n" + codexBehaviorBegin + "\n旧内容\n" + codexBehaviorEnd + "\n\n用户结尾"
	if err := os.WriteFile(path, []byte(existing), 0o644); err != nil {
		t.Fatal(err)
	}
	if !ensureCodexBehaviorPrompt("新规则") {
		t.Fatal("expected in-place update")
	}
	data, _ = os.ReadFile(path)
	if !strings.Contains(string(data), "用户前言") || !strings.Contains(string(data), "用户结尾") ||
		!strings.Contains(string(data), "新规则") || strings.Contains(string(data), "旧内容") {
		t.Fatalf("updated file = %q", data)
	}

	// Legacy brand markers are normalized before replacement.
	legacy := "标题\n<!-- clawmessenger:behavior:begin -->\n旧内容\n<!-- clawmessenger:behavior:end -->\n尾巴"
	if err := os.WriteFile(path, []byte(legacy), 0o644); err != nil {
		t.Fatal(err)
	}
	if !ensureCodexBehaviorPrompt("规则B") {
		t.Fatal("expected legacy migration write")
	}
	data, _ = os.ReadFile(path)
	if strings.Contains(string(data), "clawmessenger:behavior") || strings.Contains(string(data), "旧内容") ||
		!strings.Contains(string(data), "规则B") || !strings.Contains(string(data), "标题") || !strings.Contains(string(data), "尾巴") {
		t.Fatalf("legacy migrated file = %q", data)
	}

	// Empty prompt strips the managed block and leaves user text intact.
	userOnly := "用户内容\n\n" + codexBehaviorBegin + "\n规则\n" + codexBehaviorEnd + "\n"
	if err := os.WriteFile(path, []byte(userOnly), 0o644); err != nil {
		t.Fatal(err)
	}
	if !ensureCodexBehaviorPrompt("") {
		t.Fatal("expected strip write")
	}
	data, _ = os.ReadFile(path)
	if string(data) != "用户内容\n" {
		t.Fatalf("stripped file = %q", data)
	}
	if ensureCodexBehaviorPrompt("") {
		t.Fatal("already stripped should be a no-op")
	}
}

func decodeBuiltConfig(t *testing.T, text string) map[string]interface{} {
	t.Helper()
	var out map[string]interface{}
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatalf("decode built config: %v (%s)", err, text)
	}
	return out
}

func TestBuildDeviceOpencodeConfigLeanAndRestrictions(t *testing.T) {
	raw := `{
  // comment
  "model": "quukk/glm-5.2",
  "small_model": "quukk/other",
  "plugin": ["superpowers"],
  "mcp": { "x": {} },
  "instructions": ["/user.md", "/user.md"],
  "permission": { "custom": "allow" },
  "tools": { "custom": true },
  "agent": { "build": { "keep": 1 } },
  "agents": { "build": { "permissions": [{ "action": "question", "effect": "allow" }] } },
  "providers": { "quukk": { "models": { "glm-5.2": { "limit": 10 } } } },
  "provider": { "quukk": { "models": { "glm-5.2": { "options": { "temperature": 0.3 } } } } },
  "note": "http://inside-string /* not comment */"
}`
	built, dropped, ok := BuildDeviceOpencodeConfig(raw, DeviceOpencodeConfigOpts{
		FsRestricted: true, Lean: true, NoInteractiveTools: true,
		Instructions: []string{"/user.md", "/state/behavior.md"},
	})
	if !ok {
		t.Fatal("build should succeed")
	}
	joined := strings.Join(dropped, ",")
	for _, want := range []string{"plugin", "mcp", "small_model:quukk/other", "reasoning:none@quukk/glm-5.2"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("dropped = %v missing %q", dropped, want)
		}
	}
	out := decodeBuiltConfig(t, built)
	if _, exists := out["plugin"]; exists {
		t.Fatal("plugin should be dropped")
	}
	if _, exists := out["mcp"]; exists {
		t.Fatal("mcp should be dropped")
	}
	if out["small_model"] != "quukk/glm-5.2" || out["note"] != "http://inside-string /* not comment */" {
		t.Fatalf("top level = %+v", out)
	}
	instructions := out["instructions"].([]interface{})
	if len(instructions) != 2 || instructions[0] != "/user.md" || instructions[1] != "/state/behavior.md" {
		t.Fatalf("instructions = %+v", instructions)
	}
	permission := out["permission"].(map[string]interface{})
	if permission["read"] != "deny" || permission["bash"] != "deny" || permission["custom"] != "allow" {
		t.Fatalf("permission = %+v", permission)
	}
	tools := out["tools"].(map[string]interface{})
	if tools["read"] != false || tools["write"] != false || tools["custom"] != true {
		t.Fatalf("tools = %+v", tools)
	}
	agentLegacy := out["agent"].(map[string]interface{})["build"].(map[string]interface{})
	if agentLegacy["prompt"] != LeanAgentSystemPrompt || agentLegacy["keep"] != float64(1) {
		t.Fatalf("agent.build = %+v", agentLegacy)
	}
	if agentLegacy["tools"].(map[string]interface{})["*"] != false {
		t.Fatalf("lean agent tools = %+v", agentLegacy["tools"])
	}
	agentsV2 := out["agents"].(map[string]interface{})["build"].(map[string]interface{})
	if agentsV2["system"] != LeanAgentSystemPrompt {
		t.Fatalf("agents.build = %+v", agentsV2)
	}
	permissionsV2 := agentsV2["permissions"].([]interface{})
	if len(permissionsV2) != 3 {
		t.Fatalf("agents.build.permissions = %+v", permissionsV2)
	}
	if permissionsV2[0].(map[string]interface{})["action"] != "*" ||
		permissionsV2[1].(map[string]interface{})["action"] != "question" ||
		permissionsV2[2].(map[string]interface{})["action"] != "ask_user" {
		t.Fatalf("agents.build.permissions = %+v", permissionsV2)
	}
	providersV2 := out["providers"].(map[string]interface{})["quukk"].(map[string]interface{})["models"].(map[string]interface{})["glm-5.2"].(map[string]interface{})
	if providersV2["settings"].(map[string]interface{})["reasoningEffort"] != "none" || providersV2["limit"] != float64(10) {
		t.Fatalf("providers model = %+v", providersV2)
	}
	providersV1 := out["provider"].(map[string]interface{})["quukk"].(map[string]interface{})["models"].(map[string]interface{})["glm-5.2"].(map[string]interface{})
	if providersV1["options"].(map[string]interface{})["reasoningEffort"] != "none" ||
		providersV1["options"].(map[string]interface{})["temperature"] != 0.3 {
		t.Fatalf("provider model = %+v", providersV1)
	}
}

func TestBuildDeviceOpencodeConfigTerseAndInvalid(t *testing.T) {
	raw := `{"model":"a/b","agent":{"build":{"tools":{"read":true}}},"agents":{"build":{"permissions":[{"action":"question"},{"action":"bash","effect":"allow"}]}}}`
	terse, _, ok := BuildDeviceOpencodeConfig(raw, DeviceOpencodeConfigOpts{Terse: true})
	if !ok {
		t.Fatal("terse build failed")
	}
	out := decodeBuiltConfig(t, terse)
	buildLegacy := out["agent"].(map[string]interface{})["build"].(map[string]interface{})
	if buildLegacy["prompt"] != TerseAgentSystemPrompt || buildLegacy["tools"].(map[string]interface{})["read"] != true {
		t.Fatalf("terse agent.build = %+v", buildLegacy)
	}
	buildV2 := out["agents"].(map[string]interface{})["build"].(map[string]interface{})
	if buildV2["system"] != TerseAgentSystemPrompt {
		t.Fatalf("terse agents.build = %+v", buildV2)
	}
	if len(buildV2["permissions"].([]interface{})) != 2 {
		t.Fatalf("terse should keep permissions untouched: %+v", buildV2["permissions"])
	}
	noTools, _, ok := BuildDeviceOpencodeConfig(raw, DeviceOpencodeConfigOpts{NoInteractiveTools: true})
	if !ok {
		t.Fatal("no-interactive build failed")
	}
	out = decodeBuiltConfig(t, noTools)
	buildLegacy = out["agent"].(map[string]interface{})["build"].(map[string]interface{})
	legacyTools := buildLegacy["tools"].(map[string]interface{})
	if legacyTools["question"] != false || legacyTools["ask_user"] != false || legacyTools["read"] != true {
		t.Fatalf("legacy tools = %+v", legacyTools)
	}
	permissions := out["agents"].(map[string]interface{})["build"].(map[string]interface{})["permissions"].([]interface{})
	if len(permissions) != 3 || permissions[0].(map[string]interface{})["action"] != "bash" ||
		permissions[1].(map[string]interface{})["action"] != "question" ||
		permissions[2].(map[string]interface{})["action"] != "ask_user" {
		t.Fatalf("permissions = %+v", permissions)
	}

	for _, invalid := range []string{"{", "[]", `"text"`} {
		if _, _, ok := BuildDeviceOpencodeConfig(invalid, DeviceOpencodeConfigOpts{}); ok {
			t.Fatalf("invalid config %q should fail", invalid)
		}
	}
}

func TestEnsureDeviceOpencodeConfigLifecycle(t *testing.T) {
	stateDir := t.TempDir()
	xdg := t.TempDir()
	t.Setenv("AGENTSBB_HOME", stateDir)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", xdg)
	sourcePath := filepath.Join(xdg, "opencode", "opencode.json")
	if err := os.MkdirAll(filepath.Dir(sourcePath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sourcePath, []byte(`{"model":"quukk/glm-5.2","plugin":["x"],"instructions":["/user.md"]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	env := []string{"XDG_CONFIG_HOME=" + xdg, "AGENTSBB_HOME=" + stateDir}
	prompt := "行为规则"
	target := ensureDeviceOpencodeConfig(env, deviceOpencodeConfigInput{
		AgentName: "opencode", BehaviorPrompt: &prompt, FsRestricted: true, Lean: true,
	})
	wantTarget := filepath.Join(stateDir, "opencode-device-opencode-lean.json")
	if target != wantTarget {
		t.Fatalf("target = %q, want %q", target, wantTarget)
	}
	builtRaw, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	built := decodeBuiltConfig(t, string(builtRaw))
	behaviorPath := filepath.Join(stateDir, "agent-behavior", "opencode.md")
	instructions := built["instructions"].([]interface{})
	if len(instructions) != 2 || instructions[0] != "/user.md" || instructions[1] != behaviorPath {
		t.Fatalf("instructions = %+v", instructions)
	}
	behaviorBody, err := os.ReadFile(behaviorPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(behaviorBody), behaviorHeadingText) || !strings.Contains(string(behaviorBody), prompt) {
		t.Fatalf("behavior file = %q", behaviorBody)
	}
	if _, exists := built["plugin"]; exists {
		t.Fatal("derived config kept plugin")
	}

	// nil behaviorPrompt keeps the existing behavior file and instructions link.
	if got := ensureDeviceOpencodeConfig(env, deviceOpencodeConfigInput{AgentName: "opencode", Lean: true}); got != target {
		t.Fatalf("nil behavior target = %q", got)
	}
	builtRaw, _ = os.ReadFile(target)
	built = decodeBuiltConfig(t, string(builtRaw))
	if len(built["instructions"].([]interface{})) != 2 {
		t.Fatalf("nil behavior should keep instruction: %+v", built["instructions"])
	}

	// Empty behaviorPrompt clears the file and removes it from instructions.
	empty := ""
	ensureDeviceOpencodeConfig(env, deviceOpencodeConfigInput{AgentName: "opencode", BehaviorPrompt: &empty, Lean: true})
	if _, err := os.Stat(behaviorPath); !os.IsNotExist(err) {
		t.Fatalf("behavior file should be removed: %v", err)
	}
	builtRaw, _ = os.ReadFile(target)
	built = decodeBuiltConfig(t, string(builtRaw))
	if len(built["instructions"].([]interface{})) != 1 || built["instructions"].([]interface{})[0] != "/user.md" {
		t.Fatalf("cleared instructions = %+v", built["instructions"])
	}

	terseTarget := ensureDeviceOpencodeConfig(env, deviceOpencodeConfigInput{AgentName: "opencode", BehaviorPrompt: &empty, Terse: true})
	if terseTarget != filepath.Join(stateDir, "opencode-device-opencode-terse.json") {
		t.Fatalf("terse target = %q", terseTarget)
	}

	// Invalid JSON source is left alone (returns empty).
	if err := os.WriteFile(sourcePath, []byte("{broken"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := ensureDeviceOpencodeConfig(env, deviceOpencodeConfigInput{AgentName: "opencode"}); got != "" {
		t.Fatalf("broken source should fail closed: %q", got)
	}

	// Missing config source -> derive from an empty base so device-only
	// restrictions/instructions still reach OpenCode 2.x.
	if err := os.Remove(sourcePath); err != nil {
		t.Fatal(err)
	}
	if got := ensureDeviceOpencodeConfig(env, deviceOpencodeConfigInput{AgentName: "opencode", FsRestricted: true}); got == "" {
		t.Fatal("missing source should derive from an empty base")
	} else {
		raw, err := os.ReadFile(got)
		if err != nil {
			t.Fatal(err)
		}
		config := decodeBuiltConfig(t, string(raw))
		if permission := config["permission"].(map[string]interface{}); permission["edit"] != "deny" || permission["bash"] != "deny" {
			t.Fatalf("missing source restricted config = %+v", config)
		}
	}
}

func TestApplyTurnInstructions(t *testing.T) {
	stateDir := t.TempDir()
	codexHome := t.TempDir()
	xdg := t.TempDir()
	t.Setenv("AGENTSBB_HOME", stateDir)
	t.Setenv("CODEX_HOME", codexHome)
	t.Setenv("XDG_CONFIG_HOME", xdg)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", t.TempDir())
	if err := os.MkdirAll(filepath.Join(xdg, "opencode"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(xdg, "opencode", "opencode.json"), []byte(`{"model":"a/b"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	baseEnv := []string{"XDG_CONFIG_HOME=" + xdg, "AGENTSBB_HOME=" + stateDir}

	if env := applyTurnInstructions(TurnOptions{AgentName: "claude", Env: baseEnv}); len(env) != len(baseEnv) {
		t.Fatalf("claude env changed: %v", env)
	}
	if env := applyTurnInstructions(TurnOptions{AgentName: "claude"}); env != nil {
		t.Fatalf("claude inherited env = %v", env)
	}
	if env := applyTurnInstructions(TurnOptions{AgentName: "codex", BehaviorPrompt: "码规则"}); env != nil {
		t.Fatalf("codex should keep inherited env: %v", env)
	}
	codexBody, err := os.ReadFile(filepath.Join(codexHome, "AGENTS.md"))
	if err != nil || !strings.Contains(string(codexBody), "码规则") {
		t.Fatalf("codex behavior file = %q, %v", codexBody, err)
	}

	env := applyTurnInstructions(TurnOptions{
		AgentName: "opencode", AgentIdentity: "opencode", BehaviorPrompt: "私聊规则", Env: baseEnv,
	})
	configPath := envLookup(env, "OPENCODE_CONFIG")
	if configPath != filepath.Join(stateDir, "opencode-device-opencode.json") {
		t.Fatalf("opencode config env = %q (%v)", configPath, env)
	}
	if _, err := os.Stat(configPath); err != nil {
		t.Fatalf("derived config missing: %v", err)
	}
	xdgHome := envLookup(env, "XDG_CONFIG_HOME")
	if xdgHome != deviceOpencodeConfigXDGHome("opencode", false, false) {
		t.Fatalf("opencode xdg home = %q", xdgHome)
	}
	if _, err := os.Stat(filepath.Join(xdgHome, "opencode", "opencode.json")); err != nil {
		t.Fatalf("opencode xdg config missing: %v", err)
	}

	leanEnv := applyTurnInstructions(TurnOptions{
		AgentName: "opencode", AgentIdentity: "opencode", Lean: true, BehaviorPrompt: "", Env: nil,
	})
	if leanPath := envLookup(leanEnv, "OPENCODE_CONFIG"); leanPath != filepath.Join(stateDir, "opencode-device-opencode-lean.json") {
		t.Fatalf("lean config path = %q", leanPath)
	}
	if leanXDG := envLookup(leanEnv, "XDG_CONFIG_HOME"); leanXDG != deviceOpencodeConfigXDGHome("opencode", true, false) {
		t.Fatalf("lean xdg home = %q", leanXDG)
	}

	opsEnv := applyTurnInstructions(TurnOptions{
		AgentName: "opencode", AgentIdentity: "ops", BehaviorPrompt: "ops 规则", Env: baseEnv,
	})
	if opsPath := envLookup(opsEnv, "OPENCODE_CONFIG"); opsPath != filepath.Join(stateDir, "opencode-device-ops.json") {
		t.Fatalf("ops config path = %q", opsPath)
	}
	if opsXDG := envLookup(opsEnv, "XDG_CONFIG_HOME"); opsXDG != deviceOpencodeConfigXDGHome("ops", false, false) {
		t.Fatalf("ops xdg home = %q", opsXDG)
	}
	if _, err := os.Stat(filepath.Join(stateDir, "agent-behavior", "ops.md")); !os.IsNotExist(err) {
		t.Fatalf("ops should not write a behavior instruction file: %v", err)
	}
}

func TestCodexOutputStyleAndFastStart(t *testing.T) {
	codexHome := t.TempDir()
	t.Setenv("CODEX_HOME", codexHome)
	agentsPath := filepath.Join(codexHome, "AGENTS.md")
	userExisting := "用户说明\n\n<!-- clawmessenger:output-style:begin -->\n旧风格\n<!-- clawmessenger:output-style:end -->\n\n用户结尾"
	if err := os.WriteFile(agentsPath, []byte(userExisting), 0o644); err != nil {
		t.Fatal(err)
	}
	if !ensureCodexOutputStyle() {
		t.Fatal("expected output style write")
	}
	body, err := os.ReadFile(agentsPath)
	if err != nil {
		t.Fatal(err)
	}
	text := string(body)
	if !strings.Contains(text, codexOutputStyleBegin) || !strings.Contains(text, "正文只写成品内容") ||
		!strings.Contains(text, "用户说明") || !strings.Contains(text, "用户结尾") ||
		strings.Contains(text, "clawmessenger:output-style") || strings.Contains(text, "旧风格") {
		t.Fatalf("output style file = %q", text)
	}
	if ensureCodexOutputStyle() {
		t.Fatal("identical output style should not rewrite")
	}

	configPath := filepath.Join(codexHome, "config.toml")
	config := "[model]\nname = \"x\"\n\n[plugins.\"slack@openai-curated\"]\nenabled = true\ntoken = \"keep\"\n\n[plugins.\"google-calendar@openai-curated\"]\n  enabled = true\n\n[plugins.\"other\"]\nenabled = true\n"
	if err := os.WriteFile(configPath, []byte(config), 0o644); err != nil {
		t.Fatal(err)
	}
	if !ensureCodexFastStart() {
		t.Fatal("expected fast start rewrite")
	}
	updated, _ := os.ReadFile(configPath)
	updatedText := string(updated)
	if strings.Contains(updatedText, "[plugins.\"slack@openai-curated\"]\nenabled = true") ||
		strings.Contains(updatedText, "[plugins.\"google-calendar@openai-curated\"]\n  enabled = true") ||
		!strings.Contains(updatedText, "[plugins.\"slack@openai-curated\"]\nenabled = false\ntoken = \"keep\"") ||
		!strings.Contains(updatedText, "[plugins.\"other\"]\nenabled = true") {
		t.Fatalf("config after fast start = %q", updatedText)
	}
	if ensureCodexFastStart() {
		t.Fatal("already disabled plugins should not rewrite")
	}
	if err := os.Remove(configPath); err != nil {
		t.Fatal(err)
	}
	if ensureCodexFastStart() {
		t.Fatal("missing config should be a no-op")
	}

	crlf := "[plugins.\"slack@openai-curated\"]\r\nenabled = true\r\n\r\n[plugins.\"other\"]\r\nenabled = true\r\n"
	fixed, changed := disableCodexPluginSections(crlf, []string{"slack@openai-curated"})
	if !changed || !strings.Contains(fixed, "enabled = false\r\n") ||
		strings.Contains(fixed, "slack@openai-curated\"]\r\nenabled = true") ||
		!strings.Contains(fixed, "[plugins.\"other\"]\r\nenabled = true") {
		t.Fatalf("crlf rewrite = %q changed=%v", fixed, changed)
	}
}

func TestQwenFastStart(t *testing.T) {
	qwenHome := t.TempDir()
	t.Setenv("QWEN_HOME", qwenHome)
	settingsPath := filepath.Join(qwenHome, "settings.json")
	if err := os.WriteFile(settingsPath, []byte(`{"theme":"dark","memory":{"other":1}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if !ensureQwenFastStart() {
		t.Fatal("expected qwen settings rewrite")
	}
	var settings map[string]interface{}
	raw, _ := os.ReadFile(settingsPath)
	if err := json.Unmarshal(raw, &settings); err != nil {
		t.Fatal(err)
	}
	memory := settings["memory"].(map[string]interface{})
	if settings["theme"] != "dark" || memory["enableManagedAutoMemory"] != false || memory["other"] != float64(1) {
		t.Fatalf("settings = %+v", settings)
	}
	if ensureQwenFastStart() {
		t.Fatal("explicit key should stop further writes")
	}
	if err := os.WriteFile(settingsPath, []byte(`{"memory":{"enableManagedAutoMemory":true}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if ensureQwenFastStart() {
		t.Fatal("explicit true must be preserved")
	}
	preserved, _ := os.ReadFile(settingsPath)
	if !strings.Contains(string(preserved), `"enableManagedAutoMemory":true`) {
		t.Fatalf("explicit value changed: %s", preserved)
	}
	if err := os.WriteFile(settingsPath, []byte("{broken"), 0o644); err != nil {
		t.Fatal(err)
	}
	if ensureQwenFastStart() {
		t.Fatal("broken settings should be ignored")
	}
	if err := os.Remove(settingsPath); err != nil {
		t.Fatal(err)
	}
	if ensureQwenFastStart() {
		t.Fatal("missing settings should be ignored")
	}
}

func TestApplyTurnInstructionsRunsCodexAndQwenMaintenance(t *testing.T) {
	codexHome := t.TempDir()
	qwenHome := t.TempDir()
	t.Setenv("CODEX_HOME", codexHome)
	t.Setenv("QWEN_HOME", qwenHome)
	if err := os.WriteFile(filepath.Join(codexHome, "config.toml"), []byte("[plugins.\"slack@openai-curated\"]\nenabled = true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(qwenHome, "settings.json"), []byte(`{"memory":{}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	applyTurnInstructions(TurnOptions{AgentName: "codex"})
	agents, err := os.ReadFile(filepath.Join(codexHome, "AGENTS.md"))
	if err != nil || !strings.Contains(string(agents), codexOutputStyleBegin) {
		t.Fatalf("codex output style missing: %q %v", agents, err)
	}
	config, _ := os.ReadFile(filepath.Join(codexHome, "config.toml"))
	if !strings.Contains(string(config), "enabled = false") {
		t.Fatalf("codex fast start not applied: %q", config)
	}
	applyTurnInstructions(TurnOptions{AgentName: "qwen"})
	qwenRaw, _ := os.ReadFile(filepath.Join(qwenHome, "settings.json"))
	if !strings.Contains(string(qwenRaw), `"enableManagedAutoMemory": false`) {
		t.Fatalf("qwen fast start not applied: %q", qwenRaw)
	}
}

func TestSyncAgentPermissionConfig(t *testing.T) {
	stateDir := t.TempDir()
	xdg := t.TempDir()
	t.Setenv("AGENTSBB_HOME", stateDir)
	t.Setenv("XDG_CONFIG_HOME", xdg)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", t.TempDir())
	t.Setenv("OPENCODE_CONFIG", "")
	t.Setenv("AGENTSBB_OPENCODE_CONFIG", "")
	t.Setenv("CLAWMESSENGER_OPENCODE_CONFIG", "")
	t.Setenv("AGENTSBB_OPENCODE_FULL_CONFIG", "")
	t.Setenv("CLAWMESSENGER_OPENCODE_FULL_CONFIG", "")
	if err := os.MkdirAll(filepath.Join(xdg, "opencode"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(xdg, "opencode", "opencode.json"), []byte(`{"model":"quukk/glm-5.2"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(stateDir, "opencode-device-opencode.json")
	if path := SyncAgentPermissionConfig("opencode", true); path != target {
		t.Fatalf("sync restricted path = %q, want %q", path, target)
	}
	raw, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	xdgTarget := filepath.Join(stateDir, "opencode-device-opencode-config", "opencode", "opencode.json")
	if xdgRaw, err := os.ReadFile(xdgTarget); err != nil || string(xdgRaw) != string(raw) {
		t.Fatalf("sync xdg copy mismatch: err=%v", err)
	}
	config := decodeBuiltConfig(t, string(raw))
	permission := config["permission"].(map[string]interface{})
	if permission["read"] != "deny" || permission["bash"] != "deny" {
		t.Fatalf("restricted config = %+v", config)
	}
	if _, hasInstructions := config["instructions"]; hasInstructions {
		t.Fatalf("sync must preserve behavior file untouched: %+v", config)
	}
	if path := SyncAgentPermissionConfig("opencode", false); path != target {
		t.Fatalf("sync unrestricted path = %q", path)
	}
	raw, _ = os.ReadFile(target)
	config = decodeBuiltConfig(t, string(raw))
	if _, hasPermission := config["permission"]; hasPermission {
		t.Fatalf("unrestricted config kept deny keys: %+v", config)
	}
	if path := SyncAgentPermissionConfig("claude", true); path != "" {
		t.Fatalf("non-opencode sync = %q", path)
	}
	t.Setenv("AGENTSBB_OPENCODE_FULL_CONFIG", "1")
	if path := SyncAgentPermissionConfig("opencode", true); path != "" {
		t.Fatalf("full config should skip sync: %q", path)
	}
	t.Setenv("AGENTSBB_OPENCODE_FULL_CONFIG", "0")
	t.Setenv("OPENCODE_CONFIG", "/user/opencode.json")
	if path := SyncAgentPermissionConfig("opencode", true); path != "" {
		t.Fatalf("user-managed config should skip sync: %q", path)
	}
}

func TestOpenClawRestrictedConfig(t *testing.T) {
	stateDir := t.TempDir()
	home := t.TempDir()
	t.Setenv("AGENTSBB_HOME", stateDir)
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("OPENCLAW_CONFIG_PATH", "")

	env := applyTurnInstructions(TurnOptions{AgentName: "openclaw", FsRestricted: true})
	cfgPath := envLookup(env, "OPENCLAW_CONFIG_PATH")
	want := filepath.Join(stateDir, "openclaw-device-openclaw.json")
	if cfgPath != want {
		t.Fatalf("openclaw config path = %q, want %q", cfgPath, want)
	}
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	var cfg map[string]interface{}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	tools := cfg["tools"].(map[string]interface{})
	if tools["exec"].(map[string]interface{})["mode"] != "deny" {
		t.Fatalf("openclaw exec mode = %+v", tools["exec"])
	}
	denied := map[string]bool{}
	for _, item := range tools["deny"].([]interface{}) {
		denied[item.(string)] = true
	}
	for _, name := range []string{"read", "write", "edit", "apply_patch", "exec", "process"} {
		if !denied[name] {
			t.Fatalf("openclaw deny missing %q: %+v", name, denied)
		}
	}

	// Unrestricted turns keep the user's config untouched.
	if unrestricted := applyTurnInstructions(TurnOptions{AgentName: "openclaw"}); envLookup(unrestricted, "OPENCLAW_CONFIG_PATH") != "" {
		t.Fatalf("unrestricted openclaw got override: %v", unrestricted)
	}

	// Existing config fields survive and existing deny entries are kept.
	userConfig := filepath.Join(home, ".openclaw", "openclaw.json")
	if err := os.MkdirAll(filepath.Dir(userConfig), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(userConfig, []byte(`{"models":{"x":1},"tools":{"deny":["browser"]}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	env = applyTurnInstructions(TurnOptions{AgentName: "openclaw", FsRestricted: true})
	raw, err = os.ReadFile(envLookup(env, "OPENCLAW_CONFIG_PATH"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg["models"] == nil || !strings.Contains(string(raw), "browser") {
		t.Fatalf("user openclaw config not preserved: %s", raw)
	}
}
