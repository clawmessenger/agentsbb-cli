package runtime

import "testing"

func TestParseUseModelCommand(t *testing.T) {
	cases := []struct {
		text string
		want *UseModelCommand
	}{
		{"/use-model", &UseModelCommand{Kind: UseModelQuery}},
		{"  /use-model   ", &UseModelCommand{Kind: UseModelQuery}},
		{"/use-model quukk/glm-5.2", &UseModelCommand{Kind: UseModelSet, Route: "quukk/glm-5.2"}},
		{"/use-model default", &UseModelCommand{Kind: UseModelClear}},
		{"/use-model AUTO", &UseModelCommand{Kind: UseModelClear}},
		{"/use-model glm-5.2", &UseModelCommand{Kind: UseModelInvalid, Arg: "glm-5.2"}},
		{"/use-model-models", nil},
		{"please /use-model x/y", nil},
	}
	for _, tc := range cases {
		got := ParseUseModelCommand(tc.text)
		if tc.want == nil {
			if got != nil {
				t.Fatalf("ParseUseModelCommand(%q) = %+v, want nil", tc.text, got)
			}
			continue
		}
		if got == nil || got.Kind != tc.want.Kind || got.Route != tc.want.Route || got.Arg != tc.want.Arg {
			t.Fatalf("ParseUseModelCommand(%q) = %+v, want %+v", tc.text, got, tc.want)
		}
	}
}

func TestFormatUseModelAck(t *testing.T) {
	if got := FormatUseModelAck(&UseModelCommand{Kind: UseModelSet, Route: "quukk/glm-5.3"}, ""); got != "已切换模型：quukk/glm-5.3\n仅对你在此节点上的会话生效，下一轮开始使用。" {
		t.Fatalf("set ack = %q", got)
	}
	if got := FormatUseModelAck(&UseModelCommand{Kind: UseModelQuery}, "quukk/glm-5.3"); got != "当前模型：quukk/glm-5.3\n发送 /use-model default 可恢复节点默认。" {
		t.Fatalf("query ack = %q", got)
	}
	if got := FormatUseModelAck(&UseModelCommand{Kind: UseModelClear}, ""); got != "已恢复节点默认模型，仅对你在此节点上的会话生效。" {
		t.Fatalf("clear ack = %q", got)
	}
}
