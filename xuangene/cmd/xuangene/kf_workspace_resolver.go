package main

// 资源级工作区解析（2026-12-09 客户定稿）：命令只带资源 UUID，由 CLI 自己找出
// 它属于哪个工作区。
//
// 背景：犇马拉起的 agent 进程拿不到可信的 workspace（OpenCode 单进程共享 env），
// CLI 回退到 ~/.xuangene/config.json 的全局偏好，第二个工作区的 issue 直接 404。
//
// 安全边界（不可放宽）：
//   - 候选集合**只能**来自 GET /api/workspaces（本人的成员关系）。用户输入的工作区
//     id 不能当候选——那等于用输入扩大探测范围。
//   - 只有 404 表示「换下一个」；401/403/5xx/网络错误/JSON 解析失败一律中止并原样
//     上报，代理 502 不能被吞成「资源不存在」。
//   - 全不命中时对外只有一条结论，不区分「在别的租户里存在」与「不存在」。

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/spf13/cobra"

	"github.com/xuangene/xuangene/server/internal/cli"
)

// kfResourceWorkspaceNotFoundError 表示资源在本人所有工作区里都探测不到。
// 带资源描述，调用方可以原样输出，也可以换成自己的契约文案（task 类）。
type kfResourceWorkspaceNotFoundError struct {
	Resource string
}

func (e *kfResourceWorkspaceNotFoundError) Error() string {
	return fmt.Sprintf("%s 不在你的任何工作区（或本机无权访问）", e.Resource)
}

// ExitCode 保持改造前的退出码契约：资源级 404 仍是 not-found(4)，不是 generic(1)。
// （全 404 时链条里已没有 *HTTPError，cli.ExitCodeFor 会优先读这个接口。）
func (e *kfResourceWorkspaceNotFoundError) ExitCode() int { return cli.ExitNotFound }

// kfResolveResourceWorkspace 解析资源所属工作区。
//
// probe 用给定工作区执行一次只读探测：读命令的探测就是执行本身，写命令的探测
// 走只读接口（issue get / task show / collab get）。返回命中的工作区；调用方
// 用它构造后续请求的 client。
//
//   - --workspace-id 显式给出：权威，只执行一次，失败原样上报（不探测）。
//   - daemon 任务上下文：mat_ token 已绑定工作区，只执行一次。
//   - 其余：config/env 的 workspace 只当 hint（先试一次），404 必须继续遍历本人
//     工作区——把 hint 当上下文短路探测正是这次 404 的根因。
func kfResolveResourceWorkspace(ctx context.Context, cmd *cobra.Command, client *cli.APIClient,
	resource string, probe func(ws string) error) (string, error) {
	explicit := cmd != nil && cmd.Flags().Changed("workspace-id") && client.WorkspaceID != ""
	if explicit || inDaemonManagedExecutionContext() {
		if err := probe(client.WorkspaceID); err != nil {
			return "", err
		}
		return client.WorkspaceID, nil
	}

	// config/env 的 workspace 只当 hint：先试一次提速，404 必须继续遍历。
	// 把 hint 当上下文短路探测正是这次第二工作区 404 的根因。
	hint := strings.TrimSpace(client.WorkspaceID)
	seen := make(map[string]bool, 4)
	if hint != "" {
		seen[hint] = true
		if err := probe(hint); err == nil {
			return hint, nil
		} else if !kfIsWorkspaceMiss(err) {
			return "", err
		}
	}

	// hint 没命中（或没有 hint）才拉候选：候选只来自本人成员关系。
	// /api/workspaces 不按工作区路由，显式清掉 header。
	listClient := *client
	listClient.WorkspaceID = ""
	var workspaces []workspaceSummary
	if err := listClient.GetJSON(ctx, "/api/workspaces", &workspaces); err != nil {
		return "", fmt.Errorf("list workspaces: %w", err)
	}
	for _, ws := range workspaces {
		if seen[ws.ID] || strings.TrimSpace(ws.ID) == "" {
			continue
		}
		seen[ws.ID] = true
		if err := probe(ws.ID); err == nil {
			return ws.ID, nil
		} else if !kfIsWorkspaceMiss(err) {
			return "", err
		}
	}
	return "", &kfResourceWorkspaceNotFoundError{Resource: resource}
}

// kfIsWorkspaceMiss 只把 404 当作「这个工作区没有该资源」。403/401/5xx/网络错误
// 都是「说不清」，不能继续遍历。
func kfIsWorkspaceMiss(err error) bool {
	var httpErr *cli.HTTPError
	return errors.As(err, &httpErr) && httpErr.StatusCode == http.StatusNotFound
}

// kfClientWithWorkspace 复制一份 client 并换工作区：探测候选时不污染原 client
// （原 client 的 WorkspaceID 还要当 hint 用）。
func kfClientWithWorkspace(client *cli.APIClient, ws string) *cli.APIClient {
	c := *client
	c.WorkspaceID = ws
	return &c
}

// kfResourceRefIsUUID 判断资源引用是否是完整 UUID。只有 UUID 能跨工作区寻址：
// INCE-2 / #2 这类编号只在工作区内唯一，必须显式带工作区。
func kfResourceRefIsUUID(ref string) bool {
	return uuidRegexp.MatchString(strings.TrimSpace(ref))
}
