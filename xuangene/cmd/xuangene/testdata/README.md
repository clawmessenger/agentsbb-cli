# kf_task golden 夹具

本目录的 `task_*.json` 是人机协同任务 CLI/服务端契约的字节级/语义级 golden：

- 10 个 `task_*.json` golden 从 multica 仓现有 `server/cmd/xuangene/testdata/` 复制（原 `kf_task_golden_test.go` 保留为 fixture 来源与备份，multica 侧不新增/修改测试）。其中 8 个是服务端响应 golden，2 个（`task_errors.json`、`task_unbound.json`）是 CLI 输出 golden；本仓 `kf_task_render_test.go` 对全部 10 个做真实 CLI 路径校验，并用 sha256 锁定内容。
- `kf_issue_fields_fixture.json` 是 `issue list --output json` 的字段集合样例，供本仓 `validIssueFields` 契约断言（原 multica `TestValidIssueFieldsMatchListEndpointShape` 的 CLI 侧适配）。
- `team_protocol/*.txt` 4 份协议文本从 multica `internal/workflow` 渲染结果复制，`TestKfProtocolFixturesChecksum` 锁定漂移。

`kf_task_render_test.go` 的 `TestKfTaskGoldenFixturesChecksum` 锁定 10 个文件（按 LF 归一化）的 sha256；fixture 更新时从 multica 备份文件重新复制并更新 checksum。
