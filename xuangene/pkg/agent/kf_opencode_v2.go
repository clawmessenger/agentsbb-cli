package agent

// KF 二开：opencode v1/v2 双栈兼容的纯函数与版本探测。
// 方案：docs/bugs/20261014-opencode-v2-compat-minimal-port.md（方案 B，最小移植官方 v2 支持）。
// 官方大版本升级（→v0.6.x）落地后，本文件与 opencode.go 内的 KF 标记块一并按官方实现对账移除。

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strconv"
	"strings"
	"sync"
)

// opencodeDetectContractVersion 是包级可注入的版本探测入口（方案 R2）：
// 测试替换它以避免真 CLI 依赖；生产实现走 DetectVersion（--version 探测）。
var opencodeDetectContractVersion = func(ctx context.Context, execPath string) (string, error) {
	return DetectVersion(context.WithoutCancel(ctx), Command{Path: execPath})
}

// opencodeContractCache 缓存 key=resolve 后的 execPath → 是否 v2 契约。
// 进程生命周期内 CLI 版本不变（已知限制：运行中升级 opencode 需重启进程）。
var opencodeContractCache sync.Map

// opencodeUsesV2 返回 execPath 对应的 opencode CLI 是否为 v2 契约。
// 探测失败/无法解析 → false（按 v1 处理：v2 环境下会得到可识别的
// "Unrecognized flag: --dir" 错误，不静默——见方案 §4.1 判定规则）。
func opencodeUsesV2(ctx context.Context, execPath string) bool {
	if v, ok := opencodeContractCache.Load(execPath); ok {
		return v.(bool)
	}
	version, err := opencodeDetectContractVersion(ctx, execPath)
	v2 := err == nil && opencodeUsesV2Contract(version)
	if err != nil {
		// 探测失败按 v1 兜底，但留下明确日志便于现场诊断
		slog.Warn("opencode version probe failed; assuming v1 contract", "execPath", execPath, "error", err)
	}
	opencodeContractCache.Store(execPath, v2)
	return v2
}

// opencodeV2VersionRe 匹配版本串中的主版本号：
// 兼容 "2.0.16" / "opencode 2.0.10" / "v2.0.28" / "opencode v1.17.7" 等形态。
var opencodeV2VersionRe = regexp.MustCompile(`(?:^|[^0-9])v?(\d+)\.\d+`)

// opencodeUsesV2Contract 判定版本串是否为 v2（主版本 ≥2）。
// 空串/乱串 → false（按 v1 兜底）。
func opencodeUsesV2Contract(version string) bool {
	m := opencodeV2VersionRe.FindStringSubmatch(version)
	if len(m) < 2 {
		return false
	}
	major, err := strconv.Atoi(m[1])
	if err != nil {
		return false
	}
	return major >= 2
}

// opencodeModelArg 实现 v2 的档位折叠（官方逻辑：--variant 已删，
// 思考档位折叠进 --model 串的 #variant 段）。
// 返回 (model, 是否带档位)；model 为空时原样返回且不带档位。
func opencodeModelArg(model, thinkingLevel string) (string, bool) {
	if model == "" || thinkingLevel == "" {
		return model, false
	}
	// 覆盖已有 #variant 段（provider/model#low + high → provider/model#high）
	if i := strings.IndexByte(model, '#'); i >= 0 {
		return model[:i+1] + thinkingLevel, true
	}
	return model + "#" + thinkingLevel, true
}

// ErrOpenCodeV2MCPUnsupported：opencode v2 不再识别 OPENCODE_CONFIG_CONTENT
// 环境变量注入（官方 v2 改为拒绝该渠道）。daemon 检测到 agent.mcp_config
// 需要走该渠道时，以此错误拒绝启动——静默失效（配了 MCP 但 agent 看不到）
// 比硬错误更恶劣。
var ErrOpenCodeV2MCPUnsupported = errors.New("opencode v2 does not support MCP injection via OPENCODE_CONFIG_CONTENT")

// opencodeCheckMCPSupport 在 v2 契约下检查 MCP env 注入渠道：
// mcpContent 为空（无 mcp_config 或翻译后无 server）→ nil（继续启动）；
// 非空 → ErrOpenCodeV2MCPUnsupported，错误信息指明恢复路径。
func opencodeCheckMCPSupport(mcpContent string) error {
	if mcpContent == "" {
		return nil
	}
	return fmt.Errorf("%w; fix: downgrade to opencode 1.x, or reconfigure MCP through the opencode.json project file in the task workdir instead of agent.mcp_config", ErrOpenCodeV2MCPUnsupported)
}

// IsOpencodeV2Contract is the exported alias of opencodeUsesV2Contract for the
// service-layer drift-guard test (internal/service/kf_opencode_v2_test.go):
// the service package keeps its own judgement copy for layering, and this
// export lets one shared version-string table assert both copies stay in
// sync. Not used by daemon code paths.
func IsOpencodeV2Contract(version string) bool {
	return opencodeUsesV2Contract(version)
}
