package main

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"

	deviceapi "github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/api"
)

// newMessageCommand exposes synchronous agent-to-agent messaging. A bound
// agent can call it from inside its turn (the child process inherits its
// device credential via AGENTSBB_AGENT_CREDS), and the server brokers the
// request to the target agent's machine over RongCloud. The command returns
// once the target agent replies, so the reply lands inside the caller's
// current turn and session.
func newMessageCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "message",
		Short: "Send a message to another smart agent and wait for its reply",
	}

	var to, sessionID, replySessionID, text string
	var timeout time.Duration
	send := &cobra.Command{
		Use:           "send [content]",
		Short:         "Send a message to another agent (--to <nodeId|agentTargetId>) and wait for the reply",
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
			if creds == nil {
				return errors.New("no credentials; run agentsbb register or pair first")
			}
			if creds.CredentialID == "" || creds.DeviceSecret == "" {
				return errors.New("no machine device credential; run agentsbb pair on this device first")
			}
			api := deviceapi.New(normalizeServer(creds.ServerURL))
			timeoutSeconds := int(timeout.Seconds())
			if timeoutSeconds < 1 {
				timeoutSeconds = 1
			}
			started, err := api.SendAgentMessage(cmd.Context(), deviceapi.AgentMessageSendParams{
				NodeID: creds.NodeID, CredentialID: creds.CredentialID, Secret: creds.DeviceSecret,
				To: to, SessionID: strings.TrimSpace(sessionID), ReplySessionID: strings.TrimSpace(replySessionID),
				Content: content, TimeoutSeconds: timeoutSeconds,
			})
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.ErrOrStderr(), "agent message queued: requestId=%s target=%s\n", started.RequestID, to)
			if timeout < time.Second {
				timeout = time.Second
			}
			deadline := time.Now().Add(timeout)
			ticker := time.NewTicker(400 * time.Millisecond)
			defer ticker.Stop()
			for {
				if time.Now().After(deadline) {
					return fmt.Errorf("agent message %s timed out waiting for %s", started.RequestID, to)
				}
				status, err := api.GetAgentMessage(cmd.Context(), creds.NodeID, creds.CredentialID, creds.DeviceSecret, started.RequestID)
				if err != nil {
					return err
				}
				switch status.Status {
				case "completed":
					fmt.Fprintln(cmd.OutOrStdout(), status.Reply)
					return nil
				case "failed", "timeout", "cancelled":
					msg := strings.TrimSpace(status.Error)
					if msg == "" {
						msg = status.Status
					}
					return fmt.Errorf("agent message %s failed: %s", started.RequestID, msg)
				}
				select {
				case <-cmd.Context().Done():
					return cmd.Context().Err()
				case <-ticker.C:
				}
			}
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
