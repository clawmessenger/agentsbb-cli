package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/xuangene/xuangene/server/internal/cli"
)

func TestKfDefaultWorkspaceName(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"Ada", "Ada 的空间"},
		{"  Ada  ", "Ada 的空间"},
		{"", "我的空间"},
		{"   ", "我的空间"},
	} {
		if got := kfDefaultWorkspaceName(tc.in); got != tc.want {
			t.Fatalf("kfDefaultWorkspaceName(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestKfDefaultWorkspaceSlug(t *testing.T) {
	slugPattern := regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*$`)
	for _, tc := range []struct{ in, want string }{
		{"3FA2B1C9-1111-4222-8333-444455556666", "u-3fa2b1c9"},
		{"3fa2b1c9-1111-4222-8333-444455556666", "u-3fa2b1c9"},
		{"abc", "u-abc"},
		{"", "u-user"},
		{"中文", "u-user"},
	} {
		got := kfDefaultWorkspaceSlug(tc.in)
		if got != tc.want {
			t.Fatalf("kfDefaultWorkspaceSlug(%q) = %q, want %q", tc.in, got, tc.want)
		}
		if !slugPattern.MatchString(got) {
			t.Fatalf("slug %q does not match server slug pattern", got)
		}
	}
}

func TestKfCreateDefaultWorkspace_CreatesWithRetryAfter409(t *testing.T) {
	var mu sync.Mutex
	var postSlugs []string
	var postNames []string
	postCount := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/me":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "3FA2B1C9-1111-4222-8333-444455556666", "name": "Ada",
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/workspaces":
			_ = json.NewEncoder(w).Encode([]map[string]any{})
		case r.Method == http.MethodPost && r.URL.Path == "/api/workspaces":
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			postCount++
			postSlugs = append(postSlugs, body["slug"])
			postNames = append(postNames, body["name"])
			mu.Unlock()
			if postCount == 1 {
				http.Error(w, `{"error":"workspace slug already exists"}`, http.StatusConflict)
				return
			}
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "ws-new", "name": body["name"], "slug": body["slug"],
			})
		default:
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
	}))
	defer srv.Close()

	client := cli.NewAPIClient(srv.URL, "", "mul_test")
	ws, reused, err := kfCreateDefaultWorkspace(context.Background(), client)
	if err != nil {
		t.Fatalf("create default workspace: %v", err)
	}
	if reused || ws.ID != "ws-new" || ws.Name != "Ada 的空间" {
		t.Fatalf("workspace = %+v reused=%v", ws, reused)
	}
	if postCount != 2 {
		t.Fatalf("post count = %d, want 2 (base + one retry)", postCount)
	}
	if len(postNames) != 2 || postNames[0] != "Ada 的空间" || postNames[1] != "Ada 的空间" {
		t.Fatalf("post names = %v", postNames)
	}
	if postSlugs[0] != "u-3fa2b1c9" {
		t.Fatalf("first slug = %q, want u-3fa2b1c9", postSlugs[0])
	}
	if !regexp.MustCompile(`^u-3fa2b1c9-[0-9a-f]{4}$`).MatchString(postSlugs[1]) {
		t.Fatalf("retry slug = %q, want u-3fa2b1c9-<4hex>", postSlugs[1])
	}
}

func TestKfCreateDefaultWorkspace_409RecheckFindsExistingWorkspace(t *testing.T) {
	postCount := 0
	listCount := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/me":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "3fa2b1c9-1111-4222-8333-444455556666", "name": "Ada"})
		case r.Method == http.MethodGet && r.URL.Path == "/api/workspaces":
			listCount++
			_ = json.NewEncoder(w).Encode([]map[string]any{{"id": "ws-other", "name": "Ada 的空间"}})
		case r.Method == http.MethodPost && r.URL.Path == "/api/workspaces":
			postCount++
			http.Error(w, `{"error":"workspace slug already exists"}`, http.StatusConflict)
		default:
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
	}))
	defer srv.Close()

	client := cli.NewAPIClient(srv.URL, "", "mul_test")
	ws, reused, err := kfCreateDefaultWorkspace(context.Background(), client)
	if err != nil {
		t.Fatalf("create default workspace: %v", err)
	}
	if !reused || ws.ID != "ws-other" {
		t.Fatalf("workspace = %+v reused=%v, want existing ws-other reused", ws, reused)
	}
	if postCount != 1 || listCount != 1 {
		t.Fatalf("post count=%d list count=%d, want one post then one recheck list", postCount, listCount)
	}
}

func TestKfCreateDefaultWorkspace_MeFailureDoesNotCreate(t *testing.T) {
	postCount := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/me":
			http.Error(w, "me unavailable", http.StatusInternalServerError)
		case r.Method == http.MethodPost && r.URL.Path == "/api/workspaces":
			postCount++
			w.WriteHeader(http.StatusCreated)
		default:
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
	}))
	defer srv.Close()

	client := cli.NewAPIClient(srv.URL, "", "mul_test")
	if _, _, err := kfCreateDefaultWorkspace(context.Background(), client); err == nil {
		t.Fatal("/api/me failure must not create a workspace with fallback identity")
	}
	if postCount != 0 {
		t.Fatalf("post count = %d, want 0 when /api/me fails", postCount)
	}
}

func TestKfCreateDefaultWorkspace_403Disabled(t *testing.T) {
	postCount := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/me":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "3fa2b1c9-1111-4222-8333-444455556666", "name": "Ada"})
		case r.Method == http.MethodPost && r.URL.Path == "/api/workspaces":
			postCount++
			http.Error(w, `{"error":"workspace creation is disabled for this instance"}`, http.StatusForbidden)
		default:
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
	}))
	defer srv.Close()

	client := cli.NewAPIClient(srv.URL, "", "mul_test")
	_, _, err := kfCreateDefaultWorkspace(context.Background(), client)
	if err == nil {
		t.Fatal("403 must return an error")
	}
	if postCount != 1 {
		t.Fatalf("403 must not retry: post count=%d", postCount)
	}
	if msg := kfDefaultWorkspaceErrorMessage(err); !strings.Contains(msg, "disabled") {
		t.Fatalf("403 message = %q, want workspace creation disabled explanation", msg)
	}
}

func TestKfCreateDefaultWorkspace_Persistent409StopsAfterThreeRetries(t *testing.T) {
	postCount := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/me":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "3fa2b1c9-1111-4222-8333-444455556666", "name": "Ada"})
		case r.Method == http.MethodGet && r.URL.Path == "/api/workspaces":
			_ = json.NewEncoder(w).Encode([]map[string]any{})
		case r.Method == http.MethodPost && r.URL.Path == "/api/workspaces":
			postCount++
			http.Error(w, `{"error":"workspace slug already exists"}`, http.StatusConflict)
		default:
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
	}))
	defer srv.Close()

	client := cli.NewAPIClient(srv.URL, "", "mul_test")
	_, _, err := kfCreateDefaultWorkspace(context.Background(), client)
	if err == nil {
		t.Fatal("persistent 409 must fail after retry budget")
	}
	if postCount != 4 {
		t.Fatalf("post count = %d, want 1 base + 3 retries", postCount)
	}
}

func TestKfCreateDefaultWorkspace_EmptyNameFallsBack(t *testing.T) {
	var gotName string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/me":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "3fa2b1c9-1111-4222-8333-444455556666", "name": "   "})
		case r.Method == http.MethodPost && r.URL.Path == "/api/workspaces":
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			gotName = body["name"]
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "ws-empty-name", "name": body["name"]})
		default:
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
	}))
	defer srv.Close()

	client := cli.NewAPIClient(srv.URL, "", "mul_test")
	ws, reused, err := kfCreateDefaultWorkspace(context.Background(), client)
	if err != nil || reused || ws.ID != "ws-empty-name" {
		t.Fatalf("create = %+v reused=%v err=%v", ws, reused, err)
	}
	if gotName != "我的空间" {
		t.Fatalf("name = %q, want 我的空间", gotName)
	}
}

func newKfAutoWorkspaceLoginCmd(t *testing.T, profile, token string) *cobra.Command {
	t.Helper()
	cmd := newLoginTestCmd()
	if err := cmd.Flags().Set("token", token); err != nil {
		t.Fatalf("set token: %v", err)
	}
	if err := cmd.Flags().Set("profile", profile); err != nil {
		t.Fatalf("set profile: %v", err)
	}
	return cmd
}

func TestRunLoginTokenAutoCreatesDefaultWorkspace(t *testing.T) {
	setTestHome(t)
	t.Setenv("XUANGENE_SERVER_URL", "")
	t.Setenv("XUANGENE_APP_URL", "")
	t.Setenv("FRONTEND_ORIGIN", "")
	t.Setenv("XUANGENE_TOKEN", "")
	t.Setenv("XUANGENE_WORKSPACE_ID", "")

	const userID = "3FA2B1C9-1111-4222-8333-444455556666"
	var createdSlug, createdName string
	postCount := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/me":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": userID, "name": "Ada", "email": "ada@example.test",
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/workspaces":
			_ = json.NewEncoder(w).Encode([]map[string]any{})
		case r.Method == http.MethodPost && r.URL.Path == "/api/workspaces":
			postCount++
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			createdSlug, createdName = body["slug"], body["name"]
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "ws-auto", "name": body["name"], "slug": body["slug"],
			})
		default:
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
	}))
	defer srv.Close()
	if err := cli.SaveCLIConfigForProfile(cli.CLIConfig{ServerURL: srv.URL, AppURL: "https://app.example.test"}, "kfauto"); err != nil {
		t.Fatalf("seed config: %v", err)
	}

	cmd := newKfAutoWorkspaceLoginCmd(t, "kfauto", "mul_token_autocreate")
	_, stderr, err := kfCaptureLogin(t, func() error { return runLogin(cmd, nil) })
	if err != nil {
		t.Fatalf("runLogin: %v", err)
	}
	if postCount != 1 || createdSlug != "u-3fa2b1c9" || createdName != "Ada 的空间" {
		t.Fatalf("create workspace post=%d slug=%q name=%q", postCount, createdSlug, createdName)
	}
	cfg, loadErr := cli.LoadCLIConfigForProfile("kfauto")
	if loadErr != nil {
		t.Fatalf("load config: %v", loadErr)
	}
	if cfg.WorkspaceID != "ws-auto" {
		t.Fatalf("workspace_id = %q, want ws-auto", cfg.WorkspaceID)
	}
	if !strings.Contains(stderr, "Created default workspace: Ada 的空间 (ws-auto)") {
		t.Fatalf("stderr missing created workspace line: %q", stderr)
	}
	for _, forbidden := range []string{"Opening browser", "workspaces/new", "No workspaces found", "Waiting for workspace creation"} {
		if strings.Contains(stderr, forbidden) {
			t.Fatalf("auto-create stderr contains %q:\n%s", forbidden, stderr)
		}
	}
}

func TestRunLoginAutoCreateDisabledStillSucceedsNoWait(t *testing.T) {
	setTestHome(t)
	t.Setenv("XUANGENE_SERVER_URL", "")
	t.Setenv("XUANGENE_APP_URL", "")
	t.Setenv("FRONTEND_ORIGIN", "")
	t.Setenv("XUANGENE_TOKEN", "")
	t.Setenv("XUANGENE_WORKSPACE_ID", "")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/me":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "3fa2b1c9-1111-4222-8333-444455556666", "name": "Ada", "email": "ada@example.test",
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/workspaces":
			_ = json.NewEncoder(w).Encode([]map[string]any{})
		case r.Method == http.MethodPost && r.URL.Path == "/api/workspaces":
			http.Error(w, `{"error":"workspace creation is disabled for this instance"}`, http.StatusForbidden)
		default:
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
	}))
	defer srv.Close()
	if err := cli.SaveCLIConfigForProfile(cli.CLIConfig{ServerURL: srv.URL}, "kfauto2"); err != nil {
		t.Fatalf("seed config: %v", err)
	}

	cmd := newKfAutoWorkspaceLoginCmd(t, "kfauto2", "mul_token_disabled")
	start := time.Now()
	_, stderr, err := kfCaptureLogin(t, func() error { return runLogin(cmd, nil) })
	if err != nil {
		t.Fatalf("login must still succeed when workspace creation is disabled: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("disabled auto-create waited %v; must not poll for 5 minutes", elapsed)
	}
	if !strings.Contains(strings.ToLower(stderr), "disabled") {
		t.Fatalf("stderr missing clear disabled explanation: %q", stderr)
	}
	for _, forbidden := range []string{"Opening browser", "workspaces/new", "No workspaces found", "Waiting for workspace creation"} {
		if strings.Contains(stderr, forbidden) {
			t.Fatalf("disabled auto-create stderr contains %q:\n%s", forbidden, stderr)
		}
	}
	cfg, loadErr := cli.LoadCLIConfigForProfile("kfauto2")
	if loadErr != nil {
		t.Fatalf("load config: %v", loadErr)
	}
	if cfg.Token != "mul_token_disabled" {
		t.Fatalf("login token not saved: %q", cfg.Token)
	}
}
