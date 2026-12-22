# multica installer / 发布脚本对多文件 rc-hub 归档的影响盘点（只读）

> 日期：2026-12-22　作者：小丁　状态：**盘点报告，multica 仓库未改**
>
> 背景：xuangene 归档从单文件 `xuangene(.exe)` 变为 4 平台三文件
> （`xuangene(.exe)` + `agentsbb-rc-hub(.exe)` + `agentsbb-rongcloud-bridge(.exe)`），
> 另 2 平台（windows-arm64、darwin-amd64）只有 `xuangene(.exe)`，manifest 标 `rc_hub: unavailable`
> （见 `xuangene-rc-hub-contract.md` §3）。按架构师要求先盘点 multica 内嵌安装脚本与相关发布脚本，
> 未评审不动 multica。核对时间 2026-12-22，multica 工作区有与本任务无关的未提交改动，保持只读。

## 1. 结论摘要

- **`server/internal/handler/kf_install.ps1` 与 `kf_install.sh`（KF 自托管安装入口）只安装
  `xuangene(.exe)`**：多文件归档不会让脚本报错（多余文件被忽略），但 hub/bridge 不会落到安装目录，
  CLI 会降级 `hub_unavailable` 纯轮询；升级时也不会先 `agentsbb-rc-hub stop --all`，旧 hub 若已在
  运行/同目录存在会继续驻留（协议主版本升级时 `protocol_mismatch` 降级）。
- **`scripts/install.ps1` / `scripts/install.sh`（上游自托管 server/CLI 安装器）同样只取 `xuangene(.exe)`**，
  并且直接拉 GitHub `xuangene/xuangene` 发布，不走 KF 自托管渠道；是否纳入本期取决于发布渠道是否替换归档。
- **发布辅助脚本**：`server/internal/handler/kf_cli_release.go` 是纯文件透传（asset 名正则 + 路径穿越校验），
  **多文件归档与 manifest 新增 `rc_hub` 字段无需改 server 代码**；但 `scripts/kf_release_manifest.mjs`
  （及 `xuangene/internal/cli/kf_release_manifest.go`）当前 schema 无 `rc_hub`，manifest 若加字段需同步解析。
- `server/internal/handler/kf_install.go` 使用 `go:embed` 嵌入两份脚本；改脚本必须改 multica 代码、
  重建/重发 server（并更新 `kf_cli_install_test.go` 等断言）。本轮不改，待评审/归属确认后在 multica 单独 PR。

## 2. 逐项盘点

### 2.1 `server/internal/handler/kf_install.ps1`（`/api/kf/cli/install.ps1` 提供，来自 `kf_cli_install.go` go:embed）

- 取最新 tag（`$ReleaseBase/latest/tag`）→ 下载 `xuangene-cli-<ver>-windows-<arch>.zip` 到临时目录 →
  `checksums.txt` 存在才校验归档 SHA256（可选）→ `Expand-Archive` 全量解到临时目录 →
  **只复制 `$TempDir\xuangene.exe`** 到 `%LOCALAPPDATA%\xuangene\bin\xuangene.exe`
  （旧文件先尝试直接覆盖，失败则 rename `.old-$PID` → 写入 → 删旧，沿用现有 Windows 文件占用处理）。
- PATH 持久化（用户 PATH 去重、广播环境变更）；安装记录 `%APPDATA%\xuangene\install.json`
  `{"path":"..."}` 原子写；迁移既有 HKCU Run 自启；清理 `bin\xuangene.exe.old-*`。
- 多文件影响：
  - `Expand-Archive` 会把 hub/bridge 也解到 `$TempDir`，但 finally 删除临时目录；**只复制 `xuangene.exe`**，
    目标目录没有 hub/bridge → `xuangene` 找不到 hub（同目录/PATH）→ `hub_unavailable` 纯轮询。
  - 未调用 `agentsbb-rc-hub stop --all`：若既有 hub 正在运行（新版本 xuangene 更新或旧归档已带 hub），
    安装新 `xuangene.exe` 后客户端会 attach 旧 hub；主版本不一致会 `protocol_mismatch` 降级（不自动杀 hub）。
  - 归档含桥/ hub 时不会失败；若后续 `rc_hub: unavailable` 平台（windows-arm64）归档只含 `xuangene.exe`，
    现脚本也正常（只是也无法安装 hub/bridge，符合预期降级）。
  - 若升级为复制三文件：现有 `.old-*` 清理仅匹配 `xuangene.exe`，hub/bridge 被占用时需同类 rename/copy
    fallback 与回滚；当前安装记录与 PATH/自启逻辑无需变（路径仍指向 `xuangene.exe`）。

### 2.2 `server/internal/handler/kf_install.sh`（`/api/kf/cli/install.sh` 提供，go:embed）

- 检测 OS/ARCH（darwin/linux × amd64/arm64）→ 下载 `xuangene-cli-<ver>-<os>-<arch>.tar.gz` →
  `checksums.txt` 存在才校验归档 SHA256 → `tar -xzf ... xuangene`（**只解 `xuangene` 单个成员**）→
  `mv` 到 `${XUANGENE_BIN_DIR:-$HOME/.local/bin}/xuangene` + `chmod +x` → PATH/profile 持久化 →
  安装记录 `~/Library/Application Support/xuangene/install.json`（darwin）或 `~/.config/xuangene/install.json`。
- 多文件影响：
  - 只解 `xuangene`，hub/bridge 不安装 → CLI `hub_unavailable` 纯轮询；不报错。
  - 未调用 hub `stop --all`，旧 hub（若同目录已存在/运行）在替换期间继续运行；Windows 类似版本风险
    在 Unix 上表现为旧进程仍在监听旧协议/旧 token（新客户端 attach 旧 hub → `protocol_mismatch` 或 token 不匹配，
    直到 idle 退出）。
  - 直接 `mv` 覆盖运行中的 `xuangene` 在 Unix 可行（旧 inode 仍运行）；三文件替换要做暂存+失败回滚。
  - tar.gz 需保持 hub/bridge 可执行位（现有 `xuangene/scripts/kf_tar.go` 只打单文件，需扩展多文件 0755）。
  - darwin-amd64 平台新归档将只有 `xuangene`（`rc_hub: unavailable`），现脚本可正常安装。

### 2.3 `scripts/install.ps1` / `scripts/install.sh`（multica 上游自托管安装器，非 KF 渠道？）

- `scripts/install.sh`：`install_cli_binary` 从 `https://github.com/xuangene/xuangene/releases/download/<tag>/xuangene-cli-<ver>-<os>-<arch>.tar.gz`
  下载，`tar -xzf ... xuangene` 只解单文件，移到 `/usr/local/bin` 或 `XUANGENE_BIN_DIR`；另有服务器安装/升级流程。
  `install.ps1`：从 GitHub Releases API 取最新 tag/asset `xuangene-cli-<ver>-windows-<arch>.zip`，
  `Expand-Archive` 后**只复制 `xuangene.exe`** 到 `~/.xuangene\bin\xuangene.exe`；不处理 hub/bridge/停止 hub。
- 影响：同 §2.1/§2.2；若这两个脚本不在 KF 自托管分发路径内（仍指 GitHub `xuangene/xuangene` 上游发布），
  多文件归档只在新发布渠道生效后才有影响。**OPEN-架构师/小丁**：是否纳入本期多文件改造（以及是否改 GitHub 发布渠道）。
- 测试：`scripts/install.test.sh`、`scripts/install.ps1.test.ps1` 覆盖现有行为；若改脚本需同步。

### 2.4 发布/打包辅助脚本

- `server/internal/handler/kf_cli_install.go`（`go:embed kf_install.sh/kf_install.ps1`）：占位符
  `{{KF_CLI_RELEASE_BASE}}` 替换；路由 `/api/kf/cli/install.sh|install.ps1`、`latest/tag`。
- `server/internal/handler/kf_cli_release.go`：`/api/kf/cli/releases/latest`、`{tag}`、`{tag}/{asset}`；
  asset 文件名正则 `^[A-Za-z0-9._-]+$` 且禁止路径分隔/`.`/`..`；普通文件透传、`checksums.txt` 禁缓存。
  **无需改动**即可服务多文件归档 zip/tar.gz 与新 manifest 字段；`latest.json` 形状不变。
- `scripts/kf_release_manifest.mjs`：从 `dist/checksums.txt` + dist 归档生成 `manifest.json`
  `{version, artifacts:[{os,arch,format,file,sha256}]}`（仅认 `xuangene-cli-<ver>-<os>-<arch>`）。
  若 manifest 新增 `rc_hub`，需同步该脚本（按 4/2 平台写 `available`/`unavailable`）以及
  xuangene `xuangene/internal/cli/kf_release_manifest.go` 的 `kfStaticArtifact` 解析结构
  （当前未知字段会被忽略；不更新也能跑，但会丢失 `rc_hub` 信息，不可据其判定平台可用性）。
- `scripts/kf_package_cli.ps1`、`scripts/kf_tar.go`、`scripts/package-cli.ps1`：multica 中的 CLI 打包/旧
  goreleaser 脚手架（xuangene P0 已迁入 `xuangene/scripts/kf_package_cli.ps1` + `kf_tar.go`，xuangene-release
  workflow 用 xuangene 侧版本）；multica 侧副本是否还在用需确认；多文件打包改造走 xuangene 侧（小丁），
  不在 multica 改，但需确认不要继续用 multica 旧副本发布。
- `server/internal/cli/update.go` 等（multica 备份 CLI，`server/cmd/xuangene`）：仍是单文件
  `extractBinaryFromZip/TarGz` 自更新；P0 起 CLI 主源在 `xuangene/`，备份 CLI 若不再发布到同一渠道可不动；
  若仍分发则需同样多文件改造（**OPEN**）。
- `server/internal/handler/kf_cli_install_test.go` / `kf_cli_release_test.go` / `kf_install.*` 测试：改脚本或
  路由/响应后需跑 multica 测试；本轮未运行/未改。

### 2.5 非 installer 但 X2 需要的 multica server 配合（小爱/郝二职责，记录以免混淆）

- `server/internal/handler/kf_task_delivery_handler.go` `ClaimDeliveries`：当前只读 query `daemon_id`、
  middleware workspace，忽略 body；claim 增量 `message_id`（建议 query）与响应/旧 server 兼容见
  `xuangene-rc-hub-contract.md` §2.3 C。
- `server/internal/handler/kf_task_cli_handler.go` `kfTaskScope`（ws 成员 + daemon 归属/越权验证）与
  `/api/kf/im/token` 新接口（小爱实现）；`daemon_id→rcUserId` 映射建议在 token 成功时落库（方案 A）。
- 这些属于 multica server 功能改动（与小爱排期），不在本次「installer 影响」改造范围，且同样需评审后
  另开 multica PR。

## 3. 需改清单与建议（若纳入 X3/安装归属）

1. `kf_install.ps1` / `kf_install.sh`（高优先级，KF 自托管安装主入口）：
   - 解包/复制白名单：`xuangene(.exe)` 必需；`agentsbb-rc-hub(.exe)`、`agentsbb-rongcloud-bridge(.exe)`
     存在则一起装到 `xuangene` 同目录（不塞不可用占位文件；缺省时只装 xuangene）。
   - 替换前若目标/PATH 有 `agentsbb-rc-hub[.exe]`，调用 `stop --all`（幂等 exit 0；失败记录并中止或回滚，
     避免 Windows 占用与旧版本驻留）；不改 armed 自启/安装记录/PATH 逻辑。
   - 三文件暂存替换 + 任一步失败回滚全部已替换文件；保留现有 `xuangene.exe.old-*` 清理并覆盖三文件；
     Unix 保持 0755。
   - 更新 `kf_cli_install_test.go`（如需）与脚本测试；multica server 重新部署后 `/api/kf/cli/install.*` 生效。
2. `scripts/install.sh` / `scripts/install.ps1`：若仍作为分发入口则同样处理；先与架构师确认渠道归属。
3. `scripts/kf_release_manifest.mjs`：manifest schema 加 `rc_hub`；与 xuangene `kf_release_manifest.go` 同步。
4. 工作量：两份 `kf_install.*` 多文件/停 hub/回滚/测试约 0.5–1 人日（multica PR 评审另计）；
   `scripts/install.*` 类似；不动 multica 代码前当前脚本仍安全回退纯轮询（不会破坏用户安装）。

## 4. 阻塞 / 待确认

- 架构师/小丁：`kf_install.ps1/sh` 是否纳入本轮 X3（v6 §13.1 已写「若受多文件归档影响，先盘点再报」），
  改动需跨 multica 仓库 PR，是否允许本轮提交 multica？
- 小斯：agentsbb release / xuangene-release 是否继续复用 multica `scripts/kf_*`；
  `manifest.json` `rc_hub` 字段最终形状（见契约文档 §3.2）。
- 小爱：multica server X2 接口排期（`/api/kf/im/token`、claim `message_id`、映射）。
