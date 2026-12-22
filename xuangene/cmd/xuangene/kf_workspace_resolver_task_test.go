package main

// 资源级工作区解析：task / project 两个命令族的接线护栏。
//
// 与 kf_workspace_resolver_test.go 同一套假服务端；拆开是因为这两族命令
// （task show/claim/bind、project collab get）各自有独立的写路径。

import (
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/xuangene/xuangene/server/internal/cli"
)

// task claim：先 task show 定位，再在命中的工作区 claim（写路径不变）。
func TestKfWorkspaceResolver_TaskClaimProbesThenWrites(t *testing.T) {
	setTestHome(t)
	t.Setenv("XUANGENE_TOKEN", "test-token")
	t.Setenv("XUANGENE_WORKSPACE_ID", kfWsA)
	t.Setenv("XUANGENE_DAEMON_ID", "daemon-kf-ws-test")

	fake, _ := kfWsNewServer(t, func(method, path, ws string) (int, any) {
		switch {
		case method == http.MethodGet && path == "/api/workspaces":
			return http.StatusOK, kfWsWorkspaces()
		case method == http.MethodGet && path == "/api/kf/tasks/"+kfWsTaskB:
			if ws == kfWsB {
				return http.StatusOK, map[string]any{"taskId": kfWsTaskB, "status": "pending", "nodeName": "人机协同", "issueNumber": 1}
			}
			return http.StatusNotFound, nil
		case method == http.MethodPost && path == "/api/kf/tasks/"+kfWsTaskB+"/claim":
			if ws != kfWsB {
				t.Errorf("claim sent to workspace %q, want %q", ws, kfWsB)
			}
			return http.StatusOK, map[string]any{
				"taskId": kfWsTaskB, "status": "claimed", "nodeName": "人机协同", "issueNumber": 1,
				"claimedAt": "2026-12-09T01:02:03Z", "prompt": "p",
			}
		}
		return http.StatusNotFound, nil
	})

	out, err := captureStdout(t, func() error { return runKfTaskClaim(taskClaimCmd, []string{kfWsTaskB}) })
	if err != nil {
		t.Fatalf("runKfTaskClaim: %v", err)
	}
	if !strings.Contains(out, "2026-12-09T01:02:03Z") {
		t.Fatalf("claim output must keep claimedAt, got:\n%s", out)
	}
	var claimCalls int
	for _, call := range fake.snapshot() {
		if call.Method == http.MethodPost && strings.HasSuffix(call.Path, "/claim") {
			claimCalls++
		}
	}
	if claimCalls != 1 {
		t.Fatalf("want exactly one claim request, got %+v", fake.snapshot())
	}
}

// project collab 的全 404 同样必须保留 not-found 退出码。
func TestKfWorkspaceResolver_ProjectCollabNotFoundKeepsExitCode(t *testing.T) {
	setTestHome(t)
	t.Setenv("XUANGENE_TOKEN", "test-token")
	t.Setenv("XUANGENE_WORKSPACE_ID", kfWsA)
	const projectID = "77777777-7777-4777-8777-777777777777"

	kfWsNewServer(t, func(method, path, ws string) (int, any) {
		if method == http.MethodGet && path == "/api/workspaces" {
			return http.StatusOK, kfWsWorkspaces()
		}
		return http.StatusNotFound, nil
	})

	err := runKfProjectCollabGet(kfProjectCollabGetTestCmd(), []string{projectID})
	if err == nil {
		t.Fatal("expected the unified not-found error")
	}
	var notFound *kfResourceWorkspaceNotFoundError
	if !errors.As(err, &notFound) {
		t.Fatalf("error must be the unified not-found, got %T: %v", err, err)
	}
	if code := cli.ExitCodeFor(err); code != cli.ExitNotFound {
		t.Fatalf("exit code = %d, want ExitNotFound(%d)", code, cli.ExitNotFound)
	}
}

// project collab get 也是资源寻址：人机协同节点在第二个工作区时，协作规范必须读得到。
func TestKfWorkspaceResolver_ProjectCollabUsesResolvedWorkspace(t *testing.T) {
	setTestHome(t)
	t.Setenv("XUANGENE_TOKEN", "test-token")
	t.Setenv("XUANGENE_WORKSPACE_ID", kfWsA)
	const projectID = "66666666-6666-4666-8666-666666666666"

	fake, _ := kfWsNewServer(t, func(method, path, ws string) (int, any) {
		switch {
		case method == http.MethodGet && path == "/api/workspaces":
			return http.StatusOK, kfWsWorkspaces()
		case method == http.MethodGet && path == "/api/kf/projects/"+projectID+"/collab":
			if ws == kfWsB {
				return http.StatusOK, map[string]any{
					"project_name": "历史故事项目", "project_description": "",
					"project_collaboration_guidelines": "## Git\n\n- 推 dev",
				}
			}
			return http.StatusNotFound, nil
		}
		return http.StatusNotFound, nil
	})

	out, err := captureStdout(t, func() error {
		return runKfProjectCollabGet(kfProjectCollabGetTestCmd(), []string{projectID})
	})
	if err != nil {
		t.Fatalf("runKfProjectCollabGet: %v", err)
	}
	if !strings.Contains(out, "推 dev") {
		t.Fatalf("guidelines must come from workspace B, got:\n%s", out)
	}
	want := []kfWsCall{
		{Method: http.MethodGet, Path: "/api/kf/projects/" + projectID + "/collab", Workspace: kfWsA},
		{Method: http.MethodGet, Path: "/api/workspaces", Workspace: ""},
		{Method: http.MethodGet, Path: "/api/kf/projects/" + projectID + "/collab", Workspace: kfWsB},
	}
	if got := fake.snapshot(); !reflect.DeepEqual(got, want) {
		t.Fatalf("request sequence drift\n got: %+v\nwant: %+v", got, want)
	}
}
