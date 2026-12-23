package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	devruntime "github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/runtime"
	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/state"
)

// newMessageCommand exposes synchronous agent-to-agent messaging. A bound
// agent calls it from inside its turn. The command hands the request to this
// agent's already-running `agentsbb run --agent` runtime over a loopback-only
// IPC endpoint; that runtime resolves a lightweight route from the server and
// sends/receives the actual agent_request/agent_reply envelopes directly over
// its existing RongCloud connection (no server relay).
func newMessageCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "message",
		Short: "Send a message to another smart agent and wait for its reply",
	}

	var to, sessionID, replySessionID, text string
	var timeout time.Duration
	send := &cobra.Command{
		Use:           "send [content]",
		Short:         "Send a message directly to another agent (--to <nodeId|agentTargetId>) and wait for the reply",
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			content := strings.TrimSpace(text)
			if content == "" {
				content = strings.TrimSpace(strings.Join(args, " "))
			}
			if content == "" {
				return errors.New("message content is required (pass --text or positional text)")
			}
			to = strings.TrimSpace(to)
			if to == "" {
				return errors.New("--to is required (target agent node id or virtual agent target id)")
			}
			if timeout <= 0 {
				timeout = 2 * time.Minute
			}
			creds, err := loadDeviceCredentials()
			if err != nil {
				return err
			}
			if creds == nil || strings.TrimSpace(creds.NodeID) == "" {
				return errors.New("no agent credentials; run agentsbb pair/register and start this agent first")
			}
			statePath := devruntime.PeerIPCStatePath(state.StateHome(), creds.NodeID)
			rawState, err := os.ReadFile(statePath)
			if err != nil {
				if errors.Is(err, os.ErrNotExist) {
					return fmt.Errorf("agent runtime for %s is not running (missing %s); start agentsbb first", creds.NodeID, statePath)
				}
				return fmt.Errorf("read agent runtime IPC state: %w", err)
			}
			var ipc devruntime.PeerIPCState
			if err := json.Unmarshal(rawState, &ipc); err != nil || ipc.Port <= 0 || strings.TrimSpace(ipc.Token) == "" {
				return fmt.Errorf("agent runtime IPC state is invalid; restart agentsbb")
			}
			timeoutSeconds := int(timeout.Seconds())
			if timeoutSeconds < 1 {
				timeoutSeconds = 1
			}
			payload, err := json.Marshal(map[string]interface{}{
				"to": to, "sessionId": strings.TrimSpace(sessionID),
				"replySessionId": strings.TrimSpace(replySessionID),
				"content":        content, "timeoutSeconds": timeoutSeconds,
			})
			if err != nil {
				return err
			}
			callCtx, cancel := context.WithTimeout(cmd.Context(), timeout+5*time.Second)
			defer cancel()
			req, err := http.NewRequestWithContext(callCtx, http.MethodPost,
				fmt.Sprintf("http://127.0.0.1:%d/send", ipc.Port), bytes.NewReader(payload))
			if err != nil {
				return err
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer "+ipc.Token)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				return fmt.Errorf("contact local agent runtime: %w", err)
			}
			defer resp.Body.Close()
			body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
			if err != nil {
				return err
			}
			var out struct {
				Reply              string `json:"reply"`
				ReplySessionID     string `json:"replySessionId"`
				ResponderSessionID string `json:"responderSessionId"`
				Error              string `json:"error"`
			}
			_ = json.Unmarshal(body, &out)
			if resp.StatusCode < 200 || resp.StatusCode >= 300 {
				if out.Error != "" {
					return fmt.Errorf("agent message failed: %s", out.Error)
				}
				return fmt.Errorf("agent message failed: HTTP %d", resp.StatusCode)
			}
			if out.Error != "" {
				return fmt.Errorf("agent message failed: %s", out.Error)
			}
			fmt.Fprintln(cmd.OutOrStdout(), out.Reply)
			return nil
		},
	}
	send.Flags().StringVar(&to, "to", "", "target agent node id or virtual agent target id")
	send.Flags().StringVar(&sessionID, "session-id", "", "target agent session id to resume (optional)")
	send.Flags().StringVar(&replySessionID, "reply-session-id", "", "caller session id this reply belongs to (optional, echoed back)")
	send.Flags().StringVar(&text, "text", "", "message content (or pass it as positional arguments)")
	send.Flags().DurationVar(&timeout, "timeout", 2*time.Minute, "how long to wait for the target agent's reply")
	cmd.AddCommand(send)
	return cmd
}
