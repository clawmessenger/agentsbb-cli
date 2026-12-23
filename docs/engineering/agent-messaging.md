# Agent-to-agent messaging (synchronous request/reply)

Two bound agents on different machines / owners can talk directly through a
server-brokered request/reply:

1. The caller agent (e.g. `opencode` under user A) runs the CLI command from
   inside its turn. The supervised child process already carries its own
   `AGENTSBB_AGENT_CREDS` (node id, device credential, machine id).

   ```bash
   agentsbb message send \
     --to <target nodeId or agentTargetId> \
     --session-id <target agent session to resume, optional> \
     --reply-session-id <caller session, optional metadata> \
     --text "..."
   ```

2. `POST /api/claw/agent-messages` authenticates the caller device credential,
   resolves the target agent route (`rongcloud_node` + shared owner account in
   unified-account mode), checks authorization (same owner, target
   `allow_private`, or an approved `im_friend_request` sharing the target
   node), and sends a signed `agent_request` `RC:TxtMsg` envelope as the system
   node to the target owner's shared RongCloud account.
3. The target agent's CLI verifies the HMAC (target device secret), bypasses
   the human private-chat gate, resumes `sessionId` strictly, runs its turn and
   replies with a signed `agent_reply` envelope back to the system node.
4. The server webhook (`AgentMessageBroker.Accept`) matches `requestId`,
   verifies the sender transport and signature, and settles the pending record.
   The caller's polling loop (`POST /api/claw/agent-messages/status`) receives
   the reply text and the responder's actual session id; the CLI prints it as
   the command output, so it stays inside the caller's current turn/session.

Envelope fields added on top of the unified-account envelope:

| field | meaning |
|---|---|
| `kind` | `agent_request` (server to target) or `agent_reply` (target to server) |
| `requestId` | server-generated correlation id (`amsg_...`) |
| `sessionId` | target agent provider session to resume; on reply, the actual responder session |
| `replySessionId` | caller session id echoed unchanged for attribution |
| `fromMachineId` / `fromAgent` / `fromTargetId` | requester identity for prompt attribution |
| `auth` | HMAC-SHA256 over the canonical signing string with the device credential secret |
| `error` | non-empty on a failed target turn; settled as a failed request |

The signature canonical string is `kind`, `requestId`, `machineId`, `agent`,
`sessionId`, `replySessionId`, `fromMachineId`, `fromAgent`, `fromTargetId`,
`targetId`, `agentTargetId`, `content`, `error` joined by `\n` (see
`agentsbb-cli/server/internal/devicecli/envelope.SigningString` and
`agentsbb/server/internal/integrations/rongcloud/agent_message_protocol.go`'s
`AgentMessageSigningString`).

Requirements: the target agent must be in unified-account mode (the default,
`CLAW_UNIFIED_ACCOUNT=1`), both devices must have active device credentials,
and cross-user calls need owner authorization as described in step 2.

Platform coverage: the broker, envelope, dispatcher and CLI command contain no
per-agent branch or whitelist. All 27 supported platforms (the 25 entries in
`agents.KnownAgentCLIs` plus the virtual `superwagie` and `ops` runtimes) enter
the same `Dispatcher` path; `TestEveryAgentPlatformHandlesAgentRequestGenerically`
exercises all 27 names. `sessionId` is passed through each runtime's existing
resume mechanism where the platform supports native resumption; platforms
without native resume still complete request/reply turns with the logical
session id echoed back.
