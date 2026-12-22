package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/xuangene/xuangene/server/internal/cli"
)

const (
	kfAuthStatusOutputTable = "table"
	kfAuthStatusOutputJSON  = "json"

	kfAuthStatusCodeNotAuthenticated   = "not_authenticated"
	kfAuthStatusCodeInvalidToken       = "invalid_token"
	kfAuthStatusCodeNoServerConfigured = "no_server_configured"
	kfAuthStatusCodeServerUnreachable  = "server_unreachable"
	kfAuthStatusCodeRequestFailed      = "request_failed"
)

type kfAuthStatusUserJSON struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	Email        string `json:"email"`
	UnihubUserID string `json:"unihub_user_id,omitempty"`
}

type kfAuthStatusJSON struct {
	Authenticated bool                  `json:"authenticated"`
	ServerURL     string                `json:"server_url"`
	User          *kfAuthStatusUserJSON `json:"user,omitempty"`
	WorkspaceID   *string               `json:"workspace_id,omitempty"`
	Code          string                `json:"code,omitempty"`
}

func kfAuthStatusOutputFlag(cmd *cobra.Command) (string, error) {
	if cmd == nil || cmd.Flags().Lookup("output") == nil {
		return kfAuthStatusOutputTable, nil
	}
	output, err := cmd.Flags().GetString("output")
	if err != nil {
		return "", err
	}
	switch output {
	case kfAuthStatusOutputTable, kfAuthStatusOutputJSON:
		return output, nil
	default:
		return "", fmt.Errorf("invalid --output %q: must be table or json", output)
	}
}

func runKfAuthStatusJSON(cmd *cobra.Command) error {
	// 状态结果均为 exit 0；仅用法/执行上下文错误（此处守卫、非法 --output）非零。
	if err := requireTaskLocalConfigRoot(); err != nil {
		return err
	}
	taskContext := inDaemonManagedExecutionContext()
	token := resolveToken(cmd)
	if taskContext && !strings.HasPrefix(token, "mat_") {
		return fmt.Errorf("agent execution context requires XUANGENE_TOKEN to be a task-scoped mat_ token")
	}

	serverURL := tryResolveHumanServerURL(cmd)
	result := kfAuthStatusJSON{ServerURL: serverURL}
	if token == "" {
		result.Code = kfAuthStatusCodeNotAuthenticated
		return cli.PrintJSON(os.Stdout, result)
	}
	if serverURL == "" {
		result.Code = kfAuthStatusCodeNoServerConfigured
		return cli.PrintJSON(os.Stdout, result)
	}

	client := cli.NewAPIClient(result.ServerURL, "", token)
	ctx, cancel := cli.APIContext(context.Background())
	defer cancel()

	var me struct {
		ID           string `json:"id"`
		Name         string `json:"name"`
		Email        string `json:"email"`
		UnihubUserID string `json:"unihub_user_id"`
	}
	if err := client.GetJSON(ctx, "/api/me", &me); err != nil {
		result.Code = kfAuthStatusErrorCode(err)
		return cli.PrintJSON(os.Stdout, result)
	}

	cfg, _ := cli.LoadCLIConfigForProfile(resolveProfile(cmd))
	workspaceID := cfg.WorkspaceID
	result.Authenticated = true
	result.User = &kfAuthStatusUserJSON{
		ID:           me.ID,
		Name:         me.Name,
		Email:        me.Email,
		UnihubUserID: me.UnihubUserID,
	}
	result.WorkspaceID = &workspaceID
	return cli.PrintJSON(os.Stdout, result)
}

func kfAuthStatusErrorCode(err error) string {
	var httpErr *cli.HTTPError
	if errors.As(err, &httpErr) {
		if httpErr.StatusCode == http.StatusUnauthorized || httpErr.StatusCode == http.StatusForbidden {
			return kfAuthStatusCodeInvalidToken
		}
		return kfAuthStatusCodeRequestFailed
	}
	var netErr *cli.NetworkError
	if errors.As(err, &netErr) {
		return kfAuthStatusCodeServerUnreachable
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return kfAuthStatusCodeServerUnreachable
	}
	return kfAuthStatusCodeRequestFailed
}
