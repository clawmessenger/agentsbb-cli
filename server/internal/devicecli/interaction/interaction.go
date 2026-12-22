// Package interaction implements the single-chat confirmation and question
// marker protocol plus the interaction card payloads consumed by the web UI.
package interaction

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"strings"
	"time"
)

type PermissionReply string

const (
	ReplyOnce   PermissionReply = "once"
	ReplyAlways PermissionReply = "always"
	ReplyReject PermissionReply = "reject"
)

const QuestionProtocolInstruction = "【提问协议】\n" +
	"设备端没有交互界面：绝对不要调用内置的 question / ask_user 交互工具（调用后没有任何人能回答，会永久卡住）。\n" +
	"需要让用户从选项里做选择时，直接在回复末尾另起一段输出如下标记并停止本轮：\n" +
	"[interaction:question] {\"question\":\"一句话说明要问什么\",\"options\":[\"选项一\",\"选项二\"],\"multiple\":false} [/interaction]\n" +
	"用户选择后会作为新消息发给你，届时再按用户的选择继续；不要为了等答案而调用任何工具。"

const PermissionProtocolInstruction = "【操作确认协议】\n" +
	"当你准备执行删除文件、发送消息、支付、修改系统设置或其它不可逆/敏感操作时，\n" +
	"不要直接执行；先在回复末尾另起一段输出如下标记，然后停止本轮（不要继续执行该操作）：\n" +
	"[interaction:permission] {\"permission\":\"用一句话说明你要执行的操作\",\"options\":[{\"reply\":\"once\",\"label\":\"允许一次\"},{\"reply\":\"always\",\"label\":\"始终允许\"},{\"reply\":\"reject\",\"label\":\"拒绝\"}]} [/interaction]\n" +
	"用户选择后会把决定作为新消息发给你：若允许则继续执行该操作，若拒绝则取消并说明。\n\n" +
	QuestionProtocolInstruction

type PermissionChoice struct {
	OptionID string
	Label    string
	Reply    PermissionReply
}

type ParsedPermission struct {
	Permission string
	Choices    []PermissionChoice
}

type ParsedQuestion struct {
	QuestionID string
	Question   string
	Options    []string
	Multiple   bool
}

type PermissionInteractionRequest struct {
	Kind         string
	PermissionID string
	Permission   string
	Choices      []PermissionChoice
	RequesterID  string
	SessionKey   string
}

type QuestionInteractionRequest struct {
	Kind        string
	QuestionID  string
	Question    string
	Options     []string
	Multiple    bool
	RequesterID string
	SessionKey  string
}

var permissionMarkerPattern = regexp.MustCompile("\\[interaction:permission\\]\\s*([\\s\\S]*?)\\s*\\[\\/interaction\\]")
var questionMarkerPattern = regexp.MustCompile("\\[interaction:question\\]\\s*([\\s\\S]*?)\\s*\\[\\/interaction\\]")

func ParsePermissionMarkers(text string) []ParsedPermission {
	if text == "" {
		return nil
	}
	matches := permissionMarkerPattern.FindAllStringSubmatch(text, -1)
	out := make([]ParsedPermission, 0)
	for _, match := range matches {
		var raw map[string]interface{}
		if json.Unmarshal([]byte(match[1]), &raw) != nil || raw == nil {
			continue
		}
		permission, _ := raw["permission"].(string)
		permission = strings.TrimSpace(permission)
		rawOptions, _ := raw["options"].([]interface{})
		choices := make([]PermissionChoice, 0)
		for _, item := range rawOptions {
			option, ok := item.(map[string]interface{})
			if !ok {
				continue
			}
			replyText, _ := option["reply"].(string)
			replyText = strings.TrimSpace(replyText)
			var reply PermissionReply
			switch replyText {
			case string(ReplyOnce):
				reply = ReplyOnce
			case string(ReplyAlways):
				reply = ReplyAlways
			case string(ReplyReject):
				reply = ReplyReject
			default:
				continue
			}
			label, _ := option["label"].(string)
			label = strings.TrimSpace(label)
			if label == "" {
				label = replyText
			}
			choices = append(choices, PermissionChoice{OptionID: replyText, Label: label, Reply: reply})
		}
		if permission == "" || len(choices) == 0 {
			continue
		}
		out = append(out, ParsedPermission{Permission: permission, Choices: choices})
	}
	return out
}

func StripPermissionMarkers(text string) string {
	return strings.TrimSpace(permissionMarkerPattern.ReplaceAllString(text, ""))
}

func randomSuffix() string {
	buf := make([]byte, 3)
	if _, err := rand.Read(buf); err != nil {
		return "000000"
	}
	return hex.EncodeToString(buf)
}

func ParseQuestionMarkers(text string) []ParsedQuestion {
	if text == "" {
		return nil
	}
	matches := questionMarkerPattern.FindAllStringSubmatch(text, -1)
	out := make([]ParsedQuestion, 0)
	for _, match := range matches {
		var raw map[string]interface{}
		if json.Unmarshal([]byte(match[1]), &raw) != nil || raw == nil {
			continue
		}
		question, _ := raw["question"].(string)
		question = strings.TrimSpace(question)
		rawOptions, _ := raw["options"].([]interface{})
		options := make([]string, 0)
		for _, item := range rawOptions {
			if text, ok := item.(string); ok {
				if trimmed := strings.TrimSpace(text); trimmed != "" {
					options = append(options, trimmed)
				}
			}
		}
		if question == "" || len(options) == 0 {
			continue
		}
		id, _ := raw["questionId"].(string)
		id = strings.TrimSpace(id)
		if id == "" {
			id = "q-" + formatMillis(time.Now().UnixMilli()) + "-" + randomSuffix()
		}
		multiple, _ := raw["multiple"].(bool)
		out = append(out, ParsedQuestion{QuestionID: id, Question: question, Options: options, Multiple: multiple})
	}
	return out
}

func StripQuestionMarkers(text string) string {
	return strings.TrimSpace(questionMarkerPattern.ReplaceAllString(text, ""))
}

func ParseNativeQuestionToolInput(raw string) []ParsedQuestion {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var root map[string]interface{}
	if json.Unmarshal([]byte(raw), &root) != nil || root == nil {
		return nil
	}
	var candidates []interface{}
	if list, ok := root["questions"].([]interface{}); ok {
		candidates = list
	} else if _, ok := root["question"].(string); ok {
		candidates = []interface{}{root}
	}
	out := make([]ParsedQuestion, 0)
	for _, candidate := range candidates {
		item, ok := candidate.(map[string]interface{})
		if !ok {
			continue
		}
		question, _ := item["question"].(string)
		question = strings.TrimSpace(question)
		if question == "" {
			if header, ok := item["header"].(string); ok {
				question = strings.TrimSpace(header)
			}
		}
		rawOptions, _ := item["options"].([]interface{})
		options := make([]string, 0)
		for _, option := range rawOptions {
			label := ""
			if text, ok := option.(string); ok {
				label = strings.TrimSpace(text)
			} else if record, ok := option.(map[string]interface{}); ok {
				if text, ok := record["label"].(string); ok {
					label = strings.TrimSpace(text)
				}
			}
			if label != "" {
				options = append(options, label)
			}
		}
		if question == "" || len(options) == 0 {
			continue
		}
		multiple, _ := item["multiple"].(bool)
		out = append(out, ParsedQuestion{
			QuestionID: "native-q-" + formatMillis(time.Now().UnixMilli()) + "-" + randomSuffix(),
			Question:   question, Options: options, Multiple: multiple,
		})
	}
	return out
}

func formatMillis(ms int64) string {
	if ms == 0 {
		return "0"
	}
	neg := ms < 0
	if neg {
		ms = -ms
	}
	var digits []byte
	for ms > 0 {
		digits = append([]byte{byte('0' + ms%10)}, digits...)
		ms /= 10
	}
	if neg {
		return "-" + string(digits)
	}
	return string(digits)
}

type InteractionCardShape map[string]interface{}

func BuildPermissionCard(req PermissionInteractionRequest) InteractionCardShape {
	buttons := make([]interface{}, 0, len(req.Choices))
	for _, choice := range req.Choices {
		variant := "primary"
		if choice.Reply == ReplyReject {
			variant = "danger"
		} else if choice.Reply == ReplyAlways {
			variant = "default"
		}
		buttons = append(buttons, map[string]interface{}{
			"id": "perm_" + string(choice.Reply), "label": choice.Label, "variant": variant,
			"action": map[string]interface{}{
				"type": "permission", "permissionId": req.PermissionID, "reply": string(choice.Reply),
			},
		})
	}
	content := req.Permission
	if content == "" {
		content = "智能体请求执行一个操作，请确认。"
	}
	return InteractionCardShape{
		"schema": "1.0.0",
		"id":     req.PermissionID,
		"header": map[string]string{"title": "需要你的确认", "icon": "?"},
		"sections": []interface{}{
			map[string]interface{}{"kind": "markdown", "content": content},
			map[string]interface{}{
				"kind": "permission", "permissionId": req.PermissionID,
				"permission": req.Permission, "buttons": buttons,
			},
		},
	}
}

func BuildQuestionCard(req QuestionInteractionRequest) InteractionCardShape {
	options := make([]interface{}, 0, len(req.Options))
	for _, label := range req.Options {
		options = append(options, map[string]string{"label": label})
	}
	return InteractionCardShape{
		"schema": "1.0.0",
		"id":     req.QuestionID,
		"header": map[string]string{"title": "请你选择", "icon": "?"},
		"sections": []interface{}{
			map[string]interface{}{"kind": "markdown", "content": req.Question},
			map[string]interface{}{
				"kind": "question", "questionId": req.QuestionID, "question": req.Question,
				"options": options, "multiple": req.Multiple,
			},
		},
	}
}

type ACPOption struct {
	OptionID string
	Kind     string
}

func MapACPOptionsToChoices(options []ACPOption) []PermissionChoice {
	findKind := func(kind string) *ACPOption {
		for i := range options {
			if strings.ToLower(strings.TrimSpace(options[i].Kind)) == kind {
				return &options[i]
			}
		}
		return nil
	}
	once := findKind("allow_once")
	always := findKind("allow_always")
	if always == nil {
		for i := range options {
			if options[i].OptionID == "allow_session" || options[i].OptionID == "approve_for_session" {
				always = &options[i]
				break
			}
		}
	}
	reject := findKind("reject_once")
	choices := make([]PermissionChoice, 0, 3)
	if once != nil {
		choices = append(choices, PermissionChoice{OptionID: once.OptionID, Label: "允许一次", Reply: ReplyOnce})
	}
	if always != nil {
		choices = append(choices, PermissionChoice{OptionID: always.OptionID, Label: "始终允许", Reply: ReplyAlways})
	}
	if reject != nil {
		choices = append(choices, PermissionChoice{OptionID: reject.OptionID, Label: "拒绝", Reply: ReplyReject})
	}
	if len(choices) == 0 {
		return nil
	}
	return choices
}

func ResolvePermissionOptionID(choices []PermissionChoice, reply PermissionReply) (string, bool) {
	for _, choice := range choices {
		if choice.Reply == reply {
			return choice.OptionID, true
		}
	}
	return "", false
}
