package main

// 人机协同团队消息投递 CLI：task deliveries / task delivery-ack。
// 均为整机（daemon）级操作，需要 workspace 上下文与 localDaemonID（与 task list 一致）。

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"strings"

	"github.com/google/uuid"
	"github.com/spf13/cobra"

	"github.com/xuangene/xuangene/server/internal/cli"
)

var kfTaskDeliveryCodePattern = regexp.MustCompile(`^[A-Z0-9_]{1,64}$`)

var taskDeliveriesCmd = &cobra.Command{
	Use:   "deliveries",
	Short: "Claim queued team messages for this machine",
	Long: `Claim queued team messages for this machine's daemon (machine-wide operation).

Requirements:
  - --workspace-id <ws>: workspace ID (or XUANGENE_WORKSPACE_ID / config fallback, like task list)
  - Local daemon ID from XUANGENE_DAEMON_ID or ~/.xuangene/daemon.id; missing = daemon-unavailable
  - Run from a daemon context with a valid user/task token; agent task-scoped tokens are rejected

Response (JSON):
  { deliveries: [{ messageId, workspaceId, leaseToken, taskId, sessionId, directory,
    agentId, agentName, injectText, createdAt }] }
  - Every listed field is non-empty; injectText is <= 8000 runes
  - Ack each delivery with "task delivery-ack <messageId> --lease-token <leaseToken> ..."

Failure contract:
  stdout is empty; stderr is one JSON line {error, code}.
  Exit codes: 2 usage, 3 conflict, 4 daemon-unavailable, 5 server, 6 not-found.`,
	Example: `  xuangene task deliveries --workspace-id <ws> --output json`,
	RunE:    runKfTaskDeliveries,
}

var taskDeliveryAckCmd = &cobra.Command{
	Use:   "delivery-ack <messageId>",
	Short: "Acknowledge a claimed team message (delivered or failed)",
	Long: `Acknowledge a claimed team message delivery.

Requirements:
  - <messageId>: delivery messageId (UUID)
  - --workspace-id <ws>: workspace ID (or XUANGENE_WORKSPACE_ID / config fallback, like task list)
  - --lease-token <token>: lease token from the matching delivery item (required)
  - --status delivered|failed (required)
  - delivered: do not pass --code, --retryable or --error
  - failed: --retryable=true|false is required; with false --code is required and must match
    ^[A-Z0-9_]{1,64}$; with true --code and --error may be empty
  - Local daemon ID from XUANGENE_DAEMON_ID or ~/.xuangene/daemon.id

Response (JSON):
  - delivered: { messageId, status: "delivered" }
  - failed retryable: { messageId, status: "queued" } (backoff; capped at 24h)
  - failed non-retryable: { messageId, status: "failed" }
  - delivered with changed target: { messageId, status: "queued", result: "target_changed" }

Failure contract:
  stdout is empty; stderr is one JSON line {error, code}.
  Exit codes: 2 usage, 3 conflict, 4 daemon-unavailable, 5 server, 6 not-found.`,
	Example: `  xuangene task delivery-ack <messageId> --workspace-id <ws> --lease-token <token> --status delivered
  xuangene task delivery-ack <messageId> --workspace-id <ws> --lease-token <token> --status failed --retryable=true --code HOST_ERROR --error "retry later"
  xuangene task delivery-ack <messageId> --workspace-id <ws> --lease-token <token> --status failed --retryable=false --code NOT_FOUND --error "session deleted"`,
	RunE: runKfTaskDeliveryAck,
}

func init() {
	taskCmd.AddCommand(taskDeliveriesCmd, taskDeliveryAckCmd)

	taskDeliveriesCmd.Flags().String("output", "json", "Output format: json (primary) or table")

	taskDeliveryAckCmd.Flags().String("lease-token", "", "Lease token from the matching delivery item (required)")
	taskDeliveryAckCmd.Flags().String("status", "", "Ack status: delivered or failed (required)")
	taskDeliveryAckCmd.Flags().String("code", "", "Failure code: required for failed+retryable=false, optional for retryable=true; ^[A-Z0-9_]{1,64}$")
	taskDeliveryAckCmd.Flags().String("error", "", "Failure error text (optional; allowed only with --status failed)")
	taskDeliveryAckCmd.Flags().Bool("retryable", false, "Required with --status failed: true requeues with backoff, false fails terminally")
	taskDeliveryAckCmd.Flags().String("output", "json", "Output format: json (primary) or table")
}

func kfTaskDeliveryOutputMode(cmd *cobra.Command) (string, error) {
	output, _ := cmd.Flags().GetString("output")
	if output != "json" && output != "table" {
		return "", kfTaskUsage("--output 只支持 json 或 table")
	}
	return output, nil
}

func runKfTaskDeliveries(cmd *cobra.Command, args []string) error {
	if len(args) != 0 {
		return kfTaskUsage("task deliveries 不接受位置参数")
	}
	output, err := kfTaskDeliveryOutputMode(cmd)
	if err != nil {
		return err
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
	var resp map[string]any
	path := "/api/kf/task-deliveries/claim?daemon_id=" + url.QueryEscape(daemonID)
	if err := client.PostJSON(ctx, path, map[string]any{}, &resp); err != nil {
		return kfTaskWrap(err)
	}
	if output == "json" {
		return cli.PrintJSON(os.Stdout, resp)
	}
	deliveries, _ := resp["deliveries"].([]any)
	fmt.Printf("deliveries\t%d\n", len(deliveries))
	for _, raw := range deliveries {
		item, _ := raw.(map[string]any)
		fmt.Printf("%s\t%s\t%s\n", strVal(item, "messageId"), strVal(item, "agentName"), strVal(item, "agentId"))
	}
	return nil
}

func runKfTaskDeliveryAck(cmd *cobra.Command, args []string) error {
	if len(args) != 1 {
		return kfTaskUsage("task delivery-ack 需要且只需要一个 messageId")
	}
	messageID := strings.TrimSpace(args[0])
	if _, err := uuid.Parse(messageID); err != nil {
		return kfTaskUsage("messageId 必须是合法的 UUID")
	}
	output, err := kfTaskDeliveryOutputMode(cmd)
	if err != nil {
		return err
	}
	leaseToken, _ := cmd.Flags().GetString("lease-token")
	leaseToken = strings.TrimSpace(leaseToken)
	if leaseToken == "" {
		return kfTaskUsage("--lease-token 必填")
	}
	status, _ := cmd.Flags().GetString("status")
	status = strings.TrimSpace(status)
	if status != "delivered" && status != "failed" {
		return kfTaskUsage("--status 只能是 delivered 或 failed")
	}
	codeChanged := cmd.Flags().Changed("code")
	retryableChanged := cmd.Flags().Changed("retryable")
	errorChanged := cmd.Flags().Changed("error")

	body := map[string]any{
		"leaseToken": leaseToken,
		"status":     status,
	}
	if status == "delivered" {
		if codeChanged || retryableChanged || errorChanged {
			return kfTaskUsage("delivered 回执不能带 --code、--retryable 或 --error")
		}
	} else {
		if !retryableChanged {
			return kfTaskUsage("failed 回执必须带 --retryable=true|false")
		}
		retryable, _ := cmd.Flags().GetBool("retryable")
		code, _ := cmd.Flags().GetString("code")
		code = strings.TrimSpace(code)
		errText, _ := cmd.Flags().GetString("error")
		errText = strings.TrimSpace(errText)
		if !retryable {
			if code == "" || !kfTaskDeliveryCodePattern.MatchString(code) {
				return kfTaskUsage("--retryable=false 时 --code 必填且必须匹配 ^[A-Z0-9_]{1,64}$")
			}
		} else if code != "" && !kfTaskDeliveryCodePattern.MatchString(code) {
			return kfTaskUsage("--code 必须匹配 ^[A-Z0-9_]{1,64}$")
		}
		body["retryable"] = retryable
		body["code"] = code
		body["error"] = errText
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
	var resp map[string]any
	path := "/api/kf/task-deliveries/" + url.PathEscape(messageID) + "/ack?daemon_id=" + url.QueryEscape(daemonID)
	if err := client.PostJSON(ctx, path, body, &resp); err != nil {
		return kfTaskWrap(err)
	}
	if output == "json" {
		return cli.PrintJSON(os.Stdout, resp)
	}
	fmt.Printf("messageId\t%s\n", strVal(resp, "messageId"))
	fmt.Printf("status\t%s\n", strVal(resp, "status"))
	if result := strVal(resp, "result"); result != "" {
		fmt.Printf("result\t%s\n", result)
	}
	return nil
}
