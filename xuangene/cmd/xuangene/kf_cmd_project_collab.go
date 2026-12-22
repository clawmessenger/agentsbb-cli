package main

// `xuangene project collab get <id>`：项目协作规范的只读查询。人机协同节点的
// 「开工前读取项目协作规范」指令调的就是它。
//
// 设计依据：docs/design/2026-12-08-项目协作规范-CLI输出契约精简.md（取代 12-07
// 那单的输出形状；注入点与无条件注入等结论不变）。
//
// 输出恒为三键：project_name / project_description / project_collaboration_guidelines。
// 这是「键投影」不是「重新渲染」：正文（git 段 → 空行 → memory 段）由服务端的
// kfProjectCollabGuidelines 拼好，CLI 不认识任何段、不出现 "\n\n"。
//
// 为什么不改 /collab 的响应形状：那个端点同时是协作 tab 与 PATCH 回包的契约。
// 只增键 + CLI 投影是零风险路径。

import (
	"context"
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"github.com/xuangene/xuangene/server/internal/cli"
)

// kfProjectCollabOutput 是对外契约，字段顺序即输出顺序。全部 string 且不带
// omitempty：缺失与空串是两种含义，调用方只该看值、不该判「键在不在」。
type kfProjectCollabOutput struct {
	ProjectName                    string `json:"project_name"`
	ProjectDescription             string `json:"project_description"`
	ProjectCollaborationGuidelines string `json:"project_collaboration_guidelines"`
}

var kfProjectCollabCmd = &cobra.Command{
	Use:   "collab",
	Short: "Project collaboration guidelines (name, description, guidelines text)",
}

var kfProjectCollabGetCmd = &cobra.Command{
	Use:   "get <id>",
	Short: "Print a project's name, description and collaboration guidelines as JSON",
	Args:  exactArgs(1),
	RunE:  runKfProjectCollabGet,
}

func init() {
	kfProjectCollabCmd.AddCommand(kfProjectCollabGetCmd)
	kfProjectCollabGetCmd.Flags().String("output", "json", "Output format: only json")
}

func runKfProjectCollabGet(cmd *cobra.Command, args []string) error {
	// 唯一支持的格式。假装支持 table 只会让调用方拿到一份「看起来像表格的 JSON」。
	if output, _ := cmd.Flags().GetString("output"); output != "json" {
		return fmt.Errorf("unsupported --output %q: only json is supported", output)
	}

	client, err := newAPIClient(cmd)
	if err != nil {
		return err
	}
	ctx, cancel := cli.APIContext(context.Background())
	defer cancel()

	// 完整 UUID 直接短路；短前缀会去拉 /api/projects?workspace_id=，
	// 而 task context 下没有可用的 workspace 配置（见 cmd_id_resolver.go）。
	projectRef, err := resolveProjectID(ctx, client, args[0])
	if err != nil {
		return fmt.Errorf("resolve project: %w", err)
	}

	// 服务端响应里有约 30 个键（tab 与 PATCH 共用），解到这里只剩契约三键
	// （多余键由 encoding/json 忽略，缺键则是空串）。
	var payload kfProjectCollabOutput
	if kfResourceRefIsUUID(args[0]) {
		// 探测即执行：命中哪个工作区就用哪个工作区的响应。
		if _, err := kfResolveResourceWorkspace(ctx, cmd, client, "project "+projectRef.ID, func(ws string) error {
			payload = kfProjectCollabOutput{}
			return kfClientWithWorkspace(client, ws).GetJSON(ctx, "/api/kf/projects/"+projectRef.ID+"/collab", &payload)
		}); err != nil {
			return fmt.Errorf("get project collaboration settings: %w", err)
		}
	} else if err := client.GetJSON(ctx, "/api/kf/projects/"+projectRef.ID+"/collab", &payload); err != nil {
		return fmt.Errorf("get project collaboration settings: %w", err)
	}
	return cli.PrintJSON(os.Stdout, payload)
}
