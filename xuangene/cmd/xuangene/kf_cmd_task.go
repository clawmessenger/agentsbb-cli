package main

// 人机协同任务 CLI（W4）：task list / show / claim / bind。
// 契约见 docs/design/2026-12-01-人机协同节点-集成2-设计.md §3.2。
//
// 失败形状是契约的一部分：stdout 必空、stderr 只有一行 JSON、
// 退出码 2/3/4/5/6 与 code 一一对应（1 留给 cobra，不表达业务含义）。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"text/tabwriter"

	"github.com/google/uuid"
	"github.com/spf13/cobra"

	"github.com/xuangene/xuangene/server/internal/cli"
)

var taskCmd = &cobra.Command{
	Use:   "task",
	Short: "Work with human-collab tasks",
}

var taskListCmd = &cobra.Command{
	Use:   "list",
	Short: "List human-collab tasks on this machine",
	RunE:  runKfTaskList,
}

var taskShowCmd = &cobra.Command{
	Use:   "show <taskId>",
	Short: "Show one human-collab task",
	RunE:  runKfTaskShow,
}

var taskClaimCmd = &cobra.Command{
	Use:   "claim <taskId>",
	Short: "Claim a task on this machine (idempotent)",
	RunE:  runKfTaskClaim,
}

var taskBindCmd = &cobra.Command{
	Use:   "bind <taskId> --session <sid> --dir <path> --prompt-dispatched=<bool> [--rebind]",
	Short: "Bind a task to a session, or release it with --session=",
	Long: `Bind a claimed task to the session that picked it up.

Same sessionId is idempotent: the directory may be updated and
promptDispatched may move false -> true, never the other way. Binding a
running task to a different session needs --rebind, so a late retry cannot
overwrite a session that was already replaced.

--session= (empty) is the only way to put a task back to pending, and it only
works on claimed tasks. It resets session, directory, claimedAt and the
rebind fields; input_data and issue_id are left alone.`,
	RunE: runKfTaskBind,
}

func init() {
	taskCmd.AddCommand(taskListCmd, taskShowCmd, taskClaimCmd, taskBindCmd)
	taskListCmd.Flags().String("kind", "human-collab", "Task kind (only human-collab today)")
	taskListCmd.Flags().String("since", "30d", "Completed window, e.g. 30d or 24h (only affects completed)")
	taskListCmd.Flags().Int("limit", 200, "Max completed items (only affects completed)")
	taskListCmd.Flags().String("output", "json", "Output format: json or table")
	taskShowCmd.Flags().Int("max-chars", 2000, "Truncate context.text to this many characters; 0 = full")
	taskShowCmd.Flags().String("output", "json", "Output format: json or table")
	taskClaimCmd.Flags().String("output", "json", "Output format: json or table")
	taskBindCmd.Flags().String("session", "", "Session id; empty means release back to pending")
	taskBindCmd.Flags().String("dir", "", "Working directory of the session")
	taskBindCmd.Flags().Bool("prompt-dispatched", false, "Whether the first prompt was actually delivered (false->true only)")
	taskBindCmd.Flags().Bool("rebind", false, "Take over a task that is already running in another session")
	taskBindCmd.Flags().String("output", "json", "Output format: json or table")
}

// ---------------------------------------------------------------------------
// 命令
// ---------------------------------------------------------------------------

func runKfTaskList(cmd *cobra.Command, args []string) error {
	if len(args) != 0 {
		return kfTaskUsage("task list 不接受位置参数")
	}
	daemonID, err := localDaemonID()
	if err != nil {
		return &kfTaskError{Message: err.Error(), Code: "internal"}
	}
	output, _ := cmd.Flags().GetString("output")

	var resp map[string]any
	if daemonID == "" {
		// unbound：本机从没跑过 daemon，没有 id 可查 —— 不请求服务端。
		resp = kfTaskUnboundBody()
	} else {
		client, cErr := newAPIClient(cmd)
		if cErr != nil {
			return kfTaskWrap(cErr)
		}
		q := url.Values{}
		q.Set("daemon_id", daemonID)
		if kind, _ := cmd.Flags().GetString("kind"); kind != "" {
			q.Set("kind", kind)
		}
		if since, _ := cmd.Flags().GetString("since"); since != "" {
			q.Set("since", since)
		}
		if limit, _ := cmd.Flags().GetInt("limit"); limit > 0 {
			q.Set("limit", strconv.Itoa(limit))
		}
		ctx, cancel := cli.APIContext(context.Background())
		defer cancel()
		// API 层失败一律报 server（exit 5），绝不伪装成 offline：
		// 报「daemon 离线」会让人去重启 daemon，而真正的修法可能是重新登录。
		if err := client.GetJSON(ctx, "/api/kf/tasks?"+q.Encode(), &resp); err != nil {
			return kfTaskWrap(err)
		}
	}

	if output == "json" {
		return cli.PrintJSON(os.Stdout, resp)
	}
	// 文本输出是最简形态：桶名 + 条数（犇马只用 JSON）。
	tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	for _, bucket := range []string{"pending", "claimed", "running", "completed"} {
		count := 0
		if arr, ok := resp[bucket].([]any); ok {
			count = len(arr)
		}
		fmt.Fprintf(tw, "%s\t%d\n", bucket, count)
	}
	return tw.Flush()
}

func runKfTaskShow(cmd *cobra.Command, args []string) error {
	if len(args) != 1 {
		return kfTaskUsage("task show 需要且只需要一个 taskId")
	}
	daemonID, err := localDaemonID()
	if err != nil {
		return &kfTaskError{Message: err.Error(), Code: "internal"}
	}
	if daemonID == "" {
		return kfTaskDaemonUnavailable()
	}
	client, err := newAPIClient(cmd)
	if err != nil {
		return kfTaskWrap(err)
	}
	maxChars, _ := cmd.Flags().GetInt("max-chars")
	if maxChars < 0 {
		return kfTaskUsage("--max-chars 不能小于 0")
	}
	path := kfTaskShowPath(args[0], daemonID, maxChars)

	ctx, cancel := cli.APIContext(context.Background())
	defer cancel()
	var resp map[string]any
	// 探测即执行：任务可能属于其它工作区，默认工作区不该挡住它。
	if _, wsErr := kfResolveResourceWorkspace(ctx, cmd, client, "task "+args[0], func(ws string) error {
		resp = nil
		return kfClientWithWorkspace(client, ws).GetJSON(ctx, path, &resp)
	}); wsErr != nil {
		return kfTaskWorkspaceError(wsErr)
	}

	output, _ := cmd.Flags().GetString("output")
	if output == "json" {
		return cli.PrintJSON(os.Stdout, resp)
	}
	fmt.Printf("taskId\t%s\n", strVal(resp, "taskId"))
	fmt.Printf("status\t%s\n", strVal(resp, "status"))
	fmt.Printf("nodeName\t%s\n", strVal(resp, "nodeName"))
	fmt.Printf("issueNumber\t%s\n", strVal(resp, "issueNumber"))
	return nil
}

func runKfTaskClaim(cmd *cobra.Command, args []string) error {
	if len(args) != 1 {
		return kfTaskUsage("task claim 需要且只需要一个 taskId")
	}
	daemonID, err := localDaemonID()
	if err != nil {
		return &kfTaskError{Message: err.Error(), Code: "internal"}
	}
	if daemonID == "" {
		return kfTaskDaemonUnavailable()
	}
	client, err := newAPIClient(cmd)
	if err != nil {
		return kfTaskWrap(err)
	}
	ctx, cancel := cli.APIContext(context.Background())
	defer cancel()

	// 写前先只读定位：claim 只对「本机 + 该任务所属工作区」有意义。
	ws, wsErr := kfResolveResourceWorkspace(ctx, cmd, client, "task "+args[0], func(ws string) error {
		var probe map[string]any
		return kfClientWithWorkspace(client, ws).GetJSON(ctx, kfTaskShowPath(args[0], daemonID, 0), &probe)
	})
	if wsErr != nil {
		return kfTaskWorkspaceError(wsErr)
	}
	client.WorkspaceID = ws

	var resp map[string]any
	path := "/api/kf/tasks/" + url.PathEscape(args[0]) + "/claim?daemon_id=" + url.QueryEscape(daemonID)
	if err := client.PostJSON(ctx, path, map[string]any{}, &resp); err != nil {
		return kfTaskWrap(err)
	}

	output, _ := cmd.Flags().GetString("output")
	if output == "json" {
		return cli.PrintJSON(os.Stdout, resp)
	}
	fmt.Printf("issueNumber\t%s\n", strVal(resp, "issueNumber"))
	fmt.Printf("nodeName\t%s\n", strVal(resp, "nodeName"))
	fmt.Printf("prompt\t%s\n", strVal(resp, "prompt"))
	return nil
}

func runKfTaskBind(cmd *cobra.Command, args []string) error {
	if len(args) != 1 {
		return kfTaskUsage("task bind 需要且只需要一个 taskId")
	}
	if !cmd.Flags().Changed("session") {
		return kfTaskUsage("task bind 需要 --session（释放传 --session=）")
	}
	session, _ := cmd.Flags().GetString("session")
	dir, _ := cmd.Flags().GetString("dir")
	promptDispatched, _ := cmd.Flags().GetBool("prompt-dispatched")
	promptDispatchedSet := cmd.Flags().Changed("prompt-dispatched")
	rebind, _ := cmd.Flags().GetBool("rebind")

	if session == "" {
		// 释放只带 --session=；多传的参数是用法错误，不静默忽略。
		if dir != "" || promptDispatchedSet || rebind {
			return kfTaskUsage("释放只带 --session=，不能同时带 --dir / --prompt-dispatched / --rebind")
		}
	} else {
		if dir == "" {
			return kfTaskUsage("task bind 需要 --dir")
		}
		if !promptDispatchedSet {
			return kfTaskUsage("task bind 需要 --prompt-dispatched=<true|false>")
		}
	}

	daemonID, err := localDaemonID()
	if err != nil {
		return &kfTaskError{Message: err.Error(), Code: "internal"}
	}
	if daemonID == "" {
		return kfTaskDaemonUnavailable()
	}
	client, err := newAPIClient(cmd)
	if err != nil {
		return kfTaskWrap(err)
	}
	body := map[string]any{
		"sessionId":        session,
		"directory":        dir,
		"promptDispatched": promptDispatched,
		"rebind":           rebind,
	}
	ctx, cancel := cli.APIContext(context.Background())
	defer cancel()

	// 写前先只读定位：bind 的读-改-写必须落在任务所属工作区。
	ws, wsErr := kfResolveResourceWorkspace(ctx, cmd, client, "task "+args[0], func(ws string) error {
		var probe map[string]any
		return kfClientWithWorkspace(client, ws).GetJSON(ctx, kfTaskShowPath(args[0], daemonID, 0), &probe)
	})
	if wsErr != nil {
		return kfTaskWorkspaceError(wsErr)
	}
	client.WorkspaceID = ws

	var resp map[string]any
	path := "/api/kf/tasks/" + url.PathEscape(args[0]) + "/bind?daemon_id=" + url.QueryEscape(daemonID)
	if err := client.PostJSON(ctx, path, body, &resp); err != nil {
		return kfTaskWrap(err)
	}

	output, _ := cmd.Flags().GetString("output")
	if output == "json" {
		return cli.PrintJSON(os.Stdout, resp)
	}
	fmt.Printf("taskId\t%s\n", strVal(resp, "taskId"))
	fmt.Printf("status\t%s\n", strVal(resp, "status"))
	fmt.Printf("sessionId\t%s\n", strVal(resp, "sessionId"))
	return nil
}

// kfTaskShowPath 是 `task show` 的读取路径；claim / bind 的写前探测也复用它，
// 保证探测和真实读取是同一个端点、同一组参数。
func kfTaskShowPath(taskID, daemonID string, maxChars int) string {
	q := url.Values{}
	q.Set("daemon_id", daemonID)
	q.Set("max_chars", strconv.Itoa(maxChars))
	return "/api/kf/tasks/" + url.PathEscape(taskID) + "?" + q.Encode()
}

// kfTaskWorkspaceError 把工作区解析错误换成人机协同任务的契约形状：
// 全部 404 仍是 not-found（exit 6），但要说明「可能属于其它工作区」；其余错误
// 原样归一到 kfTaskWrap（401/403/5xx 不能被吞成「任务不存在」）。
func kfTaskWorkspaceError(err error) error {
	var notFound *kfResourceWorkspaceNotFoundError
	if errors.As(err, &notFound) {
		return &kfTaskError{
			Message: "这个任务不在这台机器上，可能已被删除、换了机器，或属于其它工作区",
			Code:    "not-found",
		}
	}
	return kfTaskWrap(err)
}

// ---------------------------------------------------------------------------
// 失败形状：code 与退出码一一对应
// ---------------------------------------------------------------------------

type kfTaskHolder struct {
	DaemonID   string `json:"daemonId"`
	DaemonName string `json:"daemonName,omitempty"`
	SessionID  string `json:"sessionId,omitempty"`
}

type kfTaskError struct {
	Message    string        `json:"error"`
	Code       string        `json:"code"`
	TaskStatus string        `json:"taskStatus,omitempty"`
	Holder     *kfTaskHolder `json:"holder,omitempty"`
}

func (e *kfTaskError) Error() string { return e.Message }

func kfTaskUsage(msg string) error { return &kfTaskError{Message: msg, Code: "usage"} }

func kfTaskDaemonUnavailable() error {
	return &kfTaskError{Message: "本机没有 daemon.id，先启动一次 daemon", Code: "daemon-unavailable"}
}

// kfTaskWrap 把请求失败归一成契约里的 code：服务端结构化错误原样透传，
// 否则按 HTTP 状态分档（404 = 任务不在这台机器上，400 = 用法）。
func kfTaskWrap(err error) error {
	var httpErr *cli.HTTPError
	if errors.As(err, &httpErr) {
		var body kfTaskError
		if json.Unmarshal([]byte(httpErr.Body), &body) == nil && body.Code != "" {
			return &body
		}
		switch httpErr.StatusCode {
		case http.StatusNotFound:
			return &kfTaskError{Message: "这个任务不在这台机器上，可能已被删除或换了机器", Code: "not-found"}
		case http.StatusBadRequest:
			return &kfTaskError{Message: httpErr.Error(), Code: "usage"}
		}
		return &kfTaskError{Message: httpErr.Error(), Code: "server"}
	}
	return &kfTaskError{Message: err.Error(), Code: "server"}
}

func kfTaskExitCode(code string) int {
	switch code {
	case "usage":
		return 2
	case "conflict":
		return 3
	case "daemon-unavailable":
		return 4
	case "server":
		return 5
	case "not-found":
		return 6
	default:
		return 1
	}
}

// kfTaskWriteError 是 stderr 的唯一写法：一行 JSON + 换行，返回退出码。
// main 和 golden 生成器都走它，保证「golden 里的 stderr」与真实 stderr 逐字节相同。
func kfTaskWriteError(w io.Writer, err error) int {
	body, code := kfTaskErrorBody(err)
	_ = json.NewEncoder(w).Encode(body)
	return code
}

// kfTaskErrorBody 是过滤后的输出形状；非 kfTaskError 只可能来自 cobra 的参数/标志解析，
// 那属于用法错误。
func kfTaskErrorBody(err error) (kfTaskError, int) {
	var taskErr *kfTaskError
	if errors.As(err, &taskErr) {
		return *taskErr, kfTaskExitCode(taskErr.Code)
	}
	return kfTaskError{Message: err.Error(), Code: "usage"}, kfTaskExitCode("usage")
}

// kfInvokedTaskCommand 判断这次调用是否落在 task / workflow 子树下（main 用它接管失败输出）。
func kfInvokedTaskCommand(args []string) bool {
	return len(args) > 1 && (args[1] == "task" || args[1] == "workflow")
}

// ---------------------------------------------------------------------------
// 本机身份
// ---------------------------------------------------------------------------

// kfTaskUnboundBody 是本机没有 daemon.id 时的输出：四态里的 unbound 是客户端的判断，
// 服务端拿不到这个信息（没有 id 就不该请求）。四个桶必须是 []，不是 null。
func kfTaskUnboundBody() map[string]any {
	return map[string]any{
		"daemon":    map[string]any{"id": nil, "name": nil, "status": "unbound"},
		"runtimes":  []any{},
		"pending":   []any{},
		"claimed":   []any{},
		"running":   []any{},
		"completed": []any{},
	}
}

// localDaemonID 只读解析本机 daemon id：XUANGENE_DAEMON_ID > ~/.xuangene/daemon.id。
// **绝不调用 daemon.EnsureDaemonID** —— 它会为从没跑过 daemon 的机器凭空创建
// daemon.id，让 task list 永远报 detached 而不是 unbound（用户被指去重新选运行时）。
// shortcut: 暂时没有 --daemon-id override；需要「查另一台机器的任务」时再加。
func localDaemonID() (string, error) {
	if id := strings.TrimSpace(os.Getenv("XUANGENE_DAEMON_ID")); id != "" {
		return id, nil
	}
	dir, err := cli.ProfileDir("")
	if err != nil {
		return "", err
	}
	data, err := os.ReadFile(filepath.Join(dir, "daemon.id"))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
		return "", fmt.Errorf("read daemon id: %w", err)
	}
	id := strings.TrimSpace(string(data))
	if _, err := uuid.Parse(id); err != nil {
		// 损坏的文件按「没绑定」处理：daemon 下次启动会重新生成。
		return "", nil
	}
	return id, nil
}
