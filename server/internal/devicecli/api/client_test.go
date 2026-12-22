package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestRegisterClaimRefreshAndDevicePairing(t *testing.T) {
	var sawRegister map[string]interface{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/ai/register":
			_ = json.NewDecoder(r.Body).Decode(&sawRegister)
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"node_id": "node-9", "token": "tok-9", "device_credential_ticket": "cred-9", "binding_version": 2,
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/claw/pairing/pt_1/claim":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"device_credential_id": "cred-9", "device_secret": "sec-9", "node_id": "node-9",
				"session": map[string]interface{}{"status": "claimed", "ticket": "pt_1"},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/claw/refresh-token/node-9":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"token": "tok-new"})
		case r.Method == http.MethodPost && r.URL.Path == "/api/claw/pairing/device":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"data": map[string]interface{}{
				"ticket": "pt_dev", "user_code": "ABC123", "verify_url": "https://example.test/pair",
				"expires_at": "2026-12-18T23:59:59Z", "interval_seconds": 3,
			}})
		case r.Method == http.MethodGet && r.URL.Path == "/api/claw/pairing/device/pt_dev":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"data": map[string]interface{}{
				"status": "claimed", "expires_at": "2026-12-18T23:59:59Z",
				"bound_agents": []map[string]interface{}{{"agent": "claude", "node_id": "node-9"}},
			}})
		case r.Method == http.MethodPost && r.URL.Path == "/api/claw/device/control/set":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"data": map[string]interface{}{
				"agent": "claude", "nodeId": "node-9", "desiredState": "running", "version": 4, "restart": false,
			}})
		case r.Method == http.MethodGet && r.URL.Path == "/api/config/rongcloud":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"appKey": "app-key-1"})
		case r.Method == http.MethodPost && r.URL.Path == "/api/claw/device/nodes":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"data": map[string]interface{}{"nodes": []map[string]interface{}{{
				"agent": "claude", "nodeId": "claude_123", "rongCloudUser": "claude_rc",
				"token": "agent-token", "credentialId": "agent-cred", "deviceSecret": "agent-secret",
			}}}})
		case r.Method == http.MethodPost && r.URL.Path == "/api/claw/device/control":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"data": map[string]interface{}{
				"ownerUserId": "owner-1",
				"agents":      []map[string]interface{}{{"agent": "claude", "nodeId": "claude_123", "desiredState": "running", "version": 2}},
				"upgrade":     map[string]interface{}{"generation": 7, "targetVersion": "1.4.0", "assetName": "agentsbb-windows-x64.exe", "sha256": "abc", "force": false, "mirrors": []string{"https://example.test/a.exe"}},
			}})
		case r.Method == http.MethodPost && r.URL.Path == "/api/claw/device/upgrade/report":
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"code": 409, "message": "stale generation"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	ctx := context.Background()
	client := New(srv.URL + "/")
	reg, err := client.Register(ctx, RegisterParams{
		Name: "machine claude", AIType: "claude", MacAddress: "1234567890",
		PairingTicket: "pt_1", Agents: []string{"claude"},
	})
	if err != nil {
		t.Fatalf("register: %v", err)
	}
	if reg.NodeID != "node-9" || reg.Token != "tok-9" || reg.BindingVersion != 2 {
		t.Fatalf("unexpected register result: %+v", reg)
	}
	if sawRegister["pairing_ticket"] != "pt_1" || sawRegister["node_type"] != "ai" {
		t.Fatalf("unexpected register body: %+v", sawRegister)
	}
	claim, err := client.ClaimPairing(ctx, "pt_1", "", "idem-1")
	if err != nil || claim.NodeID != "node-9" || claim.DeviceSecret != "sec-9" || claim.SessionStatus != "claimed" {
		t.Fatalf("claim = %+v, %v", claim, err)
	}
	token, err := client.RefreshToken(ctx, "node-9")
	if err != nil || token != "tok-new" {
		t.Fatalf("refresh = %q, %v", token, err)
	}
	session, err := client.StartDevicePairing(ctx, "1234567890", "host", "linux", []string{"claude"})
	if err != nil || session.Ticket != "pt_dev" || session.UserCode != "ABC123" || session.IntervalSeconds != 3 {
		t.Fatalf("start pairing = %+v, %v", session, err)
	}
	state, err := client.PollDevicePairing(ctx, "pt_dev")
	if err != nil || state.Status != "claimed" || len(state.BoundAgents) != 1 || state.BoundAgents[0].Agent != "claude" {
		t.Fatalf("poll pairing = %+v, %v", state, err)
	}
	control, err := client.SetDeviceControl(ctx, "node-9", "cred-9", "sec-9", "claude", "start")
	if err != nil || control.Agent != "claude" || control.DesiredState != "running" || control.Version != 4 {
		t.Fatalf("control = %+v, %v", control, err)
	}
	appKey, err := client.GetConfig(ctx)
	if err != nil || appKey != "app-key-1" {
		t.Fatalf("appKey = %q, %v", appKey, err)
	}
	nodes, err := client.FetchDeviceNodes(ctx, "node-9", "cred-9", "sec-9")
	if err != nil || len(nodes) != 1 || nodes[0].RongCloudUser != "claude_rc" || nodes[0].DeviceSecret != "agent-secret" {
		t.Fatalf("device nodes = %+v, %v", nodes, err)
	}
	snapshot, err := client.FetchDeviceControl(ctx, "node-9", "cred-9", "sec-9", DeviceControlReport{Version: "1.3.0"})
	if err != nil || snapshot.OwnerUserID != "owner-1" || len(snapshot.Agents) != 1 || snapshot.Upgrade == nil || snapshot.Upgrade.Generation != 7 {
		t.Fatalf("control snapshot = %+v, %v", snapshot, err)
	}
	// A 409 from upgrade report is a normal stale-generation race and must be ignored.
	if err := client.ReportDeviceUpgrade(ctx, "node-9", "cred-9", "sec-9", DeviceUpgradeReport{Generation: 7, Status: "downloading"}); err != nil {
		t.Fatalf("upgrade report 409 should be ignored: %v", err)
	}
}

func TestHTTPErrorIncludesServerMessage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusConflict)
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"code": 409, "message": "ticket already claimed"})
	}))
	defer srv.Close()
	_, err := New(srv.URL).RefreshToken(context.Background(), "node-9")
	if err == nil || err.Error() != "POST /api/claw/refresh-token/node-9: HTTP 409: ticket already claimed" {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestUploadNodeFile(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/claw/node-files" {
			t.Errorf("request = %s %s", r.Method, r.URL.Path)
		}
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Errorf("parse multipart: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if r.FormValue("nodeId") != "node-9" || r.FormValue("credentialId") != "cred-9" || r.FormValue("secret") != "sec-9" {
			t.Errorf("form credentials = %q %q %q", r.FormValue("nodeId"), r.FormValue("credentialId"), r.FormValue("secret"))
		}
		file, header, err := r.FormFile("file")
		if err != nil {
			t.Errorf("form file: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		defer file.Close()
		data, _ := io.ReadAll(file)
		if header.Filename != "报告.md" || string(data) != "hello" {
			t.Errorf("uploaded = %q %q", header.Filename, string(data))
		}
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"code": 0,
			"data": map[string]interface{}{
				"url": "/api/claw/files/key-1", "key": "key-1", "filename": "报告.md",
				"type": "text/markdown", "size": 5,
			},
		})
	}))
	defer srv.Close()
	result, err := New(srv.URL).UploadNodeFile(context.Background(), "node-9", "cred-9", "sec-9", "报告.md", []byte("hello"))
	if err != nil {
		t.Fatal(err)
	}
	if result.URL != "/api/claw/files/key-1" || result.Key != "key-1" || result.Filename != "报告.md" ||
		result.Type != "text/markdown" || result.Size != 5 {
		t.Fatalf("upload result = %+v", result)
	}
}

func TestUploadNodeFileErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusRequestEntityTooLarge)
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"code": 413, "message": "file too large"})
	}))
	defer srv.Close()
	if _, err := New(srv.URL).UploadNodeFile(context.Background(), "n", "c", "s", "a.txt", []byte("x")); err == nil ||
		err.Error() != "POST /api/claw/node-files: HTTP 413: file too large" {
		t.Fatalf("upload error = %v", err)
	}

	srvMissing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"code": 500, "message": "unexpected response shape"})
	}))
	defer srvMissing.Close()
	if _, err := New(srvMissing.URL).UploadNodeFile(context.Background(), "n", "c", "s", "a.txt", []byte("x")); err == nil ||
		err.Error() != "POST /api/claw/node-files: unexpected response shape" {
		t.Fatalf("missing-url error = %v", err)
	}
}
