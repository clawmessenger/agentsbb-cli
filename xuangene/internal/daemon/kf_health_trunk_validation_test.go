package daemon

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// trunk_retry_limit 已退役：老客户端与存量任务仍可能带 0 或负数，而该值在任何
// 执行路径上都没有消费方。daemon 不得因此拒绝检出 —— 拒绝会让一次本来完全正常
// 的运行失败，且错误信息指向一个已经没人实现的配置项。
func TestRepoCheckoutAcceptsRetiredTrunkRetryLimit(t *testing.T) {
	t.Parallel()

	const workspaceID = "ws-checkout"
	const repoURL = "https://github.com/org/repo.git"
	cache := &recordingRepoCache{lookupPath: "/cache/org/repo.git"}
	workDir := t.TempDir()
	d := newRepoCheckoutTestDaemon(t, workspaceID, repoURL, workDir, cache)

	for _, retry := range []int{0, -3} {
		rec := httptest.NewRecorder()
		body := repoCheckoutBody(t, map[string]any{
			"url":                repoURL,
			"workspace_id":       workspaceID,
			"workdir":            workDir,
			"collaboration_mode": "trunk_based",
			"trunk_branch":       "dev",
			"trunk_retry_limit":  retry,
		})
		d.repoCheckoutHandler().ServeHTTP(rec, authorizedRepoCheckoutRequest(body))

		if rec.Code != http.StatusOK {
			t.Fatalf("trunk_retry_limit=%d: expected 200, got %d: %s", retry, rec.Code, rec.Body.String())
		}
	}
}

func TestRepoCheckoutRejectsInvalidTrunkBranch(t *testing.T) {
	t.Parallel()

	const workspaceID = "ws-checkout"
	const repoURL = "https://github.com/org/repo.git"
	cache := &recordingRepoCache{lookupPath: "/cache/org/repo.git"}
	workDir := t.TempDir()
	d := newRepoCheckoutTestDaemon(t, workspaceID, repoURL, workDir, cache)

	rec := httptest.NewRecorder()
	body := repoCheckoutBody(t, map[string]any{
		"url":                repoURL,
		"workspace_id":       workspaceID,
		"workdir":            workDir,
		"collaboration_mode": "trunk_based",
		"trunk_branch":       "bad name",
	})
	d.repoCheckoutHandler().ServeHTTP(rec, authorizedRepoCheckoutRequest(body))

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d: %s", rec.Code, rec.Body.String())
	}
	if got := rec.Body.String(); !strings.Contains(got, "invalid trunk_branch") {
		t.Fatalf("expected invalid trunk_branch error, got %q", got)
	}
}
