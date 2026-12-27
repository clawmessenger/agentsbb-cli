# xuangene CLI 发布说明

## 版本、tag 与发布渠道

- 统一发布只认 tag `agentsbb-vX.Y.Z`（2.0.0 起仅 `agentsbb-vX.Y.Z` 触发 `agentsbb-release.yml`；`xuangene-release.yml` 作为可复用 workflow 被调用）。
- 单一 tag 对应单一 GitHub Release，包含 20 个资产（`v2.0.0`–`v2.0.3` 曾含 10 个 `clawmessenger-*` 过渡别名，共 30 个）：
  - agentsbb 10 个资产 + `SHA256SUMS`（10 行）；
  - xuangene 9 个资产：6 平台归档 `xuangene-cli-<ver>-<os>-<arch>.(zip|tar.gz)`、`checksums.txt`、`manifest.json`、`latest.json`；全部平铺为 Release assets，**没有 `v<ver>/` 子目录**。
- 同 tag/同版本号只是发布策略与建议（便于验证、避免旧 sidecar 混跑），**不是**两产品共用同一 hub 的前提；共用前提见下。

### GitHub 渠道与更新器

- 2.0.0 构建默认烘焙发布渠道 `https://api.github.com/repos/clawmessenger/agentsbb-cli/releases`（`XUANGENE_KF_RELEASE_API_BASE` 仍可覆盖；私有部署/站点可退回旧站点头）。
- 查询路径：latest 为 `{base}/latest`；按 tag 查询在 GitHub 渠道为 `{base}/tags/agentsbb-vX.Y.Z`，站点渠道为 `{base}/vX.Y.Z`。
- tag/version 统一解析 `agentsbb-vX.Y.Z` / `clawmessenger-vX.Y.Z` / `vX.Y.Z`（裸版本 `X.Y.Z` 也可），`update --check`、`update --manifest`、自动更新与 `runUpdate` 均按裸版本 `X.Y.Z` 比较与展示。
- 下载与清单：GitHub 渠道直接使用 Release API 返回的 `browser_download_url`，形如
  `https://github.com/clawmessenger/agentsbb-cli/releases/download/agentsbb-vX.Y.Z/<file>`，
  不再拼静态 `{channel}/{tag}/<file>`；`manifest.json`、`checksums.txt` 均作为 Release asset 提供，GitHub 渠道跳过 `{channel}/{tag}/manifest.json` 的静态路径探测，缺少 `manifest.json` 时回落 `assets + checksums.txt`。`checksums.txt` 是 xuangene 6 归档校验清单，与 agentsbb 的 `SHA256SUMS` 互不冲突。
- `latest.json`：GitHub 渠道发布物中为 GitHub 形状（`tag_name: agentsbb-vX.Y.Z`，`html_url` 指向 GitHub tag，`assets[].browser_download_url` 指向 GitHub download）；GitHub 渠道 API 更新器不消费它，仅作为 Release 资产保留。
- cloud config 解耦：`cloudDefaults` 不再从 release 渠道 base 推导 config 地址；config base 默认 `https://www.xuangene.com/api/kf/cli/releases`（`XUANGENE_KF_CLOUD_CONFIG_BASE` 覆盖），取 `https://www.xuangene.com/api/kf/cli/config`。嵌入的 `kf_cloud_defaults.json` 保持 127.0.0.1 占位不动，仅作离线兜底。
- GitHub 未认证 API 限流 60 次/h/IP：遇到 403/429 时更新器明确报限流错误并给出手动下载地址
  `https://github.com/clawmessenger/agentsbb-cli/releases/latest`；保留 `XUANGENE_KF_RELEASE_API_BASE` 指向站点作为兜底。

### 共用 rc-hub 前提（与版本号无关）

- **同机 + 同 OS 用户 + 同账号**（`accountKey = sha256(appKey + 0x00 + userId)` → 同一 hub 目录）；
- **双方都走 hub 路径**（xuangene `XUANGENE_RC_HUB=1`、agentsbb `AGENTSBB_RC_HUB=1`，GA 后默认 1；旧 agentsbb 或开关为 0 仍走各自旧 sidecar，才会多连接）；
- **`protocolVersion` 兼容**（当前协议 v1 必须相等；`hubVersion` 仅展示、不比较）。

因此 xuangene 2.0.0 与 agentsbb 1.3.x（含 hub 且开关开）可以 attach 同一个 hub；运行中的 hub 是「先启动者」自带的 `agentsbb-rc-hub`，后者只是客户端。只有未来 `protocolVersion` 主版本升级才不兼容（旧客户端 attach 得 `protocol_mismatch`，xuangene 降级轮询 / agentsbb 报错回退；v1 内只做向后兼容增量字段）。「同 tag 升级」只是发布建议（便于验证、避免旧 sidecar 混跑），不是协议/共用前提。

## 构建产物与打包脚本

打包脚本：`xuangene/scripts/kf_package_cli.ps1`（依赖同目录 `kf_tar.go`）。构建模式（GitHub / 站点）仍强制 `-Version` 与 `-ReleaseBase`。

默认输出：`xuangene/dist/kf-release/<Version>/`，含 9 文件：6 平台归档（`windows-amd64`、`windows-arm64`、`linux-amd64`、`linux-arm64`、`darwin-amd64`、`darwin-arm64`）、`checksums.txt`（GoReleaser 格式，6 行）、`manifest.json`（静态工件清单，version 为裸 `X.Y.Z`）、`latest.json`。归档内容保持既有单文件/多文件契约（zip 顶层 `xuangene.exe`，tar.gz 内 `xuangene` 权限 `0755`，可用平台附带 hub/bridge）。

### GitHub 模式（统一发布用）

```powershell
cd agentsbb_cli
.\xuangene\scripts\kf_package_cli.ps1 -Version v2.0.0 `
  -ReleaseBase https://api.github.com/repos/clawmessenger/agentsbb-cli/releases `
  -PrebuiltDir <hub/bridge 预构建目录>
```

- 烘焙 `kfReleaseBaseDefault` 为 GitHub API base，`kfCloudConfigBaseDefault` 为站点 base `https://www.xuangene.com/api/kf/cli/releases`。
- `latest.json` 为 GitHub 形状：`tag_name=agentsbb-v2.0.0`，`html_url` 为 GitHub tag URL，`assets[].browser_download_url` 为 `https://github.com/clawmessenger/agentsbb-cli/releases/download/agentsbb-v2.0.0/<file>`（6 归档 + `checksums.txt`）。
- `manifest.json` 与 `checksums.txt` 形状不变。CI 不传 `-Publish`/`-ReleasesDir`，由 `xuangene-release.yml` 将 9 文件扁平上传为 Release assets。

### 站点模式（私有部署 / 旧流程兼容）

`-ReleaseBase` 为非 GitHub base（例如 `https://www.xuangene.com/api/kf/cli/releases` 或私有地址）时保持既有行为：

- 烘焙 `kfReleaseBaseDefault` 与 `kfCloudConfigBaseDefault` 均为该 base；
- `latest.json` 为站点形状（`tag_name: vX.Y.Z`，`html_url: ""`，下载 URL 为 `$Base/$Version/<file>`）；
- `-Publish` 仍可复制到站点 releases 目录并更新根 `latest.json`；发布目录解析顺序保持
  `-ReleasesDir` > `KF_CLI_RELEASES_DIR` 环境变量 > `xuangene/.env`，都未配置时报错退出。
- 站点模式烘焙的 `kfCloudConfigBaseDefault` 为 `-ReleaseBase`；若私有部署同时用 `XUANGENE_KF_RELEASE_API_BASE` 覆盖 release base，需另设 `XUANGENE_KF_CLOUD_CONFIG_BASE` 才能保持 cloud config 指向同一私有站点。

### 镜像模式（站点过渡，不重建）

```powershell
.\xuangene\scripts\kf_package_cli.ps1 `
  -MirrorFrom <GitHub Release 下载的扁平 9 文件目录> `
  -MirrorDir <站点 releases 根目录> `
  -SiteBase https://www.xuangene.com/api/kf/cli/releases
```

- 镜像模式不要求 `-Version`/`-ReleaseBase`；从 `manifest.json.version`（或 `latest.json.tag_name` 的 `agentsbb-vX.Y.Z`）取版本并校验一致。
- **不重建、不改字节**：校验 9 文件齐全、`checksums.txt` 恰为 6 行且与归档 SHA-256 一致；原样复制 6 归档 + `checksums.txt` + `manifest.json`。
- 仅重写站点形状 `latest.json`（`tag_name: vX.Y.Z`、`html_url: ""`、`assets[].browser_download_url: $SiteBase/vX.Y.Z/<file>`，6 归档 + `checksums.txt`），写入 `$MirrorDir/vX.Y.Z/latest.json` 与 `$MirrorDir/latest.json`。
- 版本不可变：目标 `$MirrorDir/vX.Y.Z` 已存在直接报错，不覆盖；若根 `latest.json` 已有旧 tag 且新版本不更大则报错（复用数值版本比较）。
- 版本单调：`dist/kf-release/` 已有版本只能严格递增，禁止同版本重发/回滚；需要修复时发更高版本。

## 发布流程

1. 打并推送 tag `agentsbb-vX.Y.Z`（2.0.0 起只有该前缀触发发布流水线）。
2. `agentsbb-release.yml` 编排：构建 agentsbb 资产并调用 `xuangene-release.yml`：
   - 测试 job 在 `xuangene/` 与 `xuangene-ci.yml` 对齐：除 `pkg/agent` 外运行 `go test -timeout 30m`，`pkg/agent` 单独 `go test -timeout 30m -p 2 -parallel 2 ./pkg/agent/...`（Linux 环境无 Windows 平台基线失败）；
   - 构建 4 个可用平台的 rc-hub 与 bridge；package job 以 GitHub base 运行 `kf_package_cli.ps1`，产出 9 文件后做冒烟校验（解压 windows-amd64 归档执行 `xuangene.exe version --output json`，校验 `version`、`build_dirty_inputs == 0`、`os == windows`；校验 `latest.json`/`manifest.json`/`checksums.txt`）；
   - release job 聚合 agentsbb 与 xuangene 资产，创建 draft GitHub Release 并上传全部 20 个资产，校验通过后公开；任一 job 失败不会公开不完整 Release。CI 不需要仓库变量或写入凭据，不写任何本机/发布机目录。
3. **站点镜像过渡（发布机执行，不进 CI）**：GitHub Release 公开后，由发布负责人/发布机用镜像模式把 xuangene 9 文件中 6 归档 + `checksums.txt` + `manifest.json` 同字节落到站点 `vX.Y.Z/` 并更新根 `latest.json`（目标目录已存在则拒绝，不覆盖；站点写凭据只在发布机本地配置）。
   - 旧版 ≤1.1.22 客户端烘死站点 base，升级时走站点拿到 `vX.Y.Z` 后，新二进制已烘焙 GitHub 渠道，此后自动更新走 GitHub；
   - 新装/新客户端直接从 GitHub Release 下载；遇到 GitHub 未认证限流时按更新器提示手动从 `https://github.com/clawmessenger/agentsbb-cli/releases/latest` 下载。
4. 发布后核对：Release 资产 20 个、`SHA256SUMS` 10 行、xuangene 9 文件扁平、`manifest.json` 6 产物、`latest.json` GitHub 形状（`tag_name=agentsbb-vX.Y.Z`）；站点镜像后核对站点 `latest.json` 为 `vX.Y.Z` 且 6 归档哈希与 GitHub Release 一致。

## 回滚与权限

- 回滚只用“发更高版本覆盖指针”的方式；不要删除或重写已发布版本目录；镜像模式对已存在版本目录报错拒绝。
- CI 只读仓库内容并上传 Release/artifact，不需要站点写凭据；发布机凭据只在发布机本地配置，不进入 workflow、脚本参数或产物。
- 归档内不包含凭据、内部地址或额外二进制；`-ReleaseBase` 在发布时必须为 https（私有/回环地址仅允许本地演练）。

## 与 multica server 的边界

- `xuangene` 是独立 Go module；P0 不修改 multica 的安装脚本和 `internal/cli/update.go`。
- 归档安装/自更新契约保持与既有 `xuangene-cli-*` 清单一致。
