package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/xuangene/xuangene/server/internal/cli"
)

func kfAuthStatusJSONCmd(output string) *cobra.Command {
	cmd := testCmd()
	cmd.Flags().String("output", "table", "")
	if output != "" {
		_ = cmd.Flags().Set("output", output)
	}
	return cmd
}

func kfSaveStatusConfig(t *testing.T, serverURL, token, workspaceID string) {
	t.Helper()
	setTestHome(t)
	if err := cli.SaveCLIConfigForProfile(cli.CLIConfig{
		ServerURL:   serverURL,
		Token:       token,
		WorkspaceID: workspaceID,
	}, ""); err != nil {
		t.Fatalf("save config: %v", err)
	}
}

func kfCaptureAuthStatus(t *testing.T, cmd *cobra.Command) (stdout, stderr string, err error) {
	t.Helper()
	stderrCap := captureStderr(t)
	out, runErr := captureStdout(t, func() error { return runAuthStatus(cmd, nil) })
	stderrCap.restore()
	return out, stderrCap.read(), runErr
}

func kfDecodeStatusJSON(t *testing.T, out string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(out), &m); err != nil {
		t.Fatalf("stdout is not a single JSON object: %v\nout=%q", err, out)
	}
	return m
}

func TestKfAuthStatusJSON_SuccessLinked(t *testing.T) {
	const token = "mul_status_sentinel_token_1234567890"
	const unihubID = "c67a899e-1111-4222-8333-444455556666"
	var gotAuth, gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "user-1", "name": "Account A", "email": "a@example.test", "unihub_user_id": unihubID,
		})
	}))
	defer srv.Close()
	kfSaveStatusConfig(t, srv.URL, token, "ws-123")

	stdout, stderr, err := kfCaptureAuthStatus(t, kfAuthStatusJSONCmd("json"))
	if err != nil {
		t.Fatalf("runAuthStatus: %v", err)
	}
	if gotPath != "/api/me" || gotAuth != "Bearer "+token {
		t.Fatalf("request path=%q auth=%q", gotPath, gotAuth)
	}
	m := kfDecodeStatusJSON(t, stdout)
	if m["authenticated"] != true {
		t.Fatalf("authenticated = %v", m["authenticated"])
	}
	if m["server_url"] != srv.URL {
		t.Fatalf("server_url = %v, want %q", m["server_url"], srv.URL)
	}
	if m["workspace_id"] != "ws-123" {
		t.Fatalf("workspace_id = %v, want ws-123", m["workspace_id"])
	}
	user, ok := m["user"].(map[string]any)
	if !ok {
		t.Fatalf("user missing: %s", stdout)
	}
	if user["id"] != "user-1" || user["name"] != "Account A" || user["email"] != "a@example.test" {
		t.Fatalf("user = %v", user)
	}
	if user["unihub_user_id"] != unihubID {
		t.Fatalf("unihub_user_id = %v, want %q", user["unihub_user_id"], unihubID)
	}
	if strings.Contains(stdout, token) || strings.Contains(stderr, token) {
		t.Fatalf("output leaked token: stdout=%q stderr=%q", stdout, stderr)
	}
	if strings.TrimSpace(stderr) != "" {
		t.Fatalf("json mode wrote to stderr: %q", stderr)
	}
	if strings.Count(strings.TrimSpace(stdout), "\n{") > 0 {
		t.Fatalf("stdout must be a single JSON object: %q", stdout)
	}
}

func TestKfAuthStatusJSON_UnlinkedOmitsUnihubUserID(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "user-1", "name": "Account B", "email": "b@example.test"})
	}))
	defer srv.Close()
	kfSaveStatusConfig(t, srv.URL, "mul_token_b", "")

	stdout, _, err := kfCaptureAuthStatus(t, kfAuthStatusJSONCmd("json"))
	if err != nil {
		t.Fatalf("runAuthStatus: %v", err)
	}
	m := kfDecodeStatusJSON(t, stdout)
	user := m["user"].(map[string]any)
	if _, ok := user["unihub_user_id"]; ok {
		t.Fatalf("unlinked user must omit unihub_user_id: %s", stdout)
	}
	if _, ok := m["workspace_id"]; !ok {
		t.Fatalf("workspace_id key should be present (empty allowed): %s", stdout)
	}
}

func TestKfAuthStatusJSON_FailureCodesAllExitZero(t *testing.T) {
	for _, tc := range []struct {
		name     string
		serverFn func() (*httptest.Server, string)
		wantCode string
	}{
		{
			name: "not_authenticated",
			serverFn: func() (*httptest.Server, string) {
				srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
					t.Error("server must not be called without a token")
				}))
				return srv, ""
			},
			wantCode: "not_authenticated",
		},
		{
			name: "not_authenticated_without_server",
			serverFn: func() (*httptest.Server, string) {
				return nil, ""
			},
			wantCode: "not_authenticated",
		},
		{
			name: "no_server_configured",
			serverFn: func() (*httptest.Server, string) {
				return nil, "token-without-server"
			},
			wantCode: "no_server_configured",
		},
		{
			name: "invalid_token_401",
			serverFn: func() (*httptest.Server, string) {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					http.Error(w, `{"error":"invalid token"}`, http.StatusUnauthorized)
				}))
				return srv, "mul_status_token"
			},
			wantCode: "invalid_token",
		},
		{
			name: "invalid_token_403",
			serverFn: func() (*httptest.Server, string) {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					http.Error(w, `{"error":"account disabled"}`, http.StatusForbidden)
				}))
				return srv, "mul_status_token"
			},
			wantCode: "invalid_token",
		},
		{
			name: "request_failed_500",
			serverFn: func() (*httptest.Server, string) {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					http.Error(w, "boom", http.StatusInternalServerError)
				}))
				return srv, "mul_status_token"
			},
			wantCode: "request_failed",
		},
		{
			name: "server_unreachable_refused",
			serverFn: func() (*httptest.Server, string) {
				srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
				srv.Close()
				return srv, "mul_status_token"
			},
			wantCode: "server_unreachable",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, token := tc.serverFn()
			serverURL := ""
			if srv != nil {
				serverURL = srv.URL
				defer srv.Close()
			}
			kfSaveStatusConfig(t, serverURL, token, "")
			stdout, stderr, err := kfCaptureAuthStatus(t, kfAuthStatusJSONCmd("json"))
			if err != nil {
				t.Fatalf("json status must exit 0, got err: %v", err)
			}
			if strings.TrimSpace(stderr) != "" {
				t.Fatalf("json mode wrote to stderr: %q", stderr)
			}
			m := kfDecodeStatusJSON(t, stdout)
			if m["authenticated"] != false {
				t.Fatalf("authenticated = %v, want false", m["authenticated"])
			}
			if m["code"] != tc.wantCode {
				t.Fatalf("code = %v, want %q (stdout=%s)", m["code"], tc.wantCode, stdout)
			}
			if m["server_url"] != serverURL {
				t.Fatalf("server_url = %v, want %q", m["server_url"], serverURL)
			}
			if _, ok := m["user"]; ok {
				t.Fatalf("failure output must not include user: %s", stdout)
			}
			if (token != "" && strings.Contains(stdout, token)) || strings.Contains(stdout, "mul_") {
				t.Fatalf("output leaked token: %s", stdout)
			}
		})
	}
}

func TestKfAuthStatusJSON_TimeoutIsServerUnreachable(t *testing.T) {
	t.Setenv("XUANGENE_HTTP_TIMEOUT", "30ms")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(2 * time.Second):
		}
	}))
	defer srv.Close()
	kfSaveStatusConfig(t, srv.URL, "mul_timeout_token", "")

	stdout, _, err := kfCaptureAuthStatus(t, kfAuthStatusJSONCmd("json"))
	if err != nil {
		t.Fatalf("timeout status must exit 0, got %v", err)
	}
	m := kfDecodeStatusJSON(t, stdout)
	if m["authenticated"] != false || m["code"] != "server_unreachable" {
		t.Fatalf("timeout result = %v, want server_unreachable (stdout=%s)", m, stdout)
	}
}

func TestKfAuthStatusOutput_InvalidValueNonZero(t *testing.T) {
	stdout, _, err := kfCaptureAuthStatus(t, kfAuthStatusJSONCmd("yaml"))
	if err == nil {
		t.Fatal("invalid --output value must return an error (non-zero exit)")
	}
	if stdout != "" {
		t.Fatalf("invalid --output must not write stdout: %q", stdout)
	}
	if !strings.Contains(err.Error(), "output") {
		t.Fatalf("error should mention --output: %v", err)
	}
}

func TestKfAuthStatusOutputFlagWiring(t *testing.T) {
	if f := authStatusCmd.Flags().Lookup("output"); f == nil {
		t.Fatal("authStatusCmd missing --output")
	} else if f.DefValue != "table" {
		t.Fatalf("authStatusCmd --output default = %q, want table", f.DefValue)
	}
}

func TestKfAuthStatusDefaultTextUnchanged(t *testing.T) {
	const token = "mul_text_status_sentinel_1234567890"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"name": "Text User", "email": "text@example.test"})
	}))
	defer srv.Close()
	kfSaveStatusConfig(t, srv.URL, token, "")

	stdout, stderr, err := kfCaptureAuthStatus(t, kfAuthStatusJSONCmd("table"))
	if err != nil {
		t.Fatalf("text status: %v", err)
	}
	if stdout != "" {
		t.Fatalf("text mode must keep writing to stderr, stdout=%q", stdout)
	}
	for _, want := range []string{"Server:", "Text User (text@example.test)", "Token:"} {
		if !strings.Contains(stderr, want) {
			t.Fatalf("text output missing %q:\n%s", want, stderr)
		}
	}
}
