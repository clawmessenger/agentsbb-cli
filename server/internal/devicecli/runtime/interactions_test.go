package runtime

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/activity"
	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/agentrun"
	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/interaction"
	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/permissions"
	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/protocol"
)

func testPermissionCardAction(permissionID, reply, fromUserID string, conversationType int) InboundIMMessage {
	content, _ := json.Marshal(map[string]interface{}{
		"cardId": permissionID,
		"action": map[string]interface{}{"type": "permission", "permissionId": permissionID, "reply": reply},
	})
	return InboundIMMessage{
		ObjectName: "card_action", FromUserID: fromUserID, TargetID: fromUserID,
		ConversationType: conversationType, Content: string(content),
	}
}

func testAnswerCardAction(questionID string, values []string, fromUserID string) InboundIMMessage {
	content, _ := json.Marshal(map[string]interface{}{
		"action": map[string]interface{}{"type": "answer", "questionId": questionID, "value": values},
	})
	return InboundIMMessage{
		ObjectName: "card_action", FromUserID: fromUserID, TargetID: fromUserID,
		ConversationType: 1, Content: string(content),
	}
}

func testLastSentByObject(t *testing.T, h *dispatcherHarness, objectName string) sentItem {
	t.Helper()
	items := h.sent()
	for index := len(items) - 1; index >= 0; index-- {
		if items[index].ObjectName == objectName {
			return items[index]
		}
	}
	t.Fatalf("no sent %s message in %+v", objectName, items)
	return sentItem{}
}

func testInteractionSection(t *testing.T, item sentItem, kind string) map[string]interface{} {
	t.Helper()
	var payload map[string]interface{}
	if err := json.Unmarshal([]byte(item.Content), &payload); err != nil {
		t.Fatalf("decode card payload: %v", err)
	}
	card, _ := payload["card"].(map[string]interface{})
	sections, _ := card["sections"].([]interface{})
	for _, raw := range sections {
		section, _ := raw.(map[string]interface{})
		if section["kind"] == kind {
			return section
		}
	}
	t.Fatalf("card missing section %q: %+v", kind, payload)
	return nil
}

func testDecodeTextContent(t *testing.T, item sentItem) string {
	t.Helper()
	var payload map[string]string
	if err := json.Unmarshal([]byte(item.Content), &payload); err != nil {
		t.Fatalf("decode text message: %v", err)
	}
	return payload["content"]
}

func TestDispatcherHeadlessSoftPermissionFlow(t *testing.T) {
	h := newDispatcherHarness(t)
	h.dispatch.deps.SendStream = nil
	marker := `[interaction:permission] {"permission":"删除 /tmp/a.txt","options":[{"reply":"once","label":"允许一次"},{"reply":"reject","label":"拒绝"}]} [/interaction]`
	h.runner.fn = func(_ context.Context, _ agentrun.TurnOptions) (string, error) {
		return "我准备删除该文件。\n" + marker, nil
	}
	if err := h.dispatch.Handle(context.Background(), privateTextMessage("uid-soft", "删掉临时文件", "")); err != nil {
		t.Fatal(err)
	}
	cardSection := testInteractionSection(t, testLastSentByObject(t, h, "card_message"), "permission")
	if cardSection["permission"] != "删除 /tmp/a.txt" {
		t.Fatalf("permission section = %+v", cardSection)
	}
	permissionID, _ := cardSection["permissionId"].(string)
	if permissionID == "" {
		t.Fatal("missing permissionId")
	}
	if delivered := testLastSentByObject(t, h, "RC:TxtMsg"); strings.Contains(delivered.Content, "interaction:permission") {
		t.Fatalf("marker leaked to text: %s", delivered.Content)
	}

	// Only the originating user may decide, and a wrong-user click must not consume the pending card.
	before := h.runner.callCount()
	if err := h.dispatch.Handle(context.Background(), testPermissionCardAction(permissionID, "once", "user-2", 1)); err != nil {
		t.Fatal(err)
	}
	if h.runner.callCount() != before {
		t.Fatal("wrong user reply re-ran agent")
	}

	prompts := []string{}
	h.runner.fn = func(_ context.Context, opts agentrun.TurnOptions) (string, error) {
		prompts = append(prompts, opts.Prompt)
		return "已删除。", nil
	}
	click := testPermissionCardAction(permissionID, "once", "user-1", 1)
	if err := h.dispatch.Handle(context.Background(), click); err != nil {
		t.Fatal(err)
	}
	if len(prompts) != 1 {
		t.Fatalf("continuation prompts = %v", prompts)
	}
	for _, want := range []string{"允许一次", "继续执行", "删除 /tmp/a.txt"} {
		if !strings.Contains(prompts[0], want) {
			t.Fatalf("continuation prompt missing %q: %q", want, prompts[0])
		}
	}
	if update := testLastSentByObject(t, h, "card_update"); !strings.Contains(update.Content, "已处理：允许一次") {
		t.Fatalf("card_update = %s", update.Content)
	}
	if reply := testLastSentByObject(t, h, "RC:TxtMsg"); testDecodeTextContent(t, reply) != "已删除。" {
		t.Fatalf("reply = %s", reply.Content)
	}

	// Replayed click is idempotent.
	callsAfterClick := h.runner.callCount()
	if err := h.dispatch.Handle(context.Background(), click); err != nil {
		t.Fatal(err)
	}
	if h.runner.callCount() != callsAfterClick {
		t.Fatal("duplicate click re-ran agent")
	}

	// Group / discussion card actions are out of scope.
	content, _ := json.Marshal(map[string]interface{}{
		"action": map[string]interface{}{"type": "permission", "permissionId": "perm-x", "reply": "once"},
	})
	beforeSent := len(h.sent())
	if err := h.dispatch.Handle(context.Background(), InboundIMMessage{
		ObjectName: "card_action", FromUserID: "user-1", TargetID: "user-1",
		ConversationType: 3, Content: string(content),
	}); err != nil {
		t.Fatal(err)
	}
	if len(h.sent()) != beforeSent {
		t.Fatal("group permission card_action should be ignored")
	}
}

func TestDispatcherHeadlessQuestionFlow(t *testing.T) {
	h := newDispatcherHarness(t)
	h.dispatch.deps.SendStream = nil
	marker := `[interaction:question] {"question":"晚饭三选一，选哪个？","options":["番茄炒蛋盖饭","蒜香黄焖鸡","麻婆豆腐盖饭"]} [/interaction]`
	h.runner.fn = func(_ context.Context, _ agentrun.TurnOptions) (string, error) {
		return "晚晚三选一，先给你三个方向：\n" + marker, nil
	}
	if err := h.dispatch.Handle(context.Background(), privateTextMessage("uid-q", "你说我三个菜吗？", "")); err != nil {
		t.Fatal(err)
	}
	cardSection := testInteractionSection(t, testLastSentByObject(t, h, "card_message"), "question")
	if cardSection["question"] != "晚饭三选一，选哪个？" || len(cardSection["options"].([]interface{})) != 3 {
		t.Fatalf("question section = %+v", cardSection)
	}
	questionID, _ := cardSection["questionId"].(string)
	if questionID == "" {
		t.Fatal("missing questionId")
	}
	if delivered := testLastSentByObject(t, h, "RC:TxtMsg"); strings.Contains(delivered.Content, "interaction:question") {
		t.Fatalf("question marker leaked: %s", delivered.Content)
	}

	prompts := []string{}
	h.runner.fn = func(_ context.Context, opts agentrun.TurnOptions) (string, error) {
		prompts = append(prompts, opts.Prompt)
		return "好的，做法是……", nil
	}
	click := testAnswerCardAction(questionID, []string{"番茄炒蛋盖饭"}, "user-1")
	if err := h.dispatch.Handle(context.Background(), click); err != nil {
		t.Fatal(err)
	}
	if len(prompts) != 1 {
		t.Fatalf("prompts = %v", prompts)
	}
	for _, want := range []string{"晚饭三选一，选哪个？", "番茄炒蛋盖饭", "蒜香黄焖鸡", "麻婆豆腐盖饭"} {
		if !strings.Contains(prompts[0], want) {
			t.Fatalf("question continuation missing %q: %q", want, prompts[0])
		}
	}
	if strings.Contains(prompts[0], "interaction:question") {
		t.Fatalf("marker leaked into prompt: %q", prompts[0])
	}
	if update := testLastSentByObject(t, h, "card_update"); !strings.Contains(update.Content, "已收到你的选择：番茄炒蛋盖饭") {
		t.Fatalf("card_update = %s", update.Content)
	}
	if reply := testLastSentByObject(t, h, "RC:TxtMsg"); testDecodeTextContent(t, reply) != "好的，做法是……" {
		t.Fatalf("reply = %s", reply.Content)
	}
	calls := h.runner.callCount()
	if err := h.dispatch.Handle(context.Background(), click); err != nil {
		t.Fatal(err)
	}
	if h.runner.callCount() != calls {
		t.Fatal("replayed answer re-ran agent")
	}
}

func TestDispatcherStreamedTextInteractionMarkers(t *testing.T) {
	h := newDispatcherHarness(t)
	marker := `[interaction:question] {"question":"选哪个？","options":["A","B"]} [/interaction]`
	h.runner.fn = func(_ context.Context, opts agentrun.TurnOptions) (string, error) {
		opts.OnChunk("先给方向")
		return "先给方向\n" + marker, nil
	}
	if err := h.dispatch.Handle(context.Background(), privateTextMessage("uid-stream-markers", "开始", "")); err != nil {
		t.Fatal(err)
	}
	cardSection := testInteractionSection(t, testLastSentByObject(t, h, "card_message"), "question")
	if cardSection["question"] != "选哪个？" {
		t.Fatalf("question section = %+v", cardSection)
	}
	frames := h.streamFrames(t)
	if len(frames) == 0 {
		t.Fatal("no stream frames")
	}
	final := frames[len(frames)-1]
	if final["status"] != "completed" || final["text"] != "先给方向" {
		t.Fatalf("final frame = %+v", final)
	}
}

func TestDispatcherNativeQuestionActivityAbortsAndContinues(t *testing.T) {
	h := newDispatcherHarness(t)
	activityInput := `{"questions":[{"question":"晚饭吃什么？","options":["番茄炒蛋","可乐鸡翅"],"multiple":false}]}`
	h.runner.fn = func(ctx context.Context, opts agentrun.TurnOptions) (string, error) {
		opts.OnActivity([]activity.Step{{
			ID: "call-q", Kind: activity.KindTool, Label: "question", Status: activity.StatusRunning,
			InputDetail: activityInput,
		}})
		<-ctx.Done()
		return "", ctx.Err()
	}
	if err := h.dispatch.Handle(context.Background(), privateTextMessage("uid-native-q", "帮我选个晚饭", "")); err != nil {
		t.Fatal(err)
	}
	cardSection := testInteractionSection(t, testLastSentByObject(t, h, "card_message"), "question")
	if cardSection["question"] != "晚饭吃什么？" {
		t.Fatalf("question section = %+v", cardSection)
	}
	options := cardSection["options"].([]interface{})
	labels := make([]string, 0, len(options))
	for _, raw := range options {
		item, _ := raw.(map[string]interface{})
		label, _ := item["label"].(string)
		labels = append(labels, label)
	}
	if strings.Join(labels, ",") != "番茄炒蛋,可乐鸡翅" {
		t.Fatalf("options = %v", labels)
	}
	questionID, _ := cardSection["questionId"].(string)
	frames := h.streamFrames(t)
	if len(frames) == 0 || frames[len(frames)-1]["status"] != "cancelled" {
		t.Fatalf("native question should abort turn with cancelled frame: %+v", frames)
	}

	prompts := []string{}
	h.runner.fn = func(_ context.Context, opts agentrun.TurnOptions) (string, error) {
		prompts = append(prompts, opts.Prompt)
		return "好，就这个。", nil
	}
	if err := h.dispatch.Handle(context.Background(), testAnswerCardAction(questionID, []string{"可乐鸡翅"}, "user-1")); err != nil {
		t.Fatal(err)
	}
	if len(prompts) != 1 || !strings.Contains(prompts[0], "晚饭吃什么？") ||
		!strings.Contains(prompts[0], "番茄炒蛋") || !strings.Contains(prompts[0], "可乐鸡翅") {
		t.Fatalf("native question continuation = %v", prompts)
	}
}

func TestInteractionExpiryConsumesPendingAndUpdatesCard(t *testing.T) {
	h := newDispatcherHarness(t)
	h.dispatch.deps.SendStream = nil
	marker := `[interaction:permission] {"permission":"删除文件","options":[{"reply":"once","label":"允许一次"}]} [/interaction]`
	h.runner.fn = func(_ context.Context, _ agentrun.TurnOptions) (string, error) { return marker, nil }
	if err := h.dispatch.Handle(context.Background(), privateTextMessage("uid-expire", "删", "")); err != nil {
		t.Fatal(err)
	}
	cardSection := testInteractionSection(t, testLastSentByObject(t, h, "card_message"), "permission")
	permissionID, _ := cardSection["permissionId"].(string)
	h.dispatch.expireInteraction(permissionID)
	if update := testLastSentByObject(t, h, "card_update"); !strings.Contains(update.Content, "已超时，操作已取消。") {
		t.Fatalf("timeout card_update = %s", update.Content)
	}
	calls := h.runner.callCount()
	sentBefore := len(h.sent())
	if err := h.dispatch.Handle(context.Background(), testPermissionCardAction(permissionID, "once", "user-1", 1)); err != nil {
		t.Fatal(err)
	}
	if h.runner.callCount() != calls || len(h.sent()) != sentBefore {
		t.Fatal("expired pending interaction should be ignored")
	}
}

func TestPrivateTurnProtocolInjectionByAgentType(t *testing.T) {
	cases := []struct {
		agent          string
		wantPermission bool
		wantQuestion   bool
		customBehavior bool
	}{
		{"kimi", true, true, true},
		{"kiro-cli", false, true, true},
		{"", false, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.agent, func(t *testing.T) {
			h := newDispatcherHarness(t)
			h.dispatch.deps.AgentName = tc.agent
			h.dispatch.deps.AgentIdentity = tc.agent
			h.dispatch.deps.PermissionNodeID = "node-1"
			if tc.customBehavior {
				allowPrivate := true
				snapshot := &permissions.Snapshot{
					OwnerUserID: "owner-1", OwnerUserIDPresent: true,
					Agents: []permissions.AgentPermissionEntry{{
						Agent: tc.agent, NodeID: "node-1", AllowPrivate: &allowPrivate,
						BehaviorPrompt: "用户自定义行为", Version: 1,
					}},
				}
				h.dispatch.deps.PermissionSnapshot = func() *permissions.Snapshot { return snapshot }
			}
			h.runner.fn = func(_ context.Context, _ agentrun.TurnOptions) (string, error) { return "ok", nil }
			overview := privateTextMessage("uid-protocol", "你好", "")
			overview.FromUserID = "owner-1"
			overview.TargetID = "owner-1"
			if err := h.dispatch.Handle(context.Background(), overview); err != nil {
				t.Fatal(err)
			}
			if h.runner.callCount() != 1 {
				t.Fatalf("runner calls = %d", h.runner.callCount())
			}
			prompt := h.runner.call(0).BehaviorPrompt
			if tc.customBehavior && !strings.Contains(prompt, "用户自定义行为") {
				t.Fatalf("custom behavior missing: %q", prompt)
			}
			if tc.wantPermission != strings.Contains(prompt, interaction.PermissionProtocolInstruction) {
				t.Fatalf("permission protocol presence mismatch (want=%v): %q", tc.wantPermission, prompt)
			}
			if tc.wantQuestion != strings.Contains(prompt, interaction.QuestionProtocolInstruction) {
				t.Fatalf("question protocol presence mismatch (want=%v): %q", tc.wantQuestion, prompt)
			}
			if !tc.customBehavior && prompt != "" {
				t.Fatalf("missing agentName should not inject protocol: %q", prompt)
			}
		})
	}
}

func TestBehaviorPromptForTurnAppendsProtocolWithSeparator(t *testing.T) {
	prompt := behaviorPromptForTurn("用户自定义行为", "claude")
	if prompt != "用户自定义行为\n\n---\n\n"+interaction.PermissionProtocolInstruction {
		t.Fatalf("prompt = %q", prompt)
	}
	if behaviorPromptForTurn("", "") != "" {
		t.Fatal("empty agent should not inject protocol")
	}
}

func TestDispatcherProtocolPermissionInteraction(t *testing.T) {
	h := newDispatcherHarness(t)
	h.dispatch.deps.SendStream = nil
	choices := interaction.MapACPOptionsToChoices([]interaction.ACPOption{
		{OptionID: "allow_once", Kind: "allow_once"},
		{OptionID: "allow_always", Kind: "allow_always"},
		{OptionID: "reject_once", Kind: "reject_once"},
	})
	replyCalls := 0
	replyOptionID := ""
	rejected := false
	h.runner.fn = func(_ context.Context, opts agentrun.TurnOptions) (string, error) {
		if opts.OnPermissionRequest == nil {
			t.Error("private ACP turn missing OnPermissionRequest")
			return "done", nil
		}
		opts.OnPermissionRequest(agentrun.AcpPermissionRequest{
			ID: "7", Permission: "删除文件", Choices: choices,
			ReplyOptionID: func(id string) { replyCalls++; replyOptionID = id },
			Reject:        func() { rejected = true },
		})
		return "完成", nil
	}
	if err := h.dispatch.Handle(context.Background(), privateTextMessage("uid-protocol-perm", "帮我删文件", "")); err != nil {
		t.Fatal(err)
	}
	cardSection := testInteractionSection(t, testLastSentByObject(t, h, "card_message"), "permission")
	permissionID, _ := cardSection["permissionId"].(string)
	if permissionID != "perm-cm-private-user-1-7" || cardSection["permission"] != "删除文件" {
		t.Fatalf("permission card = %+v", cardSection)
	}
	if buttons, _ := cardSection["buttons"].([]interface{}); len(buttons) != 3 {
		t.Fatalf("buttons = %+v", cardSection["buttons"])
	}
	if replyCalls != 0 || rejected {
		t.Fatal("permission reply fired before user action")
	}

	if err := h.dispatch.Handle(context.Background(), testPermissionCardAction(permissionID, "once", "user-2", 1)); err != nil {
		t.Fatal(err)
	}
	if replyCalls != 0 {
		t.Fatal("wrong user should not answer the permission request")
	}
	click := testPermissionCardAction(permissionID, "always", "user-1", 1)
	if err := h.dispatch.Handle(context.Background(), click); err != nil {
		t.Fatal(err)
	}
	if replyCalls != 1 || replyOptionID != "allow_always" || rejected {
		t.Fatalf("permission reply calls=%d option=%q rejected=%v", replyCalls, replyOptionID, rejected)
	}
	update := testLastSentByObject(t, h, "card_update")
	if !strings.Contains(update.Content, "已处理：始终允许") {
		t.Fatalf("card_update = %s", update.Content)
	}
	if err := h.dispatch.Handle(context.Background(), click); err != nil {
		t.Fatal(err)
	}
	if replyCalls != 1 {
		t.Fatal("duplicate click should not reply twice")
	}

	// Timeout without a reject option invokes the protocol reject callback.
	h2 := newDispatcherHarness(t)
	h2.dispatch.deps.SendStream = nil
	rejected = false
	replyCalls = 0
	onlyAllow := interaction.MapACPOptionsToChoices([]interaction.ACPOption{{OptionID: "allow_once", Kind: "allow_once"}})
	h2.runner.fn = func(_ context.Context, opts agentrun.TurnOptions) (string, error) {
		opts.OnPermissionRequest(agentrun.AcpPermissionRequest{
			ID: "9", Permission: "执行命令", Choices: onlyAllow,
			ReplyOptionID: func(string) { replyCalls++ },
			Reject:        func() { rejected = true },
		})
		return "完成", nil
	}
	if err := h2.dispatch.Handle(context.Background(), privateTextMessage("uid-protocol-timeout", "跑命令", "")); err != nil {
		t.Fatal(err)
	}
	h2.dispatch.expireInteraction("perm-cm-private-user-1-9")
	if !rejected || replyCalls != 0 {
		t.Fatalf("timeout reject=%v replyCalls=%d", rejected, replyCalls)
	}
	if update := testLastSentByObject(t, h2, "card_update"); !strings.Contains(update.Content, "已超时，按「拒绝」处理。") {
		t.Fatalf("timeout update = %s", update.Content)
	}

	// Timeout with a reject option offered resolves to that optionId.
	h3 := newDispatcherHarness(t)
	replyOptionID = ""
	permissionID = h3.dispatch.registerProtocolPermissionInteraction(context.Background(), agentrun.AcpPermissionRequest{
		ID: "10", Permission: "写文件", Choices: choices,
		ReplyOptionID: func(id string) { replyOptionID = id },
		Reject:        func() { t.Error("should resolve reject_once instead of protocol error") },
	}, "user-1", "cm-private-user-1")
	if permissionID != "perm-cm-private-user-1-10" {
		t.Fatalf("permission id = %q", permissionID)
	}
	h3.dispatch.expireInteraction(permissionID)
	if replyOptionID != "reject_once" {
		t.Fatalf("timeout option = %q", replyOptionID)
	}
}

func TestNonPrivateTurnOmitsPermissionCallback(t *testing.T) {
	h := newDispatcherHarness(t)
	sawCallback := false
	sawRequest := false
	h.runner.fn = func(_ context.Context, opts agentrun.TurnOptions) (string, error) {
		sawRequest = true
		sawCallback = opts.OnPermissionRequest != nil
		return "ok", nil
	}
	cmd, _ := protocol.EncodeCommand("req-group-perm", "discussion", "your_turn", map[string]interface{}{
		"conversation_type": float64(3), "chatroom_id": "room-1", "role_prompt": "你是成员",
	})
	if err := h.dispatch.Handle(context.Background(), InboundIMMessage{
		ObjectName: "command", FromUserID: "node-1", Content: cmd,
	}); err != nil {
		t.Fatal(err)
	}
	if !sawRequest || sawCallback {
		t.Fatalf("sawRequest=%v sawCallback=%v", sawRequest, sawCallback)
	}
}
