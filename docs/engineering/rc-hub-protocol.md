# rc-hub-protocol v1（本机共享融云 Sidecar Hub 协议冻结）

> 日期：2026-12-22　状态：**v1 冻结（S1）**　负责人：agentsbb CLI 侧（小s）　评审：架构师小王 / 小丁 / 小爱
>
> 依据：
> - `docs/design/2026-12-22-团队消息融云共享侧车Hub-设计-v6.md`（连接模型、§13 S1 裁决，v6 为上位设计；本文件是其协议落地冻结版）
> - `docs/plans/2026-12-22-团队消息融云共享侧车Hub-P1P2实施计划.md`（任务 S1–S5）
> - 机器可读契约：`docs/engineering/testdata/rc-hub/spec.json`、`fixtures.json`
> - 校验测试（验证代码）：`server/internal/devicecli/rchub/protocol_fixture_test.go`
>
> 变更规则：`protocolVersion` 为主版本整数（= 1）。主版本必须相等；未知字段/未知事件/未知 reason 忽略；v1 内只做向后兼容的增量字段。

## 1. 范围与不变量

- 每台机器、每个 OS 用户、每个融云账号（appKey + userId）只有一个 `agentsbb-rc-hub` 进程，持有唯一 `rongcloud-bridge` 子进程和唯一融云长连接；`agentsbb`（supervisor / 每个 `run --agent`）与 `xuangene daemon` 都是本机 IPC 客户端。
- 本协议只覆盖 **hub ↔ 客户端** 的本机 IPC；hub ↔ bridge 的内部 RPC 不对外暴露，且**不存在任意 bridge 方法透传**。
- 通道无网络监听、只接受同一 OS 用户；融云 `appKey/userId/token` 只在内存与 IPC 传输，不写盘、不进日志/argv/错误响应/`status`；`hub.json`/`hub.token` 只用于发现与鉴权。
- 客户端业务语义不变：agentsbb 的 `runtime/loop.go`（`InboundIMMessage`、own-message 回显过滤、`routeFieldsMatch`、`MessageUID` 去重、`command`/`chat_stop` 分发）与 xuangene 的信封/claim/去重逻辑均不改；hub 只做连接共享、订阅过滤、RPC 复用。
- 二进制名冻结：`agentsbb-rc-hub[.exe]` 与 `agentsbb-rongcloud-bridge[.exe]`。

## 2. 发现目录与权限

### 2.1 `accountKey`

- `appKey` / `userId` 原样参与计算，**不 trim、不改大小写**；任一为空值拒绝（客户端视为 `invalid_config`，不进入 hub 路径）。
- `accountKey = sha256(appKey + 0x00 + userId)[:16]`，取 SHA-256 原始字节的小写十六进制前 16 个字符。
- 固定向量（fixtures `vectors`，Go 测试复算）：

| appKey | userId | accountKey |
|---|---|---|
| `test-appkey` | `u_1001` | `9faddc07c7df4573` |
| `app key ` | ` UserID ` | `07201ac6fe21ffa3` |
| `TestAppKey` | `u_1001` | `ee5b52bc7b74207f` |

### 2.2 目录优先级与布局

- 根目录优先级：`--hub-dir` 参数 / 环境变量 `RC_HUB_DIR` > 平台默认根目录；根目录下按账号再建 `<accountKey>/` 子目录（即 `--hub-dir`/`RC_HUB_DIR` 是**根目录**，账号目录为 `<root>/<accountKey>`）。
- 平台默认根目录：
  - Windows：`%LOCALAPPDATA%\agentsbb\rc-hub`
  - Unix：`${XDG_RUNTIME_DIR:-$HOME/.cache}/agentsbb/rc-hub`
- 账号目录内文件：
  - `hub.lock`：OS 独占锁（Unix `flock` / Windows `LockFileEx`），hub 生命周期内持有；抢锁失败 exit code 3（对应 error code `hub_busy`）。
  - `hub.json`：原子写（同目录临时文件 + rename），字段固定 `{protocolVersion, hubVersion, pid, endpoint, startedAt, accountKey}`（**不含** token / appKey / 真实 userId）。
  - `hub.token`：hub 每次启动用 crypto/rand 生成 32 字节、写 64 位小写十六进制字符串，原子写；文件仅 0600／仅当前用户。客户端读取时只去掉末尾换行（`\r`/`\n`），其余原样。
  - `hub.log`：结构化 JSON 行日志（脱敏），轮转 10 MiB × 3 个文件（`hub.log`、`hub.log.1`、`hub.log.2`）；hub 的 stdio/stderr 也重定向到日志；Windows detached 启动不弹控制台窗口。
- 权限：Unix 账号目录 0700、属主当前 uid；文件 0600。Windows 目录/文件仅当前用户 SID 的 DACL。客户端在读取 `hub.json`/`hub.token` 前校验 Unix 目录属主与 0700、文件 0600；不满足拒绝连接并记日志。
- 客户端**不删除** `hub.json`/`hub.sock`/`hub.lock`；stale 清理只在 hub 持锁后执行（删旧 socket、覆盖 `hub.json`）。`hub.token` 在 hub 启动时轮换。

### 2.3 Endpoint

- Unix：账号目录下 `hub.sock`（0600）。当 socket 路径长度 > 100 字节时，hub 与客户端两侧统一回退到 `${TMPDIR:-/tmp}/agentsbb-rc-hub-<uid>/<accountKey>` 目录下的 `hub.sock`（该目录 0700、属主校验）；仍超限则报错降级。`hub.json.endpoint` 记录实际路径。
- Windows named pipe：`\\.\pipe\agentsbb-rc-hub-<accountKey>`，创建时 SecurityDescriptor 仅当前用户 SID。
- 同用户校验：Unix 用 `SO_PEERCRED` 校验 `uid == hub uid`；Windows 用仅当前用户 SID DACL + `ImpersonateNamedPipeClient` 复核同用户。任一不满足立即关闭，不进入协议帧处理。（2026-12-22 勘误：Windows 复核实现改为管道 DACL + 客户端 PID→TokenUser SID 比对、fail-closed，见 §14.1）
- 依赖（S2 引入并经裁决批准）：`github.com/Microsoft/go-winio`（MIT）与 `golang.org/x/sys/unix`（`golang.org/x/sys` v0.48.0，BSD-3-Clause）；引入时 `go mod tidy` 并在本文件/S2 记录版本与许可证。

### 2.4 二进制查找顺序

- hub 可执行：`--hub-path` / `AGENTSBB_RC_HUB_PATH`（xuangene：`--hub-path` / `XUANGENE_RC_HUB_PATH`）> 客户端可执行同目录 > `PATH`。
- bridge 可执行：客户端侧解析顺序 `--bridge-path` / `AGENTSBB_BRIDGE_PATH`（xuangene：`--bridge-path` / `XUANGENE_BRIDGE_PATH`）> hub 可执行同目录 > `PATH`；`agentsbb` 旧每进程 sidecar 回退路径仍可使用自身内嵌 bridge，`agentsbb-rc-hub` 本体不内嵌 bridge。客户端拉起 hub 时把解析到的 bridge 路径通过 `--bridge-path` 传给 hub；hub 侧 `--bridge-path` 为可选参数，自身解析顺序相同（`--bridge-path` > hub 可执行同目录 > `PATH`），启动时解析不到可执行 bridge → exit 2（见 §8.2）。
- 找不到 hub 或 bridge：不进入共享路径，按降级 reason 处理（见 §8）；不塞入不可用文件/不半启动。

## 3. 传输与帧

- JSON-lines：UTF-8、每帧一个 JSON **对象**、`\n` 结束；空行忽略；非法 UTF-8、非对象、非法 JSON、单行多个值均视为协议错误。
- 单帧上限 1,048,576 字节（1 MiB，不含行尾 `\n`）；超限回 `frame_too_large` 后关闭（错误帧尽力发送）；实现不得为超大帧分配无界缓冲。
- 所有方向帧共享同一行协议；未知 JSON 字段忽略并继续（前向兼容）；已知字段类型错误属 `invalid_params`。
- 四类帧形状（用是否存在 `method`/`result`/`error`/`event` 区分，不允许混合）：

| 帧 | 方向 | 形状 |
|---|---|---|
| 请求 | 客户端 → hub | `{"id":<int>,"method":"<name>","params":{...}}` |
| 成功响应 | hub → 客户端 | `{"id":<int>,"result":{...}}` |
| 错误响应 | hub → 客户端 | `{"id":<int>,"error":{"code":"<code>","message":"<text>","data":{...可选}}}`；无法关联请求时省略 `id` |
| 事件 | hub → 客户端 | `{"event":"message"|"connection","params":{...}}` |

- `id`：请求必填，正整数，范围 `1..9007199254740991`（2^53-1）；每连接内同一时刻不得重复（重复/非法 → `invalid_params`，不关闭）；响应必须原样回显 `id`。
- `error.message` 只给人看，不得含 token/appKey/凭据；`error.data` 仅在协议明确要求时使用（当前仅 `protocol_mismatch`）。

## 4. 握手（hello）

连接建立后客户端第一帧**必须**是 `hello` 请求（长连接）或 `control` 请求（短连接本地控制，§6.2）；握手总超时 5s（hub 侧 5s 未完成认证则关闭；客户端 attach 单次预算 2s，见 §8）。

```json
{"id":1,"method":"hello","params":{
  "protocolVersion":1,
  "client":{"name":"agentsbb","version":"2.0.0","pid":12345},
  "appKey":"test-appkey",
  "userId":"u_1001",
  "token":"rc-token-A",
  "auth":"hub-secret-fixture",
  "subscribe":["RC:TxtMsg","card_message","xuangene_team"]
}}
```

- `protocolVersion`：正整数，必须等于 1。
- `client`：必填对象；`name`、`version` 为非空字符串 ≤ 64 字符；`pid` 为正整数。
- `appKey`、`userId`、`token`、`auth`：必填非空字符串，原样使用（不 trim、不改大小写）。
- `subscribe`：可选；数组；最多 64 项，每项非空字符串 ≤ 64 字符，空数组与省略等价（= 不收 message 事件，只收 connection 事件，适用于只发不收客户端）。

### 4.1 校验顺序与错误（确定性）

1. 帧大小/JSON/对象/`id` 形状非法 → `invalid_params`，关闭。
2. 已认证连接再次收到 `hello` → `duplicate_hello`，关闭。
3. 未认证且 `method` 既不是 `"hello"` 也不是 `"control"` → `auth_required`，关闭（不暴露方法是否存在）；`control` 走 §6.2，不进入 hello 流程。
4. hub 正在启动/排空/停止中 → `hub_busy`，关闭（客户端重试 attach）。
5. 认证失败限速已触发 → `rate_limited`，关闭。
6. `protocolVersion` 缺失/非整数 → `invalid_params`；整数但不等于 1 → `protocol_mismatch`，`data:{protocolVersion:<客户端请求值>, hubVersion:"<hub 版本>", supportedProtocolVersion:1}`，关闭。
7. 其余字段形状/长度非法 → `invalid_params`，关闭。
8. 由 `appKey`+`userId` 计算的 `accountKey` 与 hub 账号目录 `accountKey` 不一致 → `account_mismatch`，关闭。
9. `auth` 与 hub 内存 `hub.token` 常量时间比较不相等 → `unauthorized`，关闭。
10. `subscribe` 含白名单外类型 → `invalid_params`，关闭。
11. `token` 与 hub 当前融云 token 的关系（状态门控；v1 不返回 `token_mismatch`）：
    - hub 尚无当前 token（首次认证）：采纳本次 `token` 为当前 token。
    - 已有当前 token 且相等：继续。
    - 已有当前 token 且不同：
      - 当前 `connectionState` 为 `connected` 或 `connecting`（含普通启动/重连/token 刷新进行中）：**接受 hello、保留当前 token**（不覆盖、不触发重连、不影响已建连接），计数 `helloTokenKept` 并写脱敏日志提示；hello 响应按实际 state 返回。
      - 当前 `connectionState` 为 `auth_failed` 或 `disconnected`：**采纳新 token**（替换内存当前 token），按 §6.1 `updateToken` 新值语义触发一次受控重连（先 `disconnect` 再 `connect`，同一 bridge、禁止双连接），计数 `tokenAdopted`，hello 响应 `connectionState:"connecting"`，随后按状态变化广播 `connection` 事件。
    - 该门控防止受控轮换后「hub 守旧 token 反复 `auth_failed`、新客户端带新 token 又 attach 不进」的死锁。
12. 通过 → 注册客户端（上限 64，超限 → `rate_limited`，关闭）。

认证失败限速：同一 hub 对 hello 的 `unauthorized`/`account_mismatch` 与 control 的 `unauthorized`，60s 窗口内累计 5 次后，随后 60s 内新 hello/control 直接回 `rate_limited` 并关闭；成功认证（hello 成功或 control 鉴权通过）清零计数。限速不改变其它客户端已建立连接。

### 4.2 成功响应与连接快照

```json
{"id":1,"result":{"protocolVersion":1,"hubVersion":"2.0.0","userId":"u_1001","connectionState":"connecting"}}
```

- `connectionState` 取值：`connected` | `connecting` | `disconnected` | `auth_failed`。
- 认证通过后**立即**返回该响应（不等 bridge 连上）；随后**立即补发一次当前 `connection` 事件快照**（与响应中 state 相同，含 reason/code/at，connected 含 `selfUserId`）。需要“连接就绪”语义的客户端在自身 attach 超时内继续等 `connection.state == "connected"`。
- 首个认证客户端触发 bridge 启动/连接（若尚未运行）；后续客户端只复用。
- token 门控（§4.1 第 11 步）不改变响应形状：保留当前 token 时 `connectionState` 为实际状态；采纳新 token 触发受控重连时为 `connecting`。`control` 通道不建立认证会话、不返回该响应（§6.2）。

## 5. 事件（hub → 客户端）

### 5.1 `message`

```json
{"event":"message","params":{
  "objectName":"RC:TxtMsg",
  "fromUserId":"u_2002",
  "toUserId":"u_1001",
  "targetId":"u_2002",
  "conversationType":1,
  "messageUId":"MU-1",
  "content":"{\"content\":\"hi\"}",
  "receivedAt":"2026-12-22T12:00:01.123Z"
}}
```

- 必填：`objectName`（非空字符串）、`fromUserId`（非空字符串）、`targetId`（字符串，可为空串）、`conversationType`（整数）、`content`（非空字符串，**bridge 原始 JSON 字符串原样透传，不解析、不重写**）、`receivedAt`（hub 收到时刻，RFC3339 UTC）。
- 可选：`toUserId`（字符串，bridge 提供时带出）、`messageUId`（字符串；某类消息可能缺失，缺失时省略）。
- 业务对齐（已核对 `server/internal/devicecli/runtime/loop.go`）：agentsbb `InboundIMMessage` 消费 `ObjectName/FromUserID/TargetID/ConversationType/Content/MessageUID`；own-message 回显由客户端按 `FromUserID == SelfUserID` 丢弃；`RC:TxtMsg` 再做 `routeFieldsMatch(content, machineID, agent)`；`MessageUID` 走既有去重；`command`/`chat_stop` 走原分发。因此 **hub 不按发送者过滤、不去 own 消息、不解析/改写 Content**；`SelfUserID` 以 hello 响应中的 `userId` 为准。`toUserId` 为附加字段，未知字段被忽略。
- 投递：仅投给订阅了该 `objectName` 的已认证客户端；未订阅/未注册类型在 hub 丢弃并计数；不缓存、不落盘。`content`/正文不写日志。
- 每连接事件按 bridge 到达顺序写入，不保证跨客户端重排。

### 5.2 `connection`

```json
{"event":"connection","params":{"state":"connected","selfUserId":"u_1001","at":"2026-12-22T12:00:00.500Z"}}
{"event":"connection","params":{"state":"auth_failed","reason":"auth_failed","code":20005,"at":"2026-12-22T12:00:00.500Z"}}
```

- 必填：`state` ∈ `connected` | `connecting` | `disconnected` | `auth_failed`；`at`（RFC3339 UTC）。
- 可选：`reason`（字符串，v1 冻结值：`startup`、`token_refresh`、`reconnect`、`auth_failed`、`bridge_exit`、`disconnect`；未知 reason 容忍）、`code`（整数，bridge/SDK 返回码；无则省略）、`selfUserId`（`connected` 时必填且非空）。
- `auth_failed` 表示 bridge 连接因鉴权/token 被拒而失败，是客户端刷新 token 后调用 `updateToken` 的唯一触发之一；`disconnected` 表示已建立后断开或 bridge 退出（`reason` 区分 `bridge_exit`/`disconnect`/`token_refresh`）。
- `connection` 始终广播给所有已认证客户端（不受 `subscribe` 影响）；认证通过后先发一次当前快照，之后仅在状态变化时发送（相同状态重复事件可被去重，但快照必发）。

## 6. 请求方法与结果（客户端 → hub）

已认证连接上可发；未知方法回 `unsupported_method` 且**不关闭**。每客户端单次 RPC 超时 10s；参数错误回 `invalid_params` 不关闭。不存在 `connect`/`disconnect`/`sendMessage`/任意 bridge RPC 透传（`connect`/`disconnect` 只归 hub 管理；bridge 内部方法名 `sendMessage` 不出现在本协议）。`control` 是唯一未认证控制方法，见 §6.2，不属本表白名单。

| method | params | result | 说明 |
|---|---|---|---|
| `ping` | `{}` 或省略 | `{"ok":true}` | 活性检查 |
| `sendPrivate` | `{toUserId, objectName, content}` | `{"ok":true}` | 私聊（conversationType 1）；映射到 bridge 内部发送 |
| `sendMessageTo` | `{conversationType, targetId, objectName, content}` | `{"ok":true}` | conversationType ∈ 1/3/4；映射到 bridge 内部发送 |
| `updateToken` | `{appKey, userId, token}` | `{"ok":true,"changed":<bool>,"connectionState":"<state>"}` | 仅在鉴权失败/断连后可刷新，见 §6.1 |

参数校验（`sendPrivate` / `sendMessageTo` 通用）：
- `objectName` 必须在本协议注册类型集合内（§7）；`content` 必须是**合法 JSON 对象**（非空字符串），UTF-8 字节数 ≤ 262144（256 KiB）；否则 `invalid_params`。
- `toUserId` / `targetId`：非空字符串，≤ 128 字符；`conversationType` 整数且 ∈ `{1,3,4}`（`sendPrivate` 固定为 1）。
- 发送由 hub 串行转给唯一 bridge（沿用 bridge 既有发送队列/节流 220ms 与 20604/23406/23410 重试策略）；hub 不并行调用 bridge 发送。
- 结果/错误映射：bridge 未运行/未连接/状态非 `connected` → `bridge_unavailable`；bridge 10s 内无响应 → `bridge_timeout`；bridge 返回错误或响应畸形 → `internal`（message 脱敏，不含 content/token）；客户端自身显式 RPC 限速 → `rate_limited`（不关闭）；客户端事件队列/发送队列溢出 → 按 §9 尽力回 `slow_client` 后关闭并逐次计数 `eventsDroppedSlow`（2026-12-22 勘误，见 §14）。

### 6.1 `updateToken`

- 校验顺序：形状/非空 → hub 当前状态是否允许 → `appKey`/`userId` 与原样当前账号一致（否则 `account_mismatch`）→ 生效。`token` 为空 → `invalid_params`。
- 允许状态：`auth_failed`、`disconnected`，或由 token 刷新触发的重连进行中（`connectionState == "connecting"` 且当前重连由 updateToken/同 token 重试发起）。其余状态（`connected`、首次 `connecting`）→ `invalid_params`（message 提示当前状态不允许）。
- 语义：
  - 新 token（≠ 当前 token）：更新内存当前 token（不落盘、不记日志）；先 `disconnect` 旧连接（若有）再以新 token `connect`，始终复用同一 bridge 进程、**禁止双连接**；立即返回 `{"ok":true,"changed":true,"connectionState":"connecting"}`，结果由后续 `connection` 事件通知。
  - 同 token（= 当前 token）：视为一次受控重试——若当前无进行中的连接尝试，则发起一次 `connect`（必要时先 `disconnect`）并返回 `{"ok":true,"changed":false,"connectionState":"connecting"}`；若该 token 的连接尝试已在进行中，则幂等返回 `{"ok":true,"changed":false,"connectionState":"connecting"}`，不重复发起。
  - 并发调用：逐帧串行处理，最后到达者生效；每次返回基于处理该帧时点；不得产生两个并行 connect/双连接。
- xuangene 防死循环（与 server A1.3 一致）：收到 `auth_failed` 后单飞重新取 `/api/kf/im/token`，调用 `updateToken`；若同 token 重试仍失败（再次 `auth_failed`）→ 停止并降级 `token_rejected`（纯轮询），不再循环刷新。agentsbb 侧沿用既有 `ConnectTransport` 语义（unified account 不按 nodeId 刷新，只重试同 token；空 token 先 `RefreshToken`），attach 客户端把取得的 token 通过 hello/updateToken 交给 hub，hub **不调用**任何 server API 取 token。

### 6.2 本地控制通道 `control`（status / stop，免融云凭据）

`agentsbb-rc-hub status --output json` 与 `stop`（含更新器 `stop --all`）拿不到融云 `appKey/userId/token`，走仅凭 `hub.token` 的短连接控制帧；同 OS 用户校验仍由传输层（§2.3）保证。

```json
{"id":30,"method":"control","params":{"auth":"<hub.token>","op":"status"}}
```

- 仅允许在**未认证**连接上发送（可连续发 control 帧，客户端取到结果即关闭）；已认证连接发送 `control` 按未列入 RPC 白名单回 `unsupported_method`（不关闭）。
- 校验顺序：帧/`id` 形状非法 → `invalid_params` 关闭；认证失败限速已触发 → `rate_limited` 关闭；`params` 非对象、`auth` 非空字符串缺失/类型错、`op` 非空字符串缺失/类型错 → `invalid_params` 关闭；`auth` 与 hub 内存 `hub.token` 常量时间比较不相等 → `unauthorized` 关闭并计入 §4.1 认证失败限速（成功 control 鉴权清零限速计数）；`op` 不在 `{status,shutdown}` → `unsupported_method`（不关闭）。
- `op:"status"`：`result` 为 §8.3 的完整 status JSON（`running:true` + §8.3 全部字段；不含 token/appKey/凭据）；不建立认证会话、不接收事件；客户端打印后关闭。
- `op:"shutdown"`：先尽力发送 `{"id":<id>,"result":{"ok":true}}`，随后优雅停止：`disconnect` bridge → 回收 bridge 子进程（Job Object/进程组）→ 删除 `hub.json`/socket → 释放锁 → exit 0；排空期间新 hello 回 `hub_busy`（关闭）；并发 shutdown 幂等。
- CLI 行为：`status --dir <dir> --output json` 经 control status 取 JSON 打印；hub 未运行（无持锁 hub/控制连接不可达）本地输出 `{"running":false}` exit 0；hub 在跑但 control 失败 exit 1；参数错误 2。`stop --dir <account-dir>` 经 control shutdown（超时 5s，`controlStopTimeoutMs`），未运行也 exit 0（幂等）；`stop --all` 枚举 hub 根目录（`--hub-dir`/`RC_HUB_DIR` 或平台默认根目录）下账号目录，跳过非 hub 目录，逐账号 5s 超时、超时/失败记 warning 继续，最终 exit 0；参数错误 2。
- 控制帧与 hello 共用认证失败限速（§4.1）；失败与成功日志均脱敏。

## 7. 类型注册与订阅白名单

- 注册并集（bridge 连接级一次注册，共 11 个 objectName，顺序固定）：
  1. `RC:TxtMsg`
  2. `command`
  3. `card_message`
  4. `card_update`
  5. `card_action`
  6. `chat_stream`
  7. `chat_stream_chunk`
  8. `chat_stop`
  9. `chat_stop_result`
  10. `file_message`
  11. `xuangene_team`
- hub 以 `customTypes` 参数把 agentsbb 9 种自定义类型 + `xuangene_team` 作为并集注册给 bridge；注册与订阅无关。
- `hello.subscribe` 仅做 fanout 过滤：任一订阅项不在上述白名单 → `invalid_params`（关闭）；重复项接受并去重；空/省略 = 不收 `message`。
- 典型集合：agentsbb 客户端订阅 `RC:TxtMsg` + 9 种自定义类型（不订阅 `xuangene_team`，因此看不到团队消息）；xuangene 客户端只订阅 `xuangene_team`。
- 未注册类型/未订阅类型在 hub 丢弃并计数（`eventsDroppedUnsubscribed`），不报错、不缓存、不落盘。

## 8. 客户端发现、生命周期与降级

### 8.1 attach / ensure

1. 客户端准备凭据（appKey/userId/token；token 为空时先走自身既有取 token 逻辑；无凭据 → 降级 `no_credentials`/`unbound_unihub`）。
2. 计算账号目录，校验目录/文件权限（Unix owner+0700、文件 0600）。
3. **attach**：连接 endpoint + `hello`，单次预算 2s（socket 连接 + 握手响应；hub 侧独立握手上限 5s）；结果为 `unauthorized` 时重读一次 `hub.token` 后重试一次（覆盖 hub 重启轮换 token）；成功后等待 `connected`（在 attach 预算内），未就绪也已完成订阅挂接，可继续等事件或按调用方要求降级。
4. 失败 → **ensure**：以 detached 方式拉起 `agentsbb-rc-hub serve --dir <account-dir> --bridge-path <bridge-path> [--idle-timeout 60s]`（凭据不写 argv、只经 IPC），最多等 10s（轮询 `hub.json`/endpoint 每 100ms），期间反复尝试 attach；`serve` 若因锁被占 exit 3 则说明已有 hub 胜出，继续 attach 既有 hub。
5. 超过 10s 仍失败 → 记降级 reason 并走回退路径：xuangene 纯轮询（12s）；agentsbb `AGENTSBB_RC_HUB=0` 或失败时按既有每进程 sidecar 路径（内置 bridge）回退或报错（POC 默认开关 0）。
6. 客户端重连退避：0.5s 起指数退避至 30s + jitter；连续 5 次快速失败后降为 60s 一次并记日志，避免 fork 风暴。（2026-12-23 澄清，见 §14.4）

### 8.2 hub 生命周期

- `serve --dir <account-dir> [--bridge-path <path>] [--idle-timeout 60s]`：`--dir` 基名必须是 16 位小写 hex 的 `accountKey`（否则 exit 2）；`--bridge-path` 可选，解析顺序 `--bridge-path` > hub 可执行同目录 > `PATH`（客户端仍传入自身解析到的路径，见 §2.4），启动时解析不到可执行 bridge → exit 2；运行期 bridge 无法启动/崩溃按退避重启并计 `bridgeRestarts`，不退出；`--idle-timeout` 默认 60s，0 = 常驻。
- 持锁后清理 stale socket/`hub.json`，生成轮换 `hub.token`，开始监听（此时 bridge 尚未启动）；首个认证 hello 采纳 token 并启动唯一 bridge；bridge 崩溃/断连/鉴权失败由 hub 自行退避重连（0.5s→30s+jitter，升级上限 2 分钟）并广播 `connection`；hub 不因 bridge 失败退出。（2026-12-22 勘误：hub 模式由 hub 独占连接生命周期与退避，hub 启动的 bridge/sidecar 必须关闭自身自动重连，所有 connect 经 bridgeActor 串行，见 §14.2）
- 末客户端断开后保持 `--idle-timeout`（默认 60s）；期间新客户端 attach 取消退出；到期 `disconnect` bridge、回收 bridge 子进程（Windows Job Object / Unix 进程组）、删除 `hub.json`/socket、释放锁退出，无残留子进程。
- `stop --dir <account-dir> | --all`：经 §6.2 control shutdown（每账号超时 5s）；`--all` 停当前 OS 用户 hub 根目录（`--hub-dir`/`RC_HUB_DIR` 或平台默认根目录）下全部账号 hub，跳过非 hub 目录；未运行/超时/失败（记 warning）继续，幂等 exit 0；参数错误 2。
- `status --dir <dir> --output json`：经 §6.2 control status 取 §8.3 JSON（不含 token/appKey/凭据）并 exit 0；未运行本地输出 `{"running":false}` 并 exit 0；hub 在跑但 control 失败 exit 1；参数错误 2。
- exit code：0 成功/正常退出；1 一般错误；2 参数错误；3 锁被其他 hub 占用（对应 `hub_busy`）。
- 就绪判据：客户端 connect + `hello` 成功（`hub.json` 存在仅作提示，不作为就绪依据）。
- 升级：更新器先 `agentsbb-rc-hub stop --all`（当前用户全部 hub）再替换二进制/归档，随后由客户端按需拉起新 hub；`protocol_mismatch` 显式报错并降级（不自动杀 hub）；两产品同 tag 升级，旧 agentsbb（每进程 sidecar）无法可靠探测，靠发布说明/运维清单，日志尽力提示。

### 8.3 `status --output json` 结构

```json
{
  "running": true,
  "pid": 4242,
  "endpoint": "\\\\.\\pipe\\agentsbb-rc-hub-9faddc07c7df4573",
  "executable": "C:\\Program Files\\agentsbb\\agentsbb-rc-hub.exe",
  "hubVersion": "2.0.0",
  "protocolVersion": 1,
  "userId": "u_1001",
  "connectionState": "connected",
  "clients": [
    {"name": "agentsbb", "version": "2.0.0", "pid": 12345, "subscriptions": ["RC:TxtMsg", "card_message"]}
  ],
  "counters": {
    "startedAt": "2026-12-22T12:00:00Z",
    "eventsDispatched": 12,
    "eventsDroppedUnsubscribed": 3,
    "eventsDroppedSlow": 0,
    "rpcTotal": 7,
    "rpcErrors": 1,
    "bridgeRestarts": 0,
    "authFailures": 0,
    "helloTokenKept": 0,
    "tokenAdopted": 0
  }
}
```

- `clients[].subscriptions` 为去重后的实际订阅；`executable` 为 hub 可执行文件实际路径；`endpoint` 为 Unix socket 路径或命名管道名。禁止出现 `token`/`appKey`/`auth`/凭据字段。

### 8.4 降级 reason 与开关

- 开关（环境变量为准，无 v1 flag）：`AGENTSBB_RC_HUB`、`XUANGENE_RC_HUB`；POC 阶段默认 0，GA 默认 1；`0`=关、`1`=开、未设置=默认、非法值=warning + 默认。
- 降级 reason 固定集合：`disabled`、`no_credentials`、`unbound_unihub`、`hub_unavailable`、`protocol_mismatch`、`token_rejected`、`unified_account_false`、`invalid_config`。
- agentsbb 侧可观测：`agentsbb doctor` 输出保留原 `rongcloud bridge: ok` 行（发布门禁依赖），新增 hub 段；`agentsbb status --output json` 可增 `rc_hub` 信息（不改旧字段）。xuangene 不新增 doctor 命令，P1 仅 `status --output json` 增 additive 字段 `rc_hub:{enabled,attached,pid,hubVersion,protocolVersion,connectionState,degradeReason}`。

## 9. 安全与资源上限（冻结默认值）

- 并发客户端上限 64；每客户端事件队列 512、发送队列 32；任一队列溢出优先断开慢客户端（尝试发 `slow_client` 错误后关闭，不阻塞其它客户端 fanout），并逐次计数 `eventsDroppedSlow`（事件队列与发送队列两种溢出均计入；2026-12-22 勘误，见 §14）。
- 握手超时 5s；单客户端 RPC 超时 10s；idle 退出 60s；认证失败限速见 §4.1。
- 帧上限 1 MiB；`content` ≤ 256 KiB（262144 UTF-8 字节）；订阅 ≤ 64 项、每项 ≤ 64 字符；`id` ≤ 2^53-1。
- 日志/`status`/错误响应/`hub.json`/argv 均不得含融云 token、appKey、原始 content、hub token（日志 user 标识需掩码，例如仅保留末 4 位时标 `****`）。
- 握手/控制鉴权失败（`unauthorized`/`account_mismatch`）限速与连接数上限防止本机暴力尝试/资源耗尽；`control` 仅凭 `hub.token`，但同受 OS 同用户校验与常量时间比较保护。

## 10. 错误码（v1 全量 14 个）

v6 §4.6 初始 12 个，其中 `token_mismatch` 在 S1 评审修订中移除（改为 §4.1 第 11 步状态门控，v1 不再返回），再 + §13.2 追加 3 个：`auth_required`、`duplicate_hello`、`hub_busy` = 14 个。

| code | 何时 | 是否关闭连接 | 备注/`data` |
|---|---|---|---|
| `unauthorized` | hello/control `auth` 错误/缺失校验失败 | 是 | 不泄露细节；计入失败限速 |
| `protocol_mismatch` | hello `protocolVersion` 主版本 ≠ 1 | 是 | `data:{protocolVersion, hubVersion, supportedProtocolVersion}` |
| `account_mismatch` | appKey+userId 计算的 accountKey ≠ hub 账号 / updateToken 账号不符 | 是（hello/control）/否（updateToken） | |
| `unsupported_method` | 未知 RPC 方法、control 未知 op、已认证连接发 control | 否 | 不提供 bridge 透传 |
| `invalid_params` | 帧结构/字段类型/长度非法、非法 JSON、未知订阅、content 非 JSON 对象/超限、updateToken 当前状态不允许/空 token、id 非法/重复、control 参数畸形 | 非法 JSON 与 hello/control 负向为是；RPC 阶段为否 | 非法 JSON 用此码；关闭规则见 §4.1/§3/§6.2 |
| `frame_too_large` | 单帧 > 1,048,576 字节 | 是（尽力回错误后关闭） | |
| `bridge_unavailable` | 发送/连接操作时 bridge 未运行/未连接 | 否 | 可重试/等待 connection 事件 |
| `bridge_timeout` | bridge RPC 10s 未响应 | 否 | |
| `rate_limited` | 认证失败限速、客户端数超限、显式 RPC 限速（事件/发送队列溢出用 `slow_client` 关闭） | 握手/control 阶段为是；RPC 阶段为否 | |
| `slow_client` | 客户端消费过慢导致队列超限 | 是（尽力回错误后关闭） | 计数 `eventsDroppedSlow` |
| `internal` | hub 内部错误、bridge 返回错误/响应畸形 | 否 | message 脱敏 |
| `auth_required` | 未认证连接发送 `hello`/`control` 以外方法 | 是 | |
| `duplicate_hello` | 已认证连接再次发 `hello` | 是 | |
| `hub_busy` | hub 启动/排空中拒接，或 serve 抢锁失败（CLI exit 3） | 握手阶段为是 | 客户端重试 attach |

- 负向 hello（任何 hello 失败）、负向 control（`invalid_params`/`unauthorized`/`rate_limited`）与非法 JSON/超大帧：错误帧尽力发送后关闭；未知方法/参数错误/业务失败不关闭，除非上表明确为“是”。
- 响应错误帧不泄漏 token/appKey；`protocol_mismatch` 的 `data` 字段固定。`token_mismatch` 仅作为 v1 保留名（不返回）。

## 11. 机器可读契约与校验

- `docs/engineering/testdata/rc-hub/spec.json`：协议版本、错误码清单（14）、订阅白名单、二进制名、控制 op、上限/超时常量。
- `docs/engineering/testdata/rc-hub/fixtures.json`：`vectors`（accountKey）、`hello`（正/负向 + token 门控保留/采纳 + hub 上下文 + 期望）、`rpc`（各方法 + 期望 + 状态门控）、`control`（status/shutdown/负向）、`responses`（响应帧样本含 control）、`events`（message/connection 样本）、`errors`（14 个错误码帧样本）、`status`、`hub_json`、`raw_frames`（非法 JSON/超限帧合成用例）。
- 校验测试：`cd server && go test ./internal/devicecli/rchub`（测试内实现协议校验器并与文档、spec、fixtures 交叉校验；`-race` 兼容）。
- CI：`.github/workflows/rc-hub-ci.yml`（ubuntu-latest 带 `-race` + windows-latest，双平台跑 rchub + rongcloudbridge Go 测试、`go vet`、`gofmt`；paths 覆盖 `server/internal/devicecli/rchub/**`、`server/internal/devicecli/rongcloudbridge/**`、`server/cmd/agentsbb-rc-hub/**`、`packages/agentsbb-sidecar/**`、协议文档/fixtures/workflow；S3 起接入 TS bridge `build:bridge` 验证与真实 hub 管道/跨模块契约测试，跨 OS 用户 ACL 拒绝用真机人工证据补足）。

## 12. POC 增项（S4 / 小爱 A1.3 依赖）

在 v6 §11.7 清单基础上追加：
1. **token 获取幂等/在线影响**：同一 userId 连续/并发的 `session/init` 与 `user/getToken`（或现行 token 接口）是否返回同一 token、是否不踢在线连接；记录返回字段、连接状态与 REST publish 可达性。
2. **token 刷新/轮换恢复路径**：`auth_failed` → 单飞取新 token → `updateToken` 成功/失败两条路径；多客户端并发 refresh 最终仅 1 条 bridge 连接；同 token 重试一次后仍 `auth_failed` → `token_rejected` 降级轮询，无循环；旧 token 再登录被拒行为。（2026-12-22 勘误：`auth_failed` 判定的融云错误码表尚未权威，S4 POC 须用无效/过期 token 真机实测收敛码表并附证据，见 §14.2）
3. **hub 不调用 server**：抓包/日志确认 token 获取只来自客户端。
4. **共享连接观测**：同机 agentsbb N agent + xuangene daemon 仅 1 个 bridge；`xuangene_team` 不到 agentsbb 客户端；回显/去重/会话队列与旧 sidecar 对比等价。
5. 其余按 v6 §11.7（session/init 幂等、REST publish 字段、离线补投、重复 UID、连通延迟/内存基线、断网 1h 重连、跨机多设备槽位/同步）。

## 13. v6 §13.3 / §14 回填（已同步 v6 §13.4/§14；multica 仅改设计文档）

- §14 第 1 项（hub 形态）：已定——独立 `agentsbb-rc-hub[.exe]`，agentsbb module 唯一实现；`agentsbb` 内嵌 bridge 仅用于旧 sidecar 回退路径，hub 不内嵌；归档/安装目录同放 `agentsbb-rc-hub` + `agentsbb-rongcloud-bridge`；见本文件 §2.4。
- §14 第 2 项（Windows/Unix IPC）：已定——`go-winio` + `x/sys/unix`（批准）；见 §2.3/§9。
- §14 第 3 项（token 刷新责任）：已定——hub 不调 server API，客户端取/刷新；`updateToken` 状态门控与同 token 单次重试语义见 §6.1/§10。
- §14 第 4 项（loop.go 对齐与订阅集合）：已定——见 §5.1/§7（11 项并集注册；agentsbb 订阅 10 项，xuangene 订阅 `xuangene_team`）。
- §14 第 5/6 项（SLO/控台）：仍待用户/运维输入，不阻塞 S1/S2；POC 增项见 §12。
- 平台/CI/依赖/归档/开关/CLI/错误码/生命周期等按 v6 §13.1–13.2 执行；bridge 6 平台可行性结论：现有 `build-exe.mjs` 为宿主平台原生 Node SEA 构建（不可交叉编译），故 windows-amd64、linux-amd64、linux-arm64、darwin-arm64 4 平台可产 bridge（与 agentsbb release 4 平台一致）；xuangene 归档其余 2 平台（windows-arm64、darwin-amd64）只放 xuangene CLI，不放 hub/bridge，manifest 标 `rc_hub: unavailable`，CLI 纯轮询。xuangene-release 需增加原生平台构建 job（生成 bridge/hub）与 package 聚合；hub 可由 server module 交叉编译（CGO=0）。
- 错误码数量与修订：v6 §4.6 初始 12 个（非 11）；S1 评审移除 `token_mismatch`（改状态门控，v1 不返回）并 +3 追加 = 14 个（见 §10）；另新增 §6.2 本地控制通道（仅凭 `hub.token` 的 status/shutdown）、`--bridge-path` 可选解析（§2.4/§8.2）、`helloTokenKept`/`tokenAdopted` 计数。

## 14. 勘误（2026-12-22，评审：小s + 小王）

- **队列溢出错误码归属**：§6 原句「客户端自身 RPC 限速或发送队列满 → `rate_limited`（不关闭）」废止，按 §9/§10 执行：`rate_limited` 仅用于认证失败限速、客户端数超限与显式 RPC 限速；事件队列（512）与发送（响应）队列（32）任一溢出，均尽力回 `slow_client` 后关闭慢客户端（不阻塞其它客户端 fanout）。
- **计数口径**：`eventsDroppedSlow` 对事件队列溢出与发送（响应）队列溢出逐次计数。
- **兼容性**：仅文档澄清/勘误，不改 `spec.json`/`fixtures.json`/线协议；S2 实现按此执行（PR #6 评审记录）。

### 14.1 Windows 同用户校验等价实现（2026-12-22，小王确认，PR #10 评审）

- §2.3 Windows 同用户复核由 `ImpersonateNamedPipeClient` 改为：`GetNamedPipeClientProcessId` 取客户端 PID → `OpenProcess(PROCESS_QUERY_LIMITED_INFORMATION)` → `OpenProcessToken` + `GetTokenInformation(TokenUser)` 取客户端进程 TokenUser SID，与 hub 当前进程 TokenUser SID 做 **SID 相等比较**（不比较用户名）。原因：go-winio `DialPipe` 使用 `SECURITY_ANONYMOUS`，`ImpersonateNamedPipeClient` 返回 `ERROR_CANT_OPEN_ANONYMOUS`。
- **fail-closed**：取 PID、OpenProcess、OpenProcessToken、取 TokenUser 或 SID 比对任一步失败/不相等，一律立即关闭连接，不进入协议帧处理（不得放行或跳过校验）。
- 日志：只记拒绝事实（可记录 pid）与脱敏错误码；不记录 SID、token、appKey、原始 content。
- 残余风险：客户端进程退出后 PID 被他人复用的极短窗口内校验可能误放行；主控仍是 pipe DACL（仅当前用户 SID）+ `hub.token` 文件 ACL，Peer 校验为纵深防御。
- 验证：自动化单测覆盖“取 SID/TokenUser 失败 → 拒绝”分支（可注入桩）；同用户通过/跨用户拒绝真机证据按 PR 证据矩阵人工补齐。

### 14.2 `auth_failed` 分类、重连归属与退避（2026-12-22，小王定调，PR #10 评审）

- **分类口径**：bridge connect 失败 / SDK 断开事件的 `auth_failed` 判定以结构化错误码为主（当前已知集合 20005、31003、30003，集中在单一常量处维护）；错误文本正则仅作 fallback，且不得单独把未知文本/未知错误码判为 `auth_failed`。未知非零错误默认按 `disconnected`（可退避重试）；日志/status 可记录脱敏错误码（code 非机密），不得记录 token、appKey、原始 content。码表未权威，S4 POC 用无效/过期 token 真机实测后收敛并附证据（写入 §12 第 2 项）。
- **重连归属**：hub 模式下连接生命周期与重连退避由 hub 独占。**退避终表（2026-12-22 定稿）**：attempt 1..7 基础间隔 `0.5s、1s、2s、4s、8s、16s、30s`；attempt ≥8 为 `60s`；attempt ≥9 为 `120s` 封顶。除 120s 档外每档按 ±20% 乘法抖动（uniform `[0.8,1.2]×base`），结果不超过 120s 上限。进入 ≥60s 档时打一次 warn（含 attempt/间隔，脱敏），之后每次 ≥60s 重试可 warn；连接成功清零 attempt 回到 0.5s。`connection` 事件 `reason` 实际取值：`reconnect`（普通断线重连/connecting）、`token_refresh`（`updateToken` 刷新，由 hub 广播）、`auth_failed`（鉴权失败）、`bridge_exit`（bridge 进程退出）；`connected` 不带 reason。§5.2/§6.3 词汇表中的 `disconnect` 在 S2b supervisor 中**保留未使用**（`updateToken` 的主动断开不单独广播 `disconnected`，由 hub 广播 `connecting`/`token_refresh`，见 §6.1）。hub 启动 bridge 子进程时必须传入环境变量 **`AGENTSBB_BRIDGE_MANAGED=1`** 关闭 sidecar 自身自动重连；sidecar 在该开关下只执行 connect/send 并把断开作为事件上报，不自行 `scheduleReconnect`；standalone sidecar 模式（未设置该变量）保持原行为不变。
- **串行约束**：hub 的所有 connect/重连（初次、`updateToken`、崩溃恢复）必须经 bridgeActor 串行，不得绕过 actor 直接 connect（同一 bridge 禁止双连接，`connect` 最大并发 = 1）；同一时刻仅允许一个重连循环。supervisor 所有 sidecar RPC（connect/send/disconnect）经同一把 `opMu` 串行；`Close` 不得在锁外并发调用 sidecar RPC（取 `opMu` 有界等待，或取消后直接停 loop + 杀进程树）。
- **验证**：S2b 自动化测试断言 disconnected 事件 + 并发 `updateToken`/hello 及 supervisor 层并发 `Connect` 时 connect 不并发（底层 `bridge.Connect` 最大并发 = 1）、仅一个重连 loop、并发 Close/connect/send 无并发 RPC、退避边界（attempt 1..9 = 0.5/1/2/4/8/16/30/60/120、jitter 0.8/1.2 上下界、120s 不超、≥60s 档日志、成功清零）；sidecar 关闭自动重连在 S3b 用 fake/真 bridge 回归验证。

### 14.3 进程树回收说明（2026-12-22，PR #10 评审）

- Unix：bridge 以 `Setpgid`（Linux 另带 `Pdeathsig=SIGKILL`）启动，`Close` 时 `kill(-pgid, SIGKILL)` 回收整个进程组（含孙进程）。
- Windows：使用 Job Object（`KILL_ON_JOB_CLOSE`），`OpenProcess`/`AssignProcessToJobObject` 失败 fail-closed。**已知残余风险**：Job 在 `Start` 后 Assign，存在极短窗口内 bridge 派生孙进程逃逸 Job；bridge 为 Node SEA，正常不派生孙进程。自动化测试改为 ready 后 spawn 子进程验证 Job 回收；`CREATE_SUSPENDED` + assign + `ResumeThread` 记后续可选改进，不阻塞 S2b。
- 真机证据：Windows Job 回收日志与 idle 60s 实机观测在 PR #10 证据矩阵补齐；跨 OS 用户拒绝真机证据与 S4 真实融云无效/过期 token 码表实测列为 POC/发布前必验项。

### 14.4 客户端 reattach 退避终表（§8.1.6 澄清，2026-12-23）

- **适用范围**：agentsbb 客户端对「agentsbb ↔ hub」IPC 会话掉线后的 reattach 重连退避（§8.1.6 第 6 条）。与 §14.2 区分：§14.2 是 hub 管理 bridge 子进程（hub ↔ 融云侧）的退避终表；两层各自独立推进，互不共享 attempt。
- **指数档**：attempt 1..7 基础间隔 `0.5s、1s、2s、4s、8s、16s、30s`；每档 ±20% 乘法抖动（uniform `[0.8, 1.2] × base`，结果不超过 30s 上限）。
- **稳态档**：attempt ≥ 8 为 `60s` 稳态，不带抖动。
- **快速失败定义**：一次 attach/连接尝试在 `<5s` 内失败（含 dial 失败、`hello` 返回错误响应、ensure 拉起 `serve` 因锁被占立即 exit 3 等）；等待 ensure 预算（10s）耗尽的超时不算快速失败。维护连续 `fastFail` 计数：快速失败 +1；非快速失败或 attach 成功清零。
- **提前进入稳态**：`fastFail ≥ 5` 后，下一次及后续重试直接进入 60s 稳态（跳过尚未到达的指数档）。进入 60s 稳态时记一次 warn（含 attempt/间隔，日志脱敏）；之后每次 60s 重试可记 warn（≥60s 档，不刷屏）。
- **清零**：连接成功后 attempt 与 `fastFail` 全部清零，回到 0.5s 起。
- **同次澄清的 §8.1 关联口径**：
  - `hello` 已返回业务错误响应时不进入 ensure（不 spawn、不轮询 10s），直接映射返回：`protocol_mismatch` → `protocol_mismatch`；`account_mismatch`/`invalid_params` → `invalid_config`；`unauthorized`（重读 `hub.token` 重试一次仍失败）→ `hub_unavailable`；`rate_limited`/`hub_busy` → `hub_unavailable`。仅连接级失败（dial 失败、`hub.json` 不存在、等待就绪超时）才进入 ensure。
  - 运行期同 token `auth_failed` 重试一次仍失败：不关闭 transport；置会话降级标记 `tokenRejected`，该 client 后续 `auth_failed` 不再重复打日志、不再调用 `updateToken`；`status`/`doctor` 的 `degradeReason` 映射为 `token_rejected`（`connectionState` 仍为 `auth_failed`），发送接口返回明确错误；attach 阶段同 token 重试失败仍降级 `token_rejected` 并回退旧每进程 sidecar。
- **验收**：attempt 1..8 档、jitter 上下界、`fastFail=5` 触发 60s 稳态、非快速失败清零 `fastFail`、成功清零；`hello` 业务错误场景 `spawnHub` 调用次数 = 0 且 reason 映射正确；运行期二次 `auth_failed` 只记一次日志、无再次 `updateToken`、`degradeReason=token_rejected`。

---

### 附：本文件中的验证代码声明

`server/internal/devicecli/rchub/protocol_fixture_test.go` 仅为 S1 协议 fixture 的解析/校验测试（验证代码），不是 hub 业务实现；S2 的 `agentsbb-rc-hub` 生产实现另行落在 `server/cmd/agentsbb-rc-hub` 与 `server/internal/devicecli/rchub` 非测试文件。
