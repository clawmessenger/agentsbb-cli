package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestCloudDefaults_EmbeddedJSONValid(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()
	t.Setenv("XUANGENE_KF_CLOUD_CONFIG_BASE", srv.URL+"/api/kf/cli/releases")

	serverURL, appURL, err := cloudDefaults()
	if err != nil {
		t.Fatalf("cloudDefaults: %v", err)
	}
	if serverURL == "" || appURL == "" {
		t.Fatalf("cloudDefaults returned empty values: %q %q", serverURL, appURL)
	}
}

func TestCloudDefaults_JSONMatchesSchema(t *testing.T) {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(cloudDefaultsJSON, &raw); err != nil {
		t.Fatalf("parse embedded kf_cloud_defaults.json: %v", err)
	}
	for key := range raw {
		if key != "server_url" && key != "app_url" {
			t.Errorf("unexpected key %q in kf_cloud_defaults.json (must match cli.CLIConfig JSON tags: server_url, app_url)", key)
		}
	}
	for _, key := range []string{"server_url", "app_url"} {
		if _, ok := raw[key]; !ok {
			t.Errorf("missing required key %q in kf_cloud_defaults.json", key)
		}
	}
}

func TestCloudDefaults_ServerReachable_UsesServerValues(t *testing.T) {
	// 服务端 /api/kf/cli/config 可达 → 使用服务端下发的地址，忽略嵌入 JSON 的 127.0.0.1。
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/kf/cli/config" {
			t.Errorf("unexpected path %q (want /api/kf/cli/config)", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"server_url":"http://192.168.3.14:8080","app_url":"http://192.168.3.14:3000"}`)
	}))
	defer srv.Close()

	t.Setenv("XUANGENE_KF_CLOUD_CONFIG_BASE", srv.URL+"/api/kf/cli/releases")
	serverURL, appURL, err := cloudDefaults()
	if err != nil {
		t.Fatalf("cloudDefaults: %v", err)
	}
	if serverURL != "http://192.168.3.14:8080" {
		t.Errorf("server_url: want http://192.168.3.14:8080, got %q", serverURL)
	}
	if appURL != "http://192.168.3.14:3000" {
		t.Errorf("app_url: want http://192.168.3.14:3000, got %q", appURL)
	}
}

func TestCloudDefaults_ServerMissingConfig_FallsBackToEmbeddedJSON(t *testing.T) {
	// 服务端无 /api/kf/cli/config（历史 404 缺陷的回归用例）→ 必须回落嵌入 JSON 且不报错。
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	t.Setenv("XUANGENE_KF_CLOUD_CONFIG_BASE", srv.URL+"/api/kf/cli/releases")
	serverURL, appURL, err := cloudDefaults()
	if err != nil {
		t.Fatalf("cloudDefaults: %v", err)
	}

	var embedded struct {
		ServerURL string `json:"server_url"`
		AppURL    string `json:"app_url"`
	}
	if err := json.Unmarshal(cloudDefaultsJSON, &embedded); err != nil {
		t.Fatalf("parse embedded kf_cloud_defaults.json: %v", err)
	}
	if serverURL != embedded.ServerURL {
		t.Errorf("server_url: want embedded %q, got %q", embedded.ServerURL, serverURL)
	}
	if appURL != embedded.AppURL {
		t.Errorf("app_url: want embedded %q, got %q", embedded.AppURL, appURL)
	}
}

func embeddedCloudDefaults(t *testing.T) (string, string) {
	t.Helper()
	var embedded struct {
		ServerURL string `json:"server_url"`
		AppURL    string `json:"app_url"`
	}
	if err := json.Unmarshal(cloudDefaultsJSON, &embedded); err != nil {
		t.Fatalf("parse embedded kf_cloud_defaults.json: %v", err)
	}
	return embedded.ServerURL, embedded.AppURL
}

func TestCloudDefaults_ReleaseBaseDoesNotDriveConfig(t *testing.T) {
	releaseHit := false
	releaseSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		releaseHit = true
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer releaseSrv.Close()

	cloudSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/kf/cli/config" {
			t.Errorf("unexpected config path %q, want /api/kf/cli/config", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		io.WriteString(w, `{"server_url":"https://cloud-server.example","app_url":"https://cloud-app.example"}`)
	}))
	defer cloudSrv.Close()

	t.Setenv("XUANGENE_KF_RELEASE_API_BASE", releaseSrv.URL+"/api/kf/cli/releases")
	t.Setenv("XUANGENE_KF_CLOUD_CONFIG_BASE", cloudSrv.URL+"/api/kf/cli/releases")
	serverURL, appURL, err := cloudDefaults()
	if err != nil {
		t.Fatalf("cloudDefaults: %v", err)
	}
	if serverURL != "https://cloud-server.example" || appURL != "https://cloud-app.example" {
		t.Fatalf("cloudDefaults = %q/%q, want cloud config values", serverURL, appURL)
	}
	if releaseHit {
		t.Fatal("release API base must not be used to derive the cloud config endpoint")
	}
}

func TestCloudDefaults_UnreachableConfigFallsBackToEmbedded(t *testing.T) {
	dead := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	deadURL := dead.URL
	dead.Close()

	t.Setenv("XUANGENE_KF_CLOUD_CONFIG_BASE", deadURL+"/api/kf/cli/releases")
	serverURL, appURL, err := cloudDefaults()
	if err != nil {
		t.Fatalf("cloudDefaults: %v", err)
	}
	wantServer, wantApp := embeddedCloudDefaults(t)
	if serverURL != wantServer || appURL != wantApp {
		t.Fatalf("cloudDefaults = %q/%q, want embedded %q/%q", serverURL, appURL, wantServer, wantApp)
	}
}
