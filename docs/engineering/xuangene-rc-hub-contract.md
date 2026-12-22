# xuangene rc-hub 客户端与 X2 契约（v1，已按架构师/小斯/郝二确认冻结）

> 日期：2026-12-22　作者：小丁　状态：**v1 草案（待架构师评审）**
>
> 依据：
> - S1 冻结契约（PR #3 合入 main `319864c`）：`docs/engineering/rc-hub-protocol.md`、
>   `docs/engineering/testdata/rc-hub/{spec.json,fixtures.json}`、
>   `server/internal/devicecli/rchub/protocol_fixture_test.go`。
> - 上位设计 v6 §4/§13；实施计划 `...-P1P2实施计划.md`。
> - 架构师小王 + 小斯 + 郝二 2026-12-22 冻结裁决（本文 v1 已全部写入）。
> - 已落骨架：`xuangene/internal/rchub/`（`kf_protocol.go`、`kf_envelope.go`、假 hub 测试），
>   对齐 main `319864c` 的常量/14 错误码/白名单/accountKey 向量/状态门控 hello/control/updateToken。
>
> 本文所有原来标记 **OPEN** 的契约项已冻结；仍未实现的是代码本身与跨仓库 PR（见 §5）。

## 0. 不变量

- `xuangene/` 独立 Go module，禁止 import agentsbb module；`internal/depguard` 白名单已含 `internal/rchub`。
- 正确性权威始终是璇玑 server 状态机 + claim/lease/ACK；融云 IM 只做即时唤醒加速，
  **12s 轮询兜底始终保留**，IM 失败/关闭不影响 `send` 成功及最终送达。
- hub 不调用任何 server API；token/appKey/auth 只在内存与 IPC，不落 xuangene 磁盘、
  不进日志/错误响应/`daemon status`/argv。日志只允许 `userId`/掩码。
- 客户端不直连/启动/杀 bridge、不删除 `hub.json`/`hub.sock`/`hub.token`；stale 清理只由持锁 hub。
  更新器只 `agentsbb-rc-hub stop --all`。
- 同机同 OS 用户同账号（appKey+userId）唯一 hub/唯一融云连接；不跨账号复用目录。
- 协议 v1 修订（错误码/reason/字段）须先经小斯 PR 评审，不私改契约。

## 1. X1：xuangene 生产薄客户端（S1 main `319864c`）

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
- 文件：`hub.lock`、`hub.json` 原子写字段
  `{protocolVersion, hubVersion, pid, endpoint, startedAt, accountKey}`（无 token/appKey/userId）、
  `hub.token`（每次启动 32 随机字节的 64 位小写 hex；客户端只去掉末尾 `\r`/`\n`）、`hub.log`
  （JSON 行脱敏，10 MiB×3）。
- endpoint：Unix `<accountDir>/hub.sock`（目录 0700、socket 0600、`SO_PEERCRED` uid 校验）；
  路径 >100 字节两侧回退 `${TMPDIR:-/tmp}/agentsbb-rc-hub-<uid>/<accountKey>/hub.sock`
  （该目录也须 0700+owner=当前 uid），仍超限报错。客户端 **dial 前**对 endpoint 父目录做
  owner/0700 校验，并对 socket Lstat 校验 owner=当前 uid、类型=socket、mode=0600（主路径与回退路径都适用）；
  不满足拒绝连接并记降级（不泄露 token 内容）。`ensureHub` 对已存在的 accountDir/回退目录必须先校验
  owner/0700，绝不盲目 `MkdirAll`/Chmod 复用他人目录；回退目录由 hub 侧同样强制创建/校验。
  Windows `\\.\pipe\agentsbb-rc-hub-<accountKey>`（当前用户 SID DACL + `ImpersonateNamedPipeClient`）。
  依赖：`github.com/Microsoft/go-winio`（v0.6.2, MIT）+ `golang.org/x/sys/unix`（v0.48.0, BSD-3-Clause）。
- `unauthorized` 重读一次 `hub.token` 重试一次；仍失败降级。

### 1.2 CLI / 生命周期 / 降级

- `agentsbb-rc-hub serve --dir <account-dir> [--bridge-path <path>] [--idle-timeout 60s]`
  （`--bridge-path` 可选：`--bridge-path` > hub 可执行同目录 > `PATH`，解析不到 bridge exit 2；
  xuangene 仍传自己解析到的路径）。
- `stop [--dir <dir> | --all]`（`--all`=当前用户 hub 根下全部账号；未找到 hub 也 exit 0 幂等）；
  `status --dir <dir> --output json`（运行中输出 §8.3 结构 exit 0；未运行 `{"running":false}` exit 0；
  不含 token/appKey/凭据）；exit 0/1/2/3（3=锁被占/`hub_busy`）。
- 就绪判据 = connect + `hello` 成功；`hub.json` 仅提示。attach 单次预算 2s；失败 ensure：
  detached 启动 `serve`（凭据只经 IPC），最多等 10s（100ms 轮询）反复 attach；锁被占 exit 3 则继续
  attach 既有 hub。**hub 进程生命周期不绑定单个客户端/daemon 的 ctx**（不得用 `exec.CommandContext`
  随客户端取消/退出而 Kill；启动前检查 ctx.Err 即可，退出由 hub 自身 idle-timeout 管理），
  避免打断其他共享客户端。失败降到回退路径（xuangene 纯轮询）。客户端重连退避 0.5s→30s+jitter，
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
  - 校验顺序与错误（main `319864c`）：形状/id 非法 `invalid_params` 关；已认证再 hello
    `duplicate_hello` 关；未认证非 `hello`/`control` `auth_required` 关；启动/排空 `hub_busy` 关；
    认证失败限速（60s 内 5 次）`rate_limited` 关；`protocolVersion` 缺失/非整数 `invalid_params`，
    整数≠1 `protocol_mismatch` + `data:{protocolVersion:<客户端请求值>,hubVersion,supportedProtocolVersion:1}`；
    字段形状非法 `invalid_params`；accountKey 不符 `account_mismatch`；auth 不匹配 `unauthorized`；
    订阅白名单外 `invalid_params`；token 状态门控；客户端上限 64 超限 `rate_limited`。
  - token 状态门控（v1 不返回 `token_mismatch`）：hub 尚无当前 token（首次认证）采纳本次 token；
    已有且相同继续；已有且不同时，当前 `connected`/`connecting`（含普通启动/重连/token 刷新进行中）→
    **接受 hello、保留当前 token、不覆盖不重连**，计数 `helloTokenKept`，按实际 state 返回；
    当前 `auth_failed`/`disconnected` → **采纳新 token 并触发一次受控重连**（先 disconnect 再 connect，
    禁止双连接），计数 `tokenAdopted`，hello 结果 `connectionState:"connecting"`，随后广播 `connection` 事件。
  - 成功立即返回 `{protocolVersion:1,hubVersion,userId,connectionState}`（不等 bridge），
    随后立即补发 connection 快照；需要就绪的客户端在 attach 预算内等 `connected`。
- 未认证本地控制通道 `control`（仅 hub CLI `status`/`stop` 与更新器使用；xuangene 薄客户端**不发**
  control、也不订阅它；已认证连接发 control 回 `unsupported_method` 不关）：
  `params:{auth:<hub.token>,op:"status"|"shutdown"}`；`status` 返回 §8.3 status JSON（含 counters
  `helloTokenKept`/`tokenAdopted`），`shutdown` 回 `{"ok":true}` 后优雅退出；未知 op
  `unsupported_method` 不关，参数畸形 `invalid_params` 关，auth 错 `unauthorized` 关（共享认证失败限速）。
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
  `changed:true`、`connecting`；由后续 `connection` 事件通知。
- 同 token（= 当前）：受控重试一次——无进行中尝试则发起一次 connect，`changed:false`、`connecting`；
  该 token 尝试已在进行中则幂等返回（不重复 connect）。
- 并发调用逐帧串行，最后到达生效。
- xuangene 客户端防死循环：收到 `auth_failed` → 单飞（同一时刻一个）重新调
  `POST /api/kf/im/token` → 调 `updateToken`；若再 `auth_failed`（同 token 重试仍失败）→
  停止并降级 `token_rejected`，不循环刷新。
- 账号切换/登出：重新解析 `{appKey,userId,token}`；先断开旧账号 IPC，不跨账号复用目录/token。

### 1.5 `daemon status --output json` additive `rc_hub`（已冻结零值语义）

- daemon `/health` 响应追加 `rc_hub` 对象，`daemon status --output json` 原样透传；旧字段/exit code
  不变；**不新增 `doctor` 命令**。仅在 daemon 可响应 health 时出现（与 health 既有字段存在性一致）。
- 字段恒存在（不用 `omitempty`）：`enabled, attached, pid, hubVersion, protocolVersion,
  connectionState, degradeReason`；形状：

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

- 零值语义（冻结）：
  - 未启用（`enabled=false`）：`attached=false, pid=0, hubVersion="", protocolVersion=0,
    connectionState="", degradeReason="disabled"`。
  - 启用但尚未 attach（启动/attach 中）：`enabled=true, attached=false, pid=0, hubVersion="",
    protocolVersion=0, connectionState="", degradeReason=""`。
  - 已 attach：`enabled=true, attached=true, pid=<hub pid>, hubVersion=<hello>, protocolVersion=<hello>,
    connectionState ∈ connected|connecting|disconnected|auth_failed, degradeReason=""`。
  - 降级（attach/ensure/握手失败或 hub 丢失转纯轮询）：reset 为 `enabled=true, attached=false, pid=0,
    hubVersion="", protocolVersion=0, connectionState="", degradeReason=<8 个固定 reason 之一>`；
    不保留陈旧 pid/版本，细节进日志。
- `pid` 来自 `hub.json`（未知 0）；`hubVersion`/`protocolVersion` 来自 hello 结果；
  不含 token/appKey/凭据。

### 1.6 degradeReason 映射（xuangene 侧实现约定）

| reason | 触发 |
|---|---|
| `disabled` | 开关关闭（POC 未设置/0，GA 显式 0） |
| `no_credentials` | 无可用 token/凭据来源 |
| `unbound_unihub` | 服务端返回 `unbound_unihub`（`kf_unihub_identity` 无 `unihub_user_id`） |
| `unified_account_false` | 账号侧 `unifiedAccount=false`（仅客户端枚举；server 不产出该错误码） |
| `hub_unavailable` | 找不到 hub/bridge、启动失败、连接/hello 失败、权限校验失败、`unauthorized` 重读后仍失败 |
| `protocol_mismatch` | hello `protocol_mismatch`（不杀 hub） |
| `token_rejected` | `auth_failed` 刷新同 token 重试一次后仍失败 |
| `invalid_config` | 本地配置非法（accountKey 输入为空、目录/endpoint 构造失败等）；不含开关环境变量非法值（后者 warning+默认） |

## 2. X2：消息流、服务端接口（已冻结）与本地事件契约（已冻结）

### 2.1 团队消息信封（xuangene 侧冻结）

- om `xuangene_team`；content 为最小信封 JSON（不放正文/摘要），来源：REST publish 发送侧组装，
  hub 原样透传，xuangene `ParseTeamEnvelope` 解析：
  `{"kind":"team","v":1,"targetDaemonId":"...","workspaceId":"...","runId":"...","targetAgentId":"...","messageId":"...","sentAt":"2026-12-22T10:00:00Z"}`
- 校验：唯一 `kind:"team"`（不接受 `xg_team`）、`v:1`；6 个字段非空字符串、无首尾空白、单个 ≤128 字节
  （`messageId` 不额外强制 UUID 格式，非空 ≤128B 即可）；`sentAt` RFC3339（允许小数秒）≤64 字节；
  原始 JSON ≤4096 字节；未知字段忽略；超限/畸形/类型错/不匹配丢弃并计数，不报错不 claim。
- 信封只触发唤醒，不信任内容做权限判断；真实数据一律 claim 取。

### 2.2 daemon 接收、去重、pendingWake

1. `message` 事件要求 `objectName=="xuangene_team"`（客户端仍防御校验）且 `content` 为信封 JSON。
2. 过滤：`targetDaemonId != 本机 daemon_id` 丢弃；`messageId`/`messageUId` 去重环 1024/TTL 10min
   （不做本机发送记录；targetDaemonId+ring+claim 幂等足够）；`messageUId` 缺失丢弃唤醒并计数。
3. 合法唤醒入 `pendingWake`（按 `messageId` 去重，上限 200/TTL 10min，满丢最旧并记日志），
   **不立即 claim**；无活跃长轮询订阅者时不消耗 lease/attempts。pendingWake 中尚未被某活跃长轮询
   返回过的唤醒可在后续活跃长轮询再 claim 返回。
4. 活跃长轮询请求期间：收到唤醒立即（单飞串行）claim，返回 delivery 后移除 pendingWake；
   claim 空/失败记日志、退避重试、TTL 到期丢弃；不忙轮询。lease 过期交服务端重投 + 12s 轮询兜底。
5. 旧 server 兼容：claim 未识别 `message_id` 会返回全部 due deliveries → daemon 必须把响应中**每一条**
   都放入 events 推送，不得筛选/丢弃。daemon 不持久标记 processed。

### 2.3 服务端接口（冻结；multica 仓另开分支/PR 实现）

#### A. `POST /api/kf/im/token`

- 用户 token 鉴权 + `kfTaskScope` 等价（workspace 成员 + daemon 归属；task token 拒绝）；
  body `{"daemon_id":"<uuid>","workspace_id":"<uuid>"}`（不用 GET 查询串）；响应 `Cache-Control: no-store`；
  200 `{"appKey","userId","token"}`（字段名冻结）。
- 响应头/日志：token/appKey 不进响应日志；AppSecret 不出 server；错误沿用现有 kf 形状
  `{"error":"<msg>","code":"<code>"}`。
- 错误映射（冻结）：
  - 400 `usage`（body 缺/非法）；
  - 401 `unauthorized`；
  - 403 `forbidden` / `task_token_scope`（成员/归属越权）；
  - 404 `not-found`（daemon 不可解析，不泄露存在性）；
  - 409 `unbound_unihub`（未绑定 UniHub / `kf_unihub_identity` 无 `unihub_user_id`）；
  - 429 `rate_limited`（透传 `Retry-After`）；
  - 502 `upstream_error`（agentsbb `session/init` 非成功响应/5xx；401/403 配置错误记脱敏日志+告警，
    可按 502/503 合理映射但不得重试风暴）；
  - 503 `im_not_configured`（璇玑 env `XUANGENE_AGENTSBB_*` / `RONGCLOUD` 缺失）；
  - 500 `internal`。
  - **server 不产出 `unified_account_false`**（该 reason 仅保留在 xuangene 客户端降级枚举）。
- server 缓存 `{userId,token}`（短 TTL 5min 起步、配置化）+ single-flight；禁止每条消息/每次 daemon 启动
  都打 `session/init`；日志不含 secret/token。

#### B. `daemon_id → rcUserId` 映射（方案 A 冻结）

- `/api/kf/im/token` 成功时 server 将返回的 `userId` 落/刷新映射，供发送侧解析目标 `toUserId`。
- 表 `kf_daemon_rongcloud_user`（kf_ 迁移）：`daemon_id` 唯一、`workspace_id`、`rc_user_id`、`updated_at`
  （按需清理）。
- 发送侧按目标 daemon 最新映射解析 `toUserId`；解析不到/未绑定/未配置 → 不发 IM，
  消息保持 `queued` 走 12s 轮询。方案 B 不启用。

#### C. claim 增量 `message_id`（query 冻结）

- `POST /api/kf/task-deliveries/claim?daemon_id=<id>[&workspace_id=<id>][&message_id=<uuid>]`
  （现 CLI body `{}` 不变；`message_id` 可选）。
- 非法 UUID → 400 `usage`；带 `message_id` 只 claim 该条（仍满足全部 due 条件与 daemon/workspace 校验），
  不存在/不满足 due 返回 200 `{"deliveries":[]}`；不带则保持全部 due 现行为；
  `FOR UPDATE OF m SKIP LOCKED` 不变。
- 响应 `kfTaskDeliveryItem` 字段不变：`messageId, workspaceId, leaseToken, taskId, sessionId, directory,
  agentId, agentName, injectText, createdAt`（全部非空，`injectText` trim 后非空且 ≤8000 runes，
  `sessionId` 必填；server 校验/测试覆盖）。
- ack 不改现有契约：`POST /api/kf/task-deliveries/{messageId}/ack?daemon_id=...` + body
  `{leaseToken,status,code?,error?,retryable?}`；daemon events 端点只返回 delivery，不代 ack。

### 2.4 本地事件端点（daemon loopback HTTP，冻结默认）

- `GET /kf/team/events?after=<cursor>&wait=10000`，**只绑定 `127.0.0.1`**（禁止 0.0.0.0/::），
  并校验对端为 loopback（非仅靠绑定）；`wait` 夹到 `[0,10000]`（缺省/非法=10000；犇马发 8000），
  响应 ≤ `wait+1s` 返回。
- 请求带 `Origin` 或 `Sec-Fetch-Site` 非 same-origin → 403；不返回 CORS 头。
- 鉴权：`Authorization: Bearer <token>`，token 常量时间比较。
- token 文件：
  - `team_events.enabled:true` 时文件须**已存在**、当前 OS 用户可读、**开始监听前写好**（避免竞态）；
  - 单行 token，末尾换行可接受，无空白，长度 ≥32 字节（hex/base64url）；
  - 文件 0600；默认 profile `~/.xuangene/team-events.token`，命名 profile
    `~/.xuangene/profiles/<name>/team-events.token`（按既有状态布局调整）；daemon 重启可轮换 token；
    犇马只读文件，401 重读一次再退避；不在 env/stdout/status 值中。
- 响应：
  - 200（非 204）`{"cursor":"<opaque>","events":[<deliveryItem>...]}`；`Cache-Control: no-store`；
  - 超时/无事件：200 `{"cursor":"<当前>","events":[]}`；
  - 每个 event 为完整 `kfTaskDeliveryItem`（含各自 `workspaceId`/`leaseToken`；旧 server 返回全部 due 时
    每条都带各自字段，犇马逐条串行注入、逐条 ack）；`injectText` trim 后必须非空
    （server 校验/测试覆盖，daemon 透传不截断；≤8000 runes）；`sessionId` 必填（只注入已有 session）；
    其余字段保留（犇马忽略未知字段）；
  - `after` 不透明，犇马只回传上次 cursor；**首次 / 未知 / daemon 重启后的 `after` 必须返回空
    events + 当前 cursor，不从 0 重放 pendingWake、不重放已返回/已 ack 的历史**；
    pendingWake 中尚未返回过的唤醒可在后续活跃长轮询再 claim 返回；未 ack lease 过期由 12s poll
    或下次 wake 重投；
  - pendingWake 按 `messageId` 去重（上限 200/TTL 10min，见 §2.2）；同一时刻仅一个活跃长轮询；
  - 并发第二活跃长轮询 → 429 busy，body 可选 `{"code":"busy","retry_after_ms":<int>}`
    （建议 2000–5000，另带 `Retry-After` 头）；犇马优先用 `retry_after_ms`，缺省退避 2–5s 带抖动，
    **不单独解析 `Retry-After` 头**；
  - daemon 进程内 `processed` 由犇马维护（Map），daemon 不持久标记 processed。
- 发现：`daemon status --output json` 必须在 3 秒内返回（不因读文件/探端口变慢）；
  additive `team_events:{enabled,url,token_file}`（url 为原样 base，犇马自行拼 `?after=&wait=`；
  token_file 为绝对路径；端口与 health 一样按 profile 派生/绑定 127.0.0.1，避开 2941–3040、不硬编码；
  端口重启变化后 status 必须反映新 url）。daemon 未运行/功能关时省略 `team_events` 或
  `enabled:false`（url/token_file 可为 null/缺省）。
- 日志不写正文/token。

### 2.5 犇马扩展侧（郝二职责，仅记录）

- service 进程长轮询 daemon `/kf/team/events` → 向 background 暴露 `GET /team/events` →
  background 走统一 `createDeliveries` 单飞串行队列（与 12s 轮询共用实例）+ 进程内
  `processed: Map<messageId, at>`（TTL 10–30min，deliver 前查、ack 后写）→ `host.sessionPrompt` →
  现有 ack 通道。旧 server 返回全部 deliveries 时 events 每条带各自 `workspaceId`/`leaseToken`，
  扩展逐条串行注入并逐条 ack，不得二次过滤丢弃。
- `events` 通道推送的 delivery 在犇马队列内标记来源（不改 events 字段）：若注入报 `NOT_FOUND`
  （如多犇马实例时 session 在另一实例），仅对事件通道来源的 delivery 改发 ack
  `failed + retryable:true`（由持 session 实例 12s poll 领走）；12s poll 拿到的仍按现有
  `NON_RETRYABLE_CODES` 处理。
- **已知限制（不阻塞契约冻结）**：多犇马实例时事件推到持长轮询实例，session 在另一实例会
  NOT_FOUND；靠上述 retryable ack + 12s poll 兜底（受下文 server 的 attempts/lease/24h 规则约束），
  单连接设计不变。

### 2.6 server ack `failed + retryable:true` 的现行封顶（核对 multica 现状）

核对文件：`server/internal/handler/kf_task_delivery_handler.go`、
`server/internal/workflow/kf_agent_message.go`（2026-12-22 main，只读）：

- Lease 时长：`KfAgentMessageLeaseDuration = 60s`；claim 时 `attempts = attempts + 1`。
- 租约过期 sweep：`lease_expires_at <= now()` 时，`attempts >= KfAgentMessageMaxAttempts (5)` →
  `status='failed'`、`last_code='lease_expired'`；否则重新 `queued` 并按
  `KfAgentMessageBackoff(attempts)` 设置 `next_attempt_at`。
- ack `failed + retryable:true`：若 `retry_since` 已存在且 `now >= retry_since + 24h` → 立即
  `status='failed'`（24h 封顶）；否则 `status='queued'`、`retry_since = COALESCE(retry_since, now())`、
  `next_attempt_at = now() + Backoff(attempts)`。
- Backoff：`attempts<=2` 0s；3 → 15s；4 → 60s；5 → 5min；>5 → 30min。
- sweep 另将 `status='queued'` 且 `retry_since <= now()-24h` 的消息置 `failed`。
- **冻结补齐规则（架构师 2026-12-22 裁决，multica server X2 PR 实现+测试）**：ack
  `failed + retryable=true` 时先检查 `attempts >= KfAgentMessageMaxAttempts (5)` → **直接
  `status='failed'`**（不再 requeue；`last_code` 用 ack 传入 code，空则用 `max_attempts`）；
  否则再走 24h 封顶判断（`retry_since` 已存在且 `now >= retry_since+24h` → failed），再否则 requeue。
  Backoff 保持（<=2 0s；3 15s；4 60s；5 5min；>5 30min）；sweep 的 attempts>=5→failed、
  queued `retry_since<=now()-24h`→failed 保持不变。测试须覆盖：第 5 次 retryable ack→failed、
  24h 封顶、backoff、lease 过期第 5 次→failed、与 sweep 一致。
- **实现前按已知限制记录，不阻塞契约冻结**：multica server 代码尚未落该 attempts 硬封顶；
  现状仅 lease 过期路径有 attempts>=5，retryable ack 持久重试可超过 5 次（仅受 24h/backoff 约束）。

## 3. X3：打包、更新、归档与诊断（冻结）

### 3.1 平台与归档

- `build-exe.mjs` 是宿主原生 Node SEA（bridge 不可交叉编译）；可产 bridge/hub 的 4 平台：
  `windows/amd64`、`linux/amd64`、`linux/arm64`、`darwin/arm64`（manifest os 写 `macos`）。
- xuangene 归档维持 6 平台：
  - 4 可用平台归档根目录：`xuangene[.exe]`、`agentsbb-rc-hub[.exe]`、`agentsbb-rongcloud-bridge[.exe]`；
  - `windows/arm64`、`macos/amd64`（原 darwin-amd64）只放 `xuangene[.exe]`，不放不可用文件，
    manifest 标 `rc_hub: unavailable`，CLI 纯轮询。
- 归档命名不变：`xuangene-cli-<ver>-<os>-<arch>.zip|.tar.gz`。

### 3.2 manifest schema（冻结）

- `manifest.json`（静态产物清单，`xuangene/internal/cli/kf_release_manifest.go` 与
  multica `scripts/kf_release_manifest.mjs` 解析）形状：
  `{version, artifacts:[{os,arch,format,file,sha256,rc_hub}]}`；`rc_hub` 仅加在 `artifacts[]` 条目顶层，
  与 os/arch/format/file/sha256 并列，取值固定小写字符串 `"available" | "unavailable"`。
  - `available`：windows/amd64、linux/amd64、linux/arm64、macos/arm64；
  - `unavailable`：windows/arm64、macos/amd64；
  - 缺省（旧 manifest）或取值不在枚举内 → 消费者按 `unavailable` 保守处理（纯轮询降级）；
    旧 CLI/updater 忽略未知字段不受影响；新 manifest 必须 6 条 artifact 全带 `rc_hub`。
  - 不新增 `files` 清单（运行时以二进制实际存在/路径解析为准）。
- `checksums.txt` 保持 GoReleaser 格式，只对最终归档整体 SHA-256（hub/bridge 随归档校验，
  不单独列入 checksums.txt、不单独发 GitHub 资产）。
- `latest.json` 保持 GitHubRelease 形状（`tag_name` + `assets[].name/browser_download_url`）不变；
  updater 只读 latest.json 的 tag/assets，不依赖 rc_hub。
- 归档内文件命名/布局冻结为归档根三文件名；Unix tar 中三个可执行文件均需 mode 0755
  （现 `kf_tar.go` 0666 必须改为可按文件设置 0755）；zip 保持 Windows 行为。

### 3.3 xuangene-release 构建矩阵/命令（冻结；小丁实现 workflow/打包）

1. 构建 job runner 矩阵：`windows-latest`（windows/amd64）、`ubuntu-latest`（linux/amd64）、
   `ubuntu-24.04-arm`（linux/arm64）、`macos-15`（darwin/arm64）。每 job：checkout +
   setup-node 22 + setup-go（`go-version-file: server/go.mod`，
   `cache-dependency-path: server/go.sum`）+ `pnpm install --frozen-lockfile`。
2. bridge 构建（必须宿主原生，不可交叉）：
   `pnpm --filter @quukk/agentsbb-sidecar build:bridge` →
   `packages/agentsbb-sidecar/dist/agentsbb-rongcloud-bridge[.exe]`。
3. hub 构建：在 `server` 目录
   `CGO_ENABLED=0 GOOS=<goos> GOARCH=<goarch> go build -buildvcs=false -trimpath -ldflags "-s -w -X main.version=<X.Y.Z>" -o <stage>/agentsbb-rc-hub[.exe] ./cmd/agentsbb-rc-hub`
   （S2 落地该命令；建议各 runner 原生构建 hub；`hubVersion` 为裸 semver，与 tag `agentsbb-vX.Y.Z`
   去前缀一致；`hub --version` 输出裸 semver）。
4. 聚合打包：4 个构建 job upload-artifact（内部名 `hub-<os>-<arch>`、`bridge-<os>-<arch>`）；
   package job 仍 `windows-latest` 跑 `kf_package_cli.ps1`（改造接收预置 hub/bridge 目录，
   装配 4 平台三文件归档与 2 平台纯 CLI 归档，不在 package job 交叉构建 bridge）。
5. 校验：`checksums.txt`/hash 仅对最终归档计算；manifest 复用 checksums 值 + `rc_hub`。

### 3.4 更新器（xuangene 侧）

1. 下载归档 + 校验 `checksums.txt` 归档 SHA-256（不变），先验 SHA-256 后再解包/执行。
2. 解包提取白名单文件到安装目录（仅 `filepath.Base`，拒绝路径穿越与目录项，保留 0755 可执行位）：
   - `rc_hub:"available"` 需同时含 `xuangene[.exe]`、`agentsbb-rc-hub[.exe]`、
     `agentsbb-rongcloud-bridge[.exe]`，缺任一 → 整包失败；
   - `rc_hub:"unavailable"`/缺省：只装 `xuangene[.exe]`，不失败；旧包兼容。
3. 替换前若同目录/PATH 存在 hub 二进制，执行 `agentsbb-rc-hub stop --all`（超时建议 10s；
   未找到 hub 已 exit 0 幂等；失败仅记录/回滚，Windows 下必须避免旧进程占用替换失败）；
   不自动 `kill`、不删 hub 状态目录、不触碰 agentsbb 安装目录。
4. 三文件暂存替换（同目录临时文件 + rename/copy fallback）；任一失败**回滚已替换文件**恢复旧版，
   不留下新旧混合；可恢复失败下载保留策略沿用现有 `kfInstallDownloadedBinary`。
5. 替换后不主动拉起 hub；客户端下次 attach 按需拉起新版本。
6. 双产品同 tag 发布、发布说明写升级顺序+升级前停 hub；旧 agentsbb 每进程 sidecar 靠发布说明/运维清单
   +日志版本提示（不自动杀）。

### 3.5 安装脚本与 multica 归属（冻结）

- multica 安装脚本纳入 P2 X3，**单独 multica PR**（不与 xuangene PR 混）；范围只限
  `server/internal/handler/kf_install.ps1`、`kf_install.sh`、相关 `go:embed`/测试；遵循 KF 规则
  （新增 kf_ 文件、最小化改上游+标记、禁 sqlc generate、禁 migrate down、勿提交工作区无关改动）。
- 改造：白名单复制 xuangene + 存在则同目录装 `agentsbb-rc-hub`/`agentsbb-rongcloud-bridge`
  （不塞不可用文件）；替换前调用 `stop --all`（幂等 exit 0，失败中止/回滚）；三文件暂存替换+失败回滚；
  Unix 0755；Windows `.old-*` 覆盖三文件；保留 PATH/自启/install.json 逻辑；更新测试。
- `scripts/install.sh/ps1`（GitHub 旧渠道）**本轮不动**；multica 备份 CLI/daemon
  （`server/internal/cli/update.go` 等）**不动**。
- `scripts/kf_release_manifest.mjs`：先确认仍被流水线使用；未用则不动并在报告说明，在用则随
  multica PR 同步（需与 `xuangene/internal/cli/kf_release_manifest.go` 一致）。

## 4. 验收要点

- X1：`go test ./internal/rchub`（协议帧/14 错误码/accountKey 向量/信封/假 hub 握手、token 状态门控、
  订阅隔离、updateToken 状态机、control 通道）；生产薄客户端发现/attach/ensure/重连/降级/status
  rc_hub 测试；S1 fixtures 契约测试；真实 `agentsbb-rc-hub` 跨 module 契约测试（待 S2 落地）；
  Unix socket/Windows pipe 权限拒绝、stale、unauthorized 重读、旧字段/exit code 回归。
- X2：`/api/kf/im/token` 多租户隔离+`no-store`+缓存/单飞+错误映射；映射表 `kf_daemon_rongcloud_user`；
  claim 带/不带 `message_id`、非法 UUID 400、旧 server 全量 deliveries 全推送（events 每条带各自
  `workspaceId`/`leaseToken`）、`injectText` trim 非空且 ≤8000 runes、`sessionId` 必填；本地 events
  绑定 127.0.0.1/peer 校验/Origin 403/Bearer 常量时间/token 文件 0600 且监听前存在/`wait` 夹取/
  200 空数组+`no-store`/首次/未知/重启 cursor 不重放/并发 429 body `retry_after_ms`/daemon 不代 ack；
  ack retryable attempts/lease/24h 封顶（含补齐 attempts>=5 硬封顶）；信封畸形/超 4KiB/
  `messageUId` 缺失/ring 1024/pendingWake 200；daemon 空闲不 claim、扩展 NOT_FOUND retryable、
  12s 轮询并发幂等。
- X3：6 平台归档内容/checksum/manifest 全带 rc_hub；多文件一次性替换+失败回滚；升级前 `stop --all`；
  Windows 文件占用；2 平台纯轮询；multica 安装脚本回归；旧命令/JSON/exit code 回归。

## 5. 实现/交付清单（契约已冻结，待代码 PR）

| # | 事项 | 归属 | 交付位置 |
|---|---|---|---|
| 1 | X1 生产薄客户端（发现/attach/ensure/hello/重连/token 刷新/降级/status rc_hub） | 小丁 | agentsbb_cli `xuangene/rc-hub-p1` PR |
| 2 | manifest `rc_hub` + updater 多文件/stop --all/回滚 + kf_package_cli.ps1/xuangene-release 4 原生矩阵 + tar 0755 | 小丁 | 同上 |
| 3 | multica `/api/kf/im/token`、映射表 `kf_daemon_rongcloud_user`、claim `message_id` query | 小丁 | multica 另开分支/PR |
| 4 | multica `kf_install.ps1/sh` 多文件/stop --all/回滚 + `go:embed` 测试 | 小丁 | multica 另开 PR |
| 5 | 本地 `/kf/team/events` 端点、token 文件、status `team_events`、信封/去重/pendingWake/claim 编排 | 小丁 | agentsbb_cli PR（X2 daemon 侧） |
| 6 | 真实 hub 跨 module 契约联调 | 小斯 S2 后通知小丁 | agentsbb_cli CI/验收 |
| 7 | 犇马扩展消费 `/kf/team/events` + `host.sessionPrompt` + ack | 郝二 | 犇马仓 |
