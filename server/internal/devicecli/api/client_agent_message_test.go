package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestResolveAgentMessageRoute(t *testing.T) {
	var body map[string]interface{}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/claw/agent-messages/route", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Fatalf("method = %s", r.Method)
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		_, _ = w.Write([]byte(`{"code":200,"data":{"target":{"nodeId":"node-codex","machineId":"machine-2","agent":"codex","virtualTargetId":"codex_330","transportTargetId":"owner-xiao","unifiedAccount":true},"sourceTransportId":"owner-cui","peerAuth":"token-1","peerAuthExpiresAt":1893456000}}`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	client := New(srv.URL)
	route, err := client.ResolveAgentMessageRoute(context.Background(), "node-opencode", "cred-1", "sec-1", "codex_330")
	if err != nil {
		t.Fatal(err)
	}
	if route.Target.NodeID != "node-codex" || route.Target.MachineID != "machine-2" || route.Target.Agent != "codex" ||
		route.Target.VirtualTargetID != "codex_330" || route.Target.TransportTargetID != "owner-xiao" || !route.Target.UnifiedAccount {
		t.Fatalf("target = %+v", route.Target)
	}
	if route.SourceTransportID != "owner-cui" || route.PeerAuth != "token-1" || route.PeerAuthExpiresAt != 1893456000 {
		t.Fatalf("route result = %+v", route)
	}
	for key, want := range map[string]string{
		"nodeId": "node-opencode", "credentialId": "cred-1", "secret": "sec-1", "to": "codex_330",
	} {
		if got, _ := body[key].(string); got != want {
			t.Errorf("body %s = %q, want %q", key, got, want)
		}
	}
	if _, hasContent := body["content"]; hasContent {
		t.Fatal("route lookup must not carry message content")
	}
}
