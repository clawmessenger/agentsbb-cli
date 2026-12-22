package main

import (
	"fmt"
	"os"
	"regexp"
	"strings"

	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/opsscope"
	"github.com/clawmessenger/agentsbb-cli/server/internal/legacycli"
	"github.com/spf13/cobra"
)

// envCompat reads AGENTSBB_<name> first and falls back to the legacy
// CLAWMESSENGER_<name> spelling. A present new variable wins even when empty,
// matching JavaScript's nullish-coalescing semantics.
func envCompat(name string) string {
	if value, ok := os.LookupEnv("AGENTSBB_" + name); ok {
		return value
	}
	return os.Getenv("CLAWMESSENGER_" + name)
}

func isSupervisedChild() bool {
	return strings.TrimSpace(envCompat("SUPERVISED")) == "1"
}

func isOpsChild() bool {
	return strings.TrimSpace(envCompat("OPS_AGENT")) == "1"
}

func currentOpsScope() string {
	if fromEnv := strings.TrimSpace(envCompat("OPS_SCOPE")); fromEnv != "" {
		return fromEnv
	}
	if isOpsChild() {
		return opsscope.ReadScopeSync("")
	}
	return ""
}

// agentNameFromRcUser derives the agent name from a RongCloud node user id.
func agentNameFromRcUser(rcUser string) string {
	base := strings.TrimSpace(rcUser)
	if base == "" {
		return ""
	}
	if strings.HasSuffix(base, "_ops") {
		base = strings.TrimSuffix(base, "_ops")
	}
	if strings.HasPrefix(base, "rc_node_") {
		rest := strings.TrimPrefix(base, "rc_node_")
		if idx := strings.Index(rest, "_"); idx >= 0 {
			return rest[idx+1:]
		}
		return ""
	}
	if idx := strings.LastIndex(base, "_"); idx > 0 {
		return base[:idx]
	}
	return ""
}

// opsScopeAgentName maps an ops scope (either a per-agent RongCloud id or a
// machine-level ops agent name written by scope.json) to the agent name.
func opsScopeAgentName(scope string) string {
	trimmed := strings.TrimSpace(scope)
	if trimmed == "" {
		return ""
	}
	if parsed := agentNameFromRcUser(trimmed); parsed != "" {
		return parsed
	}
	return trimmed
}

func supervisedSelfKillRejection(action string) string {
	if !isSupervisedChild() {
		return ""
	}
	if action == "update" {
		return "\n`agentsbb update` 在智能体进程里执行时不重启 supervisor（重启会把这一轮连同回复一起杀掉）。" +
			"\n新版已换到磁盘上，设备下次启动 / 看门狗拉起时就跑新版；" +
			"要立刻生效，请在设备本机的终端执行 `agentsbb restart`。"
	}
	return "`agentsbb " + action + "` 不能在智能体自己的进程里执行：它会停掉拉起本轮的 supervisor，把这一轮连同回复一起杀掉（前端将一直停在「正在思考」）。" +
		"\n要停整台设备，请在设备本机的终端（不在智能体会话里）执行；只想让某个智能体上下线，用 `agentsbb agent stop|start <name>`。"
}

func wholeMachineActionRejection(action string) string {
	scope := currentOpsScope()
	if scope == "" {
		return ""
	}
	if action == "stop" {
		return "运维助手只负责本账号（" + scope + "），不能整机下线：`agentsbb stop` 会把本机所有智能体一起停掉。" +
			"\n恢复本账号在线请用 `agentsbb start`（幂等，不会动已运行的智能体）；确实要整机下线，请在虾说设备页操作。"
	}
	return "运维助手只负责本账号（" + scope + "），不能整机重启：`agentsbb restart` 会连本机其他智能体一起重启。" +
		"\n确实需要整机重启时，先用 `agentsbb restart --all-agents`，并先向用户确认影响范围。"
}

func opsScopeTargetRejection(scopeAgent, target string) string {
	return "运维助手只负责 " + scopeAgent + " 这一个账号，不能操作 " + target + "。" +
		"\n其他智能体的启停请在对应账号的运维会话里处理。"
}

// filterStatusAgents mirrors scopeDaemonReport: an ops-scoped child only sees
// its own agent rows in status output.
func filterStatusAgents(agents []string, scope string) []string {
	scopedID := strings.TrimSpace(scope)
	if scopedID == "" {
		return agents
	}
	own := map[string]bool{"ops@" + scopedID: true}
	if agentName := opsScopeAgentName(scopedID); agentName != "" {
		own[agentName] = true
		own["ops@"+agentName] = true
	}
	filtered := make([]string, 0, len(agents))
	for _, agent := range agents {
		if own[agent] {
			filtered = append(filtered, agent)
		}
	}
	return filtered
}

var httpStatusDetailPattern = regexp.MustCompile(`HTTP \d{3}: `)

func silentOutput(cmd *cobra.Command, text string) error {
	fmt.Fprintln(cmd.OutOrStdout(), text)
	return legacycli.ErrSilent()
}

func agentControlErrorText(message, target, scopeAgent string) string {
	if strings.Contains(message, "HTTP 404") && !httpStatusDetailPattern.MatchString(message) {
		return "服务端还不支持按账号启停（/api/claw/device/control/set 未上线）。请先升级服务端；临时恢复本账号在线可用 `agentsbb start`，不要用整机 stop。"
	}
	if strings.Contains(message, "HTTP 404") {
		own := scopeAgent
		if own == "" {
			own = "?"
		}
		return "服务端没有找到智能体 `" + target + "`（它不在本机已绑定的清单里）。本账号对应的名字是 `" + own + "`；可先用 `agentsbb agents` 核对可用名字。"
	}
	return message
}
