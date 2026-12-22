package main

// 人机协同智能体团队消息 CLI：workflow structure / message send/reply/list。
// 失败形状复用 task 子树的 kfTaskError 契约（stdout 空、stderr 一行 JSON、
// 退出码 2/3/4/5/6 与 code 一一对应）。

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"text/tabwriter"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/spf13/cobra"

	"github.com/xuangene/xuangene/server/internal/cli"
)

const kfAgentMessageMaxContentRunes = 4000

var kfWorkflowCmd = &cobra.Command{
	Use:   "workflow",
	Short: "Inspect the current workflow run and message other agents",
	// subHelpTemplate renders Short + Example only (not Long), so parent context lives here.
	Example: `  # Every workflow subcommand needs --issue <issueId> and --workspace-id <ws>
  # (or XUANGENE_WORKSPACE_ID; required in agent execution context).
  xuangene workflow structure --issue <issueId> --workspace-id <ws> --output json
  xuangene workflow message send --issue <issueId> --workspace-id <ws> --to <agentId> --content "hello"
  xuangene workflow message list --issue <issueId> --workspace-id <ws> --output json

  # Failure contract: stdout is empty; stderr is one JSON line {error, code}.
  # Exit codes: 2 usage, 3 conflict, 4 daemon-unavailable, 5 server, 6 not-found.`,
}

var kfWorkflowStructureCmd = &cobra.Command{
	Use:   "structure",
	Short: "Show workflow structure and communicable agents for an issue",
	Long: `Inspect the current workflow run and list agents you can communicate with.

Requirements:
  - --issue <issueId>: issue bound to this agent's human-collab task (UUID)
  - --workspace-id <ws>: workspace ID, or set XUANGENE_WORKSPACE_ID; required in agent context
  - Read-only; works even after the run reaches a terminal status

Response (JSON):
  { workflow, run, self, agents[], nodes[], edges[] }
  - agents[]: communicable human-collab agents; use agentId as --to for message send
  - nodes[]: communicable=false with notCommunicableReason=subflow_internal cannot receive messages

Failure contract:
  stdout is empty; stderr is one JSON line {error, code}.
  Exit codes: 2 usage, 3 conflict, 4 daemon-unavailable, 5 server, 6 not-found.`,
	Example: `  xuangene workflow structure --issue <issueId> --workspace-id <ws> --output json`,
	RunE:    runKfWorkflowStructure,
}

var kfWorkflowMessageCmd = &cobra.Command{
	Use:   "message",
	Short: "Send, reply to, or list team messages",
	Example: `  # --issue <issueId> identifies this agent's human-collab task and
  # --workspace-id <ws> (or XUANGENE_WORKSPACE_ID) is required in agent context.
  xuangene workflow message send --issue <issueId> --workspace-id <ws> --to <agentId> --content "text"
  xuangene workflow message reply <messageId> --issue <issueId> --workspace-id <ws> --content-file reply.txt
  xuangene workflow message list --issue <issueId> --workspace-id <ws> --limit 50 --output json

  # Failure contract: stdout is empty; stderr is one JSON line {error, code}.
  # Exit codes: 2 usage, 3 conflict, 4 daemon-unavailable, 5 server, 6 not-found.`,
}

var kfWorkflowMessageSendCmd = &cobra.Command{
	Use:   "send",
	Short: "Send a team message to another agent",
	Long: `Send a team message to another communicable agent in the same workflow run.

Requirements:
  - --issue <issueId>: issue bound to this agent's human-collab task (UUID)
  - --workspace-id <ws>: workspace ID, or set XUANGENE_WORKSPACE_ID; required in agent context
  - --to <agentId>: target from "workflow structure" agents[].agentId (UUID)
  - --content <text> or --content-file <path>: exactly one; verbatim UTF-8 body, max 4000 runes
  - --reply-to <messageId>: optional; only for a message addressed to you; if --to is also
    given it must equal the original sender
  - --message-id <uuid>: optional idempotency key (generated when omitted); replaying the same
    messageId with the same payload returns the existing message

Response (JSON):
  { messageId, to: { agentId, name }, status: "queued", targetSessionBound }

Failure contract:
  stdout is empty; stderr is one JSON line {error, code}.
  Exit codes: 2 usage, 3 conflict, 4 daemon-unavailable, 5 server, 6 not-found.`,
	Example: `  xuangene workflow message send --issue <issueId> --workspace-id <ws> --to <agentId> --content "hello"
  xuangene workflow message send --issue <issueId> --workspace-id <ws> --to <agentId> --content-file msg.txt --message-id <uuid>`,
	RunE: runKfWorkflowMessageSend,
}

var kfWorkflowMessageReplyCmd = &cobra.Command{
	Use:   "reply <messageId>",
	Short: "Reply to a team message",
	Long: `Reply to a team message addressed to this agent.

Requirements:
  - <messageId>: original message ID (UUID); the original message must be addressed to you
    and sent by a communicable human-collab agent
  - --issue <issueId>: issue bound to this agent's human-collab task (UUID)
  - --workspace-id <ws>: workspace ID, or set XUANGENE_WORKSPACE_ID; required in agent context
  - --content <text> or --content-file <path>: exactly one; verbatim UTF-8 body, max 4000 runes
  - --message-id <uuid>: optional idempotency key (generated when omitted)

Response (JSON):
  { messageId, to: { agentId, name }, status: "queued", targetSessionBound }

Failure contract:
  stdout is empty; stderr is one JSON line {error, code}.
  Exit codes: 2 usage, 3 conflict, 4 daemon-unavailable, 5 server, 6 not-found.`,
	Example: `  xuangene workflow message reply <messageId> --issue <issueId> --workspace-id <ws> --content "收到"
  xuangene workflow message reply <messageId> --issue <issueId> --workspace-id <ws> --content-file reply.txt`,
	RunE: runKfWorkflowMessageReply,
}

var kfWorkflowMessageListCmd = &cobra.Command{
	Use:   "list",
	Short: "List team messages visible to this agent",
	Long: `List team messages sent or received by this agent in the current workflow run.

Requirements:
  - --issue <issueId>: issue bound to this agent's human-collab task (UUID)
  - --workspace-id <ws>: workspace ID, or set XUANGENE_WORKSPACE_ID; required in agent context
  - --limit <n>: max messages to return, default 50, max 200 (server clamps above 200)
  - Messages are returned oldest first for the latest n involving this agent

Response (JSON):
  { messages: [{ messageId, from: { agentId, name }, to: { agentId, name }, content,
    status, lastCode, lastError, retrySince, replyToId, createdAt, deliveredAt }] }

Failure contract:
  stdout is empty; stderr is one JSON line {error, code}.
  Exit codes: 2 usage, 3 conflict, 4 daemon-unavailable, 5 server, 6 not-found.`,
	Example: `  xuangene workflow message list --issue <issueId> --workspace-id <ws> --limit 50 --output json`,
	RunE:    runKfWorkflowMessageList,
}

func init() {
	kfWorkflowMessageCmd.AddCommand(kfWorkflowMessageSendCmd, kfWorkflowMessageReplyCmd, kfWorkflowMessageListCmd)
	kfWorkflowCmd.AddCommand(kfWorkflowStructureCmd, kfWorkflowMessageCmd)

	kfWorkflowStructureCmd.Flags().String("issue", "", "Issue ID of this agent's human-collab task (UUID; required)")
	kfWorkflowStructureCmd.Flags().String("output", "json", "Output format: json (primary) or table")

	kfWorkflowMessageSendCmd.Flags().String("issue", "", "Issue ID of this agent's human-collab task (UUID; required)")
	kfWorkflowMessageSendCmd.Flags().String("to", "", "Target agent ID from workflow structure agents[].agentId (UUID; required)")
	kfWorkflowMessageSendCmd.Flags().String("content", "", "Message body; mutually exclusive with --content-file; max 4000 runes")
	kfWorkflowMessageSendCmd.Flags().String("content-file", "", "Read verbatim UTF-8 message body from file; mutually exclusive with --content; max 4000 runes")
	kfWorkflowMessageSendCmd.Flags().String("reply-to", "", "Reply-to message ID (UUID); only for a message addressed to you; must match --to when both given")
	kfWorkflowMessageSendCmd.Flags().String("message-id", "", "Idempotency message ID (UUID); generated when omitted; replaying same ID+payload is safe")
	kfWorkflowMessageSendCmd.Flags().String("output", "json", "Output format: json (primary) or table")

	kfWorkflowMessageReplyCmd.Flags().String("issue", "", "Issue ID of this agent's human-collab task (UUID; required)")
	kfWorkflowMessageReplyCmd.Flags().String("content", "", "Message body; mutually exclusive with --content-file; max 4000 runes")
	kfWorkflowMessageReplyCmd.Flags().String("content-file", "", "Read verbatim UTF-8 message body from file; mutually exclusive with --content; max 4000 runes")
	kfWorkflowMessageReplyCmd.Flags().String("message-id", "", "Idempotency message ID (UUID); generated when omitted; replaying same ID+payload is safe")
	kfWorkflowMessageReplyCmd.Flags().String("output", "json", "Output format: json (primary) or table")

	kfWorkflowMessageListCmd.Flags().String("issue", "", "Issue ID of this agent's human-collab task (UUID; required)")
	kfWorkflowMessageListCmd.Flags().Int("limit", 50, "Max messages to return (default 50, max 200; oldest first)")
	kfWorkflowMessageListCmd.Flags().String("output", "json", "Output format: json (primary) or table")
}

func kfWorkflowClient(cmd *cobra.Command) (*cli.APIClient, error) {
	client, err := newAPIClient(cmd)
	if err != nil {
		return nil, kfTaskWrap(err)
	}
	if client.WorkspaceID == "" {
		return nil, kfTaskUsage("缺少 workspace：请传 --workspace-id 或设置 XUANGENE_WORKSPACE_ID")
	}
	return client, nil
}

func kfWorkflowOutputMode(cmd *cobra.Command) (string, error) {
	output, _ := cmd.Flags().GetString("output")
	if output != "json" && output != "table" {
		return "", kfTaskUsage("--output 只支持 json 或 table")
	}
	return output, nil
}

func kfWorkflowIssueFlag(cmd *cobra.Command) (string, error) {
	issueID, _ := cmd.Flags().GetString("issue")
	issueID = strings.TrimSpace(issueID)
	if issueID == "" {
		return "", kfTaskUsage("--issue 必填")
	}
	if _, err := uuid.Parse(issueID); err != nil {
		return "", kfTaskUsage("--issue 必须是合法的 UUID")
	}
	return issueID, nil
}

func kfWorkflowUUIDFlag(cmd *cobra.Command, flagName, label string) (string, bool, error) {
	val, _ := cmd.Flags().GetString(flagName)
	val = strings.TrimSpace(val)
	if val == "" {
		return "", false, nil
	}
	if _, err := uuid.Parse(val); err != nil {
		return "", false, kfTaskUsage(fmt.Sprintf("--%s 必须是合法的 UUID（%s）", flagName, label))
	}
	return val, true, nil
}

func kfWorkflowMessageID(cmd *cobra.Command) (string, error) {
	val, _ := cmd.Flags().GetString("message-id")
	val = strings.TrimSpace(val)
	if val == "" {
		return uuid.NewString(), nil
	}
	if _, err := uuid.Parse(val); err != nil {
		return "", kfTaskUsage("--message-id 必须是合法的 UUID")
	}
	return val, nil
}

func kfWorkflowContent(cmd *cobra.Command) (string, error) {
	hasContent := cmd.Flags().Changed("content")
	hasFile := cmd.Flags().Changed("content-file")
	if hasContent == hasFile {
		return "", kfTaskUsage("--content 与 --content-file 必须且只能传一个")
	}
	var content string
	if hasContent {
		content, _ = cmd.Flags().GetString("content")
	} else {
		path, _ := cmd.Flags().GetString("content-file")
		path = strings.TrimSpace(path)
		if path == "" {
			return "", kfTaskUsage("--content-file 不能为空")
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return "", kfTaskUsage("读取 --content-file 失败: " + err.Error())
		}
		content = string(data)
	}
	if strings.TrimSpace(content) == "" {
		return "", kfTaskUsage("消息正文不能为空")
	}
	if utf8.RuneCountInString(content) > kfAgentMessageMaxContentRunes {
		return "", kfTaskUsage(fmt.Sprintf("消息正文不能超过 %d 个字符", kfAgentMessageMaxContentRunes))
	}
	return content, nil
}

func runKfWorkflowStructure(cmd *cobra.Command, args []string) error {
	if len(args) != 0 {
		return kfTaskUsage("workflow structure 不接受位置参数")
	}
	output, err := kfWorkflowOutputMode(cmd)
	if err != nil {
		return err
	}
	issueID, err := kfWorkflowIssueFlag(cmd)
	if err != nil {
		return err
	}
	client, err := kfWorkflowClient(cmd)
	if err != nil {
		return err
	}
	ctx, cancel := cli.APIContext(context.Background())
	defer cancel()
	var resp map[string]any
	if err := client.GetJSON(ctx, "/api/kf/workflow-structure?issue_id="+url.QueryEscape(issueID), &resp); err != nil {
		return kfTaskWrap(err)
	}
	if output == "json" {
		return cli.PrintJSON(os.Stdout, resp)
	}
	self, _ := resp["self"].(map[string]any)
	agents, _ := resp["agents"].([]any)
	fmt.Printf("agentId\t%s\n", strVal(self, "agentId"))
	fmt.Printf("agents\t%d\n", len(agents))
	return nil
}

func runKfWorkflowMessageSend(cmd *cobra.Command, args []string) error {
	if len(args) != 0 {
		return kfTaskUsage("workflow message send 不接受位置参数")
	}
	output, err := kfWorkflowOutputMode(cmd)
	if err != nil {
		return err
	}
	issueID, err := kfWorkflowIssueFlag(cmd)
	if err != nil {
		return err
	}
	toID, err := cmd.Flags().GetString("to")
	if err != nil {
		return err
	}
	toID = strings.TrimSpace(toID)
	if toID == "" {
		return kfTaskUsage("--to 必填（目标 agentId，可用 workflow structure 查看）")
	}
	if _, err := uuid.Parse(toID); err != nil {
		return kfTaskUsage("--to 必须是合法的 agentId（UUID）")
	}
	replyToID, hasReplyTo, err := kfWorkflowUUIDFlag(cmd, "reply-to", "被回复的消息 ID")
	if err != nil {
		return err
	}
	messageID, err := kfWorkflowMessageID(cmd)
	if err != nil {
		return err
	}
	content, err := kfWorkflowContent(cmd)
	if err != nil {
		return err
	}
	client, err := kfWorkflowClient(cmd)
	if err != nil {
		return err
	}
	body := map[string]any{
		"issueId":   issueID,
		"messageId": messageID,
		"toAgentId": toID,
		"content":   content,
	}
	if hasReplyTo {
		body["replyToId"] = replyToID
	}
	ctx, cancel := cli.APIContext(context.Background())
	defer cancel()
	var resp map[string]any
	if err := client.PostJSON(ctx, "/api/kf/workflow-messages", body, &resp); err != nil {
		return kfTaskWrap(err)
	}
	return kfWorkflowPrintMessageResult(output, resp)
}

func runKfWorkflowMessageReply(cmd *cobra.Command, args []string) error {
	if len(args) != 1 {
		return kfTaskUsage("workflow message reply 需要且只需要一个 messageId")
	}
	replyToID := strings.TrimSpace(args[0])
	if _, err := uuid.Parse(replyToID); err != nil {
		return kfTaskUsage("messageId 必须是合法的 UUID")
	}
	output, err := kfWorkflowOutputMode(cmd)
	if err != nil {
		return err
	}
	issueID, err := kfWorkflowIssueFlag(cmd)
	if err != nil {
		return err
	}
	messageID, err := kfWorkflowMessageID(cmd)
	if err != nil {
		return err
	}
	content, err := kfWorkflowContent(cmd)
	if err != nil {
		return err
	}
	client, err := kfWorkflowClient(cmd)
	if err != nil {
		return err
	}
	body := map[string]any{
		"issueId":   issueID,
		"messageId": messageID,
		"replyToId": replyToID,
		"content":   content,
	}
	ctx, cancel := cli.APIContext(context.Background())
	defer cancel()
	var resp map[string]any
	if err := client.PostJSON(ctx, "/api/kf/workflow-messages", body, &resp); err != nil {
		return kfTaskWrap(err)
	}
	return kfWorkflowPrintMessageResult(output, resp)
}

func kfWorkflowPrintMessageResult(output string, resp map[string]any) error {
	if output == "json" {
		return cli.PrintJSON(os.Stdout, resp)
	}
	fmt.Printf("messageId\t%s\n", strVal(resp, "messageId"))
	fmt.Printf("status\t%s\n", strVal(resp, "status"))
	return nil
}

func runKfWorkflowMessageList(cmd *cobra.Command, args []string) error {
	if len(args) != 0 {
		return kfTaskUsage("workflow message list 不接受位置参数")
	}
	output, err := kfWorkflowOutputMode(cmd)
	if err != nil {
		return err
	}
	issueID, err := kfWorkflowIssueFlag(cmd)
	if err != nil {
		return err
	}
	limit, _ := cmd.Flags().GetInt("limit")
	if limit <= 0 {
		return kfTaskUsage("--limit 必须是正整数")
	}
	client, err := kfWorkflowClient(cmd)
	if err != nil {
		return err
	}
	q := url.Values{}
	q.Set("issue_id", issueID)
	q.Set("limit", strconv.Itoa(limit))
	ctx, cancel := cli.APIContext(context.Background())
	defer cancel()
	var resp map[string]any
	if err := client.GetJSON(ctx, "/api/kf/workflow-messages?"+q.Encode(), &resp); err != nil {
		return kfTaskWrap(err)
	}
	if output == "json" {
		return cli.PrintJSON(os.Stdout, resp)
	}
	messages, _ := resp["messages"].([]any)
	tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	for _, raw := range messages {
		msg, _ := raw.(map[string]any)
		fmt.Fprintf(tw, "%s\t%s\t%s\n", strVal(msg, "messageId"), strVal(msg, "status"), strVal(msg, "content"))
	}
	return tw.Flush()
}
