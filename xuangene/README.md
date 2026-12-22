# xuangene CLI（独立 Go module）

本目录是璇玑 CLI（`xuangene`）的独立 Go module（module path 仍为
`github.com/xuangene/xuangene/server`），与 `agentsbb_cli/server` 是两个互不依赖的
Go module；`legacycli` 与 `packages/agentsbb-sidecar` 仍由仓库原有结构维护，P0
不引入 sidecar/IM 代码。

## 协作约定（xuangene 章节）

- 两 module 独立依赖，**禁止跨 module import**：`xuangene/` 只允许依赖本目录迁入的
  包（`internal/depguard` 白名单门禁），`server/` 不依赖 `xuangene/`。
- 修改 `xuangene` 只动 `xuangene/**`、`.github/workflows/xuangene-ci.yml`、
  `xuangene/scripts/**` 与 `xuangene-release.yml`；共享边界变更须双方 owner 确认。
- 共享边界契约（如 argv/JSON/env/golden）走文档说明 + 两端测试向量/checksum；
  不要只改一侧。
- 根 `AGENTS.md` 当前被本机 `.gitignore` 忽略，本节与 README 即 xuangene 的约定出处。
- CODEOWNERS 见 `.github/CODEOWNERS`（全部规则 owner 为 `@18739975808` 与 `@quukk`）。

## 目录结构

- `cmd/xuangene/`：CLI 入口（workflow、task、issue、daemon 等命令）与 `testdata/` 契约夹具。
- `internal/cli/`、`internal/daemon/`：HTTP 客户端/更新器与 daemon 执行器。
- `internal/shellguard/`：危险 shell 命令校验（含 `ShellSecurityLevel` 家族）。
- `internal/resumecheck/`、`internal/sourcecontext/`：从 server 复制的最小依赖包。
- `internal/{agentconfig,auth,logger,rchub,repoprompt,runtimeapps,selfexec,skill,util}/`、
  `pkg/{agent,protocol,redact,remotemcp,skillbundle,taskfailure}/`：迁入的共享包。
- `scripts/`：`kf_package_cli.ps1`、`kf_tar.go` 与 CLI daemon 测试依赖的
  `agent-cli-command-names.txt`、`go-test-with-agent-cli-guard.sh`。

## 构建与测试

```powershell
cd xuangene
go build ./cmd/xuangene
go test ./...
go test -race ./internal/auth ./internal/depguard ./internal/shellguard ./internal/resumecheck ./internal/sourcecontext ./internal/logger
go vet ./...
gofmt -l .
```

Go 版本见 `go.mod`（1.26.6）。CI 定义在 `.github/workflows/xuangene-ci.yml`，覆盖构建、
测试（常规包与 `pkg/agent` 分开、`pkg/agent` 用 `-p 2 -parallel 2` 节流，`-timeout 30m`）、
`go test -race`（关键纯逻辑包）、`go vet ./...`、`gofmt` 与 `go mod tidy` 漂移检查。
`internal/depguard` 通过 `go list -test -deps ./...` 断言 CLI 依赖不越出本 module 迁入的包
白名单（27 个包，即 `go list ./...` 全部，含 `internal/shellguard` 与 P1 新增 `internal/rchub`）。

## 打包与发布

打包脚本位于 `xuangene/scripts/`：

```powershell
cd agentsbb_cli
.\xuangene\scripts\kf_package_cli.ps1 -Version v2.0.0 -ReleaseBase https://<server>/api/kf/cli/releases `
  -ReleasesDir <releases-dir> -Publish
```

- 产物默认写入 `xuangene/dist/kf-release/<Version>/`（6 平台归档 +
  `checksums.txt` + `manifest.json` + `latest.json`）。
- `-Publish` 时 releases 目录解析顺序：`-ReleasesDir` > `KF_CLI_RELEASES_DIR` 环境变量 >
  `xuangene/.env` 中 `KF_CLI_RELEASES_DIR`；三者都未配置会明确报错。
- 版本单调保护检查 `xuangene/dist/kf-release/` 已有历史版本；`-Publish` 还会在构建前对照
  ReleasesDir 的 `latest.json` `tag_name` 检查目标版本必须严格递增（首次发布无 `latest.json`
  时放行，非法 `tag_name` 或目标版本目录已存在直接报错）。
- 归档保持单文件（仅 `xuangene(.exe)`），安装/自更新契约不变；sidecar 不在本阶段归档内。
- 统一版本从 `v2.0.0` 起、tag `agentsbb-vX.Y.Z`、CI artifact 与发布机 `-Publish` 流程见
  `xuangene/RELEASE.md`。
- P0 验收基线（依赖门禁、切边映射、测试对比、打包产物哈希）见
  `docs/engineering/xuangene-cli-p0-acceptance.md`。

## 契约测试夹具

- `cmd/xuangene/testdata/task_*.json`：10 个人机协同任务 golden 从 multica 仓现有
  `server/cmd/xuangene/testdata/` 复制（原 `kf_task_golden_test.go` 保留为 fixture
  来源与备份）。8 个服务端响应 golden 与 2 个 CLI 输出 golden（`task_errors.json`、
  `task_unbound.json`）均在 `kf_task_render_test.go` 用真实 CLI 路径校验，并以 sha256 锁定。
- `cmd/xuangene/testdata/team_protocol/*.txt`：4 份团队协作协议文本，从 multica
  `internal/workflow` 渲染结果复制，`TestKfProtocolFixturesChecksum` 锁定漂移。
- `cmd/xuangene/testdata/kf_issue_fields_fixture.json`：`issue list` JSON 字段集合，供
  CLI `validIssueFields` 断言（原 multica `TestValidIssueFieldsMatchListEndpointShape`
  的 CLI 侧适配）。
- 刷新流程：更新 multica 备份侧 fixture/协议文本后复制到本目录，运行
  `go test ./cmd/xuangene -run 'TestKfTask|TestHumanCollab|TestAgentMessageInject'`，
  更新测试内 sha256 期望值及 `testdata/README.md` 说明。

## 常见坑

- Windows 下部分测试依赖 POSIX 权限/可执行脚本语义，历史遗留失败与 multica 备份侧一致，
  以 CI（Linux）为准；新增测试需做好 HOME/USERPROFILE 隔离。
- 修改共享 fixture 后同步两端（xuangene 侧 checksum 测试会失败提醒）。
- 打包必须在 `xuangene/` 执行 `go build ./cmd/xuangene`；ldflags 中
  `github.com/xuangene/xuangene/server/internal/cli.kfReleaseBaseDefault` 路径不可改。
- 不要提交 `xuangene/dist/`、`*.exe`、`tmp/`、`.env`。
