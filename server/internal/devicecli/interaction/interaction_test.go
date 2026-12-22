package interaction

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestParsePermissionMarkers(t *testing.T) {
	text := "前文\n[interaction:permission] {\"permission\":\"删除文件\",\"options\":[{\"reply\":\"once\",\"label\":\"允许一次\"},{\"reply\":\"always\"},{\"reply\":\"bad\"}]} [/interaction]\n后文"
	parsed := ParsePermissionMarkers(text)
	if len(parsed) != 1 || parsed[0].Permission != "删除文件" || len(parsed[0].Choices) != 2 {
		t.Fatalf("parsed = %+v", parsed)
	}
	if parsed[0].Choices[0].OptionID != "once" || parsed[0].Choices[0].Label != "允许一次" ||
		parsed[0].Choices[1].Label != "always" {
		t.Fatalf("choices = %+v", parsed[0].Choices)
	}
	if got := StripPermissionMarkers(text); strings.Contains(got, "[interaction:permission]") {
		t.Fatalf("stripped = %q", got)
	}
	for _, bad := range []string{"", "bad [interaction:permission] {oops} [/interaction]",
		"[interaction:permission] {\"permission\":\"\",\"options\":[]} [/interaction]"} {
		if got := ParsePermissionMarkers(bad); len(got) != 0 {
			t.Fatalf("bad marker parsed: %q -> %+v", bad, got)
		}
	}
}

func TestParseQuestionMarkersAndNativeInput(t *testing.T) {
	text := "[interaction:question] {\"question\":\"选哪个主题？\",\"options\":[\"蓝色\",\" 红色 \",42,\"\"],\"multiple\":true} [/interaction]"
	parsed := ParseQuestionMarkers(text)
	if len(parsed) != 1 || parsed[0].Question != "选哪个主题？" || len(parsed[0].Options) != 2 ||
		!parsed[0].Multiple || !strings.HasPrefix(parsed[0].QuestionID, "q-") {
		t.Fatalf("question = %+v", parsed)
	}
	if got := StripQuestionMarkers("前\n" + text + "\n后"); strings.Contains(got, "[interaction:question]") {
		t.Fatalf("stripped question = %q", got)
	}
	native := `{"questions":[{"question":"Q1","options":[{"label":"A"},"B"],"multiple":false},{"header":"H2","options":["C"]},{}]}`
	nativeParsed := ParseNativeQuestionToolInput(native)
	if len(nativeParsed) != 2 || nativeParsed[0].Question != "Q1" || len(nativeParsed[0].Options) != 2 ||
		nativeParsed[1].Question != "H2" || nativeParsed[1].Options[0] != "C" ||
		!strings.HasPrefix(nativeParsed[0].QuestionID, "native-q-") {
		t.Fatalf("native = %+v", nativeParsed)
	}
	if got := ParseNativeQuestionToolInput(`{"question":"Q","options":["A","B"],"multiple":true}`); len(got) != 1 || !got[0].Multiple {
		t.Fatalf("single native = %+v", got)
	}
	if got := ParseNativeQuestionToolInput("not json"); len(got) != 0 {
		t.Fatalf("bad native = %+v", got)
	}
}

func TestBuildInteractionCardsAndACPChoices(t *testing.T) {
	req := PermissionInteractionRequest{
		Kind: "permission", PermissionID: "p1", Permission: "删除文件",
		Choices: []PermissionChoice{
			{OptionID: "o1", Label: "允许一次", Reply: ReplyOnce},
			{OptionID: "o2", Label: "始终允许", Reply: ReplyAlways},
			{OptionID: "o3", Label: "拒绝", Reply: ReplyReject},
		},
	}
	card := BuildPermissionCard(req)
	data, _ := json.Marshal(card)
	var parsed map[string]interface{}
	_ = json.Unmarshal(data, &parsed)
	if parsed["schema"] != "1.0.0" || parsed["id"] != "p1" {
		t.Fatalf("permission card = %v", parsed)
	}
	sections := parsed["sections"].([]interface{})
	perm := sections[1].(map[string]interface{})
	if perm["kind"] != "permission" || perm["permissionId"] != "p1" || len(perm["buttons"].([]interface{})) != 3 {
		t.Fatalf("permission section = %v", perm)
	}
	buttons := perm["buttons"].([]interface{})
	if buttons[2].(map[string]interface{})["variant"] != "danger" ||
		buttons[1].(map[string]interface{})["variant"] != "default" {
		t.Fatalf("button variants = %v", buttons)
	}
	defaultCard := BuildPermissionCard(PermissionInteractionRequest{PermissionID: "p2"})
	if defaultCard["sections"].([]interface{})[0].(map[string]interface{})["content"] != "智能体请求执行一个操作，请确认。" {
		t.Fatalf("default permission card = %v", defaultCard)
	}

	questionCard := BuildQuestionCard(QuestionInteractionRequest{
		QuestionID: "q1", Question: "选哪个？", Options: []string{"A", "B"}, Multiple: true,
	})
	qData, _ := json.Marshal(questionCard)
	var qParsed map[string]interface{}
	_ = json.Unmarshal(qData, &qParsed)
	qSections := qParsed["sections"].([]interface{})
	qSection := qSections[1].(map[string]interface{})
	if qSection["kind"] != "question" || qSection["multiple"] != true || len(qSection["options"].([]interface{})) != 2 {
		t.Fatalf("question section = %v", qSection)
	}

	choices := MapACPOptionsToChoices([]ACPOption{
		{OptionID: "a", Kind: "allow_once"}, {OptionID: "always_session", Kind: "allow_always"},
		{OptionID: "r", Kind: "reject_once"},
	})
	if len(choices) != 3 || choices[0].Reply != ReplyOnce || choices[1].Reply != ReplyAlways || choices[2].Reply != ReplyReject {
		t.Fatalf("acp choices = %+v", choices)
	}
	if id, ok := ResolvePermissionOptionID(choices, ReplyAlways); !ok || id != "always_session" {
		t.Fatalf("resolved = %q %v", id, ok)
	}
	if got := MapACPOptionsToChoices([]ACPOption{{OptionID: "x", Kind: "other"}}); got != nil {
		t.Fatalf("empty acp choices = %+v", got)
	}
	if !strings.Contains(PermissionProtocolInstruction, "【操作确认协议】") ||
		!strings.Contains(PermissionProtocolInstruction, "【提问协议】") ||
		!strings.Contains(QuestionProtocolInstruction, "绝对不要调用") {
		t.Fatal("protocol instructions missing content")
	}
}
