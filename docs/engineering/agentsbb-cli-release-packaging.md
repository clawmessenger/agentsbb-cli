# agentsbb CLI / xuangene CLI 发布打包说明

> 2026-12-23 由架构师小s 核对 GitHub 实际状态并与架构师小王对齐口径后整理。
> 正式发布渠道仍是 tag 触发的 GitHub Actions；`script/release.ps1` 只做本地构建/打包/预检（不打 tag、不推远端、不调 GitHub API）。
> **v2.0.0 起改为单一 GitHub Release 统一发布**（见 §3）：同一 tag `agentsbb-vX.Y.Z` 一次产出两产品资产（`v2.0.0`–`v2.0.3` 为 30 个资产，含 `clawmessenger-*` 旧别名 10 个；后续版本移除 `clawmessenger-*` 旧别名，精简为 20 个资产）；`XUANGENE_RELEASE_BASE` 变量与 `clawmessenger-v*` 触发不再需要（§2 前 4 条为 1.3.x 时期裁决，保留作历史/口径来源）。

## 1. 现状核对（2026-12-23）

- 所有 PR 已合入 main（open PR = 0）。main 当时 HEAD 为 `0acd483`（`fix(cli): reset stale codex thread...`，无 PR 直推）；`agentsbb-v1.3.109` tag 指向 `5de417e`（PR #15 merge，含 §14.4 + S3b + xuangene 源码），`agentsbb-v1.3.110` tag 指向 `0acd483`。
- `agentsbb-v1.3.109` / `agentsbb-v1.3.110` 的 GitHub Release 均只含 13 个资产：`agentsbb-{windows-x64.exe,linux-x64,linux-arm64,darwin-arm64}`、`agentsbb-windows-x64-daemon-scripts.zip`、`agentsbb-linux-daemon-scripts.tar.gz`、字节相同的 `clawmessenger-*` 旧别名、`SHA256SUMS`。两版 `agentsbb release` workflow 均 success。
- 两版 `xuangene release` workflow 均 failure，**xuangene CLI 产物为 0**（源码在 tag 内，产物只在 Actions artifact，不写 GitHub Release）：
  - `1.3.109` run `51211292431`：package job「Resolve version and release base」失败，原因仓库 Actions variable `XUANGENE_RELEASE_BASE` 未设置（仓库 variables 为空）。
  - `1.3.110` run `51216229921`：test job 失败，`xuangene` `pkg/agent` `TestQwenpawExtraArgsReachTheCommandLine` 报 `fork/exec .../qwenpaw: text file busy`（`FAIL .../pkg/agent 127.449s`）。`xuangene-ci.yml` 对 `pkg/agent` 用 `-p 2 -parallel 2` 节流且同 SHA success，而 `xuangene-release.yml` 跑未节流的 `go test -timeout 30m ./...` → 并发 flake。
- `agentsbb release` 资产不含 `agentsbb-rc-hub`；而 `AGENTSBB_RC_HUB=1` 时 `resolveHubPath` 只在可执行文件同目录 / `PATH` / `AGENTSBB_RC_HUB_PATH` 查找。当前 `rc-hub` 只在 `xuangene-release.yml` 的 build 阶段产出。`AGENTSBB_RC_HUB` 默认 0，因此暂时无害，但 S4 启用开关前必须补齐发布口径。

## 2. 发布口径（小王 2026-12-23 裁决）

1. **`XUANGENE_RELEASE_BASE`**：由发布负责人/用户在仓库 Settings → Secrets and variables → Actions → Variables 设置，**不是 secret**。值：`https://www.xuangene.com/api/kf/cli/releases`（旧 `http://113.249.120.24:8981/...` 是历史/已淘汰地址，不可用）。它是 xuangene updater 拉取 `$ReleaseBase/$Tag/checksums.txt` 的前缀。
   - 版本目录名是 `vX.Y.Z`，**不带 `agentsbb-` 前缀**（如 `v1.1.22/checksums.txt`；`latest.json` 的 `tag_name` 也是 `v1.1.22`；服务端只暴露版本目录，`.../latest.json` 返回 404）。
   - 验收：设置后先验现有版本 `curl -fsS "https://www.xuangene.com/api/kf/cli/releases/v1.1.22/checksums.txt"` 返回 200；新版本发布后验 `curl -fsS "$BASE/vX.Y.Z/checksums.txt"` 返回 200。
   - **不补跑 1.3.109/1.110**；修完 workflow 后随下一个新 tag（建议 `agentsbb-v1.3.111`）一起产 xuangene 归档，再由发布机 `-Publish` 落盘。
2. **`xuangene-release.yml` test job**：与 `xuangene-ci.yml` 对齐（`pkg/agent` 单独 `-p 2 -parallel 2`，其余包沿用现 CI 策略；不得为过测试删断言）。修复人：研发小丁；评审：小斯。main CI 绿后由发布负责人打新 tag，不 rerun 旧 tag（旧 tag 沿用旧 workflow）。
3. **rc-hub 发布口径**：两个渠道都发、单一构建 job 同源。
   - `agentsbb-release.yml` 追加 4 平台 `agentsbb-rc-hub-<os>-<arch>[.exe]`（os/arch 命名：`windows-x64`/`linux-x64`/`linux-arm64`/`darwin-arm64`；与 xuangene 归档内 hub 同源同 SHA）。
   - 若当前 agentsbb 资产/二进制不能独立提供可用 `agentsbb-rongcloud-bridge[.exe]`，则同时追加 `agentsbb-rongcloud-bridge-<os>-<arch>[.exe]` 资产（与 xuangene 归档同源同 SHA）；`SHA256SUMS` 覆盖新资产。
   - xuangene 归档保持三文件不变（`xuangene`、`agentsbb-rc-hub[.exe]`、`agentsbb-rongcloud-bridge[.exe]`）。
   - 验收：**仅装 agentsbb CLI 的机器设 `AGENTSBB_RC_HUB=1` 能拉起 `agentsbb-rc-hub` 并找到 bridge**（`resolveHubPath` / `resolveBridgePath` 只靠同目录/PATH/env，不依赖 xuangene 目录）；发布说明写清查找顺序与 `AGENTSBB_RC_HUB_PATH` / `AGENTSBB_BRIDGE_PATH`。S4 启用开关前此资产必须齐。状态：已指派小m 实施（小斯评审），要求见 §5。同 tag 同发/同版本只是发布建议（便于验证、避免旧 sidecar 混跑），**不是**两产品共用同一 hub 的协议前提（真实前提见 §2.5）。
4. **版本策略**：以 `agentsbb tag agentsbb-vX.Y.Z` 为两产品唯一版本号，xuangene 版本 = 同号 X.Y.Z（当前 1.3.x；xuangene updater semver `1.3.111 > 1.1.22` 可正常升级）。需把 `xuangene/RELEASE.md` 的「从 v2.0.0 起」改为「与 agentsbb tag 同号」；若老板坚持 xuangene 必须 2.0.0，则 agentsbb 同步跳 `agentsbb-v2.0.0`，两侧一起开新大版本，不能只升一侧。**同号发布是发布策略，不是共用 hub 的前提**（见 §2.5）。
5. **main 直推**：对 main 开启分支保护（`0acd483` 这类直推不应再进发布）。建议规则见 §6。

### 2.5 共用 rc-hub 前提（不以两侧版本号相同为前提）

- 两产品共用同一 hub 的真实前提只有三条：
  1. **同机 + 同 OS 用户 + 同账号**（`accountKey = sha256(appKey + 0x00 + userId)` → 同一 hub 目录）；
  2. **双方都走 hub 路径**（agentsbb `AGENTSBB_RC_HUB=1`、xuangene `XUANGENE_RC_HUB=1`，GA 后默认 1；旧 agentsbb 或开关为 0 仍走各自旧 sidecar → 才会多连接）；
  3. **`protocolVersion` 兼容**（当前 v1 必须相等；`hubVersion` 仅展示，不参与比较）。
- 所以 xuangene 2.0.0 与 agentsbb 1.3.x（含 hub 且开关开）可以 attach 同一个 hub；运行中的 hub 是「先启动者」自带的 `agentsbb-rc-hub`，后者只是客户端。
- 只有未来 `protocolVersion` 主版本升级才不兼容：旧客户端 attach 会 `protocol_mismatch`（xuangene 降级轮询 / agentsbb 报错回退）；v1 内只做向后兼容增量字段。
- 「同 tag 升级」只是发布建议（便于验证、避免旧 sidecar 混跑），不是协议/共用前提。

## 3. 正式发布流程（CI，唯一多平台渠道；v2.0.0 起统一 GitHub Release）

> 2026-12-23 起（首个版本 `agentsbb-v2.0.0`）：同一 tag 产出**单一 GitHub Release**（30 资产），不再拆两套 workflow、不再依赖仓库变量 `XUANGENE_RELEASE_BASE`、不再有 `clawmessenger-v*` 触发。
> 提前打出的 `agentsbb-v2.0.0` 已按老板确认删除 Release+tag（一次性清理）；统一改造合入 main 且 main 的 `xuangene-ci`/`rc-hub-ci` 绿后再重新打 `agentsbb-v2.0.0`。

同一 tag `agentsbb-vX.Y.Z`（仅 `agentsbb-v*.*.*` 触发）：

### A. 唯一编排 `.github/workflows/agentsbb-release.yml`
- 触发：push tag `agentsbb-v*.*.*`（2.0.0 起**删除** `clawmessenger-v*.*.*` 触发；`v2.0.3` 之后移除 `clawmessenger-*` Release 别名，`SHA256SUMS` 仅列 10 个 `agentsbb-*` 资产）。
- `build`（4 平台原生 runner：`windows-x64` / `linux-x64` / `linux-arm64` / `darwin-arm64`）：bridge SEA 内嵌 + `--version`/`doctor` 门禁；同源构建并校验 `agentsbb-rc-hub-<os>-<arch>[.exe]`；artifact 名 `agentsbb-<platform>`。
- `xuangene`：`uses: ./.github/workflows/xuangene-release.yml`（可复用工作流，无独立触发）。
- `release`（`needs: [build, xuangene]`）：
  1. `download-artifact`：`pattern: agentsbb-*`（只取 4 CLI + 4 hub）+ `name: xuangene-release-assets`（扁平 9 文件）；不拉 `hub-*`/`bridge-*` 中间 artifact。
  2. daemon 脚本打包（win zip 4 文件 / linux tar.gz 2 文件）、`SHA256SUMS`（`sha256sum agentsbb-*`，10 行，不含 xuangene 资产）。
  3. 资产校验：恰好 20 个资产名（agentsbb 10 + `SHA256SUMS` + xuangene 9）、`SHA256SUMS` 10 行且哈希匹配；`latest.json` `tag_name=agentsbb-vX.Y.Z`、`manifest.json` 6 产物/4 `rc_hub=available`、`checksums.txt` 6 行。
  4. `gh release create --draft ... artifacts/*` → `gh release view` 核对远端资产名 20 个一致 → `gh release edit --draft=false --latest` → 复核 `isDraft=false` 且 20 资产。任一步失败不公开；上传后校验失败会删 draft（draft 不进 latest）。
- Release notes 含：agentsbb 下载/daemon/legacy/hub 说明、共用 rc-hub 前提（§2.5）、xuangene 9 资产与迁移指引（旧 1.1.22 走站点镜像，升级后转 GitHub；未认证 API 60 次/h/IP 限流时手动下载或 `XUANGENE_KF_RELEASE_API_BASE` 指站点）。

### B. 被调用 `.github/workflows/xuangene-release.yml`（`on: workflow_call`）
- `test`：与 `xuangene-ci.yml` 对齐（除 `pkg/agent` 外 `go test -timeout 30m`；`pkg/agent` `-p 2 -parallel 2`）。
- `build`：4 平台原生构建 bridge + `agentsbb-rc-hub`（artifact `bridge-<goos>-<goarch>` / `hub-<goos>-<goarch>`，中间产物）。
- `package`（windows-latest）：`kf_package_cli.ps1 -Version vX.Y.Z -ReleaseBase https://api.github.com/repos/clawmessenger/agentsbb-cli/releases -PrebuiltDir <hub-*/bridge-*>`（GitHub 模式；**不传 `-Publish`/`-ReleasesDir`，不读仓库变量**）→ 输出 `xuangene/dist/kf-release/vX.Y.Z/` 9 文件 → 校验并拷贝到 `<temp>/kf-cli-release/vX.Y.Z/`（扁平）→ 冒烟（zip 解包 `xuangene.exe version --output json`、manifest 6/4、`checksums.txt` 6 行、`latest.json` GitHub 形状）→ 上传 artifact `xuangene-release-assets`（路径 `<temp>/kf-cli-release/vX.Y.Z/*`，扁平 9 文件）。
- xuangene 侧改动（updater GitHub 渠道/`agentsbb-v` tag 解析、`kf_cloud_defaults` 解耦、`kf_package_cli.ps1` GitHub/站点/镜像三模式、`xuangene/RELEASE.md`）见 `tmp/docs/unified-github-release-plan.md` §2，以实施 PR 代码为准。

### C. 站点镜像过渡（发布机/人工执行，不进 CI）
- 旧 xuangene 1.1.22 烘死 `https://www.xuangene.com/api/kf/cli/releases`，看不到 GitHub Release；2.0.0 发布后同步执行站点镜像：
  1. 从 GitHub Release 取 xuangene 9 资产（6 归档 + `checksums.txt` + `manifest.json` + `latest.json`）到扁平目录；
  2. `kf_package_cli.ps1 -MirrorFrom <flat-dir> -MirrorDir D:\multica-releases\cli -SiteBase https://www.xuangene.com/api/kf/cli/releases`：不重建、同字节写 `D:\multica-releases\cli\v2.0.0\`（9 文件）并重写站点形状 `latest.json`（`tag_name: v2.0.0`、站点 URL）；目标已存在/版本非递增拒绝覆盖；
  3. 验收：`curl -fsS https://www.xuangene.com/api/kf/cli/releases/v2.0.0/checksums.txt` 返回 200；旧 1.1.22 `xuangene update` 能拿到 2.0.0，升级后自动切 GitHub 渠道；agentsbb 旧客户端靠 Release 的 `clawmessenger-*` 别名自更新。
- GitHub 未认证 API 限流 60 次/h/IP：updater 403/429 明确报错并给手动下载地址（`https://github.com/clawmessenger/agentsbb-cli/releases/latest`）；可用 `XUANGENE_KF_RELEASE_API_BASE` 指站点兜底。
- `kf_package_cli.ps1` 的站点模式（非 GitHub base）行为保留供私有部署；`-Publish` 仅站点模式使用，CI 不再调用。

## 4. 本地发布脚本 `script/release.ps1`

定位：**本地构建/打包/预检**。不创建/不推送 tag，不调 GitHub API，不写发布目录（除非显式 `-Publish` 透传）。跨平台正式归档仍走 CI 原生 runner。

```
powershell -File script\release.ps1 -SkipXuangene
powershell -File script\release.ps1 -Version 2.0.0 -SkipXuangene
powershell -File script\release.ps1 -Version 2.0.0 -ReleaseBase https://api.github.com/repos/clawmessenger/agentsbb-cli/releases -PrebuiltDir <dir>
powershell -File script\release.ps1 -Version 2.0.0 -ReleaseBase https://www.xuangene.com/api/kf/cli/releases -PrebuiltDir <dir> -ReleasesDir <dir> -Publish
```

| 参数 | 说明 |
|---|---|
| `-Version` | `X.Y.Z`（可带 `v`）。默认取 `git describe --tags --abbrev=0` 并去 `agentsbb-v` 前缀；无 tag 时必传 |
| `-Platform` | 默认当前平台（`windows-x64`/`linux-x64`/`linux-arm64`/`darwin-arm64`）；**必须等于宿主平台**，sidecar bridge SEA 不能跨平台构建 |
| `-OutDir` | 默认 `dist/release/<Version>`（已被 `.gitignore` 忽略） |
| `-ReleaseBase` | 透传 `kf_package_cli.ps1`；也可用环境变量 `XUANGENE_RELEASE_BASE`。统一发布用 GitHub base `https://api.github.com/repos/clawmessenger/agentsbb-cli/releases`（GitHub 模式：烘焙 GitHub 渠道 + 站点 cloud config base，`latest.json` GitHub 形状）；站点模式用 `https://www.xuangene.com/api/kf/cli/releases`（公网非 https 在 `-Publish` 会被拒，非 `-Publish` 仅 warning） |
| `-PrebuiltDir` | 透传 `kf_package_cli.ps1`，需含 `hub-<os>-<arch>/` 与 `bridge-<os>-<arch>/`（4 个 rc-hub 平台：`windows-amd64`、`linux-amd64`、`linux-arm64`、`darwin-arm64`，可从 CI artifact 取） |
| `-ReleasesDir` / `-Publish` | 站点模式透传 `kf_package_cli.ps1` 发布到发布目录（需配置好 releases dir）；GitHub 模式/CI 不传 |
| `-SkipXuangene` | 只构建 agentsbb CLI + rc-hub + bridge + daemon 脚本 + SHA256SUMS；不能与 `-Publish` 或 `-ReleasesDir` 同传（直接报错） |

站点镜像（2.0.0 过渡，发布机执行，不进 CI、不走本脚本）：直接调 `xuangene/scripts/kf_package_cli.ps1 -MirrorFrom <GitHub Release 9 资产目录> -MirrorDir D:\multica-releases\cli -SiteBase https://www.xuangene.com/api/kf/cli/releases`（不重建、同字节写 `v2.0.0/` + 站点形状根 `latest.json`，已存在目录/版本非递增拒绝）。

本地产物（`-OutDir`）：
- `agentsbb-<platform>[.exe]`（内嵌 sidecar；校验 `--version` 与 `doctor`）
- `agentsbb-rc-hub[.exe]`（同目录可直接被 `AGENTSBB_RC_HUB=1` 找到）
- `agentsbb-rongcloud-bridge[.exe]`（本机 host bridge，供同目录/`--bridge-path` 使用）
- `agentsbb-windows-x64-daemon-scripts.zip`、`agentsbb-linux-daemon-scripts.tar.gz`（与 CI 同名、文件清单一致；zip 元数据不要求与 CI 字节一致）
- `SHA256SUMS`（`<sha256>  <file>`，LF、ASCII 无 BOM，与 CI 资产格式一致）
- 过渡期 `clawmessenger-*` 旧别名仅 CI 生成，本地脚本不生成

xuangene 归档（未 `-SkipXuangene` 时）：调用 `xuangene/scripts/kf_package_cli.ps1`，输出在 `xuangene/dist/kf-release/v<Version>/`（6 平台归档 + `checksums.txt` + `manifest.json` + `latest.json`）。注意该脚本有版本单调保护（`xuangene/dist/kf-release/` 已有同名或更高版本会拒绝），测试本地打包请用低于正式版本的版本号。

已做本地验证（2026-12-23，Windows amd64 / PowerShell 5.1）：
- `-SkipXuangene -Version 1.3.109`：exit 0，产出 6 个文件，`--version`=`1.3.109`、`doctor` 输出 `rongcloud bridge: ok`
- 完整路径（fake `-PrebuiltDir` + `-Version 0.0.1` + 本地 http `-ReleaseBase`）：exit 0，产出 6 平台 xuangene 归档 + 三份清单
- 错误路径：无 tag/无 `-Version`、非宿主 `-Platform`、缺 `-ReleaseBase`/`-PrebuiltDir`、`-SkipXuangene` 与 `-Publish`/`-ReleasesDir` 同传均给出明确报错
- 说明：本机默认 `%LOCALAPPDATA%` 执行内嵌 bridge 被本机安全策略拦截，脚本的 doctor 校验使用仓库 `tmp/` 下临时缓存目录并清理；CI 使用默认缓存

## 5. 待办（发布线，2026-12-23 统一 Release 改造）

| 项 | 负责 | 状态 |
|---|---|---|
| 统一发布 workflow 编排：`agentsbb-release.yml`（单 Release 30 资产、仅 `agentsbb-v*` 触发、draft→校验→公开）+ `xuangene-release.yml` 改 `workflow_call`（去变量/Publish、扁平 `xuangene-release-assets`）+ 本文件/`script/release.ps1` 文档 | 小斯 | 实施中（PR 待小王评审） |
| xuangene updater GitHub 渠道/`agentsbb-v` tag 解析/manifest 无 404 探测/`cloudDefaults` 解耦 + `kf_package_cli.ps1` GitHub/站点/镜像三模式 + `xuangene/RELEASE.md`（含「统一 Release 9 资产 + 站点镜像」旧流程改写） | 小丁（小斯评审） | 已指派 |
| 本地 release job 模拟与资产校验（30 资产/SHA256SUMS 20 行/扁平 9 文件/draft→公开顺序） | 小m | 待配合 |
| 两 PR 评审（diff+测试输出）后合 main；合并后 main `xuangene-ci`/`rc-hub-ci` 绿 | 小王/小斯 | 待办 |
| 在含统一改造的 main SHA 重新打 `agentsbb-v2.0.0`（**PR 合并前不打 tag**），核 30 资产/checksums/4 平台 hub 同 SHA/updater 实机 | 发布负责人/小斯 | 待办 |
| 2.0.0 站点镜像：`D:\multica-releases\cli\v2.0.0\` + 根 `latest.json`；验收 `curl https://www.xuangene.com/api/kf/cli/releases/v2.0.0/checksums.txt` 200 + 旧 1.1.22 升级路径 | 发布机/小斯 | 待办 |
| 开启 main 分支保护 | 仓库管理员/用户 | 待办 |
| `XUANGENE_RELEASE_BASE` 变量 | 发布负责人 | 统一发布不再需要（旧 tag 沿用旧 workflow 时才要） |

## 6. main 分支保护建议（给仓库管理员）

| 规则 | 理由 |
|---|---|
| Require pull request before merging | 防止 `0acd483` 这类直推直接进入 tag 发布 |
| Require status checks：`rc-hub-ci`、`xuangene-ci`（required） | 发布 tag 依赖这两套 CI 的同一 SHA 状态 |
| Dismiss stale approvals / require review（至少 1 人） | 避免自审自合 |
| 禁止 force push、禁止删除 main | main 是 tag 与 release 溯源基线 |
| 限制 admin bypass（如需 hotfix，走 PR + 临时 bypass 并记录） | 保留紧急通道但留痕 |
| Tag 推送保护（如可配）：仅发布负责人可推 `agentsbb-v*` | 防止误打 tag 触发发布流水线 |
