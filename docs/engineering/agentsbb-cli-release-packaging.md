# agentsbb CLI / xuangene CLI 发布打包说明

> 2026-12-23 由架构师小s 核对 GitHub 实际状态并与架构师小王对齐口径后整理。
> 正式发布渠道仍是 tag 触发的 GitHub Actions；`script/release.ps1` 只做本地构建/打包/预检（不打 tag、不推远端、不调 GitHub API）。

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

## 3. 正式发布流程（CI，唯一多平台渠道）

同一 tag `agentsbb-vX.Y.Z` 同时触发两套 workflow：

### A. agentsbb CLI（`.github/workflows/agentsbb-release.yml`）
触发：push tag `agentsbb-vX.Y.Z`（旧 `clawmessenger-v*` 过渡期也触发）。4 平台原生 runner：`windows-x64` / `linux-x64` / `linux-arm64` / `darwin-arm64`。每平台：
1. `pnpm install --frozen-lockfile` → `pnpm --filter @quukk/agentsbb-sidecar build:bridge`（Node SEA，**不能跨平台**）
2. 把 bridge 复制为 `server/cmd/agentsbb/bridgeblobs/agentsbb-rongcloud-bridge.bin`
3. `CGO_ENABLED=0 go build -buildvcs=false -tags agentsbb_embed_bridge -ldflags "-s -w -X main.version=<ver> -X main.commit=<sha> -X main.date=<utc> -X main.embeddedBridgeVersion=<ver>" ./cmd/agentsbb`
4. 校验：`--version` 纯 semver 等于 tag 版本；`doctor` 含 `rongcloud bridge: ok`
5. release job：打 daemon 脚本包（win zip 4 文件 / linux tar.gz 2 文件）、生成 `clawmessenger-*` 旧别名、`SHA256SUMS`、`gh release create`

### B. xuangene CLI（`.github/workflows/xuangene-release.yml`）
同一 tag 触发，**不上传 GitHub Release**，只上传 Actions artifact：
1. `test`：`xuangene/` 跑 `go test -timeout 30m ./...`（见 §2.2，待修）
2. `build`：4 平台原生构建 `build:bridge` + `go build ./cmd/agentsbb-rc-hub`
3. `package`（windows-latest）：`xuangene/scripts/kf_package_cli.ps1 -Version vX.Y.Z -ReleaseBase $XUANGENE_RELEASE_BASE -PrebuiltDir <hub-*/bridge-*> -ReleasesDir <tmp> -Publish`，产出 6 平台 `xuangene-cli-<ver>-<os>-<arch>.(zip|tar.gz)` + `checksums.txt` + `manifest.json` + `latest.json`；windows-amd64 归档冒烟 `xuangene.exe version --output json`
4. 正式落盘：发布机执行 `-Publish` 写 `KF_CLI_RELEASES_DIR` 并更新根 `latest.json`（版本目录不可变，单调递增）

约束：`kf_package_cli.ps1` 对**公网非 https** 的 ReleaseBase 在 `-Publish` 时直接 throw（`refusing to publish with a public non-https release base`；`xuangene-release.yml` 的 package job 也强制 `^https://`），非 `-Publish` 只 warning。所以正式 `-Publish` 必须用 §2.1 的 https base。

## 4. 本地发布脚本 `script/release.ps1`

定位：**本地构建/打包/预检**。不创建/不推送 tag，不调 GitHub API，不写发布目录（除非显式 `-Publish` 透传）。跨平台正式归档仍走 CI 原生 runner。

```
powershell -File script\release.ps1 -SkipXuangene
powershell -File script\release.ps1 -Version 1.3.111 -SkipXuangene
powershell -File script\release.ps1 -Version 1.3.111 -ReleaseBase https://www.xuangene.com/api/kf/cli/releases -PrebuiltDir <dir>
powershell -File script\release.ps1 -Version 1.3.111 -ReleaseBase https://www.xuangene.com/api/kf/cli/releases -PrebuiltDir <dir> -ReleasesDir <dir> -Publish
```

| 参数 | 说明 |
|---|---|
| `-Version` | `X.Y.Z`（可带 `v`）。默认取 `git describe --tags --abbrev=0` 并去 `agentsbb-v` 前缀；无 tag 时必传 |
| `-Platform` | 默认当前平台（`windows-x64`/`linux-x64`/`linux-arm64`/`darwin-arm64`）；**必须等于宿主平台**，sidecar bridge SEA 不能跨平台构建 |
| `-OutDir` | 默认 `dist/release/<Version>`（已被 `.gitignore` 忽略） |
| `-ReleaseBase` | 透传 `kf_package_cli.ps1`；也可用环境变量 `XUANGENE_RELEASE_BASE`。正式发布用 `https://www.xuangene.com/api/kf/cli/releases`；公网非 https 在 `-Publish` 会被拒（非 `-Publish` 仅 warning） |
| `-PrebuiltDir` | 透传 `kf_package_cli.ps1`，需含 `hub-<os>-<arch>/` 与 `bridge-<os>-<arch>/`（4 个 rc-hub 平台：`windows-amd64`、`linux-amd64`、`linux-arm64`、`darwin-arm64`，可从 CI artifact 取） |
| `-ReleasesDir` / `-Publish` | 透传 `kf_package_cli.ps1` 发布到发布目录（需配置好 releases dir） |
| `-SkipXuangene` | 只构建 agentsbb CLI + rc-hub + bridge + daemon 脚本 + SHA256SUMS；不能与 `-Publish` 或 `-ReleasesDir` 同传（直接报错） |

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

## 5. 待办（发布线）

| 项 | 负责 | 状态 |
|---|---|---|
| 设置仓库 variable `XUANGENE_RELEASE_BASE=https://www.xuangene.com/api/kf/cli/releases`（非 secret；先验 `v1.1.22/checksums.txt` 200） | 发布负责人/用户 | 待办 |
| `xuangene-release.yml` test job 与 `xuangene-ci.yml` 对齐（`pkg/agent` `-p 2 -parallel 2`） | 小丁（小斯评审） | 已发起 |
| `xuangene/RELEASE.md` 版本口径改「与 agentsbb tag 同号」+ 共用 hub 前提口径（§2.5，不以版本号相同为前提） | xuangene owner（随上条 PR 或单独） | 待办 |
| `agentsbb-release.yml` 追加 4 平台 `agentsbb-rc-hub-<os>-<arch>`（+ 必要时 `agentsbb-rongcloud-bridge-<os>-<arch>`）与 SHA256SUMS；release notes 写查找顺序与 `AGENTSBB_RC_HUB_PATH`/`AGENTSBB_BRIDGE_PATH` | 小m（小斯评审） | 待办（S4 启用 `AGENTSBB_RC_HUB=1` 前必须；验收：仅装 agentsbb CLI 设 `AGENTSBB_RC_HUB=1` 能拉起 hub+bridge） |
| 修完 workflow 后打新 tag `agentsbb-v1.3.111` → 发布机 `-Publish` xuangene 归档 | 发布负责人 | 待办（不补跑 1.3.109/1.110） |
| 开启 main 分支保护 | 仓库管理员/用户 | 待办 |

## 6. main 分支保护建议（给仓库管理员）

| 规则 | 理由 |
|---|---|
| Require pull request before merging | 防止 `0acd483` 这类直推直接进入 tag 发布 |
| Require status checks：`rc-hub-ci`、`xuangene-ci`（required） | 发布 tag 依赖这两套 CI 的同一 SHA 状态 |
| Dismiss stale approvals / require review（至少 1 人） | 避免自审自合 |
| 禁止 force push、禁止删除 main | main 是 tag 与 release 溯源基线 |
| 限制 admin bypass（如需 hotfix，走 PR + 临时 bypass 并记录） | 保留紧急通道但留痕 |
| Tag 推送保护（如可配）：仅发布负责人可推 `agentsbb-v*` | 防止误打 tag 触发发布流水线 |
