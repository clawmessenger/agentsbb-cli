package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"

	"github.com/xuangene/xuangene/server/internal/rchub"
	"github.com/xuangene/xuangene/server/internal/selfexec"
)

type kfImTokenResponse struct {
	AppKey string `json:"appKey"`
	UserID string `json:"userId"`
	Token  string `json:"token"`
}

// startRcHub wires the thin rc-hub client when XUANGENE_RC_HUB=1. When off
// (POC default) /health reports the disabled rc_hub zero shape.
func (d *Daemon) startRcHub(ctx context.Context) {
	enabled, warning := rchub.ParseSwitch(os.Getenv(rchub.SwitchEnv))
	if warning != "" {
		d.logger.Warn("rc-hub switch invalid; using default", "detail", warning)
	}
	if !enabled {
		return
	}
	exePath, _ := selfexec.Resolve()
	mgr := rchub.NewManager(rchub.ManagerConfig{
		ExePath:       exePath,
		ClientVersion: strings.TrimPrefix(d.cfg.CLIVersion, "v"),
		ClientPID:     os.Getpid(),
		Credentials:   d.kfRcHubCredentials,
		OnMessage: func(msg rchub.MessageData) {
			if d.teamEvents != nil {
				d.teamEvents.handleMessage(msg)
			}
		},
		Logf: func(format string, args ...any) {
			d.logger.Warn(fmt.Sprintf(format, args...))
		},
	})
	d.rcHubStatus = mgr.Status
	go mgr.Run(ctx)
}

func (d *Daemon) kfRcHubCredentials(ctx context.Context) (rchub.Credentials, error) {
	d.mu.Lock()
	workspaceIDs := make([]string, 0, len(d.workspaces))
	for id := range d.workspaces {
		workspaceIDs = append(workspaceIDs, id)
	}
	d.mu.Unlock()
	if len(workspaceIDs) == 0 {
		return rchub.Credentials{}, &rchub.DegradeError{Reason: rchub.DegradeNoCredentials}
	}
	var lastErr error
	for _, workspaceID := range workspaceIDs {
		var resp kfImTokenResponse
		err := d.client.postJSON(ctx, "/api/kf/im/token", map[string]string{
			"daemon_id":    d.cfg.DaemonID,
			"workspace_id": workspaceID,
		}, &resp)
		if err == nil {
			if resp.AppKey == "" || resp.UserID == "" || resp.Token == "" {
				return rchub.Credentials{}, &rchub.DegradeError{Reason: rchub.DegradeNoCredentials}
			}
			return rchub.Credentials{AppKey: resp.AppKey, UserID: resp.UserID, Token: resp.Token}, nil
		}
		lastErr = err
		var reqErr *requestError
		if errors.As(err, &reqErr) {
			switch {
			case reqErr.StatusCode == http.StatusConflict && strings.Contains(reqErr.Body, "unbound_unihub"):
				return rchub.Credentials{}, &rchub.DegradeError{Reason: rchub.DegradeUnboundUnihub, Err: err}
			case reqErr.StatusCode == http.StatusForbidden || reqErr.StatusCode == http.StatusNotFound:
				continue
			default:
				return rchub.Credentials{}, &rchub.DegradeError{Reason: rchub.DegradeNoCredentials, Err: err}
			}
		}
		return rchub.Credentials{}, &rchub.DegradeError{Reason: rchub.DegradeNoCredentials, Err: err}
	}
	return rchub.Credentials{}, &rchub.DegradeError{Reason: rchub.DegradeNoCredentials, Err: lastErr}
}
