# AgentsBB CLI Go 化（RongCloud SDK sidecar）

分支：feat/cli-go-sidecar-20261218

目标：单一 Go 入口 agentsbb，合并旧 Go 看板 CLI 命令与设备端 CLI 命令；
由于融云没有 Go 客户端 SDK，RongCloud IM SDK 保留在官方 JS SDK 中，作为
内置 sidecar 进程运行，Go 通过本机 stdin/stdout JSON RPC 调用，不开放端口、
不改造服务端长连接。

## 当前已落地（第一步）

- packages/agentsbb-sidecar/src/rongcloud-bridge.ts
  - 基于 @rongcloud/imlib-next 的本地 sidecar；stdin/stdout JSON-lines RPC。
  - 支持 connect/disconnect/sendMessage/sendMessageTo/ping；转发 inbound message
    与 connection 事件；保留已读回执、消息类型注册、串行发送节流、聊天室 join/重试逻辑。
  - 构建：pnpm --filter @quukk/agentsbb-sidecar build:bridge
    （复用 scripts/build-exe.mjs 的 Node SEA 单文件打包）。
- server/internal/devicecli/rongcloudbridge
  - Go 侧 sidecar 管理：启动、就绪等待、RPC、事件通道、退出清理；已通过单元测试。
- server/cmd/agentsbb
  - Go CLI 入口骨架（cobra），先提供 version 与 doctor（检查 sidecar 就绪/ping）。

## 第二步进展

- 已迁移设备状态目录：~/.agentsbb（首次运行从 ~/.clawmessenger 迁移，保留
  AGENTSBB_HOME / CLAWMESSENGER_HOME 覆盖与 machine_id / credentials.json 兼容）。
- 已迁移配对与凭据 HTTP 客户端：注册 /api/ai/register、领取
  /api/claw/pairing/{ticket}/claim、刷新 /api/claw/refresh-token/{nodeId}、设备码
  配对 /api/claw/pairing/device（创建+轮询）。
- Go CLI 新增命令：register、pair（手动 --ticket 与浏览器设备码授权流程）、login、
  agents（25 种已知 Agent CLI 探测，含 Windows 候选目录）、agent start|stop|restart
  （按账号启停，通过服务端 /api/claw/device/control/set 下发）、status、logs、
  daemon status|logs（读取与 TS 版兼容的 supervisor 状态/日志文件）。原 doctor/version 保留。
- 已补 Go 单测覆盖 state/api/agents/rongcloudbridge，全部通过。
- API 客户端补齐运行层所需接口：GET /api/config/rongcloud、POST /api/claw/device/nodes、
  /api/claw/device/bind-agents、/api/claw/device/heartbeat、/api/claw/device/control
  （含 agents/ownerUserId/upgrade）、/api/claw/device/upgrade/report（409 代次过期视为成功）。
- supervisor 生命周期迁移：start / stop / restart / watchdog（含 --loop 常驻看门狗与
  watchdog-loop.pid 单实例锁）、daemon start|stop|restart|status|logs|watchdog；stop 在
  Windows 使用 taskkill /T /F，Unix 先 SIGTERM 再 15s 后 SIGKILL；日志轮转与
  supervisor.log 兼容。run 运行时目前仍是占位命令（返回明确错误），待下一阶段接入
  Agent/IM 派发。
- install-service / uninstall 迁移：Windows 登录自启 VBS（含模板标记、schtasks 每 5 分钟
  watchdog 计划任务与失败降级常驻 watchdog loop 行）+ uninstall 删除任务/脚本；Linux
  systemd user/system unit（WorkingDirectory 裸写、Restart=always）+ enable --now /
  disable --now；macOS LaunchAgent plist（launchctl load/unload）；status 读取真实
  autostart 状态。暂未迁移 Windows 自启 VBS 的崩溃自愈块与旧品牌自启项清理。
- supervisor 运行时（run 无 --agent 模式）：
  - 自动 best-effort 绑定 ops，拉取设备节点与控制快照后再拉起子进程；首次拉取不携带
    observed，避免启动瞬间把未探测的 agent 误报为 missing。
  - 按绑定节点派生 run --agent 子进程，支持 --model、机器级 ops 的 --ops-agents、
    每 Agent 运维子进程的 ops@<rc> 键与 --ops-suffix / AGENTSBB_OPS_SCOPE。
  - 每 10s 轮询 /api/claw/device/control 收敛启动/停止/单 Agent 重启（版本号变化），
    忽略未知动作、轮询失败不改状态；控制回执包含 running/starting/failed/stopped/missing。
  - 子进程崩溃退避 1s→2s→4s→8s→16s，连续失败 5 次后进入 5 分钟慢通道，健康运行 60s
    后重置退避；退出/停止时清理定时器、停止子进程并释放状态文件。
  - 单例保护：supervisor.pid/state 检查 + 127.0.0.1:41307 TCP 租约锁（AGENTSBB_ALLOW_DUPLICATE_SUPERVISOR
    可显式放行），锁文件写 supervisor.lock 供 stop/status 发现孤儿进程。
  - run --agent 已接入运行循环：解析 Agent CLI、启动融云 sidecar、连接与 token
    刷新、入站消息循环、流式回合派发、30s 心跳、状态文件与退出 flush；
    ops 使用 opencode 执行器与独立 ops workdir（机器级/按 agent 后缀）。
- 运行层基础协议与状态存储（Go 侧已实现并单测覆盖）：
  - protocol：command/command_result/stream_frame 编解码，保持与 Go 服务端字节字段兼容。
  - chatstream：chat_stream 全量快照帧、activity 详情 160 字瘦身、9KB 以上 wire
    分块（protocolVersion 2 / 5700 字节 / sha256 / chat_stream_chunk）、chat_stop
    解析、融云自定义消息类型注册表。
  - opsscope：运维对象点名解析（标识符边界、入口兜底、多命中不猜）、抬头注入、
    ops/scope.json 读写（损坏按未锁定处理）。
  - stores：按节点隔离的 user-models、agent-default-model、agent-sessions、
    answered-turns、processed-uids 持久化；原子写入、损坏降级、防抖 flush、
    会话失效原文识别与按会话清理。
  - runtime：SessionQueue 同会话串行/跨会话并行、队列深度与 busy 丢弃、
    onDropped 撤销、panic 恢复；会话形态/会话键/运维轮判定；
    ConnectTransport 取 appKey、空 token 刷新与连接失败刷新重试一次。
  - 入站消息循环与快速通道：own-message 防自回环、messageUId 重放去重、
    成功派发后才记账；模型目录/默认模型/运行时探活与恢复/角色推荐/chat_stop
    绕过会话队列，chat_stop 撤销同会话排队消息；队列满回 agent_busy failed 帧、
    排队被撤销回 cancelled 帧；协议请求解析（model catalog、default model、
    runtime recovery 严格字段白名单）与新开会话指令识别。
- Agent CLI 输出与模型参数基础层：
  - agentstream：JSONL 事件增量解析（Claude/qwen/codebuddy、Codex、opencode、
    hermes、pi/omp、kimi、cursor-agent、dsh v1、agy、grok、reasonix、mcode、
    traecli/qodercli 宽松思考匹配）；最终正文权威全文提取与回退顺序；
    session_id 提取、快照行判定、硬中止 partialText 防事件流泄漏、ANSI 剥离、
    不完整 UTF-8 尾部裁剪。
  - agentrun：模型路由拆分、按 agent 生成模型参数（含 grok 连字符 id 双射、
    qwen/claude/agy/cursor 裸 id 剥离、codex/hermes/zeroclaw 提供商拆分、
    codebuddy --port 0、无策略 agent 不注入）、思考流能力集合；BuildAgentArgs
    覆蓋 24 个 agent 的一次性 argv 形态、ARGV 8000 字符 UTF-16 上限回退 stdin、
    codex sandbox/--cd/凭据参数顺序、各 agent 会话续接参数。
  - agentrun 进程与单轮执行：
    - RunAgentCommand：短命令执行、超时/上下文取消、最大输出截断、stderr 兜底、
      stopWhen 早退杀进程、Windows .cmd shim 穿透与 cmd 回退换行清理、进程树清理。
    - RunAgentTurn：headless 单轮执行，argv/stdin 模式（含 pi/omp 与 dsh execute 帧）、
      流式正文/思考/会话 id 回调、整段快照前缀换算、opencode part 去重、
      输出缓冲上限与硬上限、进程超时/中止、非零退出错误（含 stderr 与 stdout 尾部）、
      运行时 error 帧保留部分正文；工具步骤 activity 追踪（claude/codex/opencode/
      hermes/dsh/cursor/pi，步骤时间戳与 running→done/failed 收敛）、完成后失败工具
      无后续正文判 agent_incomplete；openclaw/qwenpaw JSON 信封正文与思考/工具汇总、
      openclaw 未完整收尾判定、codearts 输出清理；turn-error 稳定短码分类（额度/余额/
      鉴权/限流/无可用渠道/内容安全/超时等）、中文诊断文案、失败工具上下文与
      自动续跑提示词，运行时 error 帧按分类码上报。
  - runtime dispatcher：私聊 RC:TxtMsg 流式回合、每用户 /use-model、新开会话、
    会话续接与失效重试、chat_stream 帧与 wire 分块、chat_stop 三级定位取消与
    chat_stop_result、your_turn 群聊/讨论组/聊天室回合、command_result 回执、
    answered-turns 重放、失败工具自动续跑一次、模型目录/默认模型/运行时恢复
    指令响应；私聊权限闸门（无快照/空表/未认领 fail-open、主人放行、陌生人拒绝
    与 60s 节流占位回执、agent 间互聊回路保险）、文件读写限制判定与行为规范读取。
  - permissions：权限快照解析（camelCase/snake_case）、旧服务端字段合并、空表
    保留上一份、签名去重、5s 缓存与文件落盘；supervisor 控制轮询同步写入
    权限快照，dispatcher 读取并执行私聊闸门，文件限制状态传入 Agent 执行层。
  - cards / interaction：HTML 代码块提取与卡片构造（card_message/card_update）、
    HTML 修订提示词与超长时落盘路径；权限/提问标记解析与剥离、原生问题工具入参
    解析、权限与提问卡片、ACP 选项映射。dispatcher 已接入 HTML 卡片交付与
    card_action html_revise 修订（含卡片归属校验、超 8000 字符自动落盘并清理）。
  - 指令处理：device_status_request 状态回报（PID/运行时长/内存/会话表/诊断，
    过期请求跳过，顶层 data 与字符串 content 双写）；summarize_title 标题回合
    （20s 默认/5s~60s 超时预算、去重、10 字标题清洗、command_result 回执）；
    recommend_roles 角色推荐回合（五种讨论风格的专属角色骨架与口吻段落、
    目标角色数取 min(3, max_roles)、服务端 timeout_seconds 预算夹逼、
    10 分钟过期与 requestId 去重、新请求中止并覆盖旧推荐回合、
    JSON 裸对象/围栏/嵌入文本提取与角色名/人设/发言顺序校验、
    roles/error command_result 回执含 elapsed_ms）；
    discussion_cancel v2/v3 解析、按目标轮次/房间/非私聊定位并取消活动流、
    discussion_cancel_ack（cancelled/already_terminal/not_started）。
  - 单聊二次确认交互：permission/question 文本标记解析与剥离、交互卡片登记、
    5 分钟超时只读态、requester 校验与消费幂等、card_action permission/answer
    回灌（headless 软确认与选项提问均作为同一会话的新一轮输入续流，并携带原操作
    描述/原问题与全部选项）；流式路径识别 running 的原生 question/ask_user 工具
    入参转选择卡片并中止轮次；私聊按 Agent 类型在行为提示中追加操作确认/提问协议
    （ACP 类仅追加提问协议）；ACP 协议级权限回调已接通（OnPermissionRequest
    登记 protocol pending 并发送权限卡片，点选映射回真实 optionId/拒绝 JSON-RPC
    回复，fsRestricted 强制拒绝，超时按拒绝处理）。
  - ACP 回合通道：kiro-cli/qodercli/qoderclicn/traecli/dim/reasonix 走 ACP 服务
    回合（JSON-RPC 请求/响应与通知分发：initialize、grok 认证方式选择、session
    new/load/resume 及占用重试、set_config_option、set_model 候选回退且失败不静默、
    prompt、完成前 session/close 与优雅退出；session/update 正文/思考流、工具
    call/update 转 activity、交付物取最后工具调用后的文本；等待用户授权时不自动
    批准；启动前失败回退 headless，prompt 发出后失败不重跑；单行 8MB 上限、超时/
    取消杀进程树）。
  - 产物采集与上报：artifacts 包在回合前后对工作目录拍快照取差集（递归深度 4、
    条目预算 4000、忽略依赖/构建/隐藏目录与 cm-revise 临时文件、按扩展名筛选、
    单文件 25MB 上限、mtime 1ms 容差、按修改时间倒序最多 8 个）；runtime 回合
    开始前拍快照、结束后采集并上传，空正文按「已生成 N 个文件：…」或无产出
    占位兜底；上传成功后向会话发送 file_message 气泡（protocol_version/node_id/
    file），上传失败只记日志不影响回复；cmd/agentsbb 接入 POST /api/claw/node-files
    multipart 上传并携带设备凭据。
  - 指令层行为注入：Codex 的 `$CODEX_HOME/AGENTS.md` 行为规范标记块合并/就地
    替换/空串摘除与旧品牌标记归一（用户原有内容保留，失败静默）；opencode
    派生设备配置（发现用户配置源，剔除 plugin/mcp、small_model 对齐、instructions
    去重追加行为规范文件、fsRestricted 写 permission/tools 双套禁用键、
    noInteractiveTools 关闭 question/ask_user、lean/terse 覆写 1.x/2.x build
    提示、lean 关闭选中模型 reasoning、按 agent/lean/terse 独立文件落盘并以
    OPENCODE_CONFIG 注入子进程环境）；your_turn 非私聊轮次向 Agent 传 Terse。
    Codex 输出风格标记块与旧标记归一、config.toml 慢启动插件（slack /
    google-calendar）enabled 禁用；qwen settings.json 自动记忆提取器默认关闭
    兜底（用户显式配置不动）；supervisor 权限快照签名变化时调用
    SyncAgentPermissionConfig 预生成/更新 opencode 派生配置（保留既有 behavior
    文件，full-config/用户自管 OPENCODE_CONFIG 跳过）。
  - opencode serve 回合：1.x 走 POST /session → GET /event SSE → POST /message，
    处理 part.delta 暂存/刷新（80 条或 2s 兜底）、part.updated、工具步骤、
    session.idle/error，收尾 120ms 最小/800ms 空闲窗口与权威正文/用量提取；
    2.x 走 /api/* Basic 鉴权（opencode:<password>）：/api/session、/api/event、
    /api/session/{id}/prompt，处理 session.text.delta/reasoning.delta、tool.*、
    message.part.updated、step.failed、execution.* 终态与 300ms 尾帧，断流/超时/
    溢出/失败分类与 abort/interrupt 清理；进程侧串行闸门（execPath|identity）、
    serve env 派生配置、启动解析监听 URL 与 1200ms 密码宽限 + /api/event 401
    探测 v2、25s 启动超时、优雅停止杀进程树；启动失败按 IsServeStartupFailure
    回退 headless/run，prompt 发出后的失败不重跑。
  - sidecar 内置打包与发布灰度：`cmd/agentsbb/bridge_embed.go` 在
    `agentsbb_embed_bridge` build tag 下通过 go:embed 打包当前平台 sidecar，无 tag
    构建保持外部查找；`rongcloudbridge.RegisterEmbedded` 解析顺序为显式路径 >
    AGENTSBB_RONGCLOUD_BRIDGE > 内嵌 sidecar > 同目录 > PATH；首次使用时按版本+
    sha256 命名释放到用户缓存目录（AGENTSBB_BRIDGE_CACHE_DIR 可覆盖）
    `agentsbb/rongcloud-bridge`，临时文件原子 rename、0755 权限、已存在复用，
    版本更新自动换新文件并清理旧文件；释放失败回落外部查找或保留错误。
    发布流水线（agentsbb-release.yml）为每个矩阵平台构建 Node SEA sidecar 后以
    tag 编 Go 主二进制，校验 --version 与 doctor 内嵌 sidecar 启动，产物继续沿用
    agentsbb-* 名称（不再发布 Node SEA 旧 CLI，也不加 go 后缀）；`--version` 输出
    纯 semver 以兼容既有客户端/升级检查。
  - 自更新/安装/升级迁移：server/internal/devicecli/selfupdate 复刻 GitHub API +
    CDN 回退、SHA256SUMS 校验、暂存/原地交换/启动自愈/备份清理；
    server/internal/devicecli/install 复刻首次运行自安装、PATH 维护、旧名兼容
    垫片与一次性旧安装接管；`agentsbb update`（--check/--force/--no-restart）
    支持 GitHub Release 失败时回退服务端 control 升级指令的镜像下载，并在独立
    进程下重启 supervisor；supervisor 消费 control 快照的 upgrade intent：
    空闲判定（300s 静默 + 连续 3 次轮询，force 跳过）、waiting_idle/downloading/
    verifying/restarting/succeeded/failed 分阶段回报、失败回执重投（最多 5 次）、
    upgrade-inflight.json 自证、`__relaunch` 隐藏命令在旧 supervisor 退出后
    拉起新版并交接单例锁。
  - 与 1.3.93 发布分支对齐：迁移 superwagie 虚拟 agent（无 CLI，回合走本机
    60502 HTTP + SSE；supervisor 免 PATH 探测并 preinstall 绑定，可用
    SUPERWAGIE_PREINSTALL=0 关闭）；权限快照下发 workDir 并覆盖该 agent 的
    运行 cwd/产物目录（Codex 按是否配置 workDir 选择沙箱与 elevated 参数）；
    pair 新增 --agents 显式上报清单（含虚拟平台）。
  - 命令层保护与运行时能力补齐：supervisor 注入的托管子进程拒绝整机
    stop/restart（update 仅交换不重启）；运维作用域限制整机动作/跨智能体操作、
    status 仅展示本作用域条目，机器级 ops 读取 scope.json；ops 自动安装 opencode、
    写入服务范围 AGENTS.md 并按探测到的 shell 在 opencode.json 钉住 git-bash；
    设备端模型目录加载器按 agent 能力矩阵运行 CLI 列举命令（opencode/openclaw/
    qwenpaw/zeroclaw/cursor-agent/dsh/agy/pi/omp/grok/kimi 等）、合并静态 Claude
    目录与 Hermes 端点 /models 探测并缓存；supervisor 每轮上报 agent CLI 路径与
    版本（agent-cli-info.json 6 小时缓存）；控制快照兼容 camelCase/snake_case。
- 旧 Go CLI 合并：原 server/cmd/multica 拆为可复用 server/internal/legacycli（原
  multica 二进制入口保留为薄封装，原有命令/测试文件迁移），agentsbb 单一二进制
  同时挂载设备端与工作区命令。冲突映射：旧 login → auth login；旧 agent 子命令
  （list/get/create/update/archive/restore/tasks/avatar/skills/env/mcp/copy）并入
  agent，与新设备动作 start/stop/restart 共存；旧工作区 daemon → workspace daemon，
  新 daemon 仍是设备 supervisor；旧 update 不接入 agentsbb（它指向 multica-ai/
  multica 发布仓库并会替换错二进制，待 agentsbb 自更新替代）。共享持久 flag
  --server-url/--workspace-id/--profile/--debug；version 子命令在 agentsbb 下输出
  agentsbb 品牌版本；准备辅助进程模式与更新残留清理统一在 agentsbb main 处理。

## 后续阶段

1. 旧 Go CLI 合并已完成（server/internal/legacycli 接入 agentsbb 同一 root）。
2. 设备 CLI 外围命令 register/pair/login/agents/status/update/start/stop/
   restart/logs/watchdog/install-service/uninstall 已全部迁入 Go。
3. ACP/OpenCode serve、指令层、交互卡片与角色推荐已迁移；补 TS 测试样本 golden
   test 双跑对比与真机端到端验收。
4. sidecar go:embed 释放、发布流水线切换 Go 产物、自更新与 supervisor 服务端
   升级均已迁入 Go；sidecar 最小构建源与守护脚本已拆到 @quukk/agentsbb-sidecar，
   旧 TS CLI 代码与配置在发布验证后移除。

## 单账号身份模型（unified account）

旧模型是一台机器、每个 agent（含运维）各注册一个融云账号，靠账号本身隔离
消息。新模型改为：用户、任意机器上的 agent、运维进程全部复用同一个融云账号
（认领用户的 claw_im_users.rongcloud_token，融云 id = user_id）。区分谁是谁
不再靠账号，而靠 IM 消息 body 里的统一信封。

### 消息信封（server/internal/devicecli/envelope）

私聊 RC:TxtMsg 的 content JSON 统一为：

  kind       user 或 agent（标识指令 / 回复）
  machineId  机器 id
  agent      codex / ops / ... agent 标识
  sessionId  agent 的多轮会话 id
  targetId   融云会话标识（私聊对端 / 群 / 聊天室）
  content    正文

- machineId + agent 决定这条消息归哪台机器的哪个 agent。所有进程都收到同一条
  消息，只有被点名的进程执行，其余丢弃。
- sessionId 用于 agent 会话续接，回复时原样带出；流式 chat_stream 帧也带
  machineId/agent/sessionId，客户端据此标注回复来自哪台机器哪个 agent。
- kind 取代旧的 fromUserId == selfUserId 防自回环：单账号下收发双方 id 相同，
  kind=agent 的回复被所有 agent 进程忽略，不会被当成新指令。
- 旧 {"content":"...","opsAgent":"..."} 仍可解码，但没有 machineId/agent，
  在单账号模式下视为未指定目标而不执行，避免被所有 agent 重复处理。

### 服务端与设备端

- NodeService.MachineAgentCredentials 在开关打开时（启动参数
  CLAW_UNIFIED_ACCOUNT，默认 true）读取机器认领用户的 token，为所有 agent
  下发同一 rongCloudUser/token，并附带 machineId 与 unifiedAccount 标志。
  没认领或用户无 token 时退回旧的按 agent 独立账号，保证老设备可用。
- supervisor 把这两个字段透传到子进程凭据，子进程用共享 token 建连；
  连接失败时只重试同一个 token，不会去刷新 agent node 的 token 而换账号。
- HTTP 通道（register/pair/heartbeat/control/文件上传）契约不变，仍用
  node_id + device credential 标识设备；路由元数据只走 IM 消息 body。

## rc-hub（共享融云侧车 Hub，S2/S3）

- 契约见 `docs/engineering/rc-hub-protocol.md`（v1）。实现：协议引擎 `server/internal/devicecli/rchub`（纯逻辑，`Bridge` 注入）；平台 IPC/CLI `server/cmd/agentsbb-rc-hub`（serve/status/stop/--version，exit 0/1/2/3）。
- 安全默认：账号目录与 Unix 超长回退中间目录 owner=当前 uid + 0700（拒 symlink）；`hub.sock` 0600；`hub.token`/`hub.json` 0600 原子写；Windows named pipe 仅当前用户 SID DACL，连接用 `GetNamedPipeClientProcessId` + 进程 TokenUser SID 比对（fail-closed；go-winio DialPipe 用 SECURITY_ANONYMOUS 无法 ImpersonateNamedPipeClient）；Unix 用 `SO_PEERCRED`。
- 桥进程：`agentsbb-rc-hub` 拉起 `rongcloudbridge` sidecar 时设置 `AGENTSBB_BRIDGE_MANAGED=1`，关闭 sidecar 自带重连，由 hub 独占连接生命周期与退避：attempt 1..7 基础间隔 0.5/1/2/4/8/16/30s，attempt 8 = 60s，attempt 9+ = 120s 封顶；除 120s 档外每档 ±20% 乘法抖动（且不超过 120s）；进入 >=60s 档起每次重试打 warn（含 attempt/间隔，日志脱敏）；成功连接清零 attempt。连接状态 reason 实际发出：`reconnect`（重连 connecting 与普通断线 disconnected）、`auth_failed`、`bridge_exit`、`token_refresh`（仅 hub `updateToken` 路径），`connected` 不带 reason；supervisor 在主动断开旧连接期间抑制 SDK disconnected 事件，`disconnect` 保留未使用。所有 sidecar RPC 经 supervisor `opSem` 串行（Close 有界等待 1s，超时跳过 disconnect 直接杀树）；connect 受 `connectTimeout`（15s）约束。进程树回收：Unix `Setpgid`+`kill -pgid`（Linux 带 `Pdeathsig`），Windows Job Object `KILL_ON_JOB_CLOSE`（Start 后 Assign 存在极短窗口，Node SEA 正常无孙进程，记为残余风险；后续可选 `CREATE_SUSPENDED`+assign+Resume）。
- `hub.log`：JSON-lines，10 MiB × 3 轮转，0600，凭据/长串脱敏；`status`/日志不输出 token/appKey/content。
- bridge `connect` 失败鉴权分类：结构化错误码（当前 20005/31003/30003，码表待 S4 真机实测收敛）优先；文本正则仅无 code 时 fallback；未知非零 code → disconnected/reconnect。
- 状态：S3a（sidecar `customTypes`）已合 main；S2a（协议引擎）已合 main；S2b（平台/CLI/监督进程）PR #10 已合 main（`007aacc`）；S3b（agentsbb attach）在本分支 `agent/rc-hub-s3b`。
- S3b agentsbb 侧接入（`server/internal/devicecli/rchubattach` + `server/cmd/agentsbb/rc_hub.go`）：
  - 开关 `AGENTSBB_RC_HUB`：`0`=关、`1`=开；未设置/非法值=warning + 关（POC 默认必须为 0）。旧每进程 sidecar 路径保留，0/未设置/非法时行为不变（不建 hub 目录、argv/env 不变）。
  - attach 前置：需 `UnifiedAccount=true` 且 `RongCloudUser` 非空，否则降级（`unified_account_false` / `invalid_config`）回退旧 sidecar。supervisor 从 `AgentCredential`（config 下发）拿到统一账号字段后调用 `Keystore.MergeUnifiedAccount` 原子合并写入 keystore（只更新 `unifiedAccount`(仅置 true，不降级)/`rongCloudUser`/`appKey`(非空)、不碰 token/secret；互斥+唯一临时文件+rename，损坏文件不覆盖）；`run --agent` 子进程拿到 `AGENTSBB_AGENT_CREDS` 时（仅 `AGENTSBB_RC_HUB=1`）也做同样合并；Go 侧 register/pair/login 的 `ks.Save` 读-合并-写保留这三个字段（仅同 `nodeId`，re-pair 新节点不继承旧统一账号字段）。`appKey` 在 hubBridge `Connect`/reattach 成功或 probe `GetConfig` 成功后 best-effort 落盘；`appKey` 仍空时 `probeRCHubStatus` 以 2s 超时调 `GetConfig` 兜底并缓存 10 分钟（之后新进程离线也用已落盘 appKey）。日志不输出任何凭据（含 appKey）。
  - attach 流程：hello/端点/权限校验 → `hub.token` 门控/首次采纳 → 需要时 `updateToken`（同 token `auth_failed` 单飞一次）；hub 不存在按协议 ensure 拉起 `agentsbb-rc-hub serve`（`--dir/--bridge-path/--idle-timeout`，凭据不写 argv，等待有界 10s，超时降级 `hub_unavailable` 回退；`--hub-path`/`AGENTSBB_RC_HUB_PATH` 指定二进制；显式/同目录二进制在 Unix 校验可执行位）。
  - **hello 业务错误短路 ensure**：收到 hub 的 hello 错误帧后（首轮 Attach 与 ensure 轮询中均短路）不再 spawn/等待 10s，直接映射：`protocol_mismatch`→`protocol_mismatch`；`account_mismatch`/`invalid_params`→`invalid_config`；`unauthorized`（重读 `hub.token` 重试一次仍失败）/`rate_limited`/`hub_busy`→`hub_unavailable`。仅连接级失败（dial 失败、`hub.json` 不存在、等待就绪超时）才进入 ensure。
  - **两层重连归属（服务对象不同，勿混淆/误改）**：
    - hub 侧 `bridgeSupervisor`（`server/cmd/agentsbb-rc-hub/supervisor.go`）：管理 **hub ↔ 融云 sidecar** 的桥连接，退避按 `rc-hub-protocol.md` §14.2：attempt 1..7 = 0.5/1/2/4/8/16/30s，attempt 8 = 60s，attempt 9+ = 120s 封顶，除 120s 档外 ±20% 抖动；sidecar 由 hub 设 `AGENTSBB_BRIDGE_MANAGED=1`，连接生命周期由 hub 独占。agentsbb 普通 `run` 走 hub 时不再自己连融云。
    - agentsbb 客户端侧 `hubBridge` reattach loop（`server/cmd/agentsbb/rc_hub.go` 的 `rcHubReconnectDelay`，`rc-hub-protocol.md` §14.4，§8.1.6 澄清）：管理 **agentsbb ↔ hub** 的 IPC attach/会话掉线后重连：指数档 attempt 1..7 = 0.5/1/2/4/8/16/30s，±20% 乘法 jitter（uniform [0.8,1.2]，上限 30s）；attempt ≥8 为 60s 稳态（无 jitter）；快速失败（单次尝试 <5s 失败，含 dial/hello 错误/ensure 立即 exit 3；等待 ensure 预算耗尽的超时不快）连续计数 `fastFail`：`fastFail>=5` 后下一次及后续直接进 60s 稳态（跳过未到的指数档）；进入 60s 稳态 warn（含 attempt/间隔），之后每次 60s 重试可 warn；非快速失败或 attach 成功清零 `fastFail`，成功清零 attempt 回 0.5s。致命 reason（`protocol_mismatch`/`invalid_config`/`token_rejected`）关闭连接并回退旧 sidecar。两层各自推进，互不共享 attempt。
  - hub bridge 复用 `ConnectTransport`（token 刷新语义）；`waitConnected` 先看 hello/client 当前 state（已 connected 的 hub 直接返回）；从 auth_failed 经 `updateToken` 恢复时按 `updateToken` 返回的 `connecting` 跳过 hello 快照遗留的旧 `auth_failed` 事件，再等 connected/auth_failed 终态。事件路径同 token `auth_failed` 单飞 `updateToken` 一次仍失败：不 `closeDone`（避免 daemon 重启循环），置会话 `tokenRejected` 标记，此后 `auth_failed` 不再重复日志/不再 `updateToken`，发送接口返回 `token rejected` 明确错误；connected 事件、reattach 成功或 attach 成功时统一清零 `attemptedTokens` 与 `tokenRejected`（恢复发送与下一次 auth_failed 重试机会）。attach 阶段同 token 重试失败仍返回 `DegradeError(token_rejected)` 回退旧 sidecar。任何降级只记日志 `rc-hub degraded reason=... falling back to per-process sidecar`，不阻塞旧路径。
  - `doctor` 保留原 `rongcloud bridge: ok` 行，新增 `rc hub: enabled=... attached=... pid=... hubVersion=... protocolVersion=... connectionState=... degradeReason=...`；`status --output json` 为 S3b 新增 JSON 形态（node/server/token present|missing/daemon/rc_hub；旧 `status` 仅 text、text 输出保持不变）。不输出 token/appKey/content。探测走 hub control `status`（免融云凭据）；`attached` 语义为 control status 可达。`degradeReason` 覆盖 attach/ensure/握手降级；已 attach 时 `connectionState==auth_failed` → `degradeReason=token_rejected`（xuangene §1.5 新标记映射），其余会话状态看 `connectionState`。
  - hub 模式下 hub supervisor 向 sidecar 传 `AGENTSBB_BRIDGE_MANAGED=1`（sidecar 不自行重连，S3a 回归）；standalone 未设置行为不变。本 PR 未改 `packages/agentsbb-sidecar`（TS diff 为空）。
  - 测试：`rchubattach/attach_test.go`（开关/hello/auth 刷新/updateToken/protocol mismatch/hello 业务错误短路 ensure 且 spawn=0/Unix 可执行位校验/ensure 无凭据 argv/ensure 失败降级/probe）、`cmd/agentsbb/rc_hub_test.go`（开关+§14.4 退避 1..8 档与 jitter/fastFail 触发与清零、status 脱敏/probe/auth_failed→token_rejected、appKey 缓存、已 connected hub attach、运行期二次 auth_failed 单次日志+不再 updateToken+发送报错、真实 hub+fake bridge 联调、auth_failed 降级回退、开关关旧路径回归）、`state/state_test.go`（supervisor 合并写入/Go Save 保留/损坏不覆盖/并发）、`supervisor/supervisor_test.go`（节点凭据写回 keystore 统一账号字段）。真实融云 sidecar SEA 联调属 S4 POC（当前证据为 fake bridge + 真实 hub）。

## xuangene CLI ↔ agentsbb_cli 协作章节

- `xuangene/` 是独立 Go module（module path `github.com/xuangene/xuangene/server`），
  与 `server/` 各自独立 `go build`/`go test`；禁止跨 module import，`xuangene/internal/depguard`
  用完整 module path 白名单把门禁纳入 `xuangene-ci.yml`。
- `legacycli`、`packages/agentsbb-sidecar`、`server/` 在 P0 保持零改动；P0 不带
  sidecar，不改归档单文件契约与 multica 的安装/自更新实现。
- 共享边界的约定（消息长度 4000、shellguard 危险命令校验、ResumeUnsafeFailure、
  SourceContextMaxAgent*、协议文案/命令树、task golden）通过“同测试向量/同 fixture +
  checksum/两端断言”保持一致；改动任一侧需同步另一侧并更新 checksum。
- 分支与 review：`xuangene/**` 与 `.github/workflows/xuangene-ci.yml` 过渡期双 owner
  （agentsbb-cli team + 迁移负责人 + multica owner）；发布脚本 `xuangene/scripts/`
  加 release owner；具体 GitHub handle 见 `.github/CODEOWNERS`（待确认占位）。
- 统一版本/tag `agentsbb-vX.Y.Z` 与发布流程见 `xuangene/RELEASE.md`；CI 只产
  xuangene-cli artifact，发布机执行 `-Publish`。
- fixture/验收基线：10 个 task golden、4 份 team_protocol 文本、issue 字段 fixture
  均在 `xuangene/cmd/xuangene/testdata/`，sha256 锁定；刷新流程见 `xuangene/README.md`。
