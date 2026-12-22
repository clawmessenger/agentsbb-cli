# xuangene rc-hub 客户端与 X2 契约草案（v0.3，对齐 S1 main 319864c）

> 日期：2026-12-22　作者：小丁　状态：**草案**
>
> 依据：
> - S1 冻结契约（PR #3 已合入 main，merge commit `319864c`）：
>   `docs/engineering/rc-hub-protocol.md`、`docs/engineering/testdata/rc-hub/{spec.json,fixtures.json}`、
>   `server/internal/devicecli/rchub/protocol_fixture_test.go`。
> - 上位设计：v6 `docs/design/2026-12-22-团队消息融云共享侧车Hub-设计-v6.md` §4/§13；
>   v5 §4.2/§4.3；实施计划 `docs/plans/...-P1P2实施计划.md`。
> - PR #3 评审修订（commit `49a457d`，已随 merge 入 main）：移除 `token_mismatch`（v1 共 14 错码），
>   hello token 改为状态门控接受/采纳；新增未认证本地 `control` 通道（仅 hub CLI status/stop/更新器，
>   xuangene 薄客户端不发）；`--bridge-path` 统一为可选（`--bridge-path` > hub 同目录 > PATH）。
>
> 已落骨架（未实现生产网络/发现/端点/打包）：`xuangene/internal/rchub/`
> （`kf_protocol.go`、`kf_envelope.go`、`kf_fake_hub_test.go`、`kf_protocol_test.go`、`kf_envelope_test.go`），
> 已对齐 main `319864c` 冻结常量/14 错误码/白名单/accountKey 向量/帧与握手/state-gated hello/updateToken
> 语义与 fake hub 状态机。**OPEN** 项冻结前不猜。

## 0. 不变量

- `xuangene/` 独立 Go module，禁止 import agentsbb module；`internal/depguard` 白名单已加 `internal/rchub`。
- 正确性权威始终是璇玑 server 状态机 + claim/lease/ACK；融云 IM 只做即时唤醒加速，
  **12s 轮询兜底始终保留**，IM 失败/关闭不影响 `send` 成功及最终送达。
- hub 不调用任何 server API；token/appKey/auth 只在内存与 IPC，不落 xuangene 磁盘、
  不进日志/错误响应/`daemon status`/argv。日志只允许 `userId`/掩码。
- 客户端不直连/启动/杀 bridge、不删除 `hub.json`/`hub.sock`/`hub.token`；stale 清理只由持锁 hub。
  更新器只 `agentsbb-rc-hub stop --all`。
- 同机同 OS 用户同账号（appKey+userId）唯一 hub/唯一融云连接；不跨账号复用目录。

## 1. X1：xuangene 薄客户端（S1 冻结协议）

### 1.1 发现、目录、权限、accountKey

- 二进制名：`agentsbb-rc-hub[.exe]`、`agentsbb-rongcloud-bridge[.exe]`。
- 查找：hub `--hub-path`/`XUANGENE_RC_HUB_PATH` > xuangene 可执行同目录 > `PATH`；
  bridge 拉起 hub 时传 `--bridge-path`（`--bridge-path`/`XUANGENE_BRIDGE_PATH` > 同目录；无内嵌）。
  找不到任一 → 降级轮询（`hub_unavailable`），不启自带 sidecar。
- `accountKey = sha256(appKey + 0x00 + userId)` 原始字节的**小写十六进制前 16 字符**
  （`hex.EncodeToString(sum[:])[:16]`），`appKey`/`userId` 不 trim/不改大小写，空值拒绝
  （`invalid_config`）。冻结向量：`test-appkey`/`u_1001` → `9faddc07c7df4573`；
  `"app key "`/`" UserID "` → `07201ac6fe21ffa3`；`TestAppKey`/`u_1001` → `ee5b52bc7b74207f`。
- 目录：`--hub-dir`/`RC_HUB_DIR` 是**根目录**（账号目录 `<root>/<accountKey>`）> 平台默认根目录
  Windows `%LOCALAPPDATA%\agentsbb\rc-hub\<accountKey>`；Unix
  `${XDG_RUNTIME_DIR:-$HOME/.cache}/agentsbb/rc-hub/<accountKey>`；`serve --dir` 的基名必须是
  16 位小写 hex（否则 exit 2）。目录 0700/属主当前 uid、文件 0600（Windows 仅当前用户 SID DACL）；
  客户端读取前校验 Unix 属主/0700 与文件 0600，不满足拒绝并记日志。
- 文件：`hub.lock`（`flock`/`LockFileEx`）、`hub.json` 原子写字段
  `{protocolVersion, hubVersion, pid, endpoint, startedAt, accountKey}`（无 token/appKey/userId）、
  `hub.token`（每次启动 32 随机字节的 64 位小写 hex；客户端只去掉末尾 `\r`/`\n`）、`hub.log`
  （JSON 行脱敏，10 MiB×3）。
- endpoint：Unix `<accountDir>/hub.sock`（`SO_PEERCRED` uid 校验）；路径 >100 字节两侧回退
  `${TMPDIR:-/tmp}/agentsbb-rc-hub-<uid>/<accountKey>/hub.sock`（0700+属主校验），仍超限报错。
  Windows `\\.\pipe\agentsbb-rc-hub-<accountKey>`（当前用户 SID DACL + `ImpersonateNamedPipeClient`）。
  依赖批准：`github.com/Microsoft/go-winio`（MIT）+ `golang.org/x/sys/unix`（v0.48.0, BSD-3-Clause）。
- `unauthorized` 重读一次 `hub.token` 重试一次；仍失败降级。

### 1.2 CLI / 生命周期 / 降级

- `agentsbb-rc-hub serve --dir <account-dir> [--bridge-path <path>] [--idle-timeout 60s]`（`--bridge-path` 可选：>
  `--bridge-path` > hub 可执行同目录 > `PATH`，启动解析不到 bridge exit 2；xuangene 仍传自己解析到的路径）；
  `stop [--dir <dir> | --all]`（`--all`=当前用户 hub 根下全部账号；未找到 hub 也 exit 0 幂等）；
  `status --dir <dir> --output json`（运行中输出 §8.3 结构 exit 0；未运行 `{"running":false}` exit 0，
  不含 token/appKey/凭据）；exit 0/1/2/3（3=锁被占/`hub_busy`）。
- 就绪判据 = connect + `hello` 成功；`hub.json` 仅提示。attach 单次预算 2s；失败 ensure：
  detached 启动 `serve`（凭据只经 IPC），最多等 10s（100ms 轮询）反复 attach；锁被占 exit 3 则继续
  attach 既有 hub。失败降到回退路径（xuangene 纯轮询）。客户端重连退避 0.5s→30s+jitter，
  连续 5 次快速失败后 60s 一次并记日志。
- 末客户端断开后 `--idle-timeout`（默认 60s，0=常驻）停 bridge、清 `hub.json`/socket 并退出。
- 版本：主版本必须相等；`protocol_mismatch` 显式报错并降级 `protocol_mismatch`，**不自动杀 hub**。
- 开关：`XUANGENE_RC_HUB`；POC 默认 0、GA 默认 1；`0` 关、`1` 开、未设置=默认、非法=warning+默认；
  v1 无 CLI flag。
- 降级 reason 固定 8 个：`disabled`、`no_credentials`、`unbound_unihub`、`hub_unavailable`、
  `protocol_mismatch`、`token_rejected`、`unified_account_false`、`invalid_config`（映射见 §1.6）。

### 1.3 帧/握手/RPC/事件（冻结）

- JSON-lines UTF-8，`\n` 结束；空行忽略；非法 UTF-8、非对象、非法 JSON、单行多值 → `invalid_params`；
  帧上限 1,048,576 字节（不含 `\n`），超限 `frame_too_large`；四类帧按 `method`/`result`/`error`/`event`
  区分，**不允许混合**；`id` 正整数 `1..9007199254740991`；响应回显 `id`，无法关联时错误响应省略 `id`。
  未知字段忽略；`params`/`result`/`error.data` 为 JSON 对象。
- 事件帧：`{"event":"message"|"connection","params":{...}}`。
  - `message`：必填 `objectName`（非空）、`fromUserId`（非空）、`targetId`（可为空串）、
    `conversationType:int`、`content`（非空 JSON 对象字符串，**原样透传**，≤262144 字节）、
    `receivedAt`（RFC3339 UTC）；可选 `toUserId`、`messageUId`。hub 不按发送者过滤；
    `selfUserId` 以 hello 结果 `userId` 为准。
  - `connection`：必填 `state ∈ connected|connecting|disconnected|auth_failed`、`at`（RFC3339 UTC）；
    可选 `reason`（`startup|token_refresh|reconnect|auth_failed|bridge_exit|disconnect`，未知容忍）、
    `code:int`、`selfUserId`（`connected` 必填非空）。始终广播，握手成功立即补发一次快照
    （与 hello 结果 `connectionState` 相同）。
- `hello`（首帧，握手总超时 5s）：`protocolVersion=1`、`client{name,version(1..64 字符),pid>0}`、
  `appKey`/`userId`/`token`/`auth` 非空、`subscribe` 可选（≤64 项、每项 1..64 字符、白名单内；重复接受去重）。
  - 校验顺序与错误（main `319864c` 冻结）：形状/id 非法 `invalid_params` 关；
    已认证再 hello `duplicate_hello` 关；未认证非 `hello`/`control` `auth_required` 关；启动/排空 `hub_busy` 关；
    认证失败限速（60s 内 5 次）`rate_limited` 关；`protocolVersion` 缺失/非整数 `invalid_params`，
    整数≠1 `protocol_mismatch` + `data:{protocolVersion:<客户端请求值>,hubVersion,supportedProtocolVersion:1}`；
    字段形状非法 `invalid_params`；accountKey 不符 `account_mismatch`；auth 不匹配 `unauthorized`；
    订阅白名单外 `invalid_params`；token 状态门控（见下）；客户端上限 64 超限 `rate_limited`。
  - token 状态门控（不返回 `token_mismatch`）：hub 尚无当前 token（首次认证）采纳本次 token；
    已有且相同继续；已有且不同时，当前 `connected`/`connecting`（含普通启动/重连/token 刷新进行中）→
    **接受 hello、保留当前 token、不覆盖不重连**，计数 `helloTokenKept`，按实际 state 返回；
    当前 `auth_failed`/`disconnected` → **采纳新 token 并触发一次受控重连**（先 disconnect 再 connect，
    禁止双连接），计数 `tokenAdopted`，hello 结果 `connectionState:"connecting"`，随后广播 `connection` 事件。
  - 成功立即返回 `{protocolVersion:1,hubVersion,userId,connectionState}`（不等 bridge），
    随后立即补发 connection 快照；需要就绪的客户端在 attach 预算内等 `connected`。
- 未认证本地控制通道 `control`（`method:"control"`，仅 hub CLI `status`/`stop` 与更新器使用；
  xuangene 薄客户端**不发** control、也不订阅它；已认证连接发 control 回 `unsupported_method` 不关）：
  `params:{auth:<hub.token>,op:"status"|"shutdown"}`；`status` 返回 §8.3 status JSON（含 counters
  `helloTokenKept`/`tokenAdopted`），`shutdown` 回 `{"ok":true}` 后优雅退出；`op` 未知回
  `unsupported_method` 不关，参数畸形 `invalid_params` 关，`auth` 错 `unauthorized` 关（共享认证失败限速）。
- 认证失败限速：`unauthorized`/`account_mismatch`（hello 与 control 共用）60s 窗口 5 次后 60s 内
  `rate_limited`（不改变已建立连接）。
- 订阅白名单（11 项，顺序固定）：`RC:TxtMsg`、`command`、`card_message`、`card_update`、
  `card_action`、`chat_stream`、`chat_stream_chunk`、`chat_stop`、`chat_stop_result`、
  `file_message`、`xuangene_team`。xuangene 只订阅 `["xuangene_team"]`；agentsbb 订阅前 10 项，
  永远看不到 `xuangene_team`。空/省略=只收 connection（只发不收合法）。未订阅/未注册类型丢弃计数
  `eventsDroppedUnsubscribed`。
- RPC（认证后）：每客户端单次超时 10s；未知方法 `unsupported_method` **不关闭**。
  - `ping` `{}`/省略 → `{"ok":true}`。
  - `sendPrivate{toUserId,objectName,content}` / `sendMessageTo{conversationType:1|3|4,targetId,objectName,content}`
    → `{"ok":true}`；`objectName` 必须在白名单；`content` 必须是合法 JSON 对象字符串 ≤262144 字节；
    `toUserId`/`targetId` 1..128 字符；否则 `invalid_params`（不关）。bridge 未连接 →
    `bridge_unavailable`（不关）；bridge 10s 无响应 `bridge_timeout`；bridge 错误 `internal`；
    `updateToken` 见 §1.4。
- 错误码 14 个（v1 全量，已移除 `token_mismatch`）：`unauthorized`、`protocol_mismatch`、
  `account_mismatch`、`unsupported_method`、`invalid_params`、`frame_too_large`、`bridge_unavailable`、
  `bridge_timeout`、`rate_limited`、`slow_client`、`internal`、`auth_required`、`duplicate_hello`、`hub_busy`。

### 1.4 updateToken 与 token 刷新

- `updateToken{appKey,userId,token}` → `{"ok":true,"changed":<bool>,"connectionState":"connecting"}`。
- 允许状态：`auth_failed`、`disconnected`，或由刷新触发的重连进行中（`connecting` 且
  `tokenRefreshInProgress`）；其余状态/空 token → `invalid_params`（不关）；账号不符
  `account_mismatch`（不关）。
- 新 token（≠ 当前）：更新内存 token、先 disconnect 旧连接再 connect（禁止双连接），
  `changed:true`、`connecting`；由后续 `connection` 事件通知（状态从非 connecting 变 connecting 时广播）。
- 同 token（= 当前）：受控重试一次——当前无进行中尝试则发起一次 connect，`changed:false`、`connecting`；
  该 token 尝试已在进行中则幂等返回（不重复 connect）。
- 并发调用逐帧串行，最后到达生效。
- xuangene 客户端防死循环：收到 `auth_failed` → 单飞（同一时刻一个）重新调
  `POST /api/kf/im/token` → 调 `updateToken`；若再 `auth_failed`（同 token 重试仍失败）→
  停止并降级 `token_rejected`，不循环刷新。
- 账号切换/登出：重新解析 `{appKey,userId,token}`；先断开旧账号 IPC，不跨账号复用目录/token。

### 1.5 `daemon status --output json` additive `rc_hub`

- daemon `/health` 响应追加 `rc_hub` 对象，`daemon status --output json` 原样透传；旧字段/exit code
  不变；**不新增 `doctor` 命令**。仅在 daemon 可响应 health 时出现（与 health 既有字段存在性一致）。
- 键常出现（未附着/禁用用零值）：

```json
"rc_hub": {
  "enabled": true,
  "attached": true,
  "pid": 4242,
  "hubVersion": "2.0.0",
  "protocolVersion": 1,
  "connectionState": "connected",
  "degradeReason": ""
}
```

- `pid` 来自 `hub.json`（未知 0）；`hubVersion`/`protocolVersion`/`connectionState` 来自 hello 结果
  （或 status 诊断）；不含 token/appKey/凭据。**OPEN（小爱/架构师）**：禁用/未附着时
  `connectionState` 取空串还是 `disconnected`；`degradeReason` 是否与 `enabled` 同步（建议禁用时
  `enabled:false, attached:false, degradeReason:"disabled"`）。

### 1.6 degradeReason 映射（xuangene 侧实现约定）

| reason | 触发 |
|---|---|
| `disabled` | 开关关闭（POC 未设置/0，GA 显式 0） |
| `no_credentials` | 无可用 token/凭据来源 |
| `unbound_unihub` | `kf_unihub_identity` 无 `unihub_user_id` |
| `unified_account_false` | 账号侧 `unifiedAccount=false` |
| `hub_unavailable` | 找不到 hub/bridge、启动失败、连接/hello 失败、权限校验失败、`unauthorized` 重读后仍失败 |
| `protocol_mismatch` | hello `protocol_mismatch`（不杀 hub） |
| `token_rejected` | `auth_failed` 刷新同 token 重试一次后仍失败 |
| `invalid_config` | 本地配置非法（accountKey 输入为空、目录/endpoint 构造失败等）；不含开关环境变量非法值（后者 warning+默认） |

## 2. X2：消息流、服务端接口草案与本地事件契约

### 2.1 团队消息信封（xuangene 侧冻结；S1 协议未定义信封）

- objectName `xuangene_team`；content 为最小信封 JSON（不放正文/摘要），来源：REST publish 发送侧组装，
  hub 原样透传，xuangene `ParseTeamEnvelope` 解析：
  `{"kind":"team","v":1,"targetDaemonId":"...","workspaceId":"...","runId":"...","targetAgentId":"...","messageId":"...","sentAt":"2026-12-22T10:00:00Z"}`
- 校验（已落 `kf_envelope.go`）：唯一 `kind:"team"`（不接受 `xg_team`）、`v:1`；6 个字段非空字符串、
  无首尾空白、单个 ≤128 字节；`sentAt` RFC3339（允许小数秒）≤64 字节；原始 JSON ≤4096 字节；
  未知字段忽略；超限/畸形/类型错/不匹配丢弃并计数，不报错不 claim。
- 信封只触发唤醒，不信任内容做权限判断；真实数据一律 claim 取。

### 2.2 daemon 接收、去重、pendingWake

1. `message` 事件要求 `objectName=="xuangene_team"`（客户端仍防御校验）且 `content` 为信封 JSON。
2. 过滤：`targetDaemonId != 本机 daemon_id` 丢弃；`messageId`/`messageUId` 去重环 1024/TTL 10min
   （v5 §4.3；**OPEN-郝二**：自身回显是否需本机发送记录，或仅 target+去重环足够）；
   `messageUId` 缺失丢弃唤醒并计数。
3. 合法唤醒入 `pendingWake`（按 `messageId` 去重，上限 200/TTL 10min，满丢最旧并记日志），
   **不立即 claim**；无活跃长轮询订阅者时不消耗 lease/attempts。
4. 活跃长轮询请求期间：收到唤醒立即（单飞串行）claim，返回 delivery 后移除 pendingWake；
   claim 空/失败记日志、退避重试、TTL 到期丢弃；不忙轮询。lease 过期交服务端重投 + 12s 轮询兜底。
5. 旧 server 兼容：claim 未识别 `message_id` 会返回全部 due deliveries → daemon 必须把响应中**每一条**
   都放入 events 推送，不得筛选/丢弃。daemon 不持久标记 processed。

### 2.3 服务端接口草案（multica 只读未改；与小爱对齐后冻结）

#### A. `POST /api/kf/im/token`（v5 §4.2 定稿）

- 用户 token 鉴权 + `kfTaskScope` 等价（workspace 成员 + daemon 归属；task token 拒绝）；
  body `{"daemon_id":"<uuid>","workspace_id":"<uuid>"}`（不用 GET 查询串）；响应
  `Cache-Control: no-store`；200 `{"appKey","userId","token"}`（字段名冻结）。
- 错误沿用现有 kf 形状 `{"error":"<msg>","code":"<code>"}`；**OPEN-小爱**映射：
  - 400 `usage`（body 缺/非法）；401 `unauthorized`；403 `forbidden`/`task_token_scope`；
    404 `not-found`（daemon 不属于该用户/工作区，不泄露存在性）；
  - 409 `unbound_unihub` / `unified_account_false`；
  - 503 `im_not_configured`（App/session 配置缺失）；502 `upstream_error`（agentsbb `session/init` 失败）；
    429 `rate_limited`；
  - cache/刷新：server 缓存 `{userId,token}`，不重签顶在线；返回字段不含 AppSecret。

#### B. `daemon_id → rcUserId` 上报（草案，推荐方案 A）

- **方案 A（推荐，零新增端点）**：`/api/kf/im/token` 成功时 server 将返回的 `userId` 落/刷新
  `(workspace_id, daemon_id) → rc_user_id` 映射，供发送侧解析目标 `toUserId`；表结构/命名由小爱定
  （建议沿用 `kf_` 前缀）。
- **方案 B（备选）**：`POST /api/kf/daemon/rongcloud-user`（用户/daemon 鉴权+同 scope），
  body `{"daemon_id":"<uuid>","workspace_id":"<uuid>","rc_user_id":"<userId>"}`，200 `{"ok":true}`；
  仅允许上报当前 token 对应账号 userId。daemon 启动/登录后上报，失败退避重试。
- 发送侧解析不到映射/未绑定/App 未配置 → 不发送 IM，消息保持 `queued` 走 12s 轮询。
- **OPEN-小爱**：选 A 还是 B；若 B，路径/表 schema/重试约定。

#### C. claim 增量 `message_id`（草案）

现有实现核对：`POST /api/kf/task-deliveries/claim?daemon_id=<id>[&workspace_id=<id>]`，CLI body `{}`；
`ClaimDeliveries` 只读 `daemon_id` query 与 middleware workspace，忽略 body；SQL 按 workspace +
`latest.daemon_id` 查全部 queued due 并加 lease，响应 `{"deliveries":[kfTaskDeliveryItem]}`；ack 仍为
`POST /api/kf/task-deliveries/{messageId}/ack?daemon_id=...` + body `{leaseToken,status,code?,error?,retryable?}`。

- **放置建议（推荐 query）**：`POST /api/kf/task-deliveries/claim?daemon_id=<id>&message_id=<uuid>`
  可选；旧 server 天然忽略未知 query，CLI 现有 body `{}` 不变。备选 body `{"message_id":"<uuid>"}`；
  **OPEN-小爱/郝二**二选一冻结。
- 语义：带 `message_id` 只 claim 该条（仍满足全部 due 条件与 daemon/workspace 校验），不满足/不存在
  返回 200 `{"deliveries":[]}`；非法 UUID → 400 `usage`；不带则保持全部 due 现行为；
  `FOR UPDATE OF m SKIP LOCKED` 不变。旧 server 兼容见 §2.2 #5。
- 响应 `kfTaskDeliveryItem` 字段不变：`messageId, workspaceId, leaseToken, taskId, sessionId, directory,
  agentId, agentName, injectText, createdAt`（全部非空，`injectText` ≤8000 runes）。
- ack 不改现有契约；**OPEN-郝二**：IM 路径复用现有 delivery-ack 通道的职责边界（daemon 端点只返回
  delivery，不代 ack）。

### 2.4 本地事件端点（daemon loopback HTTP，草案）

- `GET /kf/team/events?after=<cursor>&wait=10000`，仅 `127.0.0.1`；`wait` 毫秒默认 10000、上限
  10000–15000（< 犇马 `host.serviceRequest` 20s）。
- 鉴权：`Authorization: Bearer <token>`；请求带 `Origin` 头直接拒绝（403）；token 随机、文件 0600、
  不在 env/stdout/status 值中。**OPEN-郝二** token 路径/轮转：建议默认 profile
  `~/.xuangene/team-events.token`、命名 profile `~/.xuangene/profiles/<name>/team-events.token`
  （或按既有 `~/.xuangene/` 状态布局调整），status 只暴露绝对路径。
- 响应：`200 {"cursor":"<opaque>","events":[<deliveryItem>...]}`；等待超时无事件返回
  `{"cursor":"<当前>","events":[]}`（**OPEN-郝二**：200 空数组 vs 204；cursor 单调/不透明，
  `after` 省略返回当前）。同一时刻仅一个活跃长轮询（**OPEN-郝二**：并发第二请求 429/排队/立即空）。
- 发现：`daemon status --output json` additive（**OPEN-郝二**字段名）建议
  `"team_events":{"enabled":true,"url":"http://127.0.0.1:<port>/kf/team/events","token_file":"<绝对路径>"}`，
  或按 v5 备选顶层 `events_url`/`events_port`。默认 profile 行为唯一；端口与 health 端口一样按 profile
  派生/绑定 `127.0.0.1`（避开 2941–3040）。

### 2.5 犇马扩展侧（郝二职责，仅记录）

- service 进程长轮询 daemon `/kf/team/events` → 向 background 暴露 `GET /team/events` →
  background 走统一 `createDeliveries` 单飞串行队列（与 12s 轮询共用实例）+ 进程内
  `processed: Map<messageId, at>`（TTL 10–30min，deliver 前查、ack 后写）→ `host.sessionPrompt` →
  现有 ack 通道。daemon 已把旧 server 返回的全部 deliveries 原样放 events，扩展不得二次过滤丢弃。

## 3. X3：打包、更新、归档与诊断

### 3.1 平台与归档（S1/架构师 2026-12-22 结论）

- `build-exe.mjs` 是宿主原生 Node SEA（bridge 不可交叉编译）；可产 bridge/hub 的 4 平台：
  `windows-amd64`、`linux-amd64`、`linux-arm64`、`darwin-arm64`（与 agentsbb release 一致）。
- xuangene 归档维持 6 平台：
  - 4 个可用平台归档内含：`xuangene[.exe]` + `agentsbb-rc-hub[.exe]` + `agentsbb-rongcloud-bridge[.exe]`
    （全部归档根目录，同目录查找；hub 可由 server module CGO=0 交叉编译，bridge 用原生构建产物）；
  - `windows-arm64`、`darwin-amd64` 归档只放 `xuangene[.exe]`，**不放不可用文件**；
    manifest 标 `rc_hub: unavailable`，CLI 纯轮询。
- `xuangene-release.yml` 需增加 4 原生平台 build matrix（`windows-latest`、`ubuntu-latest`、
  `ubuntu-24.04-arm`、`macos-15`）产出 hub+bridge artifact，package job 聚合 6 平台归档；命令/产物命名/
  校验与小斯对齐（他负责 agentsbb release 产物与命名/校验，我方负责 xuangene workflow/打包/updater）。

### 3.2 manifest schema 草案（待与小斯对齐）

- 归档名不变：`xuangene-cli-<ver>-windows-<arch>.zip` / `xuangene-cli-<ver>-<os>-<arch>.tar.gz`。
- `checksums.txt` 保持 GoReleaser 格式，覆盖归档文件整体 SHA256（不变）。
- `manifest.json`（静态产物清单，xuangene `kf_release_manifest.go` 与 multica
  `scripts/kf_release_manifest.mjs` 解析）每 artifact 增加字段：

```json
{
  "version": "2.0.0",
  "artifacts": [
    {
      "os": "windows", "arch": "amd64", "format": "zip",
      "file": "xuangene-cli-2.0.0-windows-amd64.zip", "sha256": "<hex>",
      "rc_hub": "available"
    },
    {
      "os": "windows", "arch": "arm64", "format": "zip",
      "file": "xuangene-cli-2.0.0-windows-arm64.zip", "sha256": "<hex>",
      "rc_hub": "unavailable"
    }
  ]
}
```

- `rc_hub` 取值（与小斯 2026-12-22 消息对齐）：`"available"` | `"unavailable"`；缺省（旧 manifest）按
  `unavailable` 处理（保守纯轮询，旧 CLI 忽略未知字段）。`latest.json` 保持 GitHubRelease 形状
  （`tag_name` + `assets[].name/browser_download_url`）不变；可选在 `latest.json` assets 之外无新增字段。
- **OPEN-小斯**：`rc_hub` 字段名/放置层级确认；是否需要 `files` 清单（当前固定三文件名可不加）。
- 归档内文件命名/布局冻结为归档根：`xuangene(.exe)`、`agentsbb-rc-hub(.exe)`、
  `agentsbb-rongcloud-bridge(.exe)`；Unix tar 需保持 0755 可执行位（扩展现有 `kf_tar.go` 多文件）。

### 3.3 更新器（xuangene 侧）

1. 下载归档 + 校验 `checksums.txt` 归档 SHA256（不变）。
2. 解包并一次性提取白名单文件（zip/tar.gz；manifest `rc_hub:"available"` 但缺 hub/bridge → 整包失败；
   `unavailable` 时只装 `xuangene`，不失败）；拒绝路径穿越/重复/超大项；保留旧 `xuangene.exe`
   Windows 重命名/复制 fallback 与 `.old-*` 清理。
3. 替换前执行 `agentsbb-rc-hub stop --all`（同目录/PATH 存在 hub 二进制时；超时建议 10s；
   未找到 hub 已明确 exit 0 幂等；失败仅记录/回滚，Windows 下必须避免旧进程占用替换失败）。
   不自动 `kill`、不删 hub 状态目录、不触碰 agentsbb 安装目录。
4. 三文件暂存替换（同目录临时文件 + rename/copy fallback）；任一失败**回滚已替换文件**恢复旧版，
   不留下新旧混合；可恢复失败下载保留策略沿用现有 `kfInstallDownloadedBinary`。
5. 替换后不主动拉起 hub；客户端下次 attach 按需拉起新版本。
6. 双产品同 tag 发布、发布说明写升级顺序+升级前停 hub；旧 agentsbb 每进程 sidecar 靠发布说明/运维清单
   +日志版本提示（不自动杀）。
7. 安装脚本：multica 内嵌 `kf_install.ps1/sh` 及 `scripts/install.*` 盘点见
   `docs/engineering/multica-installer-rc-hub-impact.md`；本轮未改 multica。

## 4. 验收要点

- X1：`go test ./internal/rchub`（已含协议帧/14 错误码/accountKey 向量/信封/假 hub 握手、token 状态门控、
  负向错误码、订阅隔离、updateToken 状态机、control 通道）；接 S1 main `319864c` fixtures 契约测试
  + 真实 `agentsbb-rc-hub` 跨 module 契约测试；Unix socket/Windows pipe 权限拒绝、stale、unauthorized 重读、开关/降级枚举、
  `daemon status` additive 字段与旧字段回归。
- X2：`/api/kf/im/token` 多租户隔离+`no-store`+未配置降级；claim 带/不带 `message_id`、旧 server
  全量 deliveries 全推送；本地 events 长轮询/Origin 拒绝/token 0600/并发/空响应/cursor；信封畸形/
  超 4KiB/`messageUId` 缺失/ring 1024/pendingWake 200；daemon 空闲不 claim、`host.sessionPrompt` 注入、
  终态与 12s 轮询并发幂等。
- X3：6 平台归档内容/checksum/manifest；多文件一次性替换+失败回滚；升级前 `stop --all`；
  Windows 文件占用；2 不可用平台纯轮询；旧命令/JSON/exit code 回归。

## 5. OPEN 清单（按 owner）

| # | 事项 | 归属 | 阻塞 |
|---|---|---|---|
| 1 | `/api/kf/im/token` 错误码/HTTP 映射/缓存限流；映射方案 A/B 与表结构 | 小爱 | X2 端到端 |
| 2 | claim `message_id` query vs body、非法 UUID 行为 | 小爱/郝二 | X2 claim |
| 3 | 本地 events 端口/status 发现字段、token 文件路径/轮转、空响应/并发/cursor、ack 职责、自身回显细节 | 郝二 | X2 本地端点/注入 |
| 4 | manifest `rc_hub` schema、4 原生平台构建产物命名/对接、多文件 tar 可执行位 | 小斯/小丁 | X3 打包 |
| 5 | `kf_install.ps1/sh` 与 multica `scripts/install.*` 是否纳入多文件改造及归属/PR 流程 | 架构师/小丁 | X3 安装 |
| 6 | `rc_hub` 零值字段语义（未附着 connectionState/degradeReason/enabled） | 小爱/架构师 | status 契约测试 |

> S1 PR #3 已合入 main `319864c`（control 通道 + token 状态门控 + `--bridge-path` 统一），原修订阻塞已关闭。
