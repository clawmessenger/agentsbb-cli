package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/agentrun"
	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/protocol"
)

func decodeRoleResult(t *testing.T, raw string) (string, string, map[string]interface{}) {
	t.Helper()
	var envelope struct {
		RequestID string                 `json:"request_id"`
		MsgType   string                 `json:"msg_type"`
		Payload   map[string]interface{} `json:"payload"`
	}
	if err := json.Unmarshal([]byte(raw), &envelope); err != nil {
		t.Fatalf("decode command_result: %v (%s)", err, raw)
	}
	return envelope.RequestID, envelope.MsgType, envelope.Payload
}

func TestParseRoleRecommendRequest(t *testing.T) {
	base := func(params map[string]interface{}) *protocol.CommandContent {
		return &protocol.CommandContent{
			RequestID: "roles_1", Service: "discussion", Action: RoleRecommendAction, Params: params,
		}
	}

	parsed := ParseRoleRecommendRequest(base(map[string]interface{}{
		"topic": "AI 与就业", "goal": "", "max_roles": float64(3), "timestamp": float64(1_700_000_000_000),
	}))
	if parsed == nil {
		t.Fatal("expected valid request")
	}
	if parsed.RequestID != "roles_1" || parsed.Topic != "AI 与就业" || parsed.Goal != "" ||
		parsed.MaxRoles != 3 || parsed.RecommendationPrompt != "" || parsed.TimeoutMs != 55_000 ||
		!parsed.HasTimestamp || parsed.Timestamp != 1_700_000_000_000 {
		t.Fatalf("parsed = %+v", parsed)
	}

	defaults := ParseRoleRecommendRequest(base(map[string]interface{}{"topic": "t"}))
	if defaults == nil || defaults.MaxRoles != 3 || defaults.Goal != "" ||
		defaults.RecommendationPrompt != "" || defaults.HasTimestamp || defaults.Style != "" || defaults.Model != "" {
		t.Fatalf("defaults = %+v", defaults)
	}

	model := ParseRoleRecommendRequest(base(map[string]interface{}{
		"topic": "t", "model": "opencode/minimax-m2.1-flash-free",
	}))
	if model == nil || model.Model != "opencode/minimax-m2.1-flash-free" {
		t.Fatalf("model = %+v", model)
	}
	for _, raw := range []interface{}{"   ", float64(42), strings.Repeat("x", 201)} {
		if got := ParseRoleRecommendRequest(base(map[string]interface{}{"topic": "t", "model": raw})); got == nil || got.Model != "" {
			t.Fatalf("model %v should be ignored: %+v", raw, got)
		}
	}
	if got := ParseRoleRecommendRequest(base(map[string]interface{}{"topic": "t", "model": strings.Repeat("x", 200)})); got == nil || got.Model != strings.Repeat("x", 200) {
		t.Fatalf("200-char model should be kept: %+v", got)
	}

	if got := ParseRoleRecommendRequest(base(map[string]interface{}{"max_roles": float64(3)})); got != nil {
		t.Fatalf("missing topic should reject: %+v", got)
	}
	if got := ParseRoleRecommendRequest(base(map[string]interface{}{"topic": "   "})); got != nil {
		t.Fatalf("blank topic should reject: %+v", got)
	}
	for _, raw := range []interface{}{
		float64(0), float64(9), float64(2.5), "3", true, []interface{}{1},
	} {
		if got := ParseRoleRecommendRequest(base(map[string]interface{}{"topic": "t", "max_roles": raw})); got != nil {
			t.Fatalf("max_roles %v should reject: %+v", raw, got)
		}
	}
	if got := ParseRoleRecommendRequest(base(map[string]interface{}{"topic": "t", "max_roles": nil})); got == nil || got.MaxRoles != 3 {
		t.Fatalf("null max_roles should default to 3: %+v", got)
	}
	if got := ParseRoleRecommendRequest(base(map[string]interface{}{"topic": "t", "max_roles": float64(8)})); got == nil || got.MaxRoles != 8 {
		t.Fatalf("max_roles 8 should accept: %+v", got)
	}

	styleCases := []struct {
		name   string
		params map[string]interface{}
		want   string
	}{
		{"absent", map[string]interface{}{"topic": "t"}, ""},
		{"camel", map[string]interface{}{"topic": "t", "style": "debate"}, "debate"},
		{"snake", map[string]interface{}{"topic": "t", "discussion_style": "review"}, "review"},
		{"null falls back", map[string]interface{}{"topic": "t", "style": nil, "discussion_style": "review"}, "review"},
		{"blank", map[string]interface{}{"topic": "t", "style": "   "}, ""},
		{"too long", map[string]interface{}{"topic": "t", "style": strings.Repeat("x", 65)}, ""},
		{"max length", map[string]interface{}{"topic": "t", "style": strings.Repeat("x", 64)}, strings.Repeat("x", 64)},
	}
	for _, tc := range styleCases {
		got := ParseRoleRecommendRequest(base(tc.params))
		if got == nil || got.Style != tc.want {
			t.Fatalf("style %s: got %+v, want %q", tc.name, got, tc.want)
		}
	}

	badTimestamp := ParseRoleRecommendRequest(base(map[string]interface{}{
		"topic": "t", "timestamp": float64(1.5),
	}))
	if badTimestamp == nil || badTimestamp.HasTimestamp {
		t.Fatalf("non-integer timestamp should be ignored: %+v", badTimestamp)
	}
}

func TestRoleRecommendTurnTimeout(t *testing.T) {
	cases := []struct {
		input interface{}
		want  int64
	}{
		{float64(60), 57_000},
		{float64(600), 300_000},
		{float64(2), 5_000},
		{nil, 55_000},
		{float64(0), 55_000},
		{float64(-5), 55_000},
		{"60", 55_000},
		{60, 57_000},
	}
	for _, tc := range cases {
		if got := RoleRecommendTurnTimeout(tc.input); got != tc.want {
			t.Fatalf("timeout(%v) = %d, want %d", tc.input, got, tc.want)
		}
	}
	parsed := ParseRoleRecommendRequest(&protocol.CommandContent{
		RequestID: "roles_1", Params: map[string]interface{}{"topic": "t", "timeout_seconds": float64(60)},
	})
	if parsed == nil || parsed.TimeoutMs != 57_000 {
		t.Fatalf("carried timeout = %+v", parsed)
	}
}

func TestRoleRecommendTargetRoleCount(t *testing.T) {
	cases := map[int]int{1: 1, 2: 2, 3: 3, 4: 3, 8: 3, 0: 1, -5: 1, 99: 3}
	for input, want := range cases {
		if got := RoleRecommendTargetRoleCount(input); got != want {
			t.Fatalf("target(%d) = %d, want %d", input, got, want)
		}
	}
}

func roleRecommendReq(overrides map[string]interface{}) *RoleRecommendRequest {
	req := &RoleRecommendRequest{
		RequestID: "r", Topic: "AI 与就业", MaxRoles: 3,
	}
	for key, value := range overrides {
		switch key {
		case "topic":
			req.Topic, _ = value.(string)
		case "goal":
			req.Goal, _ = value.(string)
		case "maxRoles":
			req.MaxRoles, _ = value.(int)
		case "recommendationPrompt":
			req.RecommendationPrompt, _ = value.(string)
		case "style":
			req.Style, _ = value.(string)
		}
	}
	return req
}

func TestBuildRoleRecommendPrompt(t *testing.T) {
	prompt := BuildRoleRecommendPrompt(roleRecommendReq(map[string]interface{}{
		"goal": "找平衡", "maxRoles": 4, "recommendationPrompt": "用中文，角色要具体",
	}))
	if !strings.HasPrefix(prompt, "用中文，角色要具体") {
		t.Fatalf("operator prompt should lead: %q", prompt)
	}
	for _, want := range []string{
		"Topic: AI 与就业", "Goal: 找平衡", "Return exactly 3 roles.",
		`"speaking_order"`, "不写小标题、不分点、不举例", "<= 20 characters", "120",
	} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("prompt missing %q:\n%s", want, prompt)
		}
	}
	if strings.Contains(prompt, "Return exactly 4 roles.") || strings.Contains(prompt, "Discussion style:") {
		t.Fatalf("unexpected prompt content:\n%s", prompt)
	}

	noGoal := BuildRoleRecommendPrompt(roleRecommendReq(map[string]interface{}{"maxRoles": 2, "topic": "t"}))
	if strings.Contains(noGoal, "Goal:") || !strings.Contains(noGoal, "Return exactly 2 roles.") {
		t.Fatalf("no-goal prompt =\n%s", noGoal)
	}

	debate := BuildRoleRecommendPrompt(roleRecommendReq(map[string]interface{}{
		"style": "debate", "maxRoles": 2, "goal": "以正反辩论的方式展开讨论",
	}))
	for _, want := range []string{
		"Discussion style: 正反辩论 (debate).", "1. 正方主辩", "2. 反方主辩",
		"Return exactly 2 roles.", "针锋相对",
		"Fold this style's speaking voice into each role_prompt's single continuous paragraph",
	} {
		if !strings.Contains(debate, want) {
			t.Fatalf("debate prompt missing %q:\n%s", want, debate)
		}
	}
	if strings.Contains(debate, "3. 证据审查员") || strings.Contains(debate, "add up to") {
		t.Fatalf("debate prompt should cap cast at 2:\n%s", debate)
	}
	roomy := BuildRoleRecommendPrompt(roleRecommendReq(map[string]interface{}{"style": "debate", "maxRoles": 8}))
	if !strings.Contains(roomy, "3. 证据审查员") || strings.Contains(roomy, "4. 裁判") ||
		!strings.Contains(roomy, "Return exactly 3 roles.") {
		t.Fatalf("roomy debate prompt:\n%s", roomy)
	}

	goalOnly := BuildRoleRecommendPrompt(roleRecommendReq(map[string]interface{}{
		"style": "", "goal": "围绕“AI 与就业”，以正反两方交锋辩论的方式展开讨论。",
	}))
	explicit := BuildRoleRecommendPrompt(roleRecommendReq(map[string]interface{}{
		"style": "debate", "goal": "围绕“AI 与就业”，以正反两方交锋辩论的方式展开讨论。",
	}))
	if goalOnly != explicit {
		t.Fatal("goal-only fallback should match explicit style")
	}
}

func TestDetectDiscussionStyleAndVoices(t *testing.T) {
	if got := DetectDiscussionStyle("debate", ""); got != "debate" {
		t.Fatalf("got %q", got)
	}
	if got := DetectDiscussionStyle("", "围绕“X”，以专家多角度评审的方式展开讨论，形成可执行的共识。"); got != "review" {
		t.Fatalf("got %q", got)
	}
	if got := DetectDiscussionStyle("nonsense", "围绕“X”，以聚焦决策凝聚共识的方式展开讨论。"); got != "consensus" {
		t.Fatalf("got %q", got)
	}
	if got := DetectDiscussionStyle("", "没有风格短语的 goal"); got != "" {
		t.Fatalf("got %q", got)
	}
	if got := DetectDiscussionStyle("nonsense", ""); got != "" {
		t.Fatalf("got %q", got)
	}

	markers := map[string]string{
		"free": "像熟人聊天", "brainstorm": "异想天开", "debate": "我反对",
		"review": "风险等级", "consensus": "代价是",
	}
	owners := map[string]string{}
	for _, id := range roleStyleOrder {
		prompt := BuildRoleRecommendPrompt(roleRecommendReq(map[string]interface{}{"style": id, "maxRoles": 8}))
		if !strings.Contains(prompt, "Discussion style: ") || !strings.Contains(prompt, markers[id]) ||
			!strings.Contains(prompt, "role_prompt") {
			t.Fatalf("style %s prompt missing style section:\n%s", id, prompt)
		}
		for index, name := range roleStyleProfiles[id].roleNames[:RoleRecommendTargetRoles] {
			if owner, exists := owners[name]; exists {
				t.Fatalf("role %q shared by %s and %s", name, owner, id)
			}
			owners[name] = id
			line := "" + string(rune('1'+index)) + ". " + name
			if !strings.Contains(prompt, line) {
				t.Fatalf("style %s prompt missing line %q", id, line)
			}
		}
	}
	if len(owners) != len(roleStyleOrder)*RoleRecommendTargetRoles {
		t.Fatalf("owners = %v", owners)
	}
}

func TestParseRoleRecommendationOutput(t *testing.T) {
	roles := []map[string]interface{}{
		{"role_name": "主持人", "role_prompt": "引导讨论", "speaking_order": 0},
		{"role_name": "质疑者", "role_prompt": "提出反例", "speaking_order": 1},
	}
	rawRoles, _ := json.Marshal(map[string]interface{}{"roles": roles})
	cases := map[string]string{
		"bare":      string(rawRoles),
		"fenced":    "Here you go:\n```json\n" + string(rawRoles) + "\n```",
		"prose":     "Sure! " + string(rawRoles) + " done.",
		"uppercase": "```JSON\n" + string(rawRoles) + "\n```",
	}
	for name, output := range cases {
		parsed, ok := ParseRoleRecommendationOutput(output, 3)
		if !ok || len(parsed) != 2 || parsed[0].RoleName != "主持人" || parsed[1].RoleName != "质疑者" ||
			parsed[0].SpeakingOrder != 0 || parsed[1].SpeakingOrder != 1 {
			t.Fatalf("%s: parsed = %+v ok=%v", name, parsed, ok)
		}
	}

	shuffled := map[string]interface{}{"roles": []interface{}{
		map[string]interface{}{"role_name": "B", "role_prompt": "p", "speaking_order": "1"},
		map[string]interface{}{"role_name": "A", "role_prompt": "p", "speaking_order": "0"},
	}}
	data, _ := json.Marshal(shuffled)
	parsed, ok := ParseRoleRecommendationOutput(string(data), 2)
	if !ok || len(parsed) != 2 || parsed[0].RoleName != "A" || parsed[1].RoleName != "B" ||
		parsed[0].SpeakingOrder != 0 || parsed[1].SpeakingOrder != 1 {
		t.Fatalf("shuffled parsed = %+v ok=%v", parsed, ok)
	}

	trimmed := map[string]interface{}{"roles": []interface{}{
		map[string]interface{}{"role_name": " A ", "role_prompt": " p ", "speaking_order": " 0 "},
	}}
	data, _ = json.Marshal(trimmed)
	parsed, ok = ParseRoleRecommendationOutput(string(data), 1)
	if !ok || parsed[0].RoleName != "A" || parsed[0].RolePrompt != "p" {
		t.Fatalf("trimmed parsed = %+v ok=%v", parsed, ok)
	}

	rejectCases := map[string]struct {
		output string
		max    int
	}{
		"prose only":       {"I cannot help with that.", 3},
		"duplicate order":  {`{"roles":[{"role_name":"A","role_prompt":"p","speaking_order":0},{"role_name":"B","role_prompt":"p","speaking_order":0}]}`, 3},
		"gap":              {`{"roles":[{"role_name":"A","role_prompt":"p","speaking_order":3}]}`, 3},
		"duplicate name":   {`{"roles":[{"role_name":"A","role_prompt":"p","speaking_order":0},{"role_name":"A","role_prompt":"p","speaking_order":1}]}`, 3},
		"empty prompt":     {`{"roles":[{"role_name":"A","role_prompt":"  ","speaking_order":0}]}`, 3},
		"too many":         {string(rawRoles), 1},
		"empty roles":      {`{"roles":[]}`, 3},
		"non array":        {`{"roles":{}}`, 3},
		"non object":       {`[]`, 3},
		"fractional":       {`{"roles":[{"role_name":"A","role_prompt":"p","speaking_order":0.5}]}`, 3},
		"bad string order": {`{"roles":[{"role_name":"A","role_prompt":"p","speaking_order":"1.5"}]}`, 3},
		"long name":        {`{"roles":[{"role_name":"` + strings.Repeat("名", 81) + `","role_prompt":"p","speaking_order":0}]}`, 3},
		"long prompt":      {`{"roles":[{"role_name":"A","role_prompt":"` + strings.Repeat("字", 8001) + `","speaking_order":0}]}`, 3},
	}
	for name, tc := range rejectCases {
		if _, ok := ParseRoleRecommendationOutput(tc.output, tc.max); ok {
			t.Fatalf("%s should be rejected", name)
		}
	}
	if _, ok := ParseRoleRecommendationOutput(`{"roles":[{"role_name":"`+strings.Repeat("名", 80)+`","role_prompt":"`+strings.Repeat("字", 8000)+`","speaking_order":0}]}`, 3); !ok {
		t.Fatal("boundary lengths should be accepted")
	}
}

func TestBuildRoleRecommendationReplies(t *testing.T) {
	roles := []RecommendedRole{{RoleName: "A", RolePrompt: "p", SpeakingOrder: 0}}
	requestID, msgType, payload := decodeRoleResult(t, BuildRoleRecommendationResponse("roles_1", roles, nil))
	if requestID != "roles_1" || msgType != "command_result" || payload["kind"] != "text" {
		t.Fatalf("reply = %s %s %+v", requestID, msgType, payload)
	}
	if _, exists := payload["elapsed_ms"]; exists {
		t.Fatalf("elapsed_ms should be omitted: %+v", payload)
	}
	roleList, _ := payload["roles"].([]interface{})
	if len(roleList) != 1 {
		t.Fatalf("roles = %+v", payload["roles"])
	}
	first, _ := roleList[0].(map[string]interface{})
	if first["role_name"] != "A" || first["role_prompt"] != "p" || first["speaking_order"] != float64(0) {
		t.Fatalf("role = %+v", first)
	}

	elapsed := int64(42)
	requestID, msgType, payload = decodeRoleResult(t, BuildRoleRecommendationResponse("roles_1", roles, &elapsed))
	if requestID != "roles_1" || msgType != "command_result" || payload["kind"] != "text" || payload["elapsed_ms"] != float64(42) {
		t.Fatalf("reply with elapsed = %+v", payload)
	}

	requestID, msgType, payload = decodeRoleResult(t, BuildRoleRecommendationError("roles_1", "boom", nil))
	if requestID != "roles_1" || msgType != "command_result" || payload["kind"] != "error" || payload["error"] != "boom" {
		t.Fatalf("error reply = %+v", payload)
	}
	if _, exists := payload["elapsed_ms"]; exists {
		t.Fatalf("error elapsed_ms should be omitted: %+v", payload)
	}
}

func roleRecommendMessage(requestID string, params map[string]interface{}) InboundIMMessage {
	if params == nil {
		params = map[string]interface{}{}
	}
	if _, exists := params["topic"]; !exists {
		params["topic"] = "AI 与就业"
	}
	if _, exists := params["max_roles"]; !exists {
		params["max_roles"] = float64(3)
	}
	content, _ := json.Marshal(map[string]interface{}{
		"request_id": requestID, "service": "discussion", "action": RoleRecommendAction, "params": params,
	})
	return InboundIMMessage{
		ObjectName: "command", FromUserID: "system", TargetID: "node-1",
		ConversationType: 1, Content: string(content),
	}
}

func TestDispatcherRoleRecommend(t *testing.T) {
	h := newDispatcherHarness(t)
	roles := []map[string]interface{}{
		{"role_name": "主持人", "role_prompt": "引导", "speaking_order": 0},
		{"role_name": "质疑者", "role_prompt": "反驳", "speaking_order": 1},
	}
	rolesJSON, _ := json.Marshal(map[string]interface{}{"roles": roles})
	h.runner.fn = func(_ context.Context, opts agentrun.TurnOptions) (string, error) {
		if !strings.Contains(opts.Prompt, "Topic: AI 与就业") {
			t.Errorf("prompt = %q", opts.Prompt)
		}
		return string(rolesJSON), nil
	}
	msg := roleRecommendMessage("roles_1", map[string]interface{}{
		"timeout_seconds": float64(60), "model": "opencode/minimax-m2.1-flash-free",
		"style": "debate", "goal": "",
	})
	if err := h.dispatch.Handle(context.Background(), msg); err != nil {
		t.Fatal(err)
	}
	if h.runner.callCount() != 1 {
		t.Fatalf("runner calls = %d", h.runner.callCount())
	}
	call := h.runner.call(0)
	if call.Model != "opencode/minimax-m2.1-flash-free" || call.Timeout != 57*time.Second || !call.Lean {
		t.Fatalf("turn options = %+v", call)
	}
	sent := h.sent()
	if len(sent) != 1 || sent[0].To != "system" || sent[0].ObjectName != "command" {
		t.Fatalf("sent = %+v", sent)
	}
	requestID, msgType, payload := decodeRoleResult(t, sent[0].Content)
	if requestID != "roles_1" || msgType != "command_result" || payload["kind"] != "text" {
		t.Fatalf("reply = %s %s %+v", requestID, msgType, payload)
	}
	if _, ok := payload["elapsed_ms"].(float64); !ok {
		t.Fatalf("elapsed_ms missing: %+v", payload)
	}
	roleList, _ := payload["roles"].([]interface{})
	if len(roleList) != 2 {
		t.Fatalf("roles = %+v", payload["roles"])
	}

	// Replayed requestId is answered once.
	if err := h.dispatch.Handle(context.Background(), roleRecommendMessage("roles_1", nil)); err != nil {
		t.Fatal(err)
	}
	if h.runner.callCount() != 1 || len(h.sent()) != 1 {
		t.Fatalf("replay re-ran: calls=%d sent=%d", h.runner.callCount(), len(h.sent()))
	}
}

func TestDispatcherRoleRecommendInheritsDefaultModel(t *testing.T) {
	h := newDispatcherHarness(t)
	h.deviceModel.Set("quukk/glm-5.2")
	h.runner.fn = func(_ context.Context, _ agentrun.TurnOptions) (string, error) {
		return `{"roles":[{"role_name":"A","role_prompt":"p","speaking_order":0}]}`, nil
	}
	if err := h.dispatch.Handle(context.Background(), roleRecommendMessage("roles_default", nil)); err != nil {
		t.Fatal(err)
	}
	if got := h.runner.call(0).Model; got != "quukk/glm-5.2" {
		t.Fatalf("model = %q", got)
	}
	if h.runner.call(0).Timeout != 55*time.Second {
		t.Fatalf("fallback timeout = %v", h.runner.call(0).Timeout)
	}
}

func TestDispatcherRoleRecommendInvalidAnswerAndTurnError(t *testing.T) {
	h := newDispatcherHarness(t)
	h.runner.fn = func(_ context.Context, _ agentrun.TurnOptions) (string, error) {
		return "I would rather not.", nil
	}
	if err := h.dispatch.Handle(context.Background(), roleRecommendMessage("roles_bad", nil)); err != nil {
		t.Fatal(err)
	}
	requestID, _, payload := decodeRoleResult(t, h.lastSent(t).Content)
	if requestID != "roles_bad" || payload["kind"] != "error" || payload["error"] != "role recommendation invalid" {
		t.Fatalf("invalid reply = %s %+v", requestID, payload)
	}

	h.runner.fn = func(_ context.Context, _ agentrun.TurnOptions) (string, error) {
		return "", errors.New("model not found")
	}
	if err := h.dispatch.Handle(context.Background(), roleRecommendMessage("roles_err", nil)); err != nil {
		t.Fatal(err)
	}
	requestID, _, payload = decodeRoleResult(t, h.lastSent(t).Content)
	if requestID != "roles_err" || payload["kind"] != "error" || payload["error"] != "model not found" {
		t.Fatalf("error reply = %s %+v", requestID, payload)
	}
}

func TestDispatcherRoleRecommendSkipsStaleAndInvalid(t *testing.T) {
	h := newDispatcherHarness(t)
	fixed := time.UnixMilli(1_700_000_000_000)
	h.dispatch.deps.Now = func() time.Time { return fixed }
	h.runner.fn = func(_ context.Context, _ agentrun.TurnOptions) (string, error) {
		t.Fatal("runner should not be called")
		return "", nil
	}
	stale := roleRecommendMessage("roles_stale", map[string]interface{}{
		"timestamp": float64(fixed.UnixMilli() - 61*60*1000),
	})
	if err := h.dispatch.Handle(context.Background(), stale); err != nil {
		t.Fatal(err)
	}
	invalid := roleRecommendMessage("roles_nomax", map[string]interface{}{"max_roles": float64(99)})
	if err := h.dispatch.Handle(context.Background(), invalid); err != nil {
		t.Fatal(err)
	}
	if h.runner.callCount() != 0 || len(h.sent()) != 0 {
		t.Fatalf("calls=%d sent=%d", h.runner.callCount(), len(h.sent()))
	}

	// A fresh timestamp within the window is answered.
	fresh := roleRecommendMessage("roles_fresh", map[string]interface{}{
		"timestamp": float64(fixed.UnixMilli() - 60*1000),
	})
	h.runner.fn = func(_ context.Context, _ agentrun.TurnOptions) (string, error) {
		return `{"roles":[{"role_name":"A","role_prompt":"p","speaking_order":0}]}`, nil
	}
	if err := h.dispatch.Handle(context.Background(), fresh); err != nil {
		t.Fatal(err)
	}
	if h.runner.callCount() != 1 || len(h.sent()) != 1 {
		t.Fatalf("fresh calls=%d sent=%d", h.runner.callCount(), len(h.sent()))
	}
}

func TestDispatcherRoleRecommendAbortsSupersededTurn(t *testing.T) {
	h := newDispatcherHarness(t)
	started := make(chan struct{})
	var calls int32
	h.runner.fn = func(ctx context.Context, _ agentrun.TurnOptions) (string, error) {
		if atomic.AddInt32(&calls, 1) == 1 {
			close(started)
			<-ctx.Done()
			return "", ctx.Err()
		}
		return `{"roles":[{"role_name":"A","role_prompt":"p","speaking_order":0}]}`, nil
	}
	firstResult := make(chan error, 1)
	go func() {
		firstResult <- h.dispatch.Handle(context.Background(), roleRecommendMessage("roles_slow", nil))
	}()
	<-started
	if err := h.dispatch.Handle(context.Background(), roleRecommendMessage("roles_fast", nil)); err != nil {
		t.Fatal(err)
	}
	if err := <-firstResult; err != nil {
		t.Fatalf("superseded handler returned error: %v", err)
	}
	items := h.sent()
	if len(items) != 1 {
		t.Fatalf("superseded reply should be suppressed: sent=%+v", items)
	}
	requestID, _, payload := decodeRoleResult(t, items[0].Content)
	if requestID != "roles_fast" || payload["kind"] != "text" {
		t.Fatalf("reply = %s %+v", requestID, payload)
	}
	if atomic.LoadInt32(&calls) != 2 {
		t.Fatalf("calls = %d", calls)
	}
}
