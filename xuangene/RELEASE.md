# xuangene CLI 发布说明

## 版本与 tag

- 璇玑 CLI 与 agentsbb CLI 发版同号：xuangene 版本与 agentsbb tag `agentsbb-vX.Y.Z`
  同号（当前 `1.3.x`，即 xuangene 版本 = 同号 `X.Y.Z`），可正常从旧 `1.1.22` 升级。
  若后续确需 xuangene `v2.0.0`，须两侧一起跳到 `agentsbb-v2.0.0`，不单独发布。
- 统一发版 tag：`agentsbb-vX.Y.Z`（例如 `agentsbb-v1.3.110`）。同一 tag 同时触发
  `agentsbb-release.yml` 与 `xuangene-release.yml`，两者互不覆盖产物：
  - agentsbb 产物保持原有 `agentsbb-*` 资产名与 `SHA256SUMS`；
  - xuangene 产物使用 `xuangene-cli-<ver>-<os>-<arch>.(zip|tar.gz)`、`checksums.txt`、
    `manifest.json`、`latest.json`，上传为独立 GitHub Actions artifact，不写 Releases。

同号发布只是发布策略（便于验证/运维），**不是**两产品共用同一 hub 的前提；真实前提见下。

### 共用 rc-hub 前提（与版本号无关）

- **同机 + 同 OS 用户 + 同账号**（`accountKey = sha256(appKey + 0x00 + userId)` → 同一 hub 目录）；
- **双方都走 hub 路径**（xuangene `XUANGENE_RC_HUB=1`、agentsbb `AGENTSBB_RC_HUB=1`，GA 后默认 1；旧 agentsbb 或开关为 0 仍走各自旧 sidecar，才会多连接）；
- **`protocolVersion` 兼容**（当前协议 v1 必须相等；`hubVersion` 仅展示、不比较）。

因此 xuangene 2.0.0 与 agentsbb 1.3.x（含 hub 且开关开）可以 attach 同一个 hub；运行中的 hub 是「先启动者」自带的 `agentsbb-rc-hub`，后者只是客户端。只有未来 `protocolVersion` 主版本升级才不兼容（旧客户端 attach 得 `protocol_mismatch`，xuangene 降级轮询 / agentsbb 报错回退；v1 内只做向后兼容增量字段）。「同 tag 升级」只是发布建议（便于验证、避免旧 sidecar 混跑），不是协议/共用前提。

## 构建产物

打包脚本：`xuangene/scripts/kf_package_cli.ps1`（依赖同目录 `kf_tar.go`）。

```powershell
cd agentsbb_cli
.\xuangene\scripts\kf_package_cli.ps1 -Version v1.3.110 `
  -ReleaseBase https://<release-host>/api/kf/cli/releases `
  -ReleasesDir <releases-dir> -Publish
```

- 默认输出：`xuangene/dist/kf-release/<Version>/`。
- 6 平台归档：`windows-amd64`、`windows-arm64`、`linux-amd64`、`linux-arm64`、
  `darwin-amd64`、`darwin-arm64`。
- 归档内容保持 P0 单文件契约：zip 顶层仅 `xuangene.exe`，tar.gz 内 `xuangene`
  权限 `0755`；不含 sidecar。
- 同目录生成：`checksums.txt`（GoReleaser 格式）、`manifest.json`（静态工件清单）、
  `latest.json`（更新器使用的 GitHub Release 形状清单）。
- 版本单调：`dist/kf-release/` 已有版本只能严格递增，禁止同版本重发/回滚；`-Publish` 在构建前
  还会对照 ReleasesDir 的 `latest.json` `tag_name` 检查严格递增（首次发布无 `latest.json` 放行），
  版本不可变，需要修复时发更高版本。

## 发布流程

0. 打 tag 前，发布 owner 在 GitHub 仓库 Settings → Secrets and variables → Actions →
   Variables 设置 `XUANGENE_RELEASE_BASE` 为真实 https release base（不要写入仓库
   文件或文档）。为空、或不是 `https://` 开头时，`xuangene-release.yml` 的 package
   job 直接失败，不产出任何带占位/默认地址的二进制。
1. 打并推送 tag `agentsbb-vX.Y.Z`。
2. GitHub Actions `xuangene-release.yml`（测试 job 在 ubuntu-latest；打包 job 在
   windows-latest / pwsh，依赖测试 job）：
   - 测试 job 在 `xuangene/` 与 `xuangene-ci.yml` 对齐：除 `pkg/agent` 外运行 `go test -timeout 30m`，`pkg/agent` 单独 `go test -timeout 30m -p 2 -parallel 2 ./pkg/agent/...`（Linux 环境无 Windows 平台基线失败）；
   - 打包 job 解析 tag 去掉 `agentsbb-` 前缀得到 `vX.Y.Z`，并读取 `XUANGENE_RELEASE_BASE`；
   - 运行 `kf_package_cli.ps1 -Publish` 到临时 ReleasesDir，产出 6 平台归档与三份清单；
   - 解压 windows-amd64 归档执行 `xuangene.exe version --output json` 冒烟（校验 version、`build_dirty_inputs == 0`、`os == windows`）；
   - 上传 artifact，不写任何本机/发布机目录。
3. 发布机（或自托管 runner）拉取该 commit / artifact 后执行 `-Publish` 写正式
   releases 目录（路径由发布机本地 `.env` 的 `KF_CLI_RELEASES_DIR` 或
   `-ReleasesDir` 指定）。发布目录解析顺序：
   `-ReleasesDir` > `KF_CLI_RELEASES_DIR` 环境变量 > `xuangene/.env`；都未配置时脚本
   明确报错退出，不落任何默认目录。
4. 发布后核对 `latest.json` 的 `tag_name`、`assets[].name` 与 `checksums.txt`，
   以及 6 平台归档哈希。

## 回滚与权限

- 回滚只用“发更高版本覆盖指针”的方式；不要删除或重写已发布版本目录。
- CI 只读仓库内容并上传 artifact，不需要写 Release / 仓库 secret；发布机凭据只在
  发布机本地配置，不进入 workflow、脚本参数或产物。
- 归档内不包含凭据、内部地址或额外二进制；`-ReleaseBase` 在发布时必须为 https
  （私有/回环地址仅允许本地演练）。

## 与 multica server 的边界

- `xuangene` 是独立 Go module；P0 不修改 multica 的安装脚本和 `internal/cli/update.go`。
- 归档安装/自更新契约保持与既有 `xuangene-cli-*` 清单一致。
