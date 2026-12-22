package main

// 资源级工作区解析（2026-12-09 客户定稿）的行为护栏。
//
// 这里只打 httptest：真实命令入口 → 真 APIClient → 多工作区假服务端，
// 断言的是**请求序列与工作区 header**，不是内部函数返回值。
//
// 安全矩阵（设计 §7）也在本文件：候选只来自 /api/workspaces；非成员工作区
// （C）永远不出现；只有 404 才换下一个。

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/spf13/cobra"

	"github.com/xuangene/xuangene/server/internal/cli"
)

const (
	kfWsA      = "11111111-1111-4111-8111-111111111111"
	kfWsB      = "22222222-2222-4222-8222-222222222222"
	kfWsC      = "33333333-3333-4333-8333-333333333333"
	kfWsIssueB = "44444444-4444-4444-8444-444444444444"
	kfWsTaskB  = "55555555-5555-4555-8555-555555555555"
)

type kfWsCall struct {
	Method    string
	Path      string
	Workspace string
}

// kfWsFake 记录每一次请求的工作区 header，行为由 handle 决定。
type kfWsFake struct {
	mu     sync.Mutex
	calls  []kfWsCall
	handle func(method, path, ws string) (status int, body any)
}

func (f *kfWsFake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	ws := r.Header.Get("X-Workspace-ID")
	f.mu.Lock()
	f.calls = append(f.calls, kfWsCall{Method: r.Method, Path: r.URL.Path, Workspace: ws})
	f.mu.Unlock()

	status, body := f.handle(r.Method, r.URL.Path, ws)
	if status == 0 {
		status = http.StatusNotFound
	}
	if status >= http.StatusBadRequest {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"error":"not found"}`))
		return
	}
	_ = json.NewEncoder(w).Encode(body)
}

func (f *kfWsFake) snapshot() []kfWsCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]kfWsCall(nil), f.calls...)
}

func kfWsWorkspaces() []map[string]any {
	return []map[string]any{
		{"id": kfWsA, "name": "A", "slug": "a"},
		{"id": kfWsB, "name": "B", "slug": "b"},
	}
}

// ksWsNewServer 起一个假服务端；env 里不放 workspace（调用方自己决定 hint 来源）。
func kfWsNewServer(t *testing.T, handle func(method, path, ws string) (int, any)) (*kfWsFake, *httptest.Server) {
	t.Helper()
	fake := &kfWsFake{handle: handle}
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)
	t.Setenv("XUANGENE_SERVER_URL", srv.URL)
	return fake, srv
}

// kfWsWriteConfig 把 workspace hint 写进 ~/.xuangene/config.json（不是 env、不是 flag）。
func kfWsWriteConfig(t *testing.T, home, workspaceID string) {
	t.Helper()
	dir := filepath.Join(home, ".xuangene")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir config dir: %v", err)
	}
	raw, err := json.Marshal(map[string]any{"workspace_id": workspaceID})
	if err != nil {
		t.Fatalf("marshal config: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.json"), raw, 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
}

func kfWsIssueGetCmd() *cobra.Command {
	return newIssueGetTestCmd("json", false)
}

// 客户/犇马点名的固定用例：config 里 workspace_id=A，命令不带 flag/env，
// 读 B 的 issue → 必须 A(404) → B(200)，不能被 config 短路。
func TestKfWorkspaceResolver_ConfigHintIsOnlyAHint(t *testing.T) {
	home := setTestHome(t)
	t.Setenv("XUANGENE_TOKEN", "test-token")
	kfWsWriteConfig(t, home, kfWsA)

	fake, _ := kfWsNewServer(t, func(method, path, ws string) (int, any) {
		switch {
		case method == http.MethodGet && path == "/api/workspaces":
			return http.StatusOK, kfWsWorkspaces()
		case method == http.MethodGet && path == "/api/issues/"+kfWsIssueB:
			if ws == kfWsB {
				return http.StatusOK, map[string]any{"id": kfWsIssueB, "identifier": "INCE-2", "workspace_id": kfWsB}
			}
			return http.StatusNotFound, nil
		}
		return http.StatusNotFound, nil
	})

	out, err := captureStdout(t, func() error { return runIssueGet(kfWsIssueGetCmd(), []string{kfWsIssueB}) })
	if err != nil {
		t.Fatalf("runIssueGet: %v", err)
	}
	if !strings.Contains(out, "INCE-2") {
		t.Fatalf("output must come from workspace B, got:\n%s", out)
	}

	want := []kfWsCall{
		{Method: http.MethodGet, Path: "/api/issues/" + kfWsIssueB, Workspace: kfWsA},
		{Method: http.MethodGet, Path: "/api/workspaces", Workspace: ""},
		{Method: http.MethodGet, Path: "/api/issues/" + kfWsIssueB, Workspace: kfWsB},
	}
	if got := fake.snapshot(); !reflect.DeepEqual(got, want) {
		t.Fatalf("request sequence drift\n got: %+v\nwant: %+v", got, want)
	}
}

// 评论列表是读命令：探测即执行，命中 B 后输出也来自 B。
func TestKfWorkspaceResolver_CommentListUsesResolvedWorkspace(t *testing.T) {
	setTestHome(t)
	t.Setenv("XUANGENE_TOKEN", "test-token")
	t.Setenv("XUANGENE_WORKSPACE_ID", kfWsA)

	fake, _ := kfWsNewServer(t, func(method, path, ws string) (int, any) {
		switch {
		case method == http.MethodGet && path == "/api/workspaces":
			return http.StatusOK, kfWsWorkspaces()
		case method == http.MethodGet && path == "/api/issues/"+kfWsIssueB+"/comments":
			if ws == kfWsB {
				return http.StatusOK, []map[string]any{{"id": "c1", "content": "from B"}}
			}
			return http.StatusNotFound, nil
		}
		return http.StatusNotFound, nil
	})

	out, err := captureStdout(t, func() error {
		return runIssueCommentList(newIssueCommentListTestCmd(), []string{kfWsIssueB})
	})
	if err != nil {
		t.Fatalf("runIssueCommentList: %v", err)
	}
	if !strings.Contains(out, "from B") {
		t.Fatalf("comments must come from workspace B, got:\n%s", out)
	}
	want := []kfWsCall{
		{Method: http.MethodGet, Path: "/api/issues/" + kfWsIssueB + "/comments", Workspace: kfWsA},
		{Method: http.MethodGet, Path: "/api/workspaces", Workspace: ""},
		{Method: http.MethodGet, Path: "/api/issues/" + kfWsIssueB + "/comments", Workspace: kfWsB},
	}
	if got := fake.snapshot(); !reflect.DeepEqual(got, want) {
		t.Fatalf("request sequence drift\n got: %+v\nwant: %+v", got, want)
	}
}

// 安全矩阵 #1/#4：资源在别人工作区（C）时，只遍历本人 A、B，最终 fail-closed，
// 不回退默认工作区，也不泄露 C 是否存在。
func TestKfWorkspaceResolver_AllNotFoundIsFailClosed(t *testing.T) {
	home := setTestHome(t)
	t.Setenv("XUANGENE_TOKEN", "test-token")
	kfWsWriteConfig(t, home, kfWsA)

	fake, _ := kfWsNewServer(t, func(method, path, ws string) (int, any) {
		if method == http.MethodGet && path == "/api/workspaces" {
			return http.StatusOK, kfWsWorkspaces()
		}
		return http.StatusNotFound, nil
	})

	err := runIssueGet(kfWsIssueGetCmd(), []string{kfWsIssueB})
	if err == nil {
		t.Fatal("expected an error when no workspace has the resource")
	}
	var notFound *kfResourceWorkspaceNotFoundError
	if !errors.As(err, &notFound) {
		t.Fatalf("error must be the unified not-found, got %T: %v", err, err)
	}
	if !strings.Contains(err.Error(), "不在你的任何工作区") {
		t.Fatalf("error must state the unified conclusion, got: %v", err)
	}
	// 契约：改造前 issue get 的 404 是 ExitNotFound(4)，全 404 不能变成 1。
	if code := cli.ExitCodeFor(err); code != cli.ExitNotFound {
		t.Fatalf("exit code = %d, want ExitNotFound(%d)", code, cli.ExitNotFound)
	}

	calls := fake.snapshot()
	if len(calls) != 3 {
		t.Fatalf("want hint(A) + workspace list + A/B sweep, got %+v", calls)
	}
	if calls[1].Path != "/api/workspaces" {
		t.Fatalf("workspace list must be fetched once, in the middle, got %+v", calls)
	}
	for _, call := range []kfWsCall{calls[0], calls[2]} {
		if call.Path != "/api/issues/"+kfWsIssueB || (call.Workspace != kfWsA && call.Workspace != kfWsB) {
			t.Fatalf("sweep must stay inside the caller's workspaces, got %+v", calls)
		}
	}
}

// 401 / 403 / 5xx 都是「说不清」，必须中止；代理 502 不能被吞成一串 404，
// 403 也不能被当成「这个工作区没有」继续遍历。
func TestKfWorkspaceResolver_StopsOnNon404(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusBadGateway} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			home := setTestHome(t)
			t.Setenv("XUANGENE_TOKEN", "test-token")
			kfWsWriteConfig(t, home, kfWsA)

			fake, _ := kfWsNewServer(t, func(method, path, ws string) (int, any) {
				return status, nil
			})

			err := runIssueGet(kfWsIssueGetCmd(), []string{kfWsIssueB})
			if err == nil {
				t.Fatalf("%d must abort the resolution", status)
			}
			var httpErr *cli.HTTPError
			if !errors.As(err, &httpErr) || httpErr.StatusCode != status {
				t.Fatalf("error must surface %d as-is, got %T: %v", status, err, err)
			}
			if got := fake.snapshot(); len(got) != 1 {
				t.Fatalf("%d must stop after the first attempt, got %+v", status, got)
			}
		})
	}
}

// 写命令的顺序：先只读定位 issue，附件上传和评论 POST 都落在命中的工作区。
func TestKfWorkspaceResolver_CommentAddResolvesBeforeUpload(t *testing.T) {
	setTestHome(t)
	t.Setenv("XUANGENE_TOKEN", "test-token")
	t.Setenv("XUANGENE_WORKSPACE_ID", kfWsA)
	t.Chdir(t.TempDir())
	if err := os.WriteFile("out.txt", []byte("payload"), 0o644); err != nil {
		t.Fatalf("write attachment: %v", err)
	}

	fake, _ := kfWsNewServer(t, func(method, path, ws string) (int, any) {
		switch {
		case method == http.MethodGet && path == "/api/workspaces":
			return http.StatusOK, kfWsWorkspaces()
		case method == http.MethodGet && path == "/api/issues/"+kfWsIssueB:
			if ws == kfWsB {
				return http.StatusOK, map[string]any{"id": kfWsIssueB, "identifier": "INCE-2"}
			}
			return http.StatusNotFound, nil
		case method == http.MethodPost && path == "/api/upload-file":
			if ws != kfWsB {
				t.Errorf("attachment uploaded to workspace %q, want %q", ws, kfWsB)
			}
			return http.StatusOK, map[string]any{"id": "att-kf-ws"}
		case method == http.MethodPost && path == "/api/issues/"+kfWsIssueB+"/comments":
			if ws != kfWsB {
				t.Errorf("comment posted to workspace %q, want %q", ws, kfWsB)
			}
			return http.StatusOK, map[string]any{"id": "comment-kf-ws"}
		}
		return http.StatusNotFound, nil
	})

	cmd := newIssueCommentAddTestCmd()
	_ = cmd.Flags().Set("content", "hello")
	_ = cmd.Flags().Set("attachment", "out.txt")
	if _, err := captureStdout(t, func() error { return runIssueCommentAdd(cmd, []string{kfWsIssueB}) }); err != nil {
		t.Fatalf("runIssueCommentAdd: %v", err)
	}

	var uploads, comments int
	for _, call := range fake.snapshot() {
		switch {
		case call.Method == http.MethodPost && call.Path == "/api/upload-file":
			uploads++
		case call.Method == http.MethodPost && call.Path == "/api/issues/"+kfWsIssueB+"/comments":
			comments++
		}
	}
	if uploads != 1 || comments != 1 {
		t.Fatalf("want exactly one upload + one comment, got %+v", fake.snapshot())
	}
}

// 显式 --workspace-id 是权威：只发一次请求，404 原样，不进入遍历。
func TestKfWorkspaceResolver_ExplicitFlagSkipsDiscovery(t *testing.T) {
	setTestHome(t)
	t.Setenv("XUANGENE_TOKEN", "test-token")

	fake, _ := kfWsNewServer(t, func(method, path, ws string) (int, any) {
		return http.StatusNotFound, nil
	})

	cmd := kfWsIssueGetCmd()
	cmd.Flags().String("workspace-id", "", "")
	if err := cmd.Flags().Set("workspace-id", kfWsC); err != nil {
		t.Fatalf("set --workspace-id: %v", err)
	}

	err := runIssueGet(cmd, []string{kfWsIssueB})
	if err == nil {
		t.Fatal("expected the explicit workspace 404 to be reported")
	}
	var httpErr *cli.HTTPError
	if !errors.As(err, &httpErr) || httpErr.StatusCode != http.StatusNotFound {
		t.Fatalf("404 must be reported as-is, got %T: %v", err, err)
	}
	want := []kfWsCall{{Method: http.MethodGet, Path: "/api/issues/" + kfWsIssueB, Workspace: kfWsC}}
	if got := fake.snapshot(); !reflect.DeepEqual(got, want) {
		t.Fatalf("explicit workspace must not probe\n got: %+v\nwant: %+v", got, want)
	}
}

// daemon 任务上下文（mat_ token）已绑定工作区：只执行一次，不拉工作区列表。
// 资源不在 token 的工作区时必须失败，而不是去探测别的成员工作区。
func TestKfWorkspaceResolver_DaemonContextSkipsDiscovery(t *testing.T) {
	setTestHome(t)
	t.Setenv("XUANGENE_TASK_ID", "task-kf-ws")
	t.Setenv("XUANGENE_AGENT_ID", "agent-kf-ws")
	t.Setenv("XUANGENE_TOKEN", "mat_test-token")
	t.Setenv("XUANGENE_WORKSPACE_ID", kfWsB)

	fake, _ := kfWsNewServer(t, func(method, path, ws string) (int, any) {
		switch {
		case method == http.MethodGet && path == "/api/workspaces":
			return http.StatusOK, kfWsWorkspaces()
		case method == http.MethodGet && path == "/api/issues/"+kfWsIssueB:
			if ws == kfWsA {
				return http.StatusOK, map[string]any{"id": kfWsIssueB}
			}
			return http.StatusNotFound, nil
		}
		return http.StatusNotFound, nil
	})

	err := runIssueGet(kfWsIssueGetCmd(), []string{kfWsIssueB})
	if err == nil {
		t.Fatal("daemon context must not fall back to other workspaces")
	}
	want := []kfWsCall{{Method: http.MethodGet, Path: "/api/issues/" + kfWsIssueB, Workspace: kfWsB}}
	if got := fake.snapshot(); !reflect.DeepEqual(got, want) {
		t.Fatalf("daemon context must not discover workspaces\n got: %+v\nwant: %+v", got, want)
	}
}
