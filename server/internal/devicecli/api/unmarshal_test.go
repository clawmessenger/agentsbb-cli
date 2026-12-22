package api

import (
	"encoding/json"
	"testing"
)

func TestAgentControlStateUnmarshalSnakeAndCamel(t *testing.T) {
	var state AgentControlState
	raw := `{"agent":"claude","node_id":"n1","desired_state":"running","version":3,"allow_private":false,"allow_group":true,"allow_discussion":true,"allow_chatroom":false,"allow_fs":true,"behavior_prompt":"规则","work_dir":"  /tmp/work  "}`
	if err := json.Unmarshal([]byte(raw), &state); err != nil {
		t.Fatal(err)
	}
	if state.NodeID != "n1" || state.DesiredState != "running" || state.AllowPrivate == nil || *state.AllowPrivate ||
		state.AllowGroup == nil || !*state.AllowGroup || state.AllowFs == nil || !*state.AllowFs ||
		state.BehaviorPrompt != "规则" || state.WorkDir == nil || *state.WorkDir != "  /tmp/work  " {
		t.Fatalf("snake state = %+v", state)
	}
	var camel AgentControlState
	if err := json.Unmarshal([]byte(`{"agent":"codex","nodeId":"n2","desiredState":"stopped","allowFs":false,"behaviorPrompt":"行为","workDir":""}`), &camel); err != nil {
		t.Fatal(err)
	}
	if camel.NodeID != "n2" || camel.DesiredState != "stopped" || camel.AllowFs == nil || *camel.AllowFs ||
		camel.BehaviorPrompt != "行为" || camel.WorkDir == nil || *camel.WorkDir != "" {
		t.Fatalf("camel state = %+v", camel)
	}
}
