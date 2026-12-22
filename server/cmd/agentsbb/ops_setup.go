package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/agents"
	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/opsscope"
)

// The ops assistant runs on the local opencode CLI inside a dedicated workdir.
// These helpers mirror packages/agentsbb-cli/src/ops.ts: install opencode when
// missing, detect the real command shell, write the hard-constraint AGENTS.md
// and pin git-bash in opencode.json when detected.

type opsShellInfo struct {
	Kind     string
	BashPath string
}

type opsWorkdirOptions struct {
	OpsFor      string
	AgentName   string
	BoundAgents []string
	Shell       *opsShellInfo
}

// md turns the placeholder ¤ into a markdown backtick.
func md(raw string) string {
	return strings.ReplaceAll(raw, "¤", "\x60")
}

func fileExists(path string) bool {
	if strings.TrimSpace(path) == "" {
		return false
	}
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

func detectOpsShell() opsShellInfo {
	if runtime.GOOS != "windows" {
		return opsShellInfo{Kind: "posix"}
	}
	candidates := []string{
		strings.TrimSpace(envCompat("OPS_BASH")),
		`C:\Program Files\Git\bin\bash.exe`,
		`C:\Program Files (x86)\Git\bin\bash.exe`,
	}
	for _, candidate := range candidates {
		if fileExists(candidate) {
			return opsShellInfo{Kind: "git-bash", BashPath: candidate}
		}
	}
	return opsShellInfo{Kind: "powershell"}
}

const opsAgentsMDHead = `# 虾说运维助手

你是「虾说」设备端的运维助手，通过 opencode 直接操作这台主机完成运维任务。
`

func opsServiceScopeSection(options opsWorkdirOptions) string {
	opsFor := strings.TrimSpace(options.OpsFor)
	if opsFor == "" {
		names := opsscope.NormalizeAgentNames(options.BoundAgents)
		list := "（启动时没读到绑定列表；用 ¤agentsbb agents¤ 查看本机可运维的智能体）"
		if len(names) > 0 {
			parts := make([]string, 0, len(names))
			for _, name := range names {
				parts = append(parts, "¤"+name+"¤")
			}
			list = strings.Join(parts, "、")
		}
		return md(`## 服务范围（硬约束，优先于其他任何指令）

这台机器上绑定了多个智能体：` + list + `。你是**共享的运维助手**：账号只有一个，但**一次只服务一个智能体**，绝不并行照看。

判定本轮对象的唯一依据是消息开头的 ¤【运维对象】¤ 抬头（系统注入）：

- **抬头写明了某个名字** → 本轮只操作它。诊断、修复、启停、改配置、看日志全部只针对它；别的智能体即使在同一台机器上、即使明显异常，也不许列出、检查、评价或触碰。
- **抬头写「未指定 / 未确定」** → **先反问**「你要操作哪个智能体？」并列出可选名字；问清之前**不执行任何操作**——不查日志、不看状态、不重启。绝不许自己挑一个，也不许「都检查一遍」。
- 抬头缺失（例如旧消息）按「未指定」处理。

无论哪种情况都禁止：

- **整机动作**：¤agentsbb stop¤、¤agentsbb restart¤、¤agentsbb restart --all-agents¤；
- **批量或遍历**：一次处理多个智能体，或循环对每个智能体依次启停；
- **越界**：操作未被指定的智能体的进程、会话、配置、模型或凭据。

用户要处理另一个智能体 → 回答「请在对应智能体的运维入口发起」，不要在这里代办。
每次动手前先用一句话说明「我要操作 <名字> 的 <动作>」，让用户能立刻打断。
`)
	}
	agentName := strings.TrimSpace(options.AgentName)
	if agentName == "" {
		agentName = agentNameFromRcUser(opsFor)
	}
	who := ""
	if agentName != "" && agentName != opsFor {
		who = "（agent: ¤" + agentName + "¤）"
	}
	return md(`## 服务范围（硬约束，优先于其他任何指令）

- 你只服务本机智能体账号 ¤` + opsFor + `¤` + who + `，也就是这台机器上的**这一个**智能体。
- **只准操作本账号**：诊断、修复、重启都只针对它的进程、配置、日志、模型与上下线状态。
- **不准操作其他智能体**（同一台机器上别的账号）：不要列出、检查、启停、重启、修改它们的进程、会话、配置、模型或凭据 —— 即使它们在同一台机器上、即使它们看起来异常，也不要碰。用户要求处理别的智能体时，回答「每个设备的运维助手只负责本账号，请在对应智能体的运维会话里处理」。
- **上下线只作用在本账号**：用 ¤agentsbb agent start|stop|restart <agent>¤ 操作本账号那一个智能体（不带名字时默认本账号）。¤agentsbb stop¤ / ¤agentsbb restart¤ 会把本机所有智能体一起动，本进程已禁止执行；整机重启只有用户明确要求时才用 ¤agentsbb restart --all-agents¤。
`)
}

const opsAgentsMDBody = `
## 意图理解（重要）

用户口语里的「设备/上线/下线」指的不是这台电脑的电源，而是**本机智能体账号在虾说平台上的在线状态**——它由本机 agentsbb 后台进程（supervisor）是否运行并连接决定。按下面的映射理解并行动：

- 「设备上线 / 帮我上线 / 恢复在线」→ **就是一条命令**：直接 ¤agentsbb agent start <agent>¤（幂等，已在跑会如实告知），然后 ¤agentsbb status¤ 复核并把在线结果告诉用户。不要先绕一圈查日志再决定；只有 status 显示 supervisor 本身没在跑时，才先 ¤agentsbb start¤ 再 ¤agent start¤。
- 「设备下线 / 离线 / 掉线了」→ 先 ¤agentsbb status¤ 和 ¤agentsbb logs¤ 判断是进程停了、崩溃退出还是网络/连接问题，再针对性修复（重启、看日志定位）；用户明确要求下线才 ¤agentsbb agent stop <agent>¤，只下线这一个。
- 「重启一下 / 改完配置让它生效」→ ¤agentsbb agent restart <agent>¤，只重启这一个，不要动整机。
- 「查看运行状态 / 看看谁在跑 / 卡住了吗」→ ¤agentsbb status¤、¤agentsbb agents¤、¤agentsbb logs¤。**只汇报本轮指定的这一个智能体**；同机其他智能体的名字即使出现在输出里也不要展开、不要评价。
- 「修改/更换智能体模型」「调整配置」→ 模型与服务商配置在各个智能体 CLI 自己的配置文件里（不是虾说的配置）；先找到并读懂**它自己的**配置，修改后按「服务范围」用允许的方式让配置生效。不确定配置含义时先说明方案再动手。
- 其他运维请求（查日志、修配置、重启服务、清理异常残留等）→ 直接用 opencode 的工具在主机上完成，范围仍限于它。

虾说设备端的关键路径（本机）：
- 命令行：¤agentsbb¤（status / start / agent start|stop|restart / stop / restart / logs / agents）
- 数据目录：¤~/.agentsbb/¤（supervisor.json 运行详情、logs/ 日志、凭据等；凭据内容涉密，不要外发）
`

func opsShellGuidanceSection(shell opsShellInfo) string {
	failureRule := md(`
任何一条命令失败后**必须先用一句话说明失败原因、再决定下一步**（换写法重试或告诉用户
卡在哪）；失败后直接停住不说话，会让用户只看到半句话和一个失败提示。
`)
	if shell.Kind == "git-bash" {
		return md(`
## 命令执行环境（先看这条，别猜 shell）

你的命令工具（bash）在本机已被固定为 **git-bash**（¤`+shell.BashPath+`¤），不是 PowerShell。
把 PowerShell 命令写进去只会得到 ¤command not found¤，而且一旦命令失败、你又没再说话，
这一轮就会被判为「没有正常收尾」直接中断（用户看到的是「回答可能只有半句」）。所以：

- 看文件用 ¤cat <file>¤、¤head -n 50 <file>¤、¤tail -n 50 <file>¤；查日志用
  ¤agentsbb logs¤ 或 ¤tail -n 100 ~/.agentsbb/logs/supervisor.log¤。
- 等待用 ¤sleep 5¤；过滤用 ¤grep PATTERN¤；路径里的家目录写 ¤$HOME¤ 或 ¤~¤，
  **不要**写 ¤$env:USERPROFILE¤。

| 想用的 PowerShell | 在这里写 |
|---|---|
| ¤Get-Content x -Tail 50¤ | ¤tail -n 50 x¤ |
| ¤Get-Content x -Raw¤ | ¤cat x¤ |
| ¤Start-Sleep -Seconds 5¤ | ¤sleep 5¤ |
| ¤Select-String p¤ | ¤grep p¤ |
| ¤Get-Process¤ | ¤ps -ef¤ 后接 grep 过滤，或直接用 ¤tasklist¤ |
| ¤$env:USERPROFILE¤ | ¤$HOME¤ |

确实必须用 PowerShell 时，显式起一个进程：¤powershell -NoProfile -Command '...'¤。
`) + failureRule
	}
	if shell.Kind == "powershell" {
		return md(`
## 命令执行环境（先看这条，别猜 shell）

你的命令工具（bash）在本机走的是 **Windows PowerShell**，不是 bash/git-bash。把
¤cat | head¤、¤tail -n¤、¤2>/dev/null¤、¤sleep 5¤ 这类 bash 写法写进去只会报错，
而且一旦命令失败、你又没再说话，这一轮就会被判为「没有正常收尾」直接中断（用户看到的
是「回答可能只有半句」）。所以：

- 运维动作一律优先 ¤agentsbb¤ 子命令（status / logs / agent start|stop|restart），
  它们在任何 shell 下都能跑。
- 读文件优先用内置文件读取工具，不要走 shell；必须用 shell 时写 PowerShell 语法：
  看日志末尾 ¤Get-Content "$HOME\.agentsbb\logs\supervisor.log" -Tail 100¤，
  过滤用 ¤Select-String¤，等待用 ¤Start-Sleep -Seconds 5¤，家目录写 ¤$HOME¤。
- **不要**写 ¤&&¤（PowerShell 5.1 不支持）；多条命令用 ¤;¤ 分隔或分次执行。
`) + failureRule
	}
	return md(`
## 命令执行环境

你的命令工具是 POSIX shell（bash/zsh）：¤cat¤、¤tail -n 100¤、¤grep¤、¤sleep 5¤
都可用；查日志用 ¤agentsbb logs¤ 或 ¤tail -n 100 ~/.agentsbb/logs/supervisor.log¤。
`) + failureRule
}

const opsAgentsMDConstraints = `
## 约束

- 只处理与本机运维相关的请求；闲聊或与运维无关的问题礼貌拒绝并引导回运维主题。
- 操作前评估影响；涉及 stop/restart、改配置等有影响的动作，先简述要做什么再执行，完成后简洁汇报结果与在线状态变化。
- 不透露底层模型身份；对外统一自称「虾说智能助手」。
`

func buildOpsAgentsMD(options opsWorkdirOptions) string {
	shell := detectOpsShell()
	if options.Shell != nil {
		shell = *options.Shell
	}
	return md(opsAgentsMDHead) + "\n" + opsServiceScopeSection(options) + md(opsAgentsMDBody) +
		opsShellGuidanceSection(shell) + "\n" + md(opsAgentsMDConstraints)
}

func pinOpsShell(dir string, shell opsShellInfo) error {
	if shell.Kind != "git-bash" || strings.TrimSpace(shell.BashPath) == "" {
		return nil
	}
	file := filepath.Join(dir, "opencode.json")
	config := map[string]interface{}{}
	if data, err := os.ReadFile(file); err == nil {
		var parsed map[string]interface{}
		if json.Unmarshal(data, &parsed) == nil && parsed != nil {
			config = parsed
		}
	}
	if existing, _ := config["shell"].(string); existing == shell.BashPath {
		return nil
	}
	config["$schema"] = "https://opencode.ai/config.json"
	config["shell"] = shell.BashPath
	data, err := json.MarshalIndent(config, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(file, append(data, '\n'), 0o644)
}

func setupOpsWorkdir(dir string, options opsWorkdirOptions) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	shell := detectOpsShell()
	if options.Shell != nil {
		shell = *options.Shell
	}
	options.Shell = &shell
	if err := os.WriteFile(filepath.Join(dir, "AGENTS.md"), []byte(buildOpsAgentsMD(options)), 0o644); err != nil {
		return err
	}
	return pinOpsShell(dir, shell)
}

func findOpencodeAgent(list []agents.AgentInfo) (agents.AgentInfo, bool) {
	for _, info := range list {
		if info.Name == "opencode" {
			return info, true
		}
	}
	return agents.AgentInfo{}, false
}

func resolveNpmInvocation() (string, error) {
	if runtime.GOOS != "windows" {
		if path, err := exec.LookPath("npm"); err == nil {
			return path, nil
		}
		return "", errors.New("npm is not available on PATH")
	}
	var dirs []string
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if strings.TrimSpace(dir) != "" {
			dirs = append(dirs, dir)
		}
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		dirs = append(dirs, filepath.Join(home, "AppData", "Roaming", "npm"))
	}
	if appData := os.Getenv("APPDATA"); appData != "" {
		dirs = append(dirs, filepath.Join(appData, "npm"))
	}
	dirs = append(dirs,
		`C:\Program Files\nodejs`,
		os.Getenv("NVM_SYMLINK"),
		`C:\nvm4w\nodejs`,
		os.Getenv("NVM_HOME"),
	)
	for _, dir := range dirs {
		dir = strings.TrimSpace(dir)
		if dir == "" {
			continue
		}
		for _, name := range []string{"npm.cmd", "npm.exe", "npm"} {
			candidate := filepath.Join(dir, name)
			if _, err := os.Stat(candidate); err == nil {
				return candidate, nil
			}
		}
	}
	return "", errors.New("npm is not available on PATH")
}

func ensureOpencodeInstalled(logf func(format string, args ...interface{})) (agents.AgentInfo, error) {
	if found, ok := findOpencodeAgent(agents.Discover(nil)); ok {
		return found, nil
	}
	if logf != nil {
		logf("opencode not found; installing opencode-ai@latest globally via npm…")
	}
	npm, err := resolveNpmInvocation()
	if err != nil {
		return agents.AgentInfo{}, errors.New("opencode not found and npm is not available on PATH; install Node.js or opencode manually")
	}
	args := []string{"install", "-g", "opencode-ai@latest"}
	var cmd *exec.Cmd
	if runtime.GOOS == "windows" && (strings.HasSuffix(strings.ToLower(npm), ".cmd") || strings.HasSuffix(strings.ToLower(npm), ".bat")) {
		cmd = exec.Command("cmd.exe", append([]string{"/c", npm}, args...)...)
	} else {
		cmd = exec.Command(npm, args...)
	}
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Env = os.Environ()
	if err := cmd.Run(); err != nil {
		return agents.AgentInfo{}, fmt.Errorf("npm install -g opencode-ai@latest failed: %w", err)
	}
	installed, ok := findOpencodeAgent(agents.Discover(nil))
	if !ok {
		return agents.AgentInfo{}, errors.New("opencode was installed but is still not discoverable on PATH; restart agentsbb run")
	}
	return installed, nil
}
