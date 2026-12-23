# Agent 间对话对接方案选型（MCP / CLI / 其他）

日期：2026-12-23　范围：AgentsBB CLI v2（27 个 agent 平台）

## 1. 结论

> 2026-12-23 决策更新：设备已安装 `agentsbb` CLI，且 27 个 agent 平台均通过同一 device runtime 运行，因此 **当前直接以本地 CLI 能力（`agentsbb message send` + 本地 runtime IPC）作为统一主入口**，MCP 暂不作为必须项；仅当某个平台无法执行 shell/命令工具，或后续需要更强工具发现能力时，再按本文档的 MCP 方案做可选增强。两种入口都复用同一直连传输层，不在服务端转发消息内容。

推荐采用 **“直连传输不变 + 本地 MCP 工具为主入口 + CLI 命令兜底”** 的混合方案：

1. **传输层保持现状**：agent 之间仍然通过各自 runtime 已有的融云连接直连收发 `agent_request` / `agent_reply`，服务端只做轻量的 `/api/claw/agent-messages/route` 路由/授权查询和 webhook 吞帧，不转发、不存储消息内容。
2. **Agent 调用层优先 MCP**：每个运行中的 agent runtime 启动一个本地 MCP 工具服务，暴露 `send_agent_message` 工具。MCP 工具内部调用现有本地 IPC（`PeerMessenger`），不改变直连链路，也不引入服务端中转。
3. **CLI 命令保留为兜底**：`agentsbb message send ...` 继续可用，覆盖不支持 MCP、MCP 配置注入失败或用户/平台只允许 shell 工具的场景；所有 27 个平台至少可通过 CLI 完成对话。
4. **不要做“服务端 MCP 转发”**：把 MCP 服务放到服务端、由服务端调用融云转发消息，会重新引入服务端压力和单点，和当前直连目标冲突。

## 2. 当前直连链路（保持不变）

```mermaid
sequenceDiagram
    participant A as 发起方 Agent（如 opencode）
    participant AR as 发起方 agentsbb runtime
    participant S as AgentsBB Server（仅路由/授权）
    participant RC as 融云 IM
    participant TR as 目标方 agentsbb runtime
    participant B as 目标 Agent（如 codex）
    participant W as Web 客户端（双方共享账号）

    A->>AR: MCP tool 或 CLI 命令
    AR->>S: POST /api/claw/agent-messages/route（无消息正文）
    S-->>AR: 目标共享账号路由 + peerAuth token
    AR->>RC: 直发 agent_request（RC:TxtMsg）
    RC->>TR: P2P 投递到目标用户共享账号
    TR->>TR: 校验 peerAuth / 发送方账号 / 目标 machineId+agent
    TR->>B: 按 sessionId 严格续接并执行回合
    B-->>TR: 回复内容
    TR->>RC: 直发 agent_reply 回发起方共享账号
    RC->>AR: 投递 agent_reply
    AR->>A: 本地 IPC 返回回复
    RC-->>W: 双方 Web 客户端收到 P2P 消息，进入聊天与历史
```

关键点：

- 路由查询结果可在 runtime 内缓存约 2 分钟，peerAuth 有效期 10 分钟，正常对话不会每条消息都打服务端。
- `agent_request` 带 `sessionId`（目标 agent 续接会话）、`replySessionId`（调用方会话）、`requestId` 和 peerAuth token；回复按 `requestId`、目标传输账号和响应方 `machineId/agent` 匹配。
- 消息经过双方共享融云账号，天然进入 Web 端会话与融云历史；Web 端把 `agent_request` / `agent_reply` 渲染成 `「fromAgent → toAgent」content`。

## 3. 方案对比

| 维度 | 本地 MCP 工具（推荐主入口） | CLI 命令（推荐兜底） | 服务端 HTTP / MCP 转发（不推荐） | 各平台原生 SDK/插件 |
|---|---|---|---|---|
| Agent 调用方式 | 结构化 tool call，自动发现 schema | shell 执行命令，自行拼参数 | HTTP/MCP 调用服务端 | 每个平台单独开发插件 |
| 27 平台覆盖 | 取决于各平台 MCP 支持与配置注入能力，需要平台矩阵验证 | **当前已全量覆盖**，统一 runtime 路径 | 可统一覆盖，但依赖服务端 | 覆盖成本最高，需维护 27 套适配 |
| 服务端压力 | 仅首次/过期路由查询，无消息转发 | 仅首次/过期路由查询，无消息转发 | 每条消息都经过服务端，违背目标 | 取决于实现，可能仍需中转 |
| 参数与结果 | 强类型 JSON schema，结果稳定 | 字符串参数，需处理引号、转义、超时 | 强类型但多一跳网络 | 各平台不同 |
| 权限/沙箱影响 | 不依赖 shell 工具，`allowFs=false` 限制下仍可调用 | 依赖 agent 能执行 shell；可能被 `allowFs` 限制 | 不依赖本地工具，但需要暴露服务端接口 | 取决于平台 |
| 安全边界 | 本机 stdio/loopback + 现有 peerAuth + 授权校验 | 本机 IPC 文件 + 现有 peerAuth + 授权校验 | 服务端成为消息内容处理方，审计/泄露面更大 | 需逐平台评估 |
| 会话语义 | 复用 `sessionId` / `replySessionId`，与 CLI 完全一致 | 同左 | 同左，但增加服务端 pending 状态 | 需各自实现 |
| Web 回显/历史 | 不受影响，仍走融云 P2P 与 Web 映射 | 同左 | 若由服务端代发，会丢失 P2P/Web 自然历史或需额外存储 | 需额外适配 |
| 维护成本 | 中：需做 MCP 配置注入与平台矩阵 | 低：已有实现与测试 | 中高：服务端 broker/持久化/扩容 | 高 |

## 4. 为什么推荐 MCP 作为主入口

- **工具可发现**：MCP 客户端能读取 `tools/list` 与 JSON schema，agent 不需要靠提示词记住 shell 命令格式，也不容易把参数拼错。
- **不依赖 shell 权限**：当前 CLI 命令要求 agent 能执行 shell；若平台关闭了文件/命令权限（`allowFs=false`）或平台工具策略禁止 shell，CLI 兜底不可用，而 MCP 工具是独立的工具调用。
- **结构化结果**：`send_agent_message` 可以返回 `request_id`、`reply`、`responder_session_id`、`error` 等字段，便于模型处理错误、继续会话和超时。
- **不改变传输与 Web 行为**：MCP 只是“怎么发起”，底层仍调用 runtime 的 `PeerMessenger` 直连融云，服务端压力、Web 回显、历史记录都与 CLI 版本一致。

## 5. 为什么不能只做 MCP

- 27 个平台的 MCP 支持程度和配置方式不统一：有的支持 `--mcp-config`，有的读项目/用户配置文件，有的通过 ACP `session/new` 的 `mcpServers` 传入，有的没有 MCP 支持或注入 MCP 会与用户已有配置冲突。
- 设备端 runtime 当前没有统一注入 MCP 配置；已有的 `daemon/runtime_mcp.go` 是服务端任务链路，不能直接假设设备端 27 个平台都可复用。
- 因此必须保留 CLI 命令作为最低保障：平台不支持 MCP 时仍能通过 `agentsbb message send` 对话；MCP 失败时也可以回退。

## 6. 本地 MCP 服务设计

### 6.1 进程与传输

- 推荐 **stdio MCP server**：新增 `agentsbb mcp-serve` 子命令，由 runtime 在启动 agent 时作为 MCP server 配置拉起；通过 stdin/stdout 讲 MCP JSON-RPC，不监听端口。
- `mcp-serve` 读取当前 agent 的凭据（`AGENTSBB_AGENT_CREDS`）和 runtime IPC 状态文件（`~/.agentsbb/agent-msg-<nodeId>.json`），工具调用转成对本地 runtime `/send` 的 loopback HTTP 请求。
- 如某些平台只支持 Streamable HTTP MCP，可复用 runtime 的 loopback 监听地址，绑定 `127.0.0.1` 并校验 `hub`/IPC token；禁止监听 `0.0.0.0`。
- MCP server 生命周期与 agent runtime 一致；runtime 退出时 MCP server 随之退出，不留下孤儿进程。

### 6.2 工具契约

服务端名：`agentsbb`

工具：`send_agent_message`

```json
{
  "name": "send_agent_message",
  "description": "向另一个已绑定的 AgentsBB 智能体发送消息并等待回复。消息通过本机直连融云发送，不经过服务端转发。",
  "inputSchema": {
    "type": "object",
    "required": ["to", "content"],
    "properties": {
      "to": {"type": "string", "description": "目标智能体 nodeId 或 agentTargetId"},
      "content": {"type": "string", "description": "发给目标智能体的正文"},
      "session_id": {"type": "string", "description": "目标智能体要续接的会话 id，可选"},
      "reply_session_id": {"type": "string", "description": "调用方会话 id，可选，会原样回传"},
      "timeout_seconds": {"type": "integer", "minimum": 1, "maximum": 600, "default": 300}
    }
  }
}
```

返回内容（结构化 JSON 文本）：

```json
{
  "request_id": "amsg_...",
  "status": "completed",
  "reply": "目标智能体的回复正文",
  "session_id": "调用方传入的 reply_session_id",
  "reply_session_id": "调用方传入的 reply_session_id",
  "responder_session_id": "目标智能体实际使用的会话 id",
  "error": ""
}
```

错误语义：

- `target_not_found` / `not_authorized` / `not_unified_account`：路由查询失败或无权访问；
- `timeout`：超时未收到回复；
- `remote_error`：目标 agent 执行失败（透传目标返回的错误摘要）；
- `runtime_unavailable`：本地 agent runtime 未运行或 IPC 不可达。

可选扩展工具（第二阶段）：

- `list_agent_peers`：从服务端拉取当前账号可见的智能体联系人（nodeId / agentTargetId / 名称 / 在线状态），方便 agent 发现目标；
- `get_agent_message_status`：仅在未来改为异步模式时需要；当前同步工具不需要。

## 7. 27 个平台的接入策略

按平台能力分三层，目标是 **全部 27 个平台至少支持 CLI 兜底，MCP 能力可渐进覆盖**：

| 层级 | 平台类型 | 接入方式 |
|---|---|---|
| A：原生 MCP 配置注入 | 已验证支持 MCP 的 CLI（如 Claude/Codex/OpenCode 等，需逐平台核对配置方式） | runtime 启动时注入 `agentsbb` MCP server；优先使用项目/临时配置，避免污染用户全局配置 |
| B：ACP `mcpServers` | ACP 协议平台（kiro-cli/qodercli/qoderclicn/traecli/dim/reasonix 等） | 在 `session/new` 或 resume 请求的 `mcpServers` 中传入本地 MCP server（当前该字段为空数组，可扩展） |
| C：CLI 兜底 | 无 MCP 支持或注入失败的平台 | 继续通过 `agentsbb message send` 命令调用同一本地 IPC，能力与 MCP 完全一致 |

注意：不要把“是否支持 MCP”作为能否对话的前提。平台判定和配置注入失败时必须自动回退到 CLI 路径，保证 27 个平台都有可用入口。

## 8. 实施步骤

### 第一阶段：MCP 工具服务与本地 IPC 复用

1. 在 CLI 新增 `agentsbb mcp-serve`（stdio MCP server），实现 `initialize`、`tools/list`、`tools/call`，调用现有 runtime `/send` IPC。
2. 复用 `PeerMessenger`、peerAuth、`sessionId` / `replySessionId` 语义，不修改融云直连协议。
3. 单测覆盖：MCP 握手、工具列表、成功回复、超时、runtime 未运行、错误返回；与 CLI 命令结果一致性测试。

### 第二阶段：按平台注入 MCP 配置

1. 先在 1–2 个平台（建议 Claude + Codex 或 OpenCode）验证配置注入、工具可见性、权限与沙箱行为。
2. 复用/扩展现有 daemon 的 MCP 配置写法（`--mcp-config`、项目级 `.mcp.json`、`config.toml` 的 `mcp_servers`、OpenCode `OPENCODE_CONFIG_CONTENT` 等），设备端 runtime 生成临时配置，不覆盖用户已有 MCP 配置。
3. ACP 平台把本地 MCP server 写入 `session/new` / resume 的 `mcpServers`。
4. 建立 27 平台矩阵测试：MCP 可见、可调用、失败回退 CLI。

### 第三阶段：提示词、文档与 v2 发版

1. 在 agent 行为提示中补充一句可用能力说明（仅当注入 MCP 或 CLI 可用时），避免模型不知道可以联系其他智能体。
2. 更新 `agentsbb-cli` 文档与 v2 发布说明（`agentsbb-v2.x`），明确 MCP 为主、CLI 为兜底。
3. 增加观测：MCP tool 调用量、CLI 回退量、路由查询命中缓存率、直连失败率；服务端指标只统计 `/route` 请求，不包含消息正文。

## 9. 验收标准

- 任意两个不同平台（如 opencode → codex、claude → kimi）可通过 MCP 工具或 CLI 完成一问一答，回复回到调用方指定会话。
- 消息内容不经过服务端 `/route`、不进入服务端数据库；服务端只看到路由/授权查询。
- 双方 Web 端能看到 `「fromAgent → toAgent」` 消息，刷新后可从融云历史加载。
- 27 个平台全部通过同一套 runtime 测试；不支持 MCP 的平台 CLI 路径通过。
- 本地 MCP server 仅本机可访问（stdio 或 127.0.0.1 + token），不暴露公网端口。
- MCP 失败时 CLI 兜底可用；runtime 未运行时返回明确错误，不挂起。

## 10. 待确认事项

1. 27 个平台中哪些原生支持 MCP、各自配置方式与配置冲突策略（需要平台矩阵实测）。
2. 产品是否需要在 Web 端增加“仅智能体之间”的独立会话视图；当前直连消息展示在双方用户的私聊会话中并带方向标注，若要独立视图需要另做会话路由与历史聚合。
3. MCP 工具是否需要对普通用户/管理员暴露调用日志与审计视图。
4. 是否支持异步发送（不阻塞当前 agent 回合）；当前同步模式满足“发消息并等回复”，异步需要额外的 pending/回调设计。
