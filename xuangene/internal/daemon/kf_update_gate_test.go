package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

func TestRunUpdateRefusesOfficialChannelForKfBuild(t *testing.T) {
	t.Setenv("XUANGENE_KF_RELEASE_API_BASE", "")
	d := &Daemon{logger: slog.Default()}

	out, err := d.runUpdate("v0.0.10")

	if err == nil || !strings.Contains(err.Error(), "XUANGENE_KF_RELEASE_API_BASE") {
		t.Fatalf("runUpdate error = %v, want XUANGENE_KF_RELEASE_API_BASE hint", err)
	}
	if out != "" {
		t.Fatalf("output = %q, want empty on refusal", out)
	}
}

// 集成级放行：env 配置自建源时，handleUpdate 必须走到 runUpdateFn（门禁不拦截）。
// runUpdateFn 返回 error → handleUpdate 先上报 "running"（daemon.go:3424）再上报
// "failed"（daemon.go:3431）→ 共 2 次上报（B4 修订：原断言 1 次必红），随后返回，
// 不触发 restart，因此无需 stub resolveSelfExecutable / isBrewInstall。
func TestHandleUpdateAllowsSelfHostedChannel(t *testing.T) {
	t.Setenv("XUANGENE_KF_RELEASE_API_BASE", "http://releases.test/api/kf/cli/releases")
	var reports []map[string]any
	d, reportCalls := updateReportDaemon(t, func(w http.ResponseWriter, r *http.Request) {
		var p map[string]any
		if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
			t.Fatalf("decode update report: %v", err)
		}
		reports = append(reports, p)
		w.WriteHeader(http.StatusOK)
	})
	var ran atomic.Bool
	d.runUpdateFn = func(target string) (string, error) {
		ran.Store(true)
		if target != "v0.0.10" {
			t.Fatalf("runUpdateFn target = %q, want v0.0.10", target)
		}
		return "", errors.New("simulated download failure")
	}

	d.handleUpdate(context.Background(), "runtime-1", &PendingUpdate{
		ID:            "update-1",
		TargetVersion: "v0.0.10",
	})

	if !ran.Load() {
		t.Fatal("runUpdateFn was not called; self-hosted channel must be allowed")
	}
	if got := atomic.LoadInt32(reportCalls); got != 2 {
		t.Fatalf("update reports = %d, want 2 (running + failed)", got)
	}
	if len(reports) != 2 {
		t.Fatalf("captured reports = %d, want 2", len(reports))
	}
	if got := reports[0]["status"]; got != "running" {
		t.Fatalf("report[0] status = %v, want running", got)
	}
	if got := reports[1]["status"]; got != "failed" {
		t.Fatalf("report[1] status = %v, want failed", got)
	}
	if got := reports[1]["error"]; got != "simulated download failure" {
		t.Fatalf("report[1] error = %v, want simulated download failure", got)
	}
}
