package main

// `xuangene project collab get <id>` —— 人机协同节点开工前指令调用的命令。
//
// 契约（docs/design/2026-12-08-项目协作规范-CLI输出契约精简.md）：无论服务端
// `/collab` 返回多少键，stdout 恒为三键——
//   project_name / project_description / project_collaboration_guidelines。
// 三个键恒存在、恒 string、永不为 null。CLI 只做键投影，正文由服务端拼好
// （CLI 里不出现 "\n\n"、不认识 Git/Team Norms 段）。

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

func kfProjectCollabGetTestCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "get"}
	cmd.Flags().String("workspace-id", "", "")
	cmd.Flags().String("output", "json", "")
	return cmd
}

func TestKfProjectCollabGetProjectsThreeKeys(t *testing.T) {
	const projectID = "1a2b3c4d-0003-4000-8000-000000000042"
	setTestHome(t)
	t.Setenv("XUANGENE_TOKEN", "mul_test-token")
	t.Setenv("XUANGENE_WORKSPACE_ID", "ws-test")

	const guidelines = "## Git Collaboration\n\n- 推 dev\n\n## Team Norms\n\n- 提交前跑 go test"
	var gotPath, gotAuth, gotWorkspace string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		gotWorkspace = r.Header.Get("X-Workspace-ID")
		// 返回完整旧形状：CLI 必须自己把 30 个键投影成 3 个。
		_ = json.NewEncoder(w).Encode(map[string]any{
			"mode":          "trunk_based",
			"trunk_branch":  "dev",
			"repos":         []any{map[string]any{"id": "r1", "url": "https://example.test/repo.git"}},
			"repos_section": "## Repositories\n\n- https://example.test/repo.git\n",
			"git_guide":     map[string]any{"enabled": true, "rendered": "## Git Collaboration\n\n- 推 dev"},
			"memory": map[string]any{
				"agentwiki":  map[string]any{"space_id": ""},
				"team_norms": "- 提交前跑 go test",
				"rendered":   "## Team Norms\n\n- 提交前跑 go test",
			},
			"project_name":                     "历史故事项目",
			"project_description":              "",
			"project_collaboration_guidelines": guidelines,
		})
	}))
	defer srv.Close()
	t.Setenv("XUANGENE_SERVER_URL", srv.URL)

	out, err := captureStdout(t, func() error {
		return runKfProjectCollabGet(kfProjectCollabGetTestCmd(), []string{projectID})
	})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if gotPath != "/api/kf/projects/"+projectID+"/collab" {
		t.Fatalf("request path = %q, want the collab endpoint", gotPath)
	}
	// workspace 由 APIClient 统一塞 header，不需要命令自己拼 query。
	if gotWorkspace != "ws-test" {
		t.Fatalf("X-Workspace-ID = %q, want ws-test", gotWorkspace)
	}
	if gotAuth != "Bearer mul_test-token" {
		t.Fatalf("Authorization = %q", gotAuth)
	}

	var got map[string]any
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("stdout is not a JSON object: %v\n%s", err, out)
	}
	if len(got) != 3 {
		t.Fatalf("stdout must carry exactly three keys, got %d: %v", len(got), got)
	}
	for _, key := range []string{"project_name", "project_description", "project_collaboration_guidelines"} {
		value, present := got[key]
		if !present {
			t.Fatalf("stdout is missing %q: %s", key, out)
		}
		if _, isString := value.(string); !isString {
			t.Fatalf("%q = %#v, want a string (never null)", key, value)
		}
	}
	// 旧键一个都不许出现：agent 只该面对契约三键。
	for _, old := range []string{"mode", "trunk_branch", "repos", "repos_section", "git_guide", "memory"} {
		if _, leaked := got[old]; leaked {
			t.Fatalf("stdout leaked the internal key %q: %s", old, out)
		}
	}
	if strings.Contains(out, "null") {
		t.Fatalf("stdout must never contain null:\n%s", out)
	}
	if got["project_name"] != "历史故事项目" || got["project_description"] != "" {
		t.Fatalf("name/description = %#v/%#v", got["project_name"], got["project_description"])
	}
	// 正文原样透传：CLI 不重渲染，逐字相等。
	if got["project_collaboration_guidelines"] != guidelines {
		t.Fatalf("guidelines = %#v, want the server text verbatim", got["project_collaboration_guidelines"])
	}
}

// 只支持 json：假装支持 table 会让调用方拿到一份「看起来像表格的 JSON」。
func TestKfProjectCollabGetRejectsTableOutput(t *testing.T) {
	cmd := kfProjectCollabGetTestCmd()
	_ = cmd.Flags().Set("output", "table")
	err := runKfProjectCollabGet(cmd, []string{"1a2b3c4d-0003-4000-8000-000000000042"})
	if err == nil || !strings.Contains(err.Error(), "only json") {
		t.Fatalf("expected an only-json error, got %v", err)
	}
}

func TestKfProjectCollabGetRequiresOneArg(t *testing.T) {
	if err := kfProjectCollabGetCmd.Args(kfProjectCollabGetCmd, nil); err == nil {
		t.Fatal("missing project id must be rejected before any request")
	}
	if err := kfProjectCollabGetCmd.Args(kfProjectCollabGetCmd, []string{"a", "b"}); err == nil {
		t.Fatal("extra args must be rejected")
	}
	if err := kfProjectCollabGetCmd.Args(kfProjectCollabGetCmd, []string{"a"}); err != nil {
		t.Fatalf("one arg must be accepted: %v", err)
	}
}

// 命令必须挂在 project 下面：协议里写的是 xuangene project collab get。
func TestKfProjectCollabCmdIsWired(t *testing.T) {
	parent := kfChildCommand(projectCmd, "collab")
	if parent == nil {
		t.Fatal("projectCmd must have a `collab` subcommand")
	}
	if kfChildCommand(parent, "get") == nil {
		t.Fatal("`project collab` must have a `get` subcommand")
	}
}
