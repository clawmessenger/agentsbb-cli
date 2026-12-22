package agentrun

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestOpenclawJsonAndPlainExtraction(t *testing.T) {
	envelope, _ := json.Marshal(map[string]interface{}{
		"payloads": []interface{}{
			map[string]interface{}{"text": "先想想用户要什么", "isReasoning": true},
			map[string]interface{}{"text": "你好，有什么可以帮你？"},
		},
		"meta": map[string]interface{}{
			"finalAssistantVisibleText": "你好，有什么可以帮你？",
			"stopReason":                "stop",
		},
	})
	if reply, ok := parseOpenclawJSONOutput(string(envelope)); !ok || reply != "你好，有什么可以帮你？" {
		t.Fatalf("json reply = %q %v", reply, ok)
	}
	if got := ExtractOpenclawReply(string(envelope)); got != "你好，有什么可以帮你？" {
		t.Fatalf("extract envelope = %q", got)
	}
	details := ExtractOpenclawEnvelopeDetails(string(envelope))
	if details.Reasoning != "先想想用户要什么" {
		t.Fatalf("reasoning = %q", details.Reasoning)
	}

	plain := "\x1b[33m[provider-transport-fetch]\x1b[39m \x1b[36m[model-fetch] start\x1b[39m\n收到\n\x1b[33m[agents/agent-command]\x1b[39m [agent] ended\n"
	if got := NormalizeOpenclawOutput(plain); got != "收到" {
		t.Fatalf("normalized = %q", got)
	}
	if got := ExtractOpenclawReply(plain); got != "收到" {
		t.Fatalf("plain reply = %q", got)
	}
	if got := NormalizeOpenclawOutput("see [docs](https://example.com) for details"); got != "see [docs](https://example.com) for details" {
		t.Fatalf("markdown link stripped: %q", got)
	}
	if got := ExtractOpenclawReply("  \n raw fallback \n "); got != "raw fallback" {
		t.Fatalf("fallback = %q", got)
	}
	if _, ok := parseOpenclawJSONOutput(`{"foo":1}`); ok {
		t.Fatal("unknown envelope should not parse")
	}
}

func TestOpenclawEnvelopeDetailsAndHealth(t *testing.T) {
	raw, _ := json.Marshal(map[string]interface{}{
		"payloads": []interface{}{
			map[string]interface{}{"text": "第一段", "isReasoning": true},
			map[string]interface{}{"text": "第二段", "isReasoning": true},
		},
		"toolSummary": map[string]interface{}{"calls": 4, "tools": []interface{}{"web_search", "terminal"}},
	})
	details := ExtractOpenclawEnvelopeDetails(string(raw))
	if details.Reasoning != "第一段\n\n第二段" {
		t.Fatalf("reasoning = %q", details.Reasoning)
	}
	if len(details.Tools) != 2 || details.Tools[0].Calls != 1 || details.Tools[1].Name != "terminal" {
		t.Fatalf("tools = %+v", details.Tools)
	}
	single, _ := json.Marshal(map[string]interface{}{
		"toolSummary": map[string]interface{}{"calls": 3, "tools": []interface{}{"web_search"}, "failures": 1},
	})
	singleDetails := ExtractOpenclawEnvelopeDetails(string(single))
	if len(singleDetails.Tools) != 1 || singleDetails.Tools[0].Calls != 3 || singleDetails.Tools[0].Failures != 1 {
		t.Fatalf("single tool = %+v", singleDetails.Tools)
	}
	if len(ExtractOpenclawEnvelopeDetails(`{"payloads":[{"text":"hi"}]}`).Tools) != 0 ||
		ExtractOpenclawEnvelopeDetails("收到").Reasoning != "" {
		t.Fatal("old envelope should yield empty details")
	}

	for _, tc := range []struct {
		meta       interface{}
		incomplete bool
	}{
		{map[string]interface{}{"aborted": true}, true},
		{map[string]interface{}{"completion": map[string]interface{}{"finishReason": "length"}}, true},
		{map[string]interface{}{"stopReason": "content_filter"}, true},
		{map[string]interface{}{"aborted": false, "completion": map[string]interface{}{"finishReason": "stop"}}, false},
	} {
		raw, _ := json.Marshal(map[string]interface{}{"payloads": []interface{}{}, "meta": tc.meta})
		health := OpenclawHealth(string(raw))
		if health.Incomplete != tc.incomplete {
			t.Fatalf("health(%v) = %+v", tc.meta, health)
		}
	}
	if OpenclawHealth("plain stdout").Incomplete || OpenclawHealth("{}").Incomplete {
		t.Fatal("non-envelope should not be incomplete")
	}
}

func TestQwenpawAndCodeartsExtraction(t *testing.T) {
	envelope := strings.Join([]string{
		"INFO C:\\some\\path.py:80 | Unified browser experimental beta is enabled",
		"{",
		`  "status": "success",`,
		`  "response": "\n\nOK\n",`,
		`  "usage": {}`,
		"}",
	}, "\n")
	if got := ExtractQwenpawReply(envelope); got != "OK" {
		t.Fatalf("qwenpaw = %q", got)
	}
	if got := ExtractQwenpawReply("INFO a\nWARNING b\nhello"); got != "hello" {
		t.Fatalf("qwenpaw log strip = %q", got)
	}
	if got := ExtractQwenpawReply(`{"status":"error","error":"boom"}`); !strings.Contains(got, "boom") {
		t.Fatalf("qwenpaw error = %q", got)
	}
	raw := "\x1b[90m|\x1b[39m\n\x1b[34m•\x1b[39m  认证失败\n\x1b[90m|\x1b[39m  请配置 AK/SK\n"
	if got := NormalizeCodeartsOutput(raw); got != "•  认证失败\n 请配置 AK/SK" {
		t.Fatalf("codearts = %q", got)
	}
}
