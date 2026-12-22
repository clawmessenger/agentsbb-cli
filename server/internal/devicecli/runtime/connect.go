package runtime

import (
	"context"
	"fmt"

	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/state"
)

type ConnectAPI interface {
	GetConfig(ctx context.Context) (string, error)
	RefreshToken(ctx context.Context, nodeID string) (string, error)
}

type Connector interface {
	Connect(ctx context.Context, appKey, token string) (string, error)
}

type ConnectTransportOptions struct {
	Connector Connector
	API       ConnectAPI
	Creds     state.StoredCredentials
	Logf      func(format string, args ...interface{})
}

// ConnectTransport resolves the RongCloud appKey/token and connects. If the
// stored token is empty or the first connect fails, it refreshes the token
// once and retries a single time.
func ConnectTransport(ctx context.Context, opts ConnectTransportOptions) error {
	if opts.Connector == nil || opts.API == nil {
		return fmt.Errorf("runtime: Connector and API are required")
	}
	appKey := opts.Creds.AppKey
	if appKey == "" {
		value, err := opts.API.GetConfig(ctx)
		if err != nil {
			return err
		}
		appKey = value
	}
	token := opts.Creds.Token
	if token == "" {
		refreshed, err := opts.API.RefreshToken(ctx, opts.Creds.NodeID)
		if err != nil {
			return err
		}
		token = refreshed
	}
	if _, err := opts.Connector.Connect(ctx, appKey, token); err == nil {
		return nil
	} else {
		if opts.Creds.UnifiedAccount {
			// 单账号模式下 token 来自 claw_im_users.rongcloud_token，不能按
			// agent nodeId 去刷新——那会换成 agent 账号的 token，登录成另一个
			// 融云身份。这里只用同一个共享 token 重试一次。
			if opts.Logf != nil {
				opts.Logf("unified account connect failed, retrying once with the shared token: %v", err)
			}
			_, retryErr := opts.Connector.Connect(ctx, appKey, token)
			return retryErr
		}
		if opts.Logf != nil {
			opts.Logf("connect failed, refreshing token once and retrying: %v", err)
		}
	}
	refreshed, err := opts.API.RefreshToken(ctx, opts.Creds.NodeID)
	if err != nil {
		return err
	}
	_, err = opts.Connector.Connect(ctx, appKey, refreshed)
	return err
}
