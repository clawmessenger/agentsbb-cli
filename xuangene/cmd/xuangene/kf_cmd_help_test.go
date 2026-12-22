package main

import (
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

func kfTestFindCommand(t *testing.T, path ...string) *cobra.Command {
	t.Helper()
	cur := rootCmd
	for _, token := range path {
		next := kfChildCommand(cur, token)
		if next == nil {
			t.Fatalf("command %v not found under %q", path, cur.CommandPath())
		}
		cur = next
	}
	return cur
}

func kfTestRenderHelp(t *testing.T, path ...string) string {
	t.Helper()
	cmd := kfTestFindCommand(t, path...)
	out, err := captureStdout(t, func() error { return cmd.Help() })
	if err != nil {
		t.Fatalf("render help %v: %v", path, err)
	}
	return out
}

func TestKfTeamMessageHelp_RequiredAgentContext(t *testing.T) {
	leafPaths := [][]string{
		{"workflow", "structure"},
		{"workflow", "message", "send"},
		{"workflow", "message", "reply"},
		{"workflow", "message", "list"},
		{"task", "deliveries"},
		{"task", "delivery-ack"},
	}
	for _, path := range leafPaths {
		cmd := kfTestFindCommand(t, path...)
		if strings.TrimSpace(cmd.Long) == "" {
			t.Errorf("%v: Long help must explain requirements/response/failure contract", path)
		}
		if strings.TrimSpace(cmd.Example) == "" {
			t.Errorf("%v: Example must be copy-pasteable", path)
		}
	}
	for _, path := range [][]string{{"workflow"}, {"workflow", "message"}} {
		cmd := kfTestFindCommand(t, path...)
		if strings.TrimSpace(cmd.Example) == "" {
			t.Errorf("%v: parent command context must be rendered via Example (sub template ignores Long)", path)
		}
	}
}

func TestKfTeamMessageHelp_RenderedTokens(t *testing.T) {
	failure := []string{
		"stdout is empty",
		"stderr is one JSON line",
		"2 usage, 3 conflict, 4 daemon-unavailable, 5 server, 6 not-found",
	}
	cases := []struct {
		name string
		path []string
		want []string
	}{
		{
			name: "workflow",
			path: []string{"workflow"},
			want: []string{
				"--workspace-id <ws>", "XUANGENE_WORKSPACE_ID", "--issue <issueId>",
				"workflow structure", "workflow message send",
			},
		},
		{
			name: "workflow message",
			path: []string{"workflow", "message"},
			want: []string{
				"--workspace-id <ws>", "XUANGENE_WORKSPACE_ID", "--issue <issueId>",
				"message send", "message reply", "message list",
			},
		},
		{
			name: "workflow structure",
			path: []string{"workflow", "structure"},
			want: []string{
				"Requirements:", "Response (JSON):", "Failure contract:",
				"--workspace-id <ws>", "XUANGENE_WORKSPACE_ID", "--issue <issueId>",
				"agentId as --to", "notCommunicableReason=subflow_internal",
				"xuangene workflow structure --issue <issueId> --workspace-id <ws>",
			},
		},
		{
			name: "workflow message send",
			path: []string{"workflow", "message", "send"},
			want: []string{
				"Requirements:", "Response (JSON):", "Failure contract:",
				"--workspace-id <ws>", "XUANGENE_WORKSPACE_ID", "--issue <issueId>",
				"--to <agentId>", "--content", "--content-file", "exactly one", "4000 runes",
				"--reply-to", "--message-id", "idempotency", "agents[].agentId",
				"messageId", "targetSessionBound",
				"xuangene workflow message send --issue <issueId> --workspace-id <ws> --to <agentId> --content-file msg.txt",
			},
		},
		{
			name: "workflow message reply",
			path: []string{"workflow", "message", "reply"},
			want: []string{
				"Requirements:", "Response (JSON):", "Failure contract:",
				"<messageId>", "--workspace-id <ws>", "XUANGENE_WORKSPACE_ID", "--issue <issueId>",
				"--content", "--content-file", "exactly one", "4000 runes", "--message-id",
				"xuangene workflow message reply <messageId> --issue <issueId> --workspace-id <ws>",
			},
		},
		{
			name: "workflow message list",
			path: []string{"workflow", "message", "list"},
			want: []string{
				"Requirements:", "Response (JSON):", "Failure contract:",
				"--workspace-id <ws>", "XUANGENE_WORKSPACE_ID", "--issue <issueId>",
				"--limit <n>", "default 50", "max 200", "oldest first",
				"messages", "retrySince", "deliveredAt",
				"xuangene workflow message list --issue <issueId> --workspace-id <ws>",
			},
		},
		{
			name: "task deliveries",
			path: []string{"task", "deliveries"},
			want: []string{
				"Requirements:", "Response (JSON):", "Failure contract:",
				"--workspace-id <ws>", "XUANGENE_WORKSPACE_ID", "config fallback",
				"XUANGENE_DAEMON_ID", "daemon.id", "deliveries",
				"messageId", "workspaceId", "leaseToken", "taskId", "sessionId",
				"agentId", "injectText", "8000",
				"xuangene task deliveries --workspace-id <ws> --output json",
			},
		},
		{
			name: "task delivery-ack",
			path: []string{"task", "delivery-ack"},
			want: []string{
				"Requirements:", "Response (JSON):", "Failure contract:",
				"<messageId>", "--workspace-id <ws>", "XUANGENE_WORKSPACE_ID", "config fallback",
				"--lease-token <token>", "--status delivered|failed",
				"--code", "--error", "--retryable", "^[A-Z0-9_]{1,64}$",
				"target_changed", "backoff", "24h",
				"xuangene task delivery-ack <messageId> --workspace-id <ws> --lease-token <token> --status delivered",
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			help := kfTestRenderHelp(t, tc.path...)
			for _, want := range append(append([]string{}, tc.want...), failure...) {
				if !strings.Contains(help, want) {
					t.Errorf("help for %v missing %q\n--- help ---\n%s", tc.path, want, help)
				}
			}
		})
	}
}
