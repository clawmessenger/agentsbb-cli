package daemon

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"time"
)

// Desktop-agent reporting (W1 task 3).
//
// Every tick sends a full snapshot, even when nothing changed: last_seen_at is
// the heartbeat the server uses to decide "online" vs "stale", so throttling an
// unchanged report would freeze a perfectly healthy machine as 未确认/未运行.
// The loop is sequential by construction — a slow report delays the next tick
// instead of stacking a second request on top of it.
var (
	kfDesktopReportInterval = 30 * time.Second
	kfDesktopProbeTimeout   = time.Second
)

const kfDesktopProvider = "superwagie"

// kfDesktopDefaultPort is the desktop app's default local API port when no
// settings file has been written yet (first run, or right after startup). Probe
// it as the second step so a cold start still reports "running".
const kfDesktopDefaultPort = 57123

// DesktopAgentReport is one provider's observation for the report request body.
type DesktopAgentReport struct {
	Provider  string  `json:"provider"`
	Installed bool    `json:"installed"`
	Version   *string `json:"version"`
	PID       *int    `json:"pid"`
}

// kfDesktopSnapshot probes the machine once. An empty slice means "this platform
// cannot host the desktop app" — nothing is reported, so no row is created.
func kfDesktopSnapshot(env DetectEnv, httpGet func(string) ([]byte, error)) []DesktopAgentReport {
	if env.GOOS != "windows" && env.GOOS != "darwin" {
		return nil
	}
	install := detectInstall(env)
	// Two-step runtime probe: the port from settings.json first, then the app's
	// default 57123. The first step failing is normal on a cold start (no
	// settings file yet) and also covers a stale port left behind by a crashed
	// run — the app may have come back on another port. Install state stays a
	// fingerprint question; a failed probe never means "not installed".
	port := readDesktopPort(env.Home, env.ReadFile, env.Getenv)
	running := probeRuntime(port, httpGet)
	if !running.Running && port != kfDesktopDefaultPort {
		running = probeRuntime(kfDesktopDefaultPort, httpGet)
	}

	report := DesktopAgentReport{
		Provider:  kfDesktopProvider,
		Installed: install.Installed,
		Version:   install.Version,
	}
	if running.Running {
		// A successful probe is stronger evidence than the install fingerprint
		// (custom install dir + unreadable registry key). Never report
		// "not installed" while the app is answering.
		report.Installed = true
		report.PID = running.PID
		if running.Version != nil {
			report.Version = running.Version
		}
	}
	return []DesktopAgentReport{report}
}

// kfDesktopReportLoop reports to every workspace until ctx is cancelled. The
// first snapshot is sent immediately so a daemon restarted while the app is up
// does not spend a full interval looking offline.
func kfDesktopReportLoop(
	ctx context.Context,
	workspaceIDs func() []string,
	snapshot func() []DesktopAgentReport,
	reportFn func(workspaceID string, reports []DesktopAgentReport) error,
) {
	if workspaceIDs == nil || snapshot == nil || reportFn == nil {
		return
	}
	send := func() {
		reports := snapshot()
		if len(reports) == 0 {
			return
		}
		for _, workspaceID := range workspaceIDs() {
			if workspaceID == "" {
				continue
			}
			if err := reportFn(workspaceID, reports); err != nil && ctx.Err() == nil {
				// No local retry: the next tick re-sends the whole snapshot, which
				// is the retry. Logged so a permanently broken route is visible.
				slog.Warn("kf-desktop: report failed", "workspace_id", workspaceID, "error", err)
			}
		}
	}

	send()
	ticker := time.NewTicker(kfDesktopReportInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			send()
		}
	}
}

// desktopReportLoop wires the real detection into the loop. Platforms that
// cannot host the app return early so no pointless goroutine (or row) exists.
func (d *Daemon) desktopReportLoop(ctx context.Context) {
	env := defaultDetectEnv()
	if env.GOOS != "windows" && env.GOOS != "darwin" {
		return
	}
	probeClient := &http.Client{Timeout: kfDesktopProbeTimeout}
	httpGet := func(url string) ([]byte, error) {
		resp, err := probeClient.Get(url)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return nil, fmt.Errorf("probe status %d", resp.StatusCode)
		}
		return io.ReadAll(resp.Body)
	}

	kfDesktopReportLoop(ctx,
		d.kfWorkspaceIDs,
		func() []DesktopAgentReport { return kfDesktopSnapshot(env, httpGet) },
		func(workspaceID string, reports []DesktopAgentReport) error {
			return d.client.ReportDesktopAgents(ctx, workspaceID, d.cfg.DaemonID, d.cfg.DeviceName, reports)
		},
	)
}

// ReportDesktopAgents pushes one snapshot to the server. Lives here (not in
// client.go) so the upstream client file stays untouched.
func (c *Client) ReportDesktopAgents(ctx context.Context, workspaceID, daemonID, deviceName string, reports []DesktopAgentReport) error {
	return c.postJSON(ctx, "/api/daemon/kf/desktop-agents", map[string]any{
		"workspace_id":   workspaceID,
		"daemon_id":      daemonID,
		"device_name":    deviceName,
		"desktop_agents": reports,
	}, nil)
}

// kfWorkspaceIDs snapshots the watched workspace IDs under the daemon lock.
func (d *Daemon) kfWorkspaceIDs() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	ids := make([]string, 0, len(d.workspaces))
	for id := range d.workspaces {
		ids = append(ids, id)
	}
	return ids
}
