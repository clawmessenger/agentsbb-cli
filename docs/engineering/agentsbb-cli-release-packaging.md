# agentsbb CLI 发布打包说明

## 正式发布流程（GitHub Actions）

推送 tag `agentsbb-vX.Y.Z` 触发 `.github/workflows/agentsbb-release.yml`，在同一个
GitHub Release 中产出 11 个资产：

- 4 个 CLI：`agentsbb-windows-x64.exe`、`agentsbb-linux-x64`、`agentsbb-linux-arm64`、
  `agentsbb-darwin-arm64`（Go 二进制，内嵌 RongCloud bridge）
- 4 个 rc-hub：`agentsbb-rc-hub-windows-x64.exe`、`agentsbb-rc-hub-linux-x64`、
  `agentsbb-rc-hub-linux-arm64`、`agentsbb-rc-hub-darwin-arm64`
- 2 个后台守护脚本包：`agentsbb-windows-x64-daemon-scripts.zip`、
  `agentsbb-linux-daemon-scripts.tar.gz`
- `SHA256SUMS`

发布 job 先创建 draft Release，校验资产名与校验和后改为公开并标记 latest；校验失败
会删除 draft，不会产生半成品公开版本。

## 本地打包

```powershell
powershell -File script\release.ps1 -Version 2.0.3
```

- 仅能构建宿主平台：内嵌的 RongCloud bridge 是 Node SEA 可执行文件，无法交叉构建
- 产物在 `dist/release/<Version>/`：CLI、rc-hub、daemon 脚本包与 `SHA256SUMS`
- 本地脚本不创建 tag、不推送远端、不调用 GitHub API

## 设备自动更新

- 更新源：`https://github.com/clawmessenger/agentsbb-cli/releases`（可通过
  `AGENTSBB_UPDATE_API` / `AGENTSBB_UPDATE_WEB` 覆盖）
- 资产名固定为 `agentsbb-<platform>`，与 `SHA256SUMS` 对应
- 下载后校验 SHA-256，再原子替换当前可执行文件并重启
