# 璇玑 CLI 合入 agentsbb_cli P0 验收基线

分支：`xuangene/cli-merge`；基线：`origin/main`（含 `dda00a3`）。
rebase 后提交：`a665e41`（Task 2 迁入 module）、`d770a73`（Task 3 测试迁入）、`4980183`（Task 4 CI/depguard/README）、`0e746f3`（Task 5 打包/发布文档）、`3c7a8c8`（白名单补全、打包 helper 构建与 gofmt 收尾），以及验收文档与 BLOCK 修复提交（以 `git log` 为准）。

> 本文所有命令均在仓库根（agentsbb_cli 检出目录）或 `xuangene/` 下执行，不依赖本机绝对路径。
> Windows 本地验证受既有平台基线影响，Linux CI 为最终 `go test ./...` 门禁；本地基线证据见 §C。

## A. 模块边界与依赖

- `xuangene/go.mod`：`module github.com/xuangene/xuangene/server`、`go 1.26.6`；无 `replace`，无 `go.work`，与 `server/` 是并列独立 module。
- `xuangene` 共 26 个包（`cd xuangene && go list ./...`），无 multica 服务端包/未迁入包。
- `xuangene/internal/depguard` 白名单覆盖上述全部 26 个包（`github.com/xuangene/xuangene/server/` 前缀完整名单），测试扫描全 module（`go list -test -deps ./...`，同时覆盖测试变体 `pkg [pkg.test]`/`pkg.test`）并断言命中包数不少于白名单长度；作为 `xuangene-ci.yml` 的 `go test ./...` 门禁。
- `git diff origin/main..HEAD -- server legacycli packages/agentsbb-sidecar .github/workflows/agentsbb-release.yml` 为空（multica 与 agentsbb 既有资产零改动）。

复现与负例输出：

```text
# 正常
cd xuangene && go test ./internal/depguard -run TestCLIDependenciesStayInsideXuangeneModule
PASS

# 负例 1：cmd/xuangene 临时空白 import github.com/xuangene/xuangene/server/internal/legacycli
--- FAIL: TestCLIDependenciesStayInsideXuangeneModule
    depguard_test.go:53: go list -test -deps ./...: exit status 1
        go: can't load test package: cmd\xuangene\kf_neg_probe.go:3:8: no required module provides package github.com/xuangene/xuangene/server/internal/legacycli

# 负例 2：临时目录 internal/negprobe + import 后
    depguard_test.go:70: unexpected server package dependency: github.com/xuangene/xuangene/server/internal/negprobe
--- FAIL: TestCLIDependenciesStayInsideXuangeneModule
```

- `cd xuangene && go mod tidy` 后 `git diff --exit-code go.mod go.sum` 退出 0（无漂移）。
- tidy 负例：临时把 go.mod 中一行缩进改为空格，`go mod tidy` 会改写回 tab，改写前后 `git diff --no-index` 退出 1；等价于 CI 的 `go mod tidy && git diff --exit-code go.mod go.sum` 失败。
- `go vet ./...` 退出 0；`gofmt -l .` 在 LF 检出版本（Linux CI 形态）为空（本机 Windows `core.autocrlf=true` 下需按 LF 副本运行；22 个原样复制的未 gofmt 文件已用 gofmt 1.26.6 规范化，无逻辑改动；r1 修复涉及的 Go 文件同样按 LF 副本检查，`gofmt -l` 为空）。

## B. 3 条切边 parity（multica 原 CLI 保留为基线）

| 切边 | multica 旧位置/符号 | xuangene 新位置/符号 | parity 说明 |
|---|---|---|---|
| 1. 消息长度常量 | `server/internal/workflow/kf_agent_message.go`：`KfAgentMessageMaxContentRunes = 4000` | `cmd/xuangene/kf_cmd_workflow.go`：`kfAgentMessageMaxContentRunes = 4000` | 同样按 rune 计数、同阈值、同错误文案 `消息正文不能超过 4000 个字符`；`kf_agent_message_limit_test.go` 锁定 4000，服务端 handler 常量与测试保持不动。 |
| 2. shellguard | `server/internal/service/kf_opencode_service.go`：`ShellSecurityLevel`；`server/internal/service/kf_shell_task_service.go`：`DangerousPattern`/`DangerousItem`/`shellDangerousPatterns`/`stripCommentsAndStrings`/`ValidateNoDangerousCommands` | `internal/shellguard/shellguard.go` 全部同名符号 | 逻辑原样迁入；CLI `internal/daemon/kf_shell_task_executor.go` 改 import `internal/shellguard`；原 4 个 shell 校验测试迁入 `internal/shellguard/shellguard_test.go`，断言不变。 |
| 3. logger | `server/internal/logger/logger.go`：`RequestAttrs` 额外读取 `middleware.ClientMetadataFromContext` 并输出 `client_platform/client_version/client_os` | `internal/logger/logger.go`：`RequestAttrs` 仅保留 `request_id` 与 `user_id`，不再依赖 middleware | CLI 进程不产生该类客户端元数据；公开 API `NewLogger/NewWriterLoggerDefault/RequestAttrs` 签名不变；`request_attrs_test.go` 断言不输出 `client_platform`。 |

补充隐藏依赖（同样按“同向量/同测试”对齐）：

- `server/internal/service.ResumeUnsafeFailure` → `internal/resumecheck/resumecheck.go`（依赖 `taskfailure`；`resumecheck_test.go` 覆盖原 `resume_unsafe_test.go` 用例，3 个 daemon 测试改 import，断言口径不变）。
- `server/internal/service.SourceContextMaxAgent*`（64KiB/72KiB/96KiB）→ `internal/sourcecontext/sourcecontext.go`（`prompt_test.go` 改 import；常量测试锁定三值）。
- `pkg/agent/worktree_capability_contract_test.go` 因不再引用 `packages/core` 前端文件，改为锁定 `protocol.DaemonCapabilityLocalWorktreeV1 == "local-worktree-v1"`；multica 原跨端测试保留。
- `internal/daemon/runtime_mcp_workspace_test.go` 去掉 `handler.ResolveAgentMcpConfig` 依赖，改为 daemon 侧 merge 契约并增加 `HOME`/`USERPROFILE` 隔离；multica 原测试保留。
- 审计 r1 历史注释路径更正（仅注释，无逻辑改动）：`internal/daemon/agents_probe.go`（`pkg/agent/builtin_runtimes.go`）、`pkg/taskfailure/failure.go`（daemon 视角）、`pkg/taskfailure/classify.go` 两处（`pkg/agent/*`）、`internal/cli/kf_build_provenance.go`（xuangene module 根目录）、`scripts/kf_package_cli.ps1` 多处（`xuangene/internal/cli/update.go`、`xuangene/internal/cli/update.go`、构建痕迹范围 xuangene/）。

冒烟对比（multica 原 CLI 编译的 `xuangene-old.exe` vs 本仓 `xuangene-new.exe`，隔离 `HOME`/`USERPROFILE`，无配置）：

- 输出/退出码逐字节一致（18 项）：`version`、`version --output json`、`--help`、`help`、`auth/agent/daemon/chat/issue/project/squad/workflow/update --help`、`workflow structure --help`、`issue get --help`、`daemon logs --help`、`workflow`（无子命令）。
- `nosuchcmd` 在 `cmd.exe` 下输出与退出码完全一致（`unknown command "nosuchcmd" for "xuangene"`，exit 1）。
- 环境变量兼容：`XUANGENE_*` 及旧变量名、配置目录 `~/.xuangene` 未改；3 条切边无新增 stub/TODO/静默降级/硬编码本地地址。

## C. 测试完整性

统计口径：`*_test.go` 文件数 / `^func (Test|Benchmark|Example)` 数 / `t.(Fatal|Fatalf|Error|Errorf|Fail|FailNow)` + `require.*`/`assert.*` 出现次数 / `t.Skip*` 数；只统计 xuangene module 对应包目录（不含 multica 服务端目录）。

| 目录 | multica 旧 | xuangene 新 |
|---|---|---|
| cmd/xuangene | 64 / 619 / 2701 / 12 | 65 / 623 / 2698 / 9 |
| internal/auth | 9 / 47 / 135 / 2 | 9 / 47 / 135 / 2 |
| internal/cli | 12 / 117 / 416 / 1 | 12 / 117 / 416 / 1 |
| internal/daemon | 86 / 915 / 3198 / 62 | 86 / 915 / 3201 / 62 |
| internal/daemon/execenv | 54 / 667 / 3087 / 51 | 54 / 667 / 3087 / 51 |
| internal/daemon/processtree | 1 / 1 / 4 / 0 | 1 / 1 / 4 / 0 |
| internal/daemon/repocache | 5 / 81 / 455 / 8 | 5 / 81 / 455 / 8 |
| internal/logger | 1 / 1 / 4 / 0 | 2 / 2 / 8 / 0 |
| internal/repoprompt | 1 / 2 / 2 / 0 | 1 / 2 / 2 / 0 |
| internal/selfexec | 1 / 3 / 15 / 0 | 1 / 3 / 15 / 0 |
| internal/skill | 3 / 3 / 5 / 0 | 3 / 3 / 5 / 0 |
| internal/util | 5 / 19 / 48 / 0 | 5 / 19 / 48 / 0 |
| internal/util/secretbox | 1 / 6 / 14 / 0 | 1 / 6 / 14 / 0 |
| pkg/agent | 120 / 1257 / 4541 / 148 | 120 / 1257 / 4539 / 148 |
| pkg/redact | 1 / 28 / 50 / 1 | 1 / 28 / 50 / 1 |
| pkg/remotemcp | 2 / 8 / 17 / 0 | 2 / 8 / 17 / 0 |
| pkg/skillbundle | 1 / 2 / 2 / 0 | 1 / 2 / 2 / 0 |
| pkg/taskfailure | 5 / 25 / 38 / 0 | 5 / 25 / 38 / 0 |
| 新增包（depguard/resumecheck/shellguard/sourcecontext） | 0 | 4 / 7 / 18 / 0 |
| **合计** | **372 / 3801 / 14732 / 285** | **378 / 3813 / 14752 / 282** |

差异逐条说明：

- 370 个同路径测试文件中 353 个内容完全一致；17 个不同 = 8 个实质改动 + 9 个仅 gofmt/空白/BOM 差异（核对口径：统一 LF 后逐字节比较，去除空白差异归类 fmt-only）。
  - 8 个实质改动：
    1. `cmd/xuangene/cmd_issue_test.go`：去掉 `handler` import，`fullTestIssue` 改读 `testdata/kf_issue_fields_fixture.json`（`--fields` 与 `TestValidIssueFieldsMatchListEndpointShape` 断言保留）。
    2. `internal/daemon/agent_command_names_test.go`：r1 BLOCK-1/3 修复（见下方“审计 r1 修复”）。
    3. `internal/daemon/{codex_compaction_annotation,hermes_provider_annotation,poisoned,prompt}_test.go`：`service.ResumeUnsafeFailure`/`service.SourceContextMaxAgent*` → `resumecheck`/`sourcecontext`（断言不变）。
    4. `internal/daemon/runtime_mcp_workspace_test.go`：见 §B 补充，去掉 handler 耦合，断言项保留并加 `USERPROFILE` 隔离。
    5. `pkg/agent/worktree_capability_contract_test.go`：见 §B 补充（跨端文件检查改为常量契约，断言数 -2）。
  - 9 个仅 gofmt/空白/BOM 差异（无逻辑改动）：`cmd/xuangene/{cmd_runtime,cmd_setup,kf_cmd_help,kf_cmd_workflow}_test.go`、`internal/auth/{cloud_pat,kf_admin_session,membership_cache}_test.go`、`internal/daemon/helpers_test.go`、`pkg/agent/kf_opencode_v2_windows_test.go`。
- 审计 r1 修复（BLOCK-1/2/3，仅 xuangene 侧，multica 备份未动）：
  - BLOCK-1：`internal/daemon/agent_command_names_test.go` 新增 `agentTestModulePath`（`runtime.Caller(0)` 定位 module 根），三处 `../../../scripts/...` 改为按 module 根拼接 `scripts/agent-cli-command-names.txt`、`scripts/go-test-with-agent-cli-guard.sh`；两处 guard 调用改为 `exec.Command("bash", script, "--", ...)`，兼容无执行位与 Windows 调用。`go test ./internal/daemon -count=1 -run 'TestAgentCLIGuard|TestDefaultAgentCommandNamesCoversAllProbes' -v`：`TestAgentCLIGuardCoversDefaultCommands` PASS、`TestDefaultAgentCommandNamesCoversAllProbes` PASS（另两个 Linux 全量套件测试按既有 `runtime.GOOS == "windows"` 跳过）。
  - BLOCK-2：`git update-index --chmod=+x xuangene/scripts/go-test-with-agent-cli-guard.sh`，index mode 为 `100755`；提交后 `git ls-files -s xuangene/scripts/go-test-with-agent-cli-guard.sh` 输出 `100755 aa8554bfb06283535a9615297025d61bb4a1d479 0 xuangene/scripts/go-test-with-agent-cli-guard.sh`。测试侧再用 `bash <script>` 双保险。
  - BLOCK-3：`TestDefaultAgentCommandNamesCoversAllProbes` 不再要求字面 probe 数 ≥ 默认命令总数，改为按真实覆盖集合断言：用 `agent.BuiltinRuntimeCommands()` 区分内置命令（当前 `omp`），断言全部 25 个非内置默认命令都有字面 `probe(..., "<name>", ...)` 调用，且 AST 中存在 `for _, desc := range agent.BuiltinRuntimes` 循环内以 `desc.DefaultCommand` 作为第二参的 `probe(...)` 调用（动态覆盖 1 个内置命令）；同时保留 probe 命令名必须出现在 `defaultAgentCommandNames` 的反向断言。未 `t.Skip`、未删测试；本机单测 PASS，Linux CI 结果待首次实跑确认。
- `cmd/xuangene` 新增 3 个测试文件：`kf_task_render_test.go`（httptest 模拟服务端跑真实 CLI 路径，覆盖 10 个 golden 与错误/退出码契约，并做 checksum）、`kf_protocol_commands_test.go`（原 5 个协议测试 + checksum，断言口径保留）、`kf_agent_message_limit_test.go`（4000 常量契约）。移除原 `kf_task_golden_test.go`（依赖真实 DB 的 golden 生成器，3 个 `DATABASE_URL` 跳过条件随之消失；无新增 skip）与 `kf_human_collab_protocol_test.go`（功能由 `kf_protocol_commands_test.go` 接替）。
- fixture：
  - 10 个 `cmd/xuangene/testdata/task_*.json` 与 4 个 `testdata/team_protocol/*.txt` 由 multica 现有 fixture 复制；`TestKfTaskGoldenFixturesChecksum`、`TestKfProtocolFixturesChecksum` 锁定 sha256。
  - checksum 负例：在 `task_bind.json` 末尾加一个换行后测试失败（`sha256 = 15fa91..., want 6a860f...`），恢复后 PASS。
- 本地 Windows `go test -count=1 ./...` 结果（exit 1）：通过包 `internal/auth`、`internal/depguard`、`internal/logger`、`internal/repoprompt`、`internal/resumecheck`、`internal/selfexec`、`internal/shellguard`、`internal/skill`、`internal/sourcecontext`、`internal/util`、`internal/util/secretbox`、`pkg/redact`、`pkg/remotemcp`、`pkg/skillbundle`、`pkg/taskfailure`；失败集中在 `cmd/xuangene`（4 个 diskusage 测试）、`internal/cli`（权限/路径 2 个）、`internal/daemon`（junction/probe/Windows 路径）、`internal/daemon/execenv`（symlink/权限/git worktree）、`internal/daemon/repocache`（hook/worktree）、`pkg/agent`（fake executable 等）。
- 既有基线修复（B3，仅 xuangene 侧）：`TestHumanCollabTeamProtocol_CommandsExistAndPortable` 原失败是因为 team_protocol fixture 末尾两行 `xuangene workflow --help`、`xuangene workflow message --help` 是命令组帮助提示而非可执行动作命令；`kfProtocolCommands` 现在跳过带 `--help`/`-h` 的行，不再对它们做动作解析/白名单/`--workspace-id` 校验。fixture 与 checksum 未改，multica 备份未动；修复后 `go test ./cmd/xuangene -run 'TestHumanCollab|TestAgentMessage|TestKfProtocolFixturesChecksum' -count=1` 全 PASS。
- PR #1 首次 `xuangene-ci`（ubuntu + go1.26.6）唯一失败项修复（基线锚点过期，仅 xuangene 侧）：`TestBuildPrompt_InterventionMessageAppended` 的 `prompt_test.go` 锚点 `"For comment history, follow the rule in your runtime workflow file"` 已过期，`prompt.go:228` 现输出 `"For comment history, workflow step 2 applies. ..."`（MUL-6984 改写文案）；现将锚点改为稳定前缀 `"For comment history,"`，保留 `idxHist`/`idxMsg` 顺序断言及全部 `Contains` 断言，未删测试/未 skip；multica 备份未改（同测试仍 FAIL）。本地 `go test ./internal/daemon -run '^TestBuildPrompt_InterventionMessageAppended$' -count=1 -v` PASS，`go test ./internal/daemon -run 'TestBuildPrompt' -count=1` 整组 PASS；首次 Linux CI 其余 25 个包全 ok，`pkg/agent` 节流、`-race`、`go vet`、`gofmt`、`tidy` 等复跑结果待补。
- PR #1 复跑 `xuangene-ci`（head 3e32586）：常规包 step 全 ok，唯一失败在 `Test pkg/agent`（2 项基线遗留，均仅 xuangene 侧修复、multica 备份未动）：
  - `TestOpencodeBackendInjectsThinkingVariant`：v1 分支先 append `--variant` 再 append `--model`，测试期望 `--model` 在 `--variant` 之前（`argIndexOf(--model) > argIndexOf(--variant)` 报错）；`pkg/agent/opencode.go` v1 分支现改为先 `--model` 后 `--variant`（条件 `if !v2Contract && opts.ThinkingLevel != ""`，v2 折叠与无 model 分支逻辑不变，仅参数顺序调整、无功能语义变化）。本机 Windows 无 POSIX shell 无法运行 opencode fake 脚本测试（既有平台基线：`opencode executable not found`），已做 `GOOS=linux go test -c ./pkg/agent` 交叉编译通过、`go vet ./...` 通过；目标测试 Linux CI 复跑确认。
  - `TestCursorBackgroundLifecycle/finish` 时序 flake（push run 偶现 `background process <pid> survived`）：fake root 在 finish 模式打印 `result` 后立即退出，后端可能尚未处理 `tool_call completed` 完成 `captureCursorBackgroundProcess`（root 退出/reparent 导致 ownership 捕获失败，随后清理不杀 leaf）。修法：fake root 打印 `thinking ready` 后等待 `CURSOR_FAKE_FINISH_GATE` 文件；测试收到 `ready` 消息（该消息在同一扫描循环中位于 `tool_call completed` 处理之后）后再写 gate 放行 root，消除竞态；原有断言（leaf 清理、结果/计数）保持不弱化。本地 `go test ./pkg/agent -run '^TestCursorBackgroundLifecycle/finish$' -count=20`、`go test ./pkg/agent -run 'TestCursorBackgroundLifecycle' -count=20`、`go test ./pkg/agent -run 'TestCursorBackground' -count=1` 均 PASS；Linux CI 复跑确认。
- 上述失败在 multica 原 CLI 备份上同样复现（同一测试名）：`TestRunDaemonDiskUsage*`、`TestCLIConfig_TaskRootOverridesOwnerHome`、`TestExplainExecErrorQuotesPathsForTheShell`、`TestGrokUsesAdvertisedAPIKeyMethod`、`TestPrepareDirectoryMode`；`TestDefaultAgentCommandNamesCoversAllProbes` 在 xuangene 侧已按 BLOCK-3 修复并 PASS（multica 备份侧未改、仍失败）；`TestHumanCollabTeamProtocol_CommandsExistAndPortable`、`TestBuildPrompt_InterventionMessageAppended`、`TestOpencodeBackendInjectsThinkingVariant` 与 `TestCursorBackgroundLifecycle/finish` 在 multica 备份侧仍保留原问题（未改备份）。Linux CI（ubuntu-latest + go1.26.6）才有能力全绿。
- `go test -race`：本机无 gcc/CGO 且无 WSL，`go test -race` 报 `-race requires cgo`，未伪造结果；`xuangene-ci.yml` 已在 ubuntu-latest 增加关键纯逻辑包（auth/depguard/shellguard/resumecheck/sourcecontext/logger）`go test -timeout 30m -race` 步骤；`internal/daemon` 的 race 因含大量文件系统/git 用例过慢且易受环境影响暂未纳入，常规 `go test ./...` 已覆盖其测试。

复现命令：`cd xuangene && go build ./cmd/xuangene && go test ./... && go vet ./... && gofmt -l .`（本机按 LF 副本校验 gofmt，见 §A）。

## D. rebase、打包与发布

- 已 rebase 到 `origin/main`（包含 `dda00a3 fix(cli): recover RongCloud bridge after kick/decode errors`）；`git merge-base --is-ancestor dda00a3 HEAD` 退出 0。
- P0 未混入 sidecar/IM：`xuangene` 归档仅 `xuangene(.exe)`；`packages/agentsbb-sidecar`、`server/`、`legacycli` 与 `origin/main` 无 diff。
- 打包演练（本地 loopback fake server；最终干净树、commit `3c7a8c8`，`version --output json` 中 `build_dirty_inputs=0`）：
  - 6 平台归档 + `checksums.txt` + `manifest.json` + `latest.json`；`-Publish` 后临时 releases 目录有版本目录与根 `latest.json` 指针。
  - `manifest.json` 字段/形状与既有 `v1.1.12` 一致（`version` + `artifacts[]` 含 os/arch/format/file/sha256）；windows zip 顶层仅 `xuangene.exe`；linux tar `xuangene` 权限 `-rwxr-xr-x`（0755）。
  - 版本单调：已有 `v2.0.200` 时重跑同版本被拒绝：`Version 'v2.0.200' must be strictly greater than every released tag ... (re-release of the same tag is forbidden)`。
  - `-ReleasesDir`/`-Publish` 未配置 releases 目录时明确报错 `KF_CLI_RELEASES_DIR is not configured...`，不落到任何默认目录。
  - r1 建议项：`-Publish` 在构建前额外校验 ReleasesDir 的 `latest.json`（干净 checkout 下 dist 为空时也能拦住回滚/重发）：
    - `latest.json` `tag_name=v2.0.201`，目标 `v2.0.200` → 退出 1，`Version 'v2.0.200' must be strictly greater than the published latest tag.`，不产生 dist；
    - `latest.json` `tag_name=v2.0.200`，目标 `v2.0.200` → 同样拒绝；
    - 无 `latest.json`（首次发布）→ 放行（由最终打包演练覆盖）；
    - `latest.json` `tag_name` 非 `^v\d+\.\d+\.\d+(\.\d+)?$` → 报 `Published latest.json has invalid or missing tag_name 'bad'`；
    - ReleasesDir 下目标版本目录已存在 → 构建前报 `Target already exists`；
    - 未配置 ReleasesDir → 仍报 `KF_CLI_RELEASES_DIR is not configured...`，且演练不遗留 dist。
  - 临时 drills：`v2.0.200` 产物 sha256（`checksums.txt`）：
    - darwin-amd64 `ed5b13d6d3c279ef6312e9947ceac83d7c009a968dd4cffaf6643f1cc9b65089`
    - darwin-arm64 `488201ca35b9daa289262972e379563f2e498beeda18c644622c041167b98f3c`
    - linux-amd64 `c3fe58d0705e07e85fbb4a6927bed69764629e3dc1d896d8db6e223f56938dd4`
    - linux-arm64 `ff84ea474d9fc29a4932a3719f0223583539960a8491e3947d615722405d7ea6`
    - windows-amd64 `c21c4bd4a3f4187507914b9639a6b6da3f8d68d99faf89b6668659906ea6bb84`
    - windows-arm64 `9df3adea0af29ee76d2aede5783ae0cca9ad9cabaa16d67be775d2e10a86c372`
  - 解压 windows 归档运行：`version --output json` 返回 `version=v2.0.200, commit=3c7a8c8, build_dirty_inputs=0`；用烘焙的 loopback 默认源运行 `update --check --output json` 返回 `ok=true, current=2.0.200, latest=2.0.200, update_available=false`；`update --manifest --output json` 可列出 6 个产物 URL/sha256。
- 发布 workflow：`.github/workflows/xuangene-release.yml` 仅监听 `agentsbb-v*.*.*`、`permissions: contents: read`；`test` job 在 `ubuntu-latest` 运行 `go test -timeout 30m ./...`，`package` job 在 `windows-latest` 依赖 test job 并只上传独立 artifact `xuangene-cli-<ver>`，不创建 GitHub Release、不覆盖 agentsbb 资产。package job 在打包后新增 `Smoke packaged version`：解压 `xuangene-cli-<verNum>-windows-amd64.zip`，隔离 `HOME`/`USERPROFILE`，运行 `xuangene.exe version --output json`，校验 exit 0、`version == vX.Y.Z`、`build_dirty_inputs == 0`、`os == windows`。`-ReleaseBase` 从 GitHub repo variable `XUANGENE_RELEASE_BASE` 读取（必须为 `https://`；为空/非 https 直接失败，无任何默认/占位地址），真实值由发布 owner 在 GitHub Settings 配置，不写入仓库/文档。
- `xuangene-ci.yml`：ubuntu-latest 上 build + 测试拆为常规包（`go list ./... | grep -v '/pkg/agent'`，`go test -timeout 30m`）与 `pkg/agent`（`go test -timeout 30m -p 2 -parallel 2 ./pkg/agent/...` 节流）+ 关键纯逻辑包 `go test -timeout 30m -race ./internal/auth ./internal/depguard ./internal/shellguard ./internal/resumecheck ./internal/sourcecontext ./internal/logger` + `go vet ./...` + gofmt + tidy 漂移检查；daemon race 因大量文件系统/git 用例过慢且易受环境影响未纳入（其测试由常规 `go test ./...` 覆盖）。
- 统一版本：从 `v2.0.0` 起（> 旧 xuangene 1.1.22 / agentsbb 1.3.97），tag `agentsbb-vX.Y.Z`；见 `xuangene/RELEASE.md`。

## E. 仓库卫生、文档与协作

- `xuangene/README.md`、`xuangene/RELEASE.md`、`docs/engineering/agentsbb-cli-go-sidecar.md`（协作章节）已入库；文档不含本机绝对路径或私有凭据。
- `xuangene/AGENTS.md` 未新增：根 `AGENTS.md` 被既有 `.gitignore` 忽略，xuangene 约定已写入 `xuangene/README.md`；根 `.gitignore` 的既有改动（`tmp/`、`AGENTS.md`）原样未提交，本次未改 `.gitignore`（`**/dist/`、`*.exe` 已覆盖构建产物）。
- 卫生：`xuangene/dist/`、`*.exe`、`tmp/`、临时测试产物均未入库；索引 LF、工作区按 `core.autocrlf=true` 为 CRLF（新增/修改 Go 文件经 gofmt 校验）。
- `.github/CODEOWNERS` 已建骨架，真实 GitHub team slug / 个人 handle 待确认，当前全部以 TODO 注释列出：
  - `/xuangene/` 与 `/.github/workflows/xuangene-ci.yml`：agentsbb-cli team + 迁移负责人 + multica owner（过渡双 owner）。
  - `/xuangene/scripts/`：agentsbb-cli team + release owner。
  - `/server/`、`/packages/agentsbb-sidecar/`、`/.github/workflows/agentsbb-release.yml`：agentsbb team。
  - `/.github/CODEOWNERS` 与 `/docs/engineering/`：双方。
- 待办/待填项：CODEOWNERS 真实 handle；打 tag 前在 GitHub repo 配置变量 `XUANGENE_RELEASE_BASE`（真实 https release base，由发布 owner 配置）；PR #1 前两次 Linux CI 已暴露并修复的基线问题（`prompt_test` 锚点、opencode v1 参数顺序、cursor finish 时序门控）待最新一次复跑确认，关键包 `-race`、`pkg/agent` 节流全量、`go vet`/`gofmt`/`tidy` 完整结果待后续运行补齐。
