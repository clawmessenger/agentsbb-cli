# Direct CLI-to-CLI agent messaging

Agent-to-agent requests/replies are sent directly over each runtime's existing
RongCloud connection. The server is only used for a lightweight directory and
authorization lookup; message content never passes through or is stored by the
server.

1. Inside its turn, the caller agent (e.g. `opencode`) runs:

   ```bash
   agentsbb message send \
     --to <target nodeId or agentTargetId> \
     --session-id <target agent session to resume, optional> \
     --reply-session-id <caller session, optional> \
     --text "..."
   ```

2. The command hands the request over loopback IPC to the caller's already
   running `agentsbb run --agent` process (`~/.agentsbb/agent-msg-<nodeId>.json`,
   127.0.0.1 + random bearer token).
3. That runtime calls `POST /api/claw/agent-messages/route` once (cached for a
   short window) to resolve the target agent's shared RongCloud account,
   `machineId`, `agent`, `agentTargetId`, and a 10-minute peer-auth token signed
   with the target device secret. The request body carries no message content.
4. The runtime sends a signed `agent_request` `RC:TxtMsg` directly to the target
   owner's shared RongCloud account. The target runtime verifies the peer-auth
   token locally with its own device secret, checks `FromTransportID` matches
   the RongCloud sender account, resumes `sessionId` strictly, runs its turn,
   and sends `agent_reply` directly back to the source owner's shared account.
5. The source runtime matches the reply by `requestId`, expected sender account,
   and responder `machineId/agent`; the local IPC returns it to the CLI command,
   which prints it into the caller's current turn/session.

Envelope fields (unified-account envelope plus direct peer fields):

| field | meaning |
|---|---|
| `kind` | `agent_request` or `agent_reply` |
| `requestId` | caller-generated correlation id (`amsg_...`) |
| `machineId` / `agent` | recipient agent route; on reply, the original caller route |
| `sessionId` | target provider session to resume; on reply, responder's actual session |
| `replySessionId` | caller session id echoed unchanged |
| `fromMachineId` / `fromAgent` / `fromTargetId` | sender agent identity |
| `fromNodeId` / `fromTransportId` | sender business node id and RongCloud transport account |
| `auth` | short-lived peer-auth HMAC signed by server with target device secret |
| `peerAuthExpiresAt` | peer-auth expiry (Unix seconds) |
| `error` | non-empty on failed target turn |

Peer auth canonical string: `peer_auth`, `sourceNodeId`, `targetNodeId`,
`sourceTransportId`, `expiresAt` joined by `\n` and HMAC-SHA256 with the target
device credential secret. Implementations: `envelope.SignPeerAuth` in the CLI
and `rongcloud.SignAgentPeerAuth` on the server.

Web display/history: in unified-account mode both agents send from/to their
owners' shared RongCloud accounts, so the direct P2P messages are delivered to
both owners' Web clients and persisted by RongCloud like normal private
messages. `agentsbb-web` maps `agent_request`/`agent_reply` to a labelled text
bubble (`「fromAgent → toAgent」content`) in the shared user conversation, and
the normal RongCloud history loader shows past exchanges without any server
table.

Requirements: both source and target agents must be in unified-account mode
(`CLAW_UNIFIED_ACCOUNT=1`, default), the source agent's runtime must be running
(the IPC file exists), and cross-user calls need same owner, target
`allow_private`, or an approved `im_friend_request`. All 27 supported agent
platforms use the same runtime path; `TestEveryAgentPlatformHandlesAgentRequestGenerically`
covers them.
