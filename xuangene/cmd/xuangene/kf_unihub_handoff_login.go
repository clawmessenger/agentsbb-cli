package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/xuangene/xuangene/server/internal/cli"
)

const (
	kfUnihubHandoffEnv  = "XUANGENE_UNIHUB_HANDOFF"
	kfUnihubHandoffFlag = "unihub-handoff"
)

func kfUnihubHandoffFlagValue(cmd *cobra.Command) bool {
	if cmd == nil {
		return false
	}
	for c := cmd; c != nil; c = c.Parent() {
		for _, fs := range []*pflag.FlagSet{c.Flags(), c.PersistentFlags(), c.InheritedFlags()} {
			if fs == nil || fs.Lookup(kfUnihubHandoffFlag) == nil {
				continue
			}
			v, err := fs.GetBool(kfUnihubHandoffFlag)
			if err == nil {
				return v
			}
		}
	}
	return false
}

// kfConfirmOverwriteForSetup lets the non-interactive handoff setup proceed
// without reading stdin; normal setup keeps its overwrite confirmation.
func kfConfirmOverwriteForSetup(cmd *cobra.Command, profile, serverURL, appURL string) (bool, error) {
	if kfUnihubHandoffFlagValue(cmd) {
		return true, nil
	}
	return confirmOverwrite(profile, serverURL, appURL)
}

func kfUnihubHandoffHTTPStatus(err error) (int, bool) {
	var httpErr *cli.HTTPError
	if errors.As(err, &httpErr) {
		return httpErr.StatusCode, true
	}
	return 0, false
}

func kfIsNetworkError(err error) bool {
	var netErr *cli.NetworkError
	return errors.As(err, &netErr)
}

func kfUnihubHandoffErrorBodyCode(err error) string {
	var httpErr *cli.HTTPError
	if !errors.As(err, &httpErr) {
		return ""
	}
	var body struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}
	if json.Unmarshal([]byte(strings.TrimSpace(httpErr.Body)), &body) != nil {
		return ""
	}
	if body.Code != "" {
		return body.Code
	}
	return body.Error
}

func kfUnihubHandoffExchangeError(err error) error {
	if status, ok := kfUnihubHandoffHTTPStatus(err); ok {
		switch status {
		case http.StatusUnauthorized:
			return fmt.Errorf("UniHub handoff code is invalid, expired, or already used. Request a new handoff code and retry")
		case http.StatusForbidden:
			switch kfUnihubHandoffErrorBodyCode(err) {
			case "account_disabled":
				return fmt.Errorf("This UniHub account is disabled. Contact your administrator")
			case "signup_not_allowed":
				return fmt.Errorf("This UniHub account is not allowed to sign in to this server. Contact your administrator")
			default:
				return fmt.Errorf("UniHub sign-in was rejected: this account is unavailable or not permitted on this server. Contact your administrator")
			}
		case http.StatusNotFound:
			return fmt.Errorf("UniHub handoff is not enabled on this server")
		case http.StatusTooManyRequests:
			return fmt.Errorf("Too many requests for UniHub handoff. Wait a moment, then request a new handoff code and retry")
		default:
			return fmt.Errorf("UniHub handoff exchange failed (HTTP %d). Request a new handoff code and retry", status)
		}
	}
	if kfIsNetworkError(err) {
		return fmt.Errorf("Could not reach the Xuangene server. Check the network connection, then request a new handoff code and retry")
	}
	return fmt.Errorf("UniHub handoff exchange failed. Request a new handoff code and retry")
}

func kfUnihubHandoffTokenError(err error) error {
	if status, ok := kfUnihubHandoffHTTPStatus(err); ok {
		switch status {
		case http.StatusTooManyRequests:
			return fmt.Errorf("Too many requests. Wait a moment, then request a new handoff code and retry")
		case http.StatusUnauthorized, http.StatusForbidden:
			return fmt.Errorf("Sign-in did not complete: the server rejected the handoff session. Request a new handoff code and retry")
		default:
			return fmt.Errorf("Sign-in did not complete: the server could not issue an access token for the CLI (HTTP %d). Request a new handoff code and retry", status)
		}
	}
	if kfIsNetworkError(err) {
		return fmt.Errorf("Sign-in did not complete: could not reach the Xuangene server. Request a new handoff code and retry")
	}
	return fmt.Errorf("Sign-in did not complete: the server could not issue an access token for the CLI. Request a new handoff code and retry")
}

func kfUnihubHandoffVerifyError(err error) error {
	if status, ok := kfUnihubHandoffHTTPStatus(err); ok {
		return fmt.Errorf("Sign-in did not complete: the server did not accept the new credential (HTTP %d). Request a new handoff code and retry", status)
	}
	if kfIsNetworkError(err) {
		return fmt.Errorf("Sign-in did not complete: could not reach the Xuangene server. Request a new handoff code and retry")
	}
	return fmt.Errorf("Sign-in did not complete: the server did not accept the new credential. Request a new handoff code and retry")
}

type kfUnihubHandoffCodeKey struct{}

func kfTakeUnihubHandoffEnv() string {
	code := strings.TrimSpace(os.Getenv(kfUnihubHandoffEnv))
	_ = os.Unsetenv(kfUnihubHandoffEnv)
	return code
}

// kfPrepareSetupHandoffCode consumes the env before setup probes the server or
// persists config, then carries the code in-memory on cmd for the later login.
func kfPrepareSetupHandoffCode(cmd *cobra.Command) error {
	code := kfTakeUnihubHandoffEnv()
	if code == "" {
		return fmt.Errorf("XUANGENE_UNIHUB_HANDOFF is required when --unihub-handoff is set")
	}
	if cmd != nil {
		ctx := cmd.Context()
		if ctx == nil {
			ctx = context.Background()
		}
		cmd.SetContext(context.WithValue(ctx, kfUnihubHandoffCodeKey{}, code))
	}
	return nil
}

func kfStoredUnihubHandoffCode(cmd *cobra.Command) string {
	if cmd == nil || cmd.Context() == nil {
		return ""
	}
	code, _ := cmd.Context().Value(kfUnihubHandoffCodeKey{}).(string)
	return code
}

func runKfUnihubHandoffLogin(cmd *cobra.Command) error {
	// 立即清除，避免后续 daemon 子进程继承；早于任何校验/网络请求。
	envCode := kfTakeUnihubHandoffEnv()
	code := kfStoredUnihubHandoffCode(cmd)
	if code == "" {
		code = envCode
	}
	if code == "" {
		return fmt.Errorf("XUANGENE_UNIHUB_HANDOFF is required when --unihub-handoff is set")
	}

	serverURL := tryResolveHumanServerURL(cmd)
	if serverURL == "" {
		return fmt.Errorf("No server configured. Run 'xuangene setup' first")
	}
	client := cli.NewAPIClient(serverURL, "", "")
	ctx, cancel := cli.APIContext(context.Background())
	defer cancel()

	var exchangeResp struct {
		Token string `json:"token"`
	}
	if err := client.PostJSON(ctx, "/api/auth/unihub/seamless/exchange", map[string]string{
		"handoffCode": code,
	}, &exchangeResp); err != nil {
		return kfUnihubHandoffExchangeError(err)
	}
	jwtToken := strings.TrimSpace(exchangeResp.Token)
	if jwtToken == "" {
		return fmt.Errorf("Sign-in did not complete: the server returned no handoff session. Request a new handoff code and retry")
	}

	hostname, _ := os.Hostname()
	if hostname == "" {
		hostname = "unknown"
	}
	var patResp struct {
		Token string `json:"token"`
	}
	jwtClient := cli.NewAPIClient(serverURL, "", jwtToken)
	if err := jwtClient.PostJSON(ctx, "/api/tokens", map[string]any{
		"name":            fmt.Sprintf("CLI (%s)", hostname),
		"expires_in_days": 90,
	}, &patResp); err != nil {
		return kfUnihubHandoffTokenError(err)
	}
	pat := strings.TrimSpace(patResp.Token)
	if pat == "" {
		return fmt.Errorf("Sign-in did not complete: the server returned no access token for the CLI. Request a new handoff code and retry")
	}

	var me struct {
		Name  string `json:"name"`
		Email string `json:"email"`
	}
	patClient := cli.NewAPIClient(serverURL, "", pat)
	if err := patClient.GetJSON(ctx, "/api/me", &me); err != nil {
		return kfUnihubHandoffVerifyError(err)
	}

	profile := resolveProfile(cmd)
	cfg, _ := cli.LoadCLIConfigForProfile(profile)
	cfg.WorkspaceID = ""
	cfg.Token = pat
	cfg.ServerURL = serverURL
	if cfg.AppURL == "" && serverURL == defaultCloudServerURL {
		cfg.AppURL = defaultCloudAppURL
	}
	if err := cli.SaveCLIConfigForProfile(cfg, profile); err != nil {
		return fmt.Errorf("failed to save config: %w", err)
	}

	fmt.Fprintf(os.Stderr, "Authenticated as %s (%s)\nToken saved to config.\n", me.Name, me.Email)
	return nil
}
