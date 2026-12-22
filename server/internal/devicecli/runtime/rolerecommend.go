package runtime

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/protocol"
)

// Role-recommendation responder for the admin 「系统 → 讨论主持 AI →
// 测试角色推荐」 button. Mirrors packages/agentsbb-cli/src/role-recommend.ts.

const (
	RoleRecommendProtocolVersion    = "v1"
	RoleRecommendMaxRoles           = 8
	RoleRecommendMaxName            = 80
	RoleRecommendMaxPrompt          = 8000
	RoleRecommendTargetRoles        = 3
	RoleRecommendRolePromptChars    = 120
	StaleRoleRecommendRequestMs     = 10 * 60 * 1000
	RoleRecommendTurnTimeoutMs      = int64(55_000)
	roleRecommendReplyMarginMs      = int64(3_000)
	roleRecommendTurnTimeoutMaxMs   = int64(300_000)
	roleRecommendTurnTimeoutMinMs   = int64(5_000)
	roleRecommendAnsweredCacheLimit = 256
)

type RoleRecommendRequest struct {
	RequestID            string
	Topic                string
	Goal                 string
	MaxRoles             int
	RecommendationPrompt string
	Style                string
	Model                string
	TimeoutMs            int64
	HasTimestamp         bool
	Timestamp            int64
}

type RecommendedRole struct {
	RoleName      string `json:"role_name"`
	RolePrompt    string `json:"role_prompt"`
	SpeakingOrder int    `json:"speaking_order"`
}

type roleStyleProfile struct {
	label      string
	goalPhrase string
	roleNames  []string
	voice      string
}

var roleStyleOrder = []string{"free", "brainstorm", "debate", "review", "consensus"}

var roleStyleProfiles = map[string]roleStyleProfile{
	"free": {
		label:      "自由讨论 (free)",
		goalPhrase: "自由交流",
		roleNames:  []string{"观察者", "提问者", "联想者", "综合者"},
		voice:      "像熟人聊天：短句、口语，不用小标题也不用编号列表；一次只讲一个点，带上自己真实的感受或疑问。",
	},
	"brainstorm": {
		label:      "头脑风暴 (brainstorm)",
		goalPhrase: "头脑风暴发散共创",
		roleNames:  []string{"创意发起人", "联想跳跃者", "逆向挑战者", "收敛整理者"},
		voice:      "轻快跳跃，鼓励异想天开：多用「如果……会怎样」，先抛点子不急着评价，一次给 3-5 条短促的点子。",
	},
	"debate": {
		label:      "正反辩论 (debate)",
		goalPhrase: "正反两方交锋辩论",
		roleNames:  []string{"正方主辩", "反方主辩", "证据审查员", "裁判"},
		voice:      "针锋相对：先亮立场再论证，句式用「我反对……因为……」，必须引用数据或实例；不寒暄、不客套。",
	},
	"review": {
		label:      "专家评审 (review)",
		goalPhrase: "专家多角度评审",
		roleNames:  []string{"领域专家", "风险审查员", "成本评审员", "合规评审员"},
		voice:      "严谨书面：逐条编号陈述，每条给出「结论 + 依据 + 风险等级」；结尾必须给「通过 / 有条件通过 / 不通过」。",
	},
	"consensus": {
		label:      "决策共识 (consensus)",
		goalPhrase: "聚焦决策凝聚共识",
		roleNames:  []string{"决策主持人", "方案提出者", "反对派", "落地执行者"},
		voice:      "收敛务实：只谈取舍与行动，句式用「我建议……，代价是……」；结尾必须给出 1-2 条可执行动作。",
	},
}

// RoleRecommendTargetRoleCount takes the smaller of the product target and
// max_roles (a single agent can only play one role).
func RoleRecommendTargetRoleCount(maxRoles int) int {
	if maxRoles < 1 {
		maxRoles = 1
	}
	if maxRoles > RoleRecommendMaxRoles {
		maxRoles = RoleRecommendMaxRoles
	}
	if maxRoles < RoleRecommendTargetRoles {
		return maxRoles
	}
	return RoleRecommendTargetRoles
}

// RoleRecommendTurnTimeout converts the server's timeout_seconds into the
// device turn budget, stopping before the server gives up.
func RoleRecommendTurnTimeout(timeoutSeconds interface{}) int64 {
	seconds, ok := rrNumber(timeoutSeconds)
	if !ok || math.IsNaN(seconds) || math.IsInf(seconds, 0) || seconds <= 0 {
		return RoleRecommendTurnTimeoutMs
	}
	budget := int64(seconds*1000) - roleRecommendReplyMarginMs
	if budget < roleRecommendTurnTimeoutMinMs {
		budget = roleRecommendTurnTimeoutMinMs
	}
	if budget > roleRecommendTurnTimeoutMaxMs {
		budget = roleRecommendTurnTimeoutMaxMs
	}
	return budget
}

func rrNumber(value interface{}) (float64, bool) {
	switch v := value.(type) {
	case float64:
		return v, true
	case float32:
		return float64(v), true
	case int:
		return float64(v), true
	case int64:
		return float64(v), true
	default:
		return 0, false
	}
}

func rrJSStringLen(text string) int {
	return len(utf16.Encode([]rune(text)))
}

func rrTruncatedString(value interface{}, maxUTF16 int) string {
	raw, ok := value.(string)
	if !ok {
		return ""
	}
	if rrJSStringLen(raw) > maxUTF16 {
		return ""
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	return trimmed
}

func ParseRoleRecommendRequest(cmd *protocol.CommandContent) *RoleRecommendRequest {
	if cmd == nil || cmd.Params == nil {
		return nil
	}
	params := cmd.Params
	topic, ok := params["topic"].(string)
	if !ok || strings.TrimSpace(topic) == "" {
		return nil
	}
	maxRoles := 3
	if raw, exists := params["max_roles"]; exists && raw != nil {
		value, ok := rrNumber(raw)
		if !ok || math.IsNaN(value) || math.IsInf(value, 0) || math.Trunc(value) != value {
			return nil
		}
		if value < 1 || value > RoleRecommendMaxRoles {
			return nil
		}
		maxRoles = int(value)
	}
	req := &RoleRecommendRequest{
		RequestID: cmd.RequestID,
		Topic:     topic,
		MaxRoles:  maxRoles,
		TimeoutMs: RoleRecommendTurnTimeout(params["timeout_seconds"]),
	}
	if goal, ok := params["goal"].(string); ok {
		req.Goal = goal
	}
	if prompt, ok := params["recommendation_prompt"].(string); ok {
		req.RecommendationPrompt = prompt
	}
	if timestamp, exists := params["timestamp"]; exists {
		if value, ok := rrNumber(timestamp); ok && !math.IsNaN(value) && !math.IsInf(value, 0) &&
			math.Trunc(value) == value && value >= -9007199254740991 && value <= 9007199254740991 {
			req.Timestamp = int64(value)
			req.HasTimestamp = true
		}
	}
	rawStyle := params["style"]
	if rawStyle == nil {
		rawStyle = params["discussion_style"]
	}
	req.Style = rrTruncatedString(rawStyle, 64)
	req.Model = rrTruncatedString(params["model"], 200)
	return req
}

func DetectDiscussionStyle(style, goal string) string {
	if _, ok := roleStyleProfiles[style]; ok && style != "" {
		return style
	}
	for _, id := range roleStyleOrder {
		if strings.Contains(goal, "以"+roleStyleProfiles[id].goalPhrase+"的方式") {
			return id
		}
	}
	return ""
}

func roleStyleSection(profile roleStyleProfile, targetRoles int) []string {
	count := targetRoles
	if count > len(profile.roleNames) {
		count = len(profile.roleNames)
	}
	if count < 0 {
		count = 0
	}
	names := profile.roleNames[:count]
	lines := []string{
		"Discussion style: " + profile.label + ".",
		"This style has its own cast. Do not fall back on a generic set of roles — a different style must produce different role names.",
		"",
		"Use exactly these role_name values, in this order:",
	}
	for index, name := range names {
		lines = append(lines, fmt.Sprintf("%d. %s", index+1, name))
	}
	spare := targetRoles - len(names)
	if spare > 0 {
		lines = append(lines, fmt.Sprintf("This round wants %d more participant(s) than the list provides: add up to %d role(s) in the same spirit, and never reuse a name already listed.", spare, spare))
	}
	lines = append(lines,
		"",
		"Fold this style's speaking voice into each role_prompt's single continuous paragraph (do not paste the voice text verbatim, and do not add a separate sentence for it):",
		profile.voice,
		"role_prompt is handed to that participant verbatim when it speaks, so the voice has to live there — it is what keeps two different styles from sounding alike.",
	)
	return lines
}

func BuildRoleRecommendPrompt(request *RoleRecommendRequest) string {
	lines := []string{}
	if trimmed := strings.TrimSpace(request.RecommendationPrompt); trimmed != "" {
		lines = append(lines, trimmed, "")
	}
	lines = append(lines,
		"Propose the discussion roles for a multi-agent roundtable.",
		"",
		"Topic: "+request.Topic,
	)
	if goal := strings.TrimSpace(request.Goal); goal != "" {
		lines = append(lines, "Goal: "+goal)
	}
	targetRoles := RoleRecommendTargetRoleCount(request.MaxRoles)
	if style := DetectDiscussionStyle(request.Style, request.Goal); style != "" {
		lines = append(lines, "")
		lines = append(lines, roleStyleSection(roleStyleProfiles[style], targetRoles)...)
	}
	plural := "s"
	if targetRoles == 1 {
		plural = ""
	}
	lines = append(lines,
		fmt.Sprintf("Return exactly %d role%s.", targetRoles, plural),
		"",
		"Reply with ONLY a JSON object, no prose and no markdown fence:",
		`{"roles":[{"role_name":"...","role_prompt":"...","speaking_order":0}]}`,
		"",
		"- role_name: a short distinct label (<= 20 characters)",
		fmt.Sprintf("- role_prompt: ONE continuous paragraph of a natural persona, at most %d Chinese characters (中文按字数算，标点也算一个字). 不写小标题、不分点、不举例、不换行 —— 就一段话，说清这个角色是谁、关心什么、发言时怎么做。", RoleRecommendRolePromptChars),
		"- speaking_order: 0-based, and across the roles exactly 0,1,2,… with no gaps or repeats",
		"",
		fmt.Sprintf("Keep role_prompt at or under %d characters on purpose: it is injected into that participant's context on every speaking turn, so a long one slows the whole roundtable down. 一段话写清人设即可，不要为了显得完整而展开。", RoleRecommendRolePromptChars),
	)
	return strings.Join(lines, "\n")
}

var roleFencePattern = regexp.MustCompile("(?i)```(?:json)?\\s*([\\s\\S]*?)```")

func tryParseJSONValue(candidate string) (interface{}, bool) {
	var parsed interface{}
	if err := json.Unmarshal([]byte(candidate), &parsed); err != nil {
		return nil, false
	}
	switch parsed.(type) {
	case map[string]interface{}, []interface{}:
		return parsed, true
	default:
		return nil, false
	}
}

func extractJSONObject(output string) (interface{}, bool) {
	text := strings.TrimSpace(output)
	if text == "" {
		return nil, false
	}
	if direct, ok := tryParseJSONValue(text); ok {
		return direct, true
	}
	if match := roleFencePattern.FindStringSubmatch(text); match != nil {
		if fenced, ok := tryParseJSONValue(strings.TrimSpace(match[1])); ok {
			return fenced, true
		}
	}
	start := strings.IndexByte(text, '{')
	end := strings.LastIndexByte(text, '}')
	if start == -1 || end <= start {
		return nil, false
	}
	return tryParseJSONValue(text[start : end+1])
}

func ParseRoleRecommendationOutput(output string, maxRoles int) ([]RecommendedRole, bool) {
	parsed, ok := extractJSONObject(output)
	if !ok {
		return nil, false
	}
	object, ok := parsed.(map[string]interface{})
	if !ok {
		return nil, false
	}
	rawRoles, exists := object["roles"]
	if !exists {
		return nil, false
	}
	roles, ok := rawRoles.([]interface{})
	if !ok || len(roles) == 0 || len(roles) > maxRoles {
		return nil, false
	}
	names := map[string]struct{}{}
	orders := make([]float64, 0, len(roles))
	normalized := make([]RecommendedRole, 0, len(roles))
	for _, item := range roles {
		role, ok := item.(map[string]interface{})
		if !ok {
			return nil, false
		}
		name, ok := rrTrimmedText(role["role_name"], RoleRecommendMaxName)
		if !ok {
			return nil, false
		}
		if _, duplicate := names[name]; duplicate {
			return nil, false
		}
		prompt, ok := rrTrimmedText(role["role_prompt"], RoleRecommendMaxPrompt)
		if !ok {
			return nil, false
		}
		order, ok := rrIntegerValue(role["speaking_order"])
		if !ok {
			return nil, false
		}
		names[name] = struct{}{}
		orders = append(orders, order)
		normalized = append(normalized, RecommendedRole{RoleName: name, RolePrompt: prompt, SpeakingOrder: int(order)})
	}
	sorted := append([]float64(nil), orders...)
	sort.Float64s(sorted)
	for index, order := range sorted {
		if order != float64(index) {
			return nil, false
		}
	}
	sort.SliceStable(normalized, func(i, j int) bool {
		return normalized[i].SpeakingOrder < normalized[j].SpeakingOrder
	})
	return normalized, true
}

func rrTrimmedText(value interface{}, maximum int) (string, bool) {
	text, ok := value.(string)
	if !ok {
		return "", false
	}
	text = strings.TrimSpace(text)
	if text == "" || utf8.RuneCountInString(text) > maximum {
		return "", false
	}
	return text, true
}

var rrIntegerPattern = regexp.MustCompile("^-?\\d+$")

func rrIntegerValue(value interface{}) (float64, bool) {
	if number, ok := rrNumber(value); ok {
		if math.IsNaN(number) || math.IsInf(number, 0) || math.Trunc(number) != number {
			return 0, false
		}
		return number, true
	}
	if text, ok := value.(string); ok {
		trimmed := strings.TrimSpace(text)
		if !rrIntegerPattern.MatchString(trimmed) {
			return 0, false
		}
		number, err := strconv.ParseFloat(trimmed, 64)
		if err != nil {
			if numErr, ok := err.(*strconv.NumError); ok && numErr.Err == strconv.ErrRange {
				return number, true
			}
			return 0, false
		}
		return number, true
	}
	return 0, false
}

func BuildRoleRecommendationResponse(requestID string, roles []RecommendedRole, elapsedMs *int64) string {
	payload := map[string]interface{}{"roles": roles}
	if elapsedMs != nil {
		payload["elapsed_ms"] = *elapsedMs
	}
	encoded, _ := protocol.EncodeCommandResult(requestID, protocol.ResultKindText, payload)
	return encoded
}

func BuildRoleRecommendationError(requestID, message string, elapsedMs *int64) string {
	payload := map[string]interface{}{"error": message}
	if elapsedMs != nil {
		payload["elapsed_ms"] = *elapsedMs
	}
	encoded, _ := protocol.EncodeCommandResult(requestID, protocol.ResultKindError, payload)
	return encoded
}
