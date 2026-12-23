package main

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/xuangene/xuangene/server/internal/cli"
)

const (
	kfTestHandoffCode = "kf-test-handoff-code-0123456789abcdef0123456789"
	kfTestHandoffJWT  = "handoff-jwt-sentinel"
	kfTestHandoffPAT  = "mul_handoff_pat_sentinel_1234567890"
)

type kfHandoffRecorder struct {
	exchangeCalls   int
	tokenCalls      int
	meCalls         int
	workspaceCalls  int
	exchangeCode    string
	envDuringReq    string
	tokenAuth       string
	tokenName       string
	tokenExpires    int
	meAuth          string
	exchangeStatus  int
	exchangeError   string
	tokensStatus    int
	meStatus        int
	workspaceStatus int
	workspaceEmpty  bool
	createCalls     int
	createName      string
	createSlug      string
}

func newKfHandoffServer(t *testing.T, rec *kfHandoffRecorder) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/auth/unihub/seamless/exchange":
			rec.exchangeCalls++
			rec.envDuringReq = os.Getenv("XUANGENE_UNIHUB_HANDOFF")
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			rec.exchangeCode = body["handoffCode"]
			status := rec.exchangeStatus
			if status == 0 {
				status = http.StatusOK
			}
			if status != http.StatusOK {
				w.WriteHeader(status)
				errorCode := rec.exchangeError
				if errorCode == "" {
					errorCode = "handoff_step_failed"
				}
				_ = json.NewEncoder(w).Encode(map[string]string{"error": errorCode})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"token": kfTestHandoffJWT,
				"user":  map[string]any{"id": "user-a", "name": "Ada", "email": "ada@example.test"},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/tokens":
			rec.tokenCalls++
			rec.tokenAuth = r.Header.Get("Authorization")
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			rec.tokenName, _ = body["name"].(string)
			if v, ok := body["expires_in_days"].(float64); ok {
				rec.tokenExpires = int(v)
			}
			status := rec.tokensStatus
			if status == 0 {
				status = http.StatusCreated
			}
			if status >= 400 {
				w.WriteHeader(status)
				_, _ = w.Write([]byte(`{"error":"token_step_failed"}`))
				return
			}
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"token": kfTestHandoffPAT})
		case r.Method == http.MethodGet && r.URL.Path == "/api/me":
			rec.meCalls++
			rec.meAuth = r.Header.Get("Authorization")
			status := rec.meStatus
			if status == 0 {
				status = http.StatusOK
			}
			if status >= 400 {
				w.WriteHeader(status)
				_, _ = w.Write([]byte(`{"error":"me_step_failed"}`))
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "3FA2B1C9-1111-4222-8333-444455556666", "name": "Ada", "email": "ada@example.test"})
		case r.Method == http.MethodGet && r.URL.Path == "/api/workspaces":
			rec.workspaceCalls++
			status := rec.workspaceStatus
			if status == 0 {
				status = http.StatusOK
			}
			if status >= 400 {
				w.WriteHeader(status)
				_, _ = w.Write([]byte(`{"error":"workspace_step_failed"}`))
				return
			}
			if rec.workspaceEmpty {
				_ = json.NewEncoder(w).Encode([]map[string]any{})
				return
			}
			_ = json.NewEncoder(w).Encode([]map[string]any{{"id": "ws-1", "name": "Alpha"}})
		case r.Method == http.MethodPost && r.URL.Path == "/api/workspaces":
			rec.createCalls++
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			rec.createName, rec.createSlug = body["name"], body["slug"]
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "ws-created", "name": body["name"], "slug": body["slug"]})
		default:
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
	}))
}

func newHandoffTestCmd() *cobra.Command {
	cmd := testCmd()
	cmd.Flags().String("token", "", "")
	cmd.Flags().Bool("unihub-handoff", false, "")
	cmd.Flags().String("server-url", "", "")
	return cmd
}

func kfSeedExistingConfig(t *testing.T, serverURL string) {
	t.Helper()
	setTestHome(t)
	if err := cli.SaveCLIConfigForProfile(cli.CLIConfig{
		ServerURL:      serverURL,
		AppURL:         "https://app.example.test",
		Token:          "mul_old_token_sentinel",
		WorkspaceID:    "ws-old-b",
		DeviceName:     "host-profile",
		WorkspacesRoot: "/tmp/kf-workspaces-root",
	}, ""); err != nil {
		t.Fatalf("seed config: %v", err)
	}
}

func kfSetHandoffFlag(t *testing.T, cmd *cobra.Command) {
	t.Helper()
	if err := cmd.Flags().Set("unihub-handoff", "true"); err != nil {
		t.Fatalf("set handoff flag: %v", err)
	}
}

func kfCaptureLogin(t *testing.T, fn func() error) (stdout, stderr string, err error) {
	t.Helper()
	stderrCap := captureStderr(t)
	out, runErr := captureStdout(t, fn)
	stderrCap.restore()
	return out, stderrCap.read(), runErr
}

func kfAssertNoSecrets(t *testing.T, out string, extras ...string) {
	t.Helper()
	for _, secret := range append([]string{kfTestHandoffCode, kfTestHandoffJWT, kfTestHandoffPAT}, extras...) {
		if secret != "" && strings.Contains(out, secret) {
			t.Fatalf("output leaked secret %q:\n%s", secret, out)
		}
	}
}

func TestKfUnihubHandoffLogin_Success(t *testing.T) {
	t.Setenv("XUANGENE_SERVER_URL", "")
	t.Setenv("XUANGENE_TOKEN", "")
	t.Setenv("XUANGENE_WORKSPACE_ID", "")
	t.Setenv("XUANGENE_UNIHUB_HANDOFF", kfTestHandoffCode)
	var rec kfHandoffRecorder
	srv := newKfHandoffServer(t, &rec)
	defer srv.Close()
	kfSeedExistingConfig(t, srv.URL)

	cmd := newHandoffTestCmd()
	cmd.Flags().Set("unihub-handoff", "true")
	stdout, stderr, err := kfCaptureLogin(t, func() error { return runKfUnihubHandoffLogin(cmd) })
	if err != nil {
		t.Fatalf("handoff login: %v", err)
	}
	if got := os.Getenv("XUANGENE_UNIHUB_HANDOFF"); got != "" {
		t.Fatalf("env XUANGENE_UNIHUB_HANDOFF not unset after login: %q", got)
	}
	if rec.envDuringReq != "" {
		t.Fatalf("env still set during network request: %q", rec.envDuringReq)
	}
	if rec.exchangeCalls != 1 || rec.exchangeCode != kfTestHandoffCode {
		t.Fatalf("exchange calls=%d code=%q", rec.exchangeCalls, rec.exchangeCode)
	}
	if rec.tokenCalls != 1 || rec.tokenAuth != "Bearer "+kfTestHandoffJWT {
		t.Fatalf("tokens calls=%d auth=%q", rec.tokenCalls, rec.tokenAuth)
	}
	if !strings.HasPrefix(rec.tokenName, "CLI (") || rec.tokenExpires != 90 {
		t.Fatalf("PAT name=%q expires=%d, want CLI (<host>) / 90 days", rec.tokenName, rec.tokenExpires)
	}
	if rec.meCalls != 1 || rec.meAuth != "Bearer "+kfTestHandoffPAT {
		t.Fatalf("me calls=%d auth=%q, want verified with new PAT", rec.meCalls, rec.meAuth)
	}

	cfg, err := cli.LoadCLIConfigForProfile("")
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	if cfg.Token != kfTestHandoffPAT || cfg.ServerURL != srv.URL || cfg.WorkspaceID != "" {
		t.Fatalf("config token=%q server=%q workspace=%q", cfg.Token, cfg.ServerURL, cfg.WorkspaceID)
	}
	if cfg.AppURL != "https://app.example.test" || cfg.DeviceName != "host-profile" || cfg.WorkspacesRoot != "/tmp/kf-workspaces-root" {
		t.Fatalf("config local prefs/AppURL not preserved: %#v", cfg)
	}

	if !strings.Contains(stderr, "Authenticated as Ada (ada@example.test)") {
		t.Fatalf("stderr missing Authenticated line: %q", stderr)
	}
	for _, forbidden := range []string{"Opening browser", "cli_callback", "/login?", "No workspaces found"} {
		if strings.Contains(stderr, forbidden) || strings.Contains(stdout, forbidden) {
			t.Fatalf("handoff output contains %q: stdout=%q stderr=%q", forbidden, stdout, stderr)
		}
	}
	if stdout != "" {
		t.Fatalf("handoff login should write nothing to stdout: %q", stdout)
	}
	kfAssertNoSecrets(t, stdout+stderr)
}

func TestRunAuthLoginHandoffBranch(t *testing.T) {
	t.Setenv("XUANGENE_SERVER_URL", "")
	t.Setenv("XUANGENE_TOKEN", "")
	t.Setenv("XUANGENE_UNIHUB_HANDOFF", kfTestHandoffCode)
	var rec kfHandoffRecorder
	srv := newKfHandoffServer(t, &rec)
	defer srv.Close()
	kfSeedExistingConfig(t, srv.URL)

	cmd := newHandoffTestCmd()
	kfSetHandoffFlag(t, cmd)
	_, _, err := kfCaptureLogin(t, func() error { return runAuthLogin(cmd, nil) })
	if err != nil {
		t.Fatalf("runAuthLogin via handoff: %v", err)
	}
	if rec.exchangeCalls != 1 || rec.meCalls != 1 {
		t.Fatalf("expected exchange+me calls, got exchange=%d me=%d", rec.exchangeCalls, rec.meCalls)
	}
	if got := os.Getenv("XUANGENE_UNIHUB_HANDOFF"); got != "" {
		t.Fatalf("env not unset: %q", got)
	}
}

func TestKfUnihubHandoffLogin_MissingEnvFailsWithoutBrowser(t *testing.T) {
	t.Setenv("XUANGENE_SERVER_URL", "")
	t.Setenv("XUANGENE_UNIHUB_HANDOFF", "")
	var rec kfHandoffRecorder
	srv := newKfHandoffServer(t, &rec)
	defer srv.Close()
	kfSeedExistingConfig(t, srv.URL)

	cmd := newHandoffTestCmd()
	kfSetHandoffFlag(t, cmd)
	stdout, stderr, err := kfCaptureLogin(t, func() error { return runAuthLogin(cmd, nil) })
	if err == nil {
		t.Fatal("missing handoff env must fail")
	}
	if rec.exchangeCalls != 0 {
		t.Fatalf("missing env must not hit exchange: calls=%d", rec.exchangeCalls)
	}
	if !strings.Contains(err.Error(), "XUANGENE_UNIHUB_HANDOFF") {
		t.Fatalf("error should mention env name: %v", err)
	}
	for _, forbidden := range []string{"Opening browser", "cli_callback", "/login?"} {
		if strings.Contains(stdout+stderr, forbidden) || strings.Contains(err.Error(), forbidden) {
			t.Fatalf("missing env must not fall back to browser, saw %q", forbidden)
		}
	}
}

func TestRunAuthLoginBareHandoffEnvWithoutFlagIgnored(t *testing.T) {
	t.Setenv("XUANGENE_SERVER_URL", "")
	t.Setenv("XUANGENE_UNIHUB_HANDOFF", kfTestHandoffCode)
	var rec kfHandoffRecorder
	srv := newKfHandoffServer(t, &rec)
	defer srv.Close()
	kfSeedExistingConfig(t, srv.URL)

	cmd := newHandoffTestCmd()
	if err := cmd.Flags().Set("token", "mul_token_login_via_flag"); err != nil {
		t.Fatalf("set token: %v", err)
	}
	_, _, err := kfCaptureLogin(t, func() error { return runAuthLogin(cmd, nil) })
	if err != nil {
		t.Fatalf("token login with bare handoff env: %v", err)
	}
	if rec.exchangeCalls != 0 {
		t.Fatalf("bare env without --unihub-handoff must not trigger handoff: exchange calls=%d", rec.exchangeCalls)
	}
	if rec.meCalls != 1 || rec.meAuth != "Bearer mul_token_login_via_flag" {
		t.Fatalf("expected token login /api/me, got calls=%d auth=%q", rec.meCalls, rec.meAuth)
	}
	cfg, err := cli.LoadCLIConfigForProfile("")
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	if cfg.Token != "mul_token_login_via_flag" {
		t.Fatalf("config token = %q, want token login result", cfg.Token)
	}
}

func TestRunAuthLoginHandoffAndTokenMutuallyExclusive(t *testing.T) {
	t.Setenv("XUANGENE_SERVER_URL", "")
	t.Setenv("XUANGENE_UNIHUB_HANDOFF", kfTestHandoffCode)
	var rec kfHandoffRecorder
	srv := newKfHandoffServer(t, &rec)
	defer srv.Close()
	kfSeedExistingConfig(t, srv.URL)

	cmd := newHandoffTestCmd()
	kfSetHandoffFlag(t, cmd)
	if err := cmd.Flags().Set("token", "mul_token_both"); err != nil {
		t.Fatalf("set token: %v", err)
	}
	_, _, err := kfCaptureLogin(t, func() error { return runAuthLogin(cmd, nil) })
	if err == nil {
		t.Fatal("--token with --unihub-handoff must fail")
	}
	if !strings.Contains(err.Error(), "--token") || !strings.Contains(err.Error(), "--unihub-handoff") {
		t.Fatalf("error should name both flags: %v", err)
	}
	if rec.exchangeCalls != 0 || rec.tokenCalls != 0 {
		t.Fatalf("mutual exclusion must not hit network: exchange=%d tokens=%d", rec.exchangeCalls, rec.tokenCalls)
	}
}

func TestKfUnihubHandoffLogin_ErrorMapping(t *testing.T) {
	for _, tc := range []struct {
		name      string
		setStatus func(*kfHandoffRecorder)
		wantParts []string
	}{
		{
			name:      "exchange 401 expired or used",
			setStatus: func(r *kfHandoffRecorder) { r.exchangeStatus = http.StatusUnauthorized },
			wantParts: []string{"expired", "new handoff code"},
		},
		{
			name:      "exchange 404 disabled",
			setStatus: func(r *kfHandoffRecorder) { r.exchangeStatus = http.StatusNotFound },
			wantParts: []string{"not enabled"},
		},
		{
			name: "exchange 403 account disabled",
			setStatus: func(r *kfHandoffRecorder) {
				r.exchangeStatus = http.StatusForbidden
				r.exchangeError = "account_disabled"
			},
			wantParts: []string{"disabled", "administrator"},
		},
		{
			name: "exchange 403 signup not allowed",
			setStatus: func(r *kfHandoffRecorder) {
				r.exchangeStatus = http.StatusForbidden
				r.exchangeError = "signup_not_allowed"
			},
			wantParts: []string{"not allowed", "administrator"},
		},
		{
			name: "exchange 403 rejected",
			setStatus: func(r *kfHandoffRecorder) {
				r.exchangeStatus = http.StatusForbidden
				r.exchangeError = "handoff_step_failed"
			},
			wantParts: []string{"rejected", "administrator"},
		},
		{
			name:      "exchange 429 rate limited",
			setStatus: func(r *kfHandoffRecorder) { r.exchangeStatus = http.StatusTooManyRequests },
			wantParts: []string{"too many requests"},
		},
		{
			name:      "tokens 500 asks for new code",
			setStatus: func(r *kfHandoffRecorder) { r.tokensStatus = http.StatusInternalServerError },
			wantParts: []string{"new handoff code"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("XUANGENE_SERVER_URL", "")
			t.Setenv("XUANGENE_UNIHUB_HANDOFF", kfTestHandoffCode)
			var rec kfHandoffRecorder
			tc.setStatus(&rec)
			srv := newKfHandoffServer(t, &rec)
			defer srv.Close()
			kfSeedExistingConfig(t, srv.URL)

			cmd := newHandoffTestCmd()
			if err := cmd.Flags().Set("unihub-handoff", "true"); err != nil {
				t.Fatalf("set flag: %v", err)
			}
			stdout, stderr, err := kfCaptureLogin(t, func() error { return runKfUnihubHandoffLogin(cmd) })
			if err == nil {
				t.Fatalf("expected error for %s", tc.name)
			}
			lower := strings.ToLower(err.Error())
			for _, want := range tc.wantParts {
				if !strings.Contains(lower, want) {
					t.Fatalf("error = %q, want part %q", err.Error(), want)
				}
			}
			if got := os.Getenv("XUANGENE_UNIHUB_HANDOFF"); got != "" {
				t.Fatalf("env not unset on failure: %q", got)
			}
			kfAssertNoSecrets(t, err.Error()+stdout+stderr)
			formatted := cli.FormatError(err, true)
			kfAssertNoSecrets(t, formatted)
			if strings.Contains(formatted, "handoffCode") {
				t.Fatalf("--debug error must not expose request body/code: %s", formatted)
			}
			cfg, loadErr := cli.LoadCLIConfigForProfile("")
			if loadErr != nil {
				t.Fatalf("load config: %v", loadErr)
			}
			if cfg.Token != "mul_old_token_sentinel" || cfg.WorkspaceID != "ws-old-b" {
				t.Fatalf("failed handoff must not persist partial credentials: %#v", cfg)
			}
		})
	}
}

func TestKfUnihubHandoffLogin_MeVerificationFailureDoesNotSavePAT(t *testing.T) {
	t.Setenv("XUANGENE_SERVER_URL", "")
	t.Setenv("XUANGENE_UNIHUB_HANDOFF", kfTestHandoffCode)
	var rec kfHandoffRecorder
	rec.meStatus = http.StatusUnauthorized
	srv := newKfHandoffServer(t, &rec)
	defer srv.Close()
	kfSeedExistingConfig(t, srv.URL)

	cmd := newHandoffTestCmd()
	if err := cmd.Flags().Set("unihub-handoff", "true"); err != nil {
		t.Fatalf("set flag: %v", err)
	}
	stdout, stderr, err := kfCaptureLogin(t, func() error { return runKfUnihubHandoffLogin(cmd) })
	if err == nil {
		t.Fatal("PAT verification failure must fail login")
	}
	kfAssertNoSecrets(t, err.Error()+stdout+stderr)
	cfg, loadErr := cli.LoadCLIConfigForProfile("")
	if loadErr != nil {
		t.Fatalf("load config: %v", loadErr)
	}
	if cfg.Token != "mul_old_token_sentinel" {
		t.Fatalf("failed PAT verification saved token %q", cfg.Token)
	}
}

func TestRunLoginHandoffWorkspacesNonEmpty(t *testing.T) {
	t.Setenv("XUANGENE_SERVER_URL", "")
	t.Setenv("XUANGENE_UNIHUB_HANDOFF", kfTestHandoffCode)
	var rec kfHandoffRecorder
	srv := newKfHandoffServer(t, &rec)
	defer srv.Close()
	kfSeedExistingConfig(t, srv.URL)

	cmd := newHandoffTestCmd()
	if err := cmd.Flags().Set("unihub-handoff", "true"); err != nil {
		t.Fatalf("set flag: %v", err)
	}
	_, stderr, err := kfCaptureLogin(t, func() error { return runLogin(cmd, nil) })
	if err != nil {
		t.Fatalf("runLogin handoff: %v", err)
	}
	if rec.workspaceCalls != 1 {
		t.Fatalf("workspace list calls=%d, want 1", rec.workspaceCalls)
	}
	if !strings.Contains(stderr, "Found 1 workspace(s):") {
		t.Fatalf("stderr missing workspace summary: %q", stderr)
	}
	cfg, loadErr := cli.LoadCLIConfigForProfile("")
	if loadErr != nil {
		t.Fatalf("load config: %v", loadErr)
	}
	if cfg.WorkspaceID != "ws-1" || cfg.Token != kfTestHandoffPAT {
		t.Fatalf("config workspace=%q token=%q", cfg.WorkspaceID, cfg.Token)
	}
}

func TestKfSetupHandoffFlagWiring(t *testing.T) {
	if f := loginCmd.Flags().Lookup("unihub-handoff"); f == nil {
		t.Fatal("loginCmd missing --unihub-handoff")
	}
	if f := setupCmd.PersistentFlags().Lookup("unihub-handoff"); f == nil {
		t.Fatal("setupCmd missing persistent --unihub-handoff (children must inherit)")
	}
}

func TestKfConfirmOverwriteForSetup_HandoffSkipsStdin(t *testing.T) {
	setTestHome(t)
	if err := cli.SaveCLIConfigForProfile(cli.CLIConfig{
		ServerURL: "https://api.old.example",
		AppURL:    "https://old.example",
	}, ""); err != nil {
		t.Fatalf("seed config: %v", err)
	}
	cmd := newHandoffTestCmd()
	if err := cmd.Flags().Set("unihub-handoff", "true"); err != nil {
		t.Fatalf("set flag: %v", err)
	}
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	origStdin := os.Stdin
	os.Stdin = r
	defer func() {
		os.Stdin = origStdin
		_ = r.Close()
		_ = w.Close()
	}()

	type result struct {
		ok  bool
		err error
	}
	done := make(chan result, 1)
	go func() {
		ok, err := kfConfirmOverwriteForSetup(cmd, "", "https://api.new.example", "https://new.example")
		done <- result{ok: ok, err: err}
	}()
	select {
	case got := <-done:
		if got.err != nil || !got.ok {
			t.Fatalf("handoff confirm = (%v, %v), want (true, nil)", got.ok, got.err)
		}
	case <-time.After(time.Second):
		t.Fatal("handoff setup blocked reading stdin for overwrite confirmation")
	}
}

func TestRunSetupSelfHostHandoffRemoteMissingAppURLFailsWithoutStdin(t *testing.T) {
	setTestHome(t)
	t.Setenv("XUANGENE_SERVER_URL", "")
	t.Setenv("XUANGENE_APP_URL", "")
	t.Setenv("XUANGENE_UNIHUB_HANDOFF", kfTestHandoffCode)

	cmd := &cobra.Command{Use: "setup-self-host"}
	cmd.Flags().String("profile", "", "")
	cmd.Flags().String("server-url", "", "")
	cmd.Flags().String("app-url", "", "")
	cmd.Flags().Int("port", 8080, "")
	cmd.Flags().Int("frontend-port", 3000, "")
	cmd.Flags().String("callback-host", "", "")
	cmd.Flags().Bool("unihub-handoff", false, "")
	cmd.Flags().Set("unihub-handoff", "true")
	cmd.Flags().Set("server-url", "https://remote.example.test")

	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	origStdin := os.Stdin
	os.Stdin = r
	defer func() {
		os.Stdin = origStdin
		_ = r.Close()
		_ = w.Close()
	}()

	done := make(chan error, 1)
	go func() { done <- runSetupSelfHost(cmd, nil) }()
	select {
	case runErr := <-done:
		if runErr == nil || !strings.Contains(runErr.Error(), "--app-url is required") {
			t.Fatalf("runSetupSelfHost error = %v, want --app-url required", runErr)
		}
	case <-time.After(time.Second):
		t.Fatal("handoff setup self-host blocked reading stdin for --app-url prompt")
	}
	if got := os.Getenv("XUANGENE_UNIHUB_HANDOFF"); got != "" {
		t.Fatalf("handoff env not unset before early setup error: %q", got)
	}
}

func TestRunSetupSelfHostHandoffUnreachableFailsAndUnsetsEnv(t *testing.T) {
	setTestHome(t)
	t.Setenv("XUANGENE_SERVER_URL", "")
	t.Setenv("XUANGENE_APP_URL", "")
	t.Setenv("XUANGENE_UNIHUB_HANDOFF", kfTestHandoffCode)

	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	srvURL := srv.URL
	srv.Close()

	cmd := &cobra.Command{Use: "setup-self-host"}
	cmd.Flags().String("profile", "", "")
	cmd.Flags().String("server-url", "", "")
	cmd.Flags().String("app-url", "", "")
	cmd.Flags().Int("port", 8080, "")
	cmd.Flags().Int("frontend-port", 3000, "")
	cmd.Flags().String("callback-host", "", "")
	cmd.Flags().Bool("unihub-handoff", false, "")
	_ = cmd.Flags().Set("unihub-handoff", "true")
	_ = cmd.Flags().Set("server-url", srvURL)
	_ = cmd.Flags().Set("app-url", "https://app.example.test")

	var runErr error
	_, _, runErr = kfCaptureLogin(t, func() error { return runSetupSelfHost(cmd, nil) })
	if runErr == nil {
		t.Fatal("handoff setup against an unreachable server must fail non-zero")
	}
	if got := os.Getenv("XUANGENE_UNIHUB_HANDOFF"); got != "" {
		t.Fatalf("handoff env not unset before probe: %q", got)
	}
}

func TestRunSetupSelfHostHandoffMissingEnvFails(t *testing.T) {
	setTestHome(t)
	t.Setenv("XUANGENE_SERVER_URL", "")
	t.Setenv("XUANGENE_APP_URL", "")
	t.Setenv("XUANGENE_UNIHUB_HANDOFF", "")

	cmd := &cobra.Command{Use: "setup-self-host"}
	cmd.Flags().String("profile", "", "")
	cmd.Flags().String("server-url", "", "")
	cmd.Flags().String("app-url", "", "")
	cmd.Flags().Int("port", 8080, "")
	cmd.Flags().Int("frontend-port", 3000, "")
	cmd.Flags().String("callback-host", "", "")
	cmd.Flags().Bool("unihub-handoff", false, "")
	_ = cmd.Flags().Set("unihub-handoff", "true")
	_ = cmd.Flags().Set("server-url", "https://remote.example.test")
	_ = cmd.Flags().Set("app-url", "https://app.example.test")

	runErr := runSetupSelfHost(cmd, nil)
	if runErr == nil || !strings.Contains(runErr.Error(), "XUANGENE_UNIHUB_HANDOFF") {
		t.Fatalf("runSetupSelfHost error = %v, want missing env error", runErr)
	}
}

func TestKfUnihubHandoffLogin_UsesSetupPreconsumedCode(t *testing.T) {
	t.Setenv("XUANGENE_SERVER_URL", "")
	t.Setenv("XUANGENE_TOKEN", "")
	t.Setenv("XUANGENE_UNIHUB_HANDOFF", kfTestHandoffCode)
	var rec kfHandoffRecorder
	srv := newKfHandoffServer(t, &rec)
	defer srv.Close()
	kfSeedExistingConfig(t, srv.URL)

	cmd := newHandoffTestCmd()
	kfSetHandoffFlag(t, cmd)
	if err := kfPrepareSetupHandoffCode(cmd); err != nil {
		t.Fatalf("preconsume handoff code: %v", err)
	}
	if got := os.Getenv("XUANGENE_UNIHUB_HANDOFF"); got != "" {
		t.Fatalf("setup preconsume left env set: %q", got)
	}
	_, _, err := kfCaptureLogin(t, func() error { return runKfUnihubHandoffLogin(cmd) })
	if err != nil {
		t.Fatalf("login with preconsumed code: %v", err)
	}
	if rec.exchangeCalls != 1 || rec.exchangeCode != kfTestHandoffCode || rec.envDuringReq != "" {
		t.Fatalf("exchange calls=%d code=%q envDuringReq=%q", rec.exchangeCalls, rec.exchangeCode, rec.envDuringReq)
	}
}

func TestRunLoginHandoffAutoCreatesDefaultWorkspace(t *testing.T) {
	t.Setenv("XUANGENE_SERVER_URL", "")
	t.Setenv("XUANGENE_TOKEN", "")
	t.Setenv("XUANGENE_WORKSPACE_ID", "")
	t.Setenv("XUANGENE_APP_URL", "")
	t.Setenv("FRONTEND_ORIGIN", "")
	t.Setenv("XUANGENE_UNIHUB_HANDOFF", kfTestHandoffCode)
	var rec kfHandoffRecorder
	rec.workspaceEmpty = true
	srv := newKfHandoffServer(t, &rec)
	defer srv.Close()
	kfSeedExistingConfig(t, srv.URL)

	cmd := newHandoffTestCmd()
	kfSetHandoffFlag(t, cmd)
	stdout, stderr, err := kfCaptureLogin(t, func() error { return runLogin(cmd, nil) })
	if err != nil {
		t.Fatalf("handoff login with zero workspaces: %v", err)
	}
	if got := os.Getenv("XUANGENE_UNIHUB_HANDOFF"); got != "" {
		t.Fatalf("env XUANGENE_UNIHUB_HANDOFF not unset: %q", got)
	}
	if rec.exchangeCalls != 1 || rec.envDuringReq != "" {
		t.Fatalf("exchange calls=%d envDuringReq=%q", rec.exchangeCalls, rec.envDuringReq)
	}
	if rec.createCalls != 1 || rec.createName != "Ada 的空间" || rec.createSlug != "u-3fa2b1c9" {
		t.Fatalf("workspace create calls=%d name=%q slug=%q", rec.createCalls, rec.createName, rec.createSlug)
	}
	cfg, loadErr := cli.LoadCLIConfigForProfile("")
	if loadErr != nil {
		t.Fatalf("load config: %v", loadErr)
	}
	if cfg.WorkspaceID != "ws-created" || cfg.Token != kfTestHandoffPAT {
		t.Fatalf("config workspace=%q token=%q", cfg.WorkspaceID, cfg.Token)
	}
	if !strings.Contains(stderr, "Authenticated as Ada (ada@example.test)") || !strings.Contains(stderr, "Created default workspace: Ada 的空间 (ws-created)") {
		t.Fatalf("stderr missing auth/auto-create lines: %q", stderr)
	}
	for _, forbidden := range []string{"Opening browser", "cli_callback", "/login?", "No workspaces found", "workspaces/new"} {
		if strings.Contains(stdout+stderr, forbidden) {
			t.Fatalf("handoff auto-create output contains %q: stdout=%q stderr=%q", forbidden, stdout, stderr)
		}
	}
	kfAssertNoSecrets(t, stdout+stderr)
}

func TestRunSetupCloudHandoffSuccess(t *testing.T) {
	t.Setenv("XUANGENE_SERVER_URL", "")
	t.Setenv("XUANGENE_APP_URL", "")
	t.Setenv("XUANGENE_TOKEN", "")
	t.Setenv("XUANGENE_WORKSPACE_ID", "")
	t.Setenv("XUANGENE_UNIHUB_HANDOFF", kfTestHandoffCode)
	setTestHome(t)

	var rec kfHandoffRecorder
	srv := newKfHandoffServer(t, &rec)
	defer srv.Close()
	const appURL = "https://app.example.test"

	releaseSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/kf/cli/config" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{
			"server_url": srv.URL,
			"app_url":    appURL,
		})
	}))
	defer releaseSrv.Close()
	t.Setenv("XUANGENE_KF_RELEASE_API_BASE", releaseSrv.URL+"/api/kf/cli/releases")
	t.Setenv("XUANGENE_KF_CLOUD_CONFIG_BASE", releaseSrv.URL+"/api/kf/cli/releases")

	profile := fmt.Sprintf("kfcloud-%d", time.Now().UnixNano())
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", healthPortForProfile(profile)))
	if err != nil {
		t.Skipf("health port for profile %s unavailable: %v", profile, err)
	}
	healthSrv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			_, _ = w.Write([]byte(`{"status":"running","pid":0,"active_task_count":0}`))
			return
		}
		http.NotFound(w, r)
	})}
	go healthSrv.Serve(ln)
	defer healthSrv.Close()

	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	_ = w.Close()
	origStdin := os.Stdin
	os.Stdin = r
	defer func() {
		os.Stdin = origStdin
		_ = r.Close()
	}()

	cmd := &cobra.Command{Use: "setup-cloud"}
	cmd.Flags().String("profile", "", "")
	cmd.Flags().Bool("unihub-handoff", false, "")
	cmd.Flags().Bool("autostart", true, "")
	_ = cmd.Flags().Set("profile", profile)
	_ = cmd.Flags().Set("unihub-handoff", "true")

	stdout, stderr, err := kfCaptureLogin(t, func() error { return runSetupCloud(cmd, nil) })
	if err != nil {
		t.Fatalf("setup cloud handoff: %v", err)
	}
	if got := os.Getenv("XUANGENE_UNIHUB_HANDOFF"); got != "" {
		t.Fatalf("setup cloud handoff env not unset: %q", got)
	}
	if rec.exchangeCalls != 1 || rec.tokenCalls != 1 || rec.meCalls < 1 || rec.envDuringReq != "" {
		t.Fatalf("handoff calls exchange=%d tokens=%d me=%d envDuringReq=%q", rec.exchangeCalls, rec.tokenCalls, rec.meCalls, rec.envDuringReq)
	}
	cfg, loadErr := cli.LoadCLIConfigForProfile(profile)
	if loadErr != nil {
		t.Fatalf("load config: %v", loadErr)
	}
	if cfg.ServerURL != srv.URL || cfg.AppURL != appURL || cfg.Token != kfTestHandoffPAT || cfg.WorkspaceID != "ws-1" {
		t.Fatalf("config server=%q app=%q token=%q workspace=%q", cfg.ServerURL, cfg.AppURL, cfg.Token, cfg.WorkspaceID)
	}
	if !strings.Contains(stderr, "Authenticated as Ada (ada@example.test)") {
		t.Fatalf("setup cloud stderr missing Authenticated line: %q", stderr)
	}
	for _, forbidden := range []string{"Opening browser", "cli_callback", "/login?", "No workspaces found", "workspaces/new"} {
		if strings.Contains(stdout+stderr, forbidden) {
			t.Fatalf("setup cloud handoff output contains %q: stdout=%q stderr=%q", forbidden, stdout, stderr)
		}
	}
	kfAssertNoSecrets(t, stdout+stderr)
}
