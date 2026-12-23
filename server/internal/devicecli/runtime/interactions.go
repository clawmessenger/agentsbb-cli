package runtime

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/activity"
	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/agentrun"
	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/interaction"
	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/permissions"
)

const interactionTTL = 5 * time.Minute

type pendingInteraction struct {
	kind           string
	permissionID   string
	questionID     string
	permission     string
	choices        []interaction.PermissionChoice
	question       string
	options        []string
	multiple       bool
	requesterID    string
	sessionKey     string
	permissionMode string
	consumed       bool
	expiresAt      int64
	timer          *time.Timer
	reply          func(interaction.PermissionReply)
}

type cardActionPayload struct {
	Type         string                 `json:"type"`
	Kind         string                 `json:"kind"`
	PermissionID string                 `json:"permissionId"`
	Reply        string                 `json:"reply"`
	QuestionID   string                 `json:"questionId"`
	Value        interface{}            `json:"value"`
	Payload      map[string]interface{} `json:"payload"`
}

func interactionProtocolForAgent(agentName string) string {
	switch agentName {
	case "":
		return ""
	case "kiro-cli", "qodercli", "qoderclicn", "traecli", "dim", "reasonix":
		return interaction.QuestionProtocolInstruction
	default:
		return interaction.PermissionProtocolInstruction
	}
}

func behaviorPromptForTurn(behaviorPrompt, agentName string) string {
	protocol := interactionProtocolForAgent(agentName)
	if protocol == "" {
		return behaviorPrompt
	}
	if behaviorPrompt == "" {
		return protocol
	}
	return behaviorPrompt + "\n\n---\n\n" + protocol
}

func (d *Dispatcher) sendInteractionCardMessage(ctx context.Context, toUserID string, card interaction.InteractionCardShape) error {
	payload := map[string]interface{}{"msg_type": "card_message", "card": card}
	data, _ := json.Marshal(payload)
	if err := d.send(ctx, toUserID, "card_message", string(data)); err != nil {
		d.logf("interaction: send card_message failed: %v", err)
		return err
	}
	return nil
}

func (d *Dispatcher) sendInteractionCardUpdate(ctx context.Context, toUserID, cardID, text string) error {
	payload := map[string]interface{}{
		"msg_type": "card_update",
		"cardId":   cardID,
		"mode":     "replace",
		"card": map[string]interface{}{
			"schema": "1.0.0",
			"id":     cardID,
			"header": map[string]string{"title": "已处理", "icon": "✓"},
			"sections": []interface{}{
				map[string]string{"kind": "markdown", "content": text},
			},
		},
	}
	data, _ := json.Marshal(payload)
	return d.send(ctx, toUserID, "card_update", string(data))
}

func (d *Dispatcher) registerSoftPermissionInteraction(ctx context.Context, parsed interaction.ParsedPermission, requesterID, sessionKey string) string {
	permissionID := "perm-soft-" + sessionKey + "-" + strconv.FormatInt(d.deps.Now().UnixMilli(), 10) + "-" + randomStreamSuffix()
	choices := append([]interaction.PermissionChoice(nil), parsed.Choices...)
	request := interaction.PermissionInteractionRequest{
		Kind: "permission", PermissionID: permissionID, Permission: parsed.Permission,
		Choices: choices, RequesterID: requesterID, SessionKey: sessionKey,
	}
	pending := &pendingInteraction{
		kind: "permission", permissionID: permissionID, permission: parsed.Permission,
		choices: choices, requesterID: requesterID, sessionKey: sessionKey,
		permissionMode: "soft", expiresAt: d.deps.Now().Add(interactionTTL).UnixMilli(),
	}
	pending.timer = time.AfterFunc(interactionTTL, func() { d.expireInteraction(permissionID) })
	d.mu.Lock()
	d.pendingInteractions[permissionID] = pending
	d.mu.Unlock()
	_ = d.sendInteractionCardMessage(ctx, requesterID, interaction.BuildPermissionCard(request))
	return permissionID
}

func (d *Dispatcher) registerQuestionInteraction(ctx context.Context, parsed interaction.ParsedQuestion, requesterID, sessionKey string) string {
	questionID := "q-" + sessionKey + "-" + strconv.FormatInt(d.deps.Now().UnixMilli(), 10) + "-" + randomStreamSuffix()
	options := append([]string(nil), parsed.Options...)
	request := interaction.QuestionInteractionRequest{
		Kind: "question", QuestionID: questionID, Question: parsed.Question,
		Options: options, Multiple: parsed.Multiple, RequesterID: requesterID, SessionKey: sessionKey,
	}
	pending := &pendingInteraction{
		kind: "question", questionID: questionID, question: parsed.Question,
		options: options, multiple: parsed.Multiple, requesterID: requesterID,
		sessionKey: sessionKey, expiresAt: d.deps.Now().Add(interactionTTL).UnixMilli(),
	}
	pending.timer = time.AfterFunc(interactionTTL, func() { d.expireInteraction(questionID) })
	d.mu.Lock()
	d.pendingInteractions[questionID] = pending
	d.mu.Unlock()
	_ = d.sendInteractionCardMessage(ctx, requesterID, interaction.BuildQuestionCard(request))
	return questionID
}

func (d *Dispatcher) expireInteraction(cardID string) {
	d.expireInteractionMatching(cardID, nil)
}

func (d *Dispatcher) expireInteractionMatching(cardID string, expected *pendingInteraction) {
	d.mu.Lock()
	pending := d.pendingInteractions[cardID]
	if pending == nil || pending.consumed || (expected != nil && pending != expected) {
		d.mu.Unlock()
		return
	}
	pending.consumed = true
	delete(d.pendingInteractions, cardID)
	d.mu.Unlock()
	if pending.kind == "question" {
		_ = d.sendInteractionCardUpdate(context.Background(), pending.requesterID, cardID, "已超时，未收到选择。")
		return
	}
	if pending.permissionMode == "protocol" {
		if pending.reply != nil {
			pending.reply(interaction.ReplyReject)
		}
		_ = d.sendInteractionCardUpdate(context.Background(), pending.requesterID, cardID, "已超时，按「拒绝」处理。")
		return
	}
	_ = d.sendInteractionCardUpdate(context.Background(), pending.requesterID, cardID, "已超时，操作已取消。")
}

func (d *Dispatcher) registerProtocolPermissionInteraction(ctx context.Context, req agentrun.AcpPermissionRequest, requesterID, sessionKey string) string {
	permissionID := "perm-" + sessionKey + "-" + req.ID
	choices := append([]interaction.PermissionChoice(nil), req.Choices...)
	request := interaction.PermissionInteractionRequest{
		Kind: "permission", PermissionID: permissionID, Permission: req.Permission,
		Choices: choices, RequesterID: requesterID, SessionKey: sessionKey,
	}
	pending := &pendingInteraction{
		kind: "permission", permissionID: permissionID, permission: req.Permission,
		choices: choices, requesterID: requesterID, sessionKey: sessionKey,
		permissionMode: "protocol", expiresAt: d.deps.Now().Add(interactionTTL).UnixMilli(),
	}
	pending.reply = func(reply interaction.PermissionReply) {
		if optionID, ok := interaction.ResolvePermissionOptionID(choices, reply); ok {
			if req.ReplyOptionID != nil {
				req.ReplyOptionID(optionID)
			}
			return
		}
		if req.Reject != nil {
			req.Reject()
		}
	}
	pending.timer = time.AfterFunc(interactionTTL, func() { d.expireInteractionMatching(permissionID, pending) })
	d.mu.Lock()
	if previous := d.pendingInteractions[permissionID]; previous != nil && previous != pending {
		previous.consumed = true
		if previous.timer != nil {
			previous.timer.Stop()
		}
	}
	d.pendingInteractions[permissionID] = pending
	d.mu.Unlock()
	_ = d.sendInteractionCardMessage(ctx, requesterID, interaction.BuildPermissionCard(request))
	return permissionID
}

func (d *Dispatcher) emitInteractionCardsFromText(ctx context.Context, text, requesterID, sessionKey string) string {
	out := text
	permissionsFound := interaction.ParsePermissionMarkers(out)
	if len(permissionsFound) > 0 {
		out = interaction.StripPermissionMarkers(out)
		for _, parsed := range permissionsFound {
			d.registerSoftPermissionInteraction(ctx, parsed, requesterID, sessionKey)
		}
	}
	questions := interaction.ParseQuestionMarkers(out)
	if len(questions) > 0 {
		out = interaction.StripQuestionMarkers(out)
		for _, parsed := range questions {
			d.registerQuestionInteraction(ctx, parsed, requesterID, sessionKey)
		}
	}
	return out
}

func (d *Dispatcher) handleNativeQuestionActivity(ctx context.Context, steps []activity.Step, requesterID, sessionKey string) bool {
	var found *activity.Step
	for index := range steps {
		step := &steps[index]
		label := step.Label
		if !(strings.EqualFold(label, "question") || strings.EqualFold(label, "ask_user")) {
			continue
		}
		if step.Status != activity.StatusRunning || (step.InputDetail == "" && step.Detail == "") {
			continue
		}
		found = step
		break
	}
	if found == nil {
		return false
	}
	raw := found.InputDetail
	if raw == "" {
		raw = found.Detail
	}
	questions := interaction.ParseNativeQuestionToolInput(raw)
	if len(questions) > 0 {
		for _, parsed := range questions {
			d.registerQuestionInteraction(ctx, parsed, requesterID, sessionKey)
		}
	} else {
		_ = d.send(ctx, requesterID, "RC:TxtMsg", d.noticeEnvelope(
			"检测到智能体使用了本设备不支持的原生提问工具，已中止这一轮。请直接用文字告诉我你的选择，我会继续。", requesterID))
	}
	return true
}

func (d *Dispatcher) claimInteraction(cardID, fromUserID, kind string) (*pendingInteraction, string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	pending := d.pendingInteractions[cardID]
	if pending == nil || pending.consumed || pending.kind != kind {
		return nil, ""
	}
	if pending.requesterID != fromUserID {
		return nil, "wrong-user"
	}
	pending.consumed = true
	if pending.timer != nil {
		pending.timer.Stop()
	}
	delete(d.pendingInteractions, cardID)
	copied := *pending
	return &copied, ""
}

func (d *Dispatcher) handleInteractionAction(ctx context.Context, msg InboundIMMessage, action cardActionPayload) error {
	switch action.Type {
	case "permission":
		permissionID := action.PermissionID
		if permissionID == "" {
			return nil
		}
		var reply interaction.PermissionReply
		switch action.Reply {
		case string(interaction.ReplyOnce):
			reply = interaction.ReplyOnce
		case string(interaction.ReplyAlways):
			reply = interaction.ReplyAlways
		case string(interaction.ReplyReject):
			reply = interaction.ReplyReject
		default:
			return nil
		}
		pending, reason := d.claimInteraction(permissionID, msg.FromUserID, "permission")
		if reason == "wrong-user" {
			d.logf("interaction: permission %s from wrong user %s", permissionID, msg.FromUserID)
		}
		if pending == nil {
			return nil
		}
		replyLabel := "允许一次"
		if reply == interaction.ReplyReject {
			replyLabel = "拒绝"
		} else if reply == interaction.ReplyAlways {
			replyLabel = "始终允许"
		}
		if pending.permissionMode != "soft" {
			if pending.reply != nil {
				pending.reply(reply)
			}
			return d.sendInteractionCardUpdate(ctx, msg.FromUserID, permissionID, "已处理："+replyLabel)
		}
		if err := d.sendInteractionCardUpdate(ctx, msg.FromUserID, permissionID, "已处理："+replyLabel); err != nil {
			return err
		}
		decisionText := "你之前请求用户确认的操作：" + pending.permission + "\n用户选择了「" + replyLabel + "」。请继续执行该操作。"
		if reply == interaction.ReplyReject {
			decisionText = "你之前请求用户确认的操作：" + pending.permission + "\n用户选择了「拒绝」。请取消该操作并说明。"
		}
		out, err := d.runInteractionContinuation(ctx, decisionText, pending.sessionKey)
		if err != nil {
			return d.send(ctx, msg.FromUserID, "RC:TxtMsg", d.noticeEnvelope("继续执行失败: "+err.Error(), msg.FromUserID))
		}
		return d.send(ctx, msg.FromUserID, "RC:TxtMsg", d.noticeEnvelope(out, msg.FromUserID))

	case "answer":
		questionID := action.QuestionID
		if questionID == "" {
			return nil
		}
		values := make([]string, 0)
		if raw, ok := action.Value.([]interface{}); ok {
			for _, item := range raw {
				if value, ok := item.(string); ok && strings.TrimSpace(value) != "" {
					values = append(values, value)
				}
			}
		}
		if len(values) == 0 {
			return nil
		}
		pending, reason := d.claimInteraction(questionID, msg.FromUserID, "question")
		if reason == "wrong-user" {
			d.logf("interaction: question %s from wrong user %s", questionID, msg.FromUserID)
		}
		if pending == nil {
			return nil
		}
		if err := d.sendInteractionCardUpdate(ctx, msg.FromUserID, questionID, "已收到你的选择："+strings.Join(values, "、")); err != nil {
			return err
		}
		choiceText := "你之前向用户提问：" + pending.question + "\n" +
			"给出的选项：" + strings.Join(pending.options, "、") + "\n" +
			"用户选择了：" + strings.Join(values, "、") + "\n" +
			"请基于用户的选择继续完成任务。"
		out, err := d.runInteractionContinuation(ctx, choiceText, pending.sessionKey)
		if err != nil {
			return d.send(ctx, msg.FromUserID, "RC:TxtMsg", d.noticeEnvelope("回答失败: "+err.Error(), msg.FromUserID))
		}
		return d.send(ctx, msg.FromUserID, "RC:TxtMsg", d.noticeEnvelope(out, msg.FromUserID))
	}
	return nil
}

func (d *Dispatcher) runInteractionContinuation(ctx context.Context, prompt, sessionKey string) (string, error) {
	fsGate := permissions.FsRestrictionFor(d.permissionSnapshot(), d.deps.PermissionNodeID, d.agentIdentity())
	return d.withSessionResume(ctx, sessionKey, func(resumeID string) (string, error) {
		return d.deps.Runner.Run(ctx, agentrun.TurnOptions{
			ExecPath: d.deps.ExecPath, AgentName: d.deps.AgentName, AgentIdentity: d.deps.AgentIdentity,
			Prompt: prompt, Model: d.effectiveModel(""), SessionKey: sessionKey, ResumeSessionID: resumeID,
			Cwd: d.deps.Cwd, Env: d.deps.Env, FsRestricted: fsGate.Restricted,
			OnSessionID: func(id string) {
				if sessionKey != "" && d.deps.AgentSessions != nil {
					d.deps.AgentSessions.Set(sessionKey, id)
				}
			},
			Logf: d.logf,
		})
	})
}

func interactionSessionKey(req streamTurnRequest) string {
	if req.sessionKey != "" {
		return req.sessionKey
	}
	return TurnSessionKey(VenuePrivate, req.requesterID)
}
