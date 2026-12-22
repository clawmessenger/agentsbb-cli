package daemon

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/xuangene/xuangene/server/internal/daemon/repocache"
)

func TestTaskRepoLookupHelpers(t *testing.T) {
	d := &Daemon{
		workspaces: map[string]*workspaceState{
			"ws-1": {
				workspaceID:           "ws-1",
				taskRepoRefs:          map[string]map[string]string{"task-1": {"https://github.com/org/repo.git": "feature/x"}},
				taskRepoCollabModes:   map[string]map[string]string{"task-1": {"https://github.com/org/repo.git": "trunk_based"}},
				taskRepoTrunkBranches: map[string]map[string]string{"task-1": {"https://github.com/org/repo.git": "dev"}},
				taskRepoRetryLimits:   map[string]map[string]*int32{"task-1": {"https://github.com/org/repo.git": int32Ptr(3)}},
			},
		},
	}

	cases := []struct {
		name     string
		fn       func() any
		expected any
	}{
		{
			name:     "collab mode returns stored value",
			fn:       func() any { return d.taskRepoCollabMode("ws-1", "task-1", "https://github.com/org/repo.git") },
			expected: "trunk_based",
		},
		{
			name:     "trunk branch returns stored value",
			fn:       func() any { return d.taskRepoTrunkBranch("ws-1", "task-1", "https://github.com/org/repo.git") },
			expected: "dev",
		},
		{
			name:     "retry limit returns stored value",
			fn:       func() any { return d.taskRepoRetryLimit("ws-1", "task-1", "https://github.com/org/repo.git") },
			expected: int32Ptr(3),
		},
		{
			name:     "missing workspace returns empty/nil",
			fn:       func() any { return d.taskRepoCollabMode("ws-missing", "task-1", "https://github.com/org/repo.git") },
			expected: "",
		},
		{
			name:     "empty task id returns empty/nil",
			fn:       func() any { return d.taskRepoTrunkBranch("ws-1", "", "https://github.com/org/repo.git") },
			expected: "",
		},
		{
			name:     "empty repo url returns empty/nil",
			fn:       func() any { return d.taskRepoRetryLimit("ws-1", "task-1", "  ") },
			expected: (*int32)(nil),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.fn()
			switch expected := tc.expected.(type) {
			case string:
				if got != expected {
					t.Fatalf("got %q, want %q", got, expected)
				}
			case *int32:
				gotPtr, ok := got.(*int32)
				if !ok {
					t.Fatalf("got %T, want *int32", got)
				}
				if (gotPtr == nil) != (expected == nil) {
					t.Fatalf("got %v, want %v", gotPtr, expected)
				}
				if gotPtr != nil && expected != nil && *gotPtr != *expected {
					t.Fatalf("got %d, want %d", *gotPtr, *expected)
				}
			}
		})
	}
}

func TestClearTaskRepoRefs(t *testing.T) {
	d := &Daemon{
		workspaces: map[string]*workspaceState{
			"ws-1": {
				workspaceID:           "ws-1",
				taskRepoRefs:          map[string]map[string]string{"task-1": {"url": "ref"}, "task-2": {"url": "ref"}},
				taskRepoCollabModes:   map[string]map[string]string{"task-1": {"url": "trunk_based"}},
				taskRepoTrunkBranches: map[string]map[string]string{"task-1": {"url": "dev"}},
				taskRepoRetryLimits:   map[string]map[string]*int32{"task-1": {"url": int32Ptr(3)}},
				taskRepoBranches:      map[string]map[string]string{"task-1": {"url": "agent/agent/t1"}, "task-2": {"url": "agent/agent/t2"}},
			},
		},
	}

	d.clearTaskRepoRefs("ws-1", "task-1")

	ws := d.workspaces["ws-1"]
	if _, ok := ws.taskRepoRefs["task-1"]; ok {
		t.Errorf("taskRepoRefs[task-1] should be deleted")
	}
	if _, ok := ws.taskRepoCollabModes["task-1"]; ok {
		t.Errorf("taskRepoCollabModes[task-1] should be deleted")
	}
	if _, ok := ws.taskRepoTrunkBranches["task-1"]; ok {
		t.Errorf("taskRepoTrunkBranches[task-1] should be deleted")
	}
	if _, ok := ws.taskRepoRetryLimits["task-1"]; ok {
		t.Errorf("taskRepoRetryLimits[task-1] should be deleted")
	}
	// 记录的分支也要一起清，否则每个任务都会在 map 里留一条，永不释放。
	if _, ok := ws.taskRepoBranches["task-1"]; ok {
		t.Errorf("taskRepoBranches[task-1] should be deleted")
	}
	if got := d.taskRepoBranchNames("ws-1", "task-1"); len(got) != 0 {
		t.Errorf("taskRepoBranchNames(task-1) = %v, want empty", got)
	}

	// Other task should remain untouched.
	if _, ok := ws.taskRepoRefs["task-2"]; !ok {
		t.Errorf("taskRepoRefs[task-2] should remain")
	}
	if got := d.taskRepoBranchNames("ws-1", "task-2"); len(got) != 1 || got[0] != "agent/agent/t2" {
		t.Errorf("taskRepoBranches[task-2] = %v, want [agent/agent/t2]", got)
	}
}

// 特性分支的实际分支名只出现在 /repo/checkout 的响应里；trunk 模式的 trunk-local
// 是占位分支，记下来会被当成交付分支上报，必须排除。
func TestRepoCheckoutRecordsFeatureBranch(t *testing.T) {
	t.Parallel()

	const workspaceID = "ws-checkout"
	const repoURL = "https://github.com/org/repo.git"

	cases := []struct {
		name   string
		mode   string
		branch string
		want   string
	}{
		{"feature mode records the agent branch", "feature_branch", "agent/agent/t1", "agent/agent/t1"},
		{"trunk mode skips the placeholder branch", "trunk_based", "trunk-local", ""},
		{"feature mode skips a non-agent branch", "feature_branch", "someone-elses-branch", ""},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cache := &branchRepoCache{
				recordingRepoCache: recordingRepoCache{lookupPath: "/cache/org/repo.git"},
				branch:             tc.branch,
			}
			workDir := t.TempDir()
			d := newRepoCheckoutTestDaemon(t, workspaceID, repoURL, workDir, cache)

			rec := httptest.NewRecorder()
			d.repoCheckoutHandler().ServeHTTP(rec, authorizedRepoCheckoutRequest(repoCheckoutBody(t, map[string]any{
				"url":                repoURL,
				"workspace_id":       workspaceID,
				"workdir":            workDir,
				"collaboration_mode": tc.mode,
				"trunk_branch":       "dev",
			})))

			if rec.Code != http.StatusOK {
				t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
			}
			got := d.taskRepoBranchNames(workspaceID, "task-1")
			if tc.want == "" {
				if len(got) != 0 {
					t.Fatalf("recorded %v, want nothing", got)
				}
				return
			}
			if len(got) != 1 || got[0] != tc.want {
				t.Fatalf("recorded %v, want [%s]", got, tc.want)
			}
		})
	}
}

func TestResolveTaskBranchName(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		recorded []string
		existing string
		want     string
	}{
		{name: "empty result falls back to the checkout branch", recorded: []string{"agent/agent/t1"}, want: "agent/agent/t1"},
		{name: "worktree value wins over the recorded branch", recorded: []string{"agent/agent/t1"}, existing: "agent/agent/local", want: "agent/agent/local"},
		{name: "nothing recorded and nothing set stays empty", want: ""},
		{name: "same branch across repos collapses to one", recorded: []string{"agent/agent/t1", "agent/agent/t1"}, want: "agent/agent/t1"},
		{name: "differing branches report the first sorted one", recorded: []string{"agent/agent/t2", "agent/agent/t1"}, want: "agent/agent/t1"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := &Daemon{workspaces: map[string]*workspaceState{"ws-1": newWorkspaceState("ws-1", nil, "", nil, nil)}}
			for i, branch := range tc.recorded {
				d.recordTaskRepoBranch("ws-1", "task-1", fmt.Sprintf("https://github.com/org/repo%d.git", i), branch)
			}

			if got := d.resolveTaskBranchName("ws-1", "task-1", tc.existing, slog.Default()); got != tc.want {
				t.Fatalf("resolveTaskBranchName = %q, want %q", got, tc.want)
			}
		})
	}
}

// 记录入口本身要求非空 task/repo/branch；缺任一项都是 no-op（checkout 可能没有 task_id）。
func TestRecordTaskRepoBranchIgnoresIncompleteKeys(t *testing.T) {
	t.Parallel()

	d := &Daemon{workspaces: map[string]*workspaceState{"ws-1": newWorkspaceState("ws-1", nil, "", nil, nil)}}
	d.recordTaskRepoBranch("ws-1", "", "url", "agent/agent/t1")
	d.recordTaskRepoBranch("ws-1", "task-1", "  ", "agent/agent/t1")
	d.recordTaskRepoBranch("ws-1", "task-1", "url", "  ")
	d.recordTaskRepoBranch("ws-missing", "task-1", "url", "agent/agent/t1")

	if got := d.taskRepoBranchNames("ws-1", "task-1"); len(got) != 0 {
		t.Fatalf("recorded %v, want nothing", got)
	}
}

// 顺序测试：解析必须在清理之前。这一条正是 release 二进制里踩过的坑——
// runTask 的 defer 先清状态，handleTask 再解析就只剩空结果，branch_name 仍是 NULL。
func TestFinishTaskReposResolvesBeforeClearing(t *testing.T) {
	t.Parallel()

	const workspaceID = "ws-1"
	const repoURL = "https://github.com/org/repo.git"
	d := &Daemon{workspaces: map[string]*workspaceState{workspaceID: newWorkspaceState(workspaceID, nil, "", nil, nil)}}
	d.recordTaskRepoBranch(workspaceID, "task-1", repoURL, "agent/agent/t1")

	got := d.finishTaskRepos(workspaceID, "task-1", "", slog.Default())
	if got != "agent/agent/t1" {
		t.Fatalf("finishTaskRepos = %q, want agent/agent/t1", got)
	}
	if names := d.taskRepoBranchNames(workspaceID, "task-1"); len(names) != 0 {
		t.Fatalf("state not cleared: %v", names)
	}
}

// 端到端的一条：真的调 runTask，走它自己的 defer。provider 不存在会让 runTask 在
// 启动 agent 之前就返回，但此时 registerTaskRepos 与清理 defer 都已注册/执行完，
// 所以这正好覆盖「defer 与解析的先后」这条生产路径。
func TestRunTaskBackfillsFeatureBranchBeforeClearing(t *testing.T) {
	t.Parallel()

	const workspaceID = "ws-1"
	const repoURL = "https://github.com/org/repo.git"
	d := &Daemon{
		cfg:        Config{WorkspacesRoot: t.TempDir()},
		logger:     slog.Default(),
		workspaces: map[string]*workspaceState{workspaceID: newWorkspaceState(workspaceID, nil, "", nil, nil)},
	}
	d.recordTaskRepoBranch(workspaceID, "task-1", repoURL, "agent/agent/t1")

	task := Task{
		ID:          "task-1",
		WorkspaceID: workspaceID,
		AgentID:     "agent-1",
		Agent:       &AgentData{ID: "agent-1"},
	}
	result, err := d.runTask(context.Background(), task, "no-such-provider", 0, slog.Default())
	if err == nil {
		t.Fatal("expected runTask to reject an unknown provider")
	}
	if result.BranchName != "agent/agent/t1" {
		t.Fatalf("TaskResult.BranchName = %q, want agent/agent/t1", result.BranchName)
	}
	if names := d.taskRepoBranchNames(workspaceID, "task-1"); len(names) != 0 {
		t.Fatalf("state not cleared: %v", names)
	}
}

// branchRepoCache 让 checkout 返回指定的分支名：recordingRepoCache 固定返回
// agent/test，测不出 trunk 占位分支与非 agent 前缀的排除规则。
type branchRepoCache struct {
	recordingRepoCache
	branch string
}

func (c *branchRepoCache) CreateWorktree(params repocache.WorktreeParams) (*repocache.WorktreeResult, error) {
	c.mu.Lock()
	c.params = append(c.params, params)
	c.mu.Unlock()
	return &repocache.WorktreeResult{Path: params.WorkDir, BranchName: c.branch}, nil
}

func TestRegisterTaskReposStoresTrunkSettings(t *testing.T) {
	t.Parallel()

	const repoURL = "https://github.com/org/repo.git"
	d := &Daemon{
		workspaces: map[string]*workspaceState{
			"ws-1": newWorkspaceState("ws-1", nil, "", []RepoData{{URL: repoURL}}, nil),
		},
		repoCache: &recordingRepoCache{lookupPath: "/cache/org/repo.git"},
	}

	retryLimit := int32(5)
	d.registerTaskRepos("ws-1", "task-1", []RepoData{{
		URL:               repoURL,
		Ref:               "release/v2",
		CollaborationMode: "trunk_based",
		TrunkBranch:       "main",
		TrunkRetryLimit:   &retryLimit,
	}})

	if got := d.taskRepoCollabMode("ws-1", "task-1", repoURL); got != "trunk_based" {
		t.Fatalf("collab mode = %q, want trunk_based", got)
	}
	if got := d.taskRepoTrunkBranch("ws-1", "task-1", repoURL); got != "main" {
		t.Fatalf("trunk branch = %q, want main", got)
	}
	gotRetry := d.taskRepoRetryLimit("ws-1", "task-1", repoURL)
	if gotRetry == nil || *gotRetry != 5 {
		t.Fatalf("retry limit = %v, want 5", gotRetry)
	}
}

func int32Ptr(v int32) *int32 {
	return &v
}
