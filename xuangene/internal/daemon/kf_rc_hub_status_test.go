package daemon

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/xuangene/xuangene/server/internal/rchub"
)

func TestKfHealthRcHubStatusShapeAndZeroSemantics(t *testing.T) {
	d := &Daemon{
		cfg:        Config{DaemonID: "daemon-test", ServerBaseURL: "http://localhost:8080"},
		workspaces: map[string]*workspaceState{},
		logger:     slog.Default(),
	}
	read := func() map[string]any {
		t.Helper()
		rec := httptest.NewRecorder()
		d.healthHandler(time.Now()).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/health", nil))
		var raw map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
			t.Fatalf("decode health: %v", err)
		}
		rc, ok := raw["rc_hub"].(map[string]any)
		if !ok {
			t.Fatalf("rc_hub missing or not object: %v", raw["rc_hub"])
		}
		for _, key := range []string{"enabled", "attached", "pid", "hubVersion", "protocolVersion", "connectionState", "degradeReason"} {
			if _, ok := rc[key]; !ok {
				t.Errorf("rc_hub missing key %q: %v", key, rc)
			}
		}
		return rc
	}

	rc := read()
	if rc["enabled"] != false || rc["attached"] != false || rc["pid"] != float64(0) ||
		rc["hubVersion"] != "" || rc["protocolVersion"] != float64(0) ||
		rc["connectionState"] != "" || rc["degradeReason"] != "disabled" {
		t.Fatalf("disabled rc_hub = %v", rc)
	}

	d.rcHubStatus = func() rchub.RcHubStatus {
		return rchub.RcHubStatus{
			Enabled: true, Attached: true, PID: 4242, HubVersion: "2.0.0",
			ProtocolVersion: 1, ConnectionState: "connected",
		}
	}
	rc = read()
	if rc["enabled"] != true || rc["attached"] != true || rc["pid"] != float64(4242) ||
		rc["hubVersion"] != "2.0.0" || rc["protocolVersion"] != float64(1) ||
		rc["connectionState"] != "connected" || rc["degradeReason"] != "" {
		t.Fatalf("attached rc_hub = %v", rc)
	}

	d.rcHubStatus = func() rchub.RcHubStatus { return rchub.DegradedRcHubStatus("token_rejected") }
	rc = read()
	if rc["enabled"] != true || rc["attached"] != false || rc["pid"] != float64(0) ||
		rc["hubVersion"] != "" || rc["protocolVersion"] != float64(0) ||
		rc["connectionState"] != "" || rc["degradeReason"] != "token_rejected" {
		t.Fatalf("degraded rc_hub = %v", rc)
	}
}
