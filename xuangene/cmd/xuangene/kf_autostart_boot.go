package main

// kf (2026-11-13)：daemon autostart 真正开机自启。
// systemd user unit 只在「用户登录」时启动；服务器无人登录 → 永不启动。
// 唯一解法是 loginctl enable-linger <user>（开机就拉起 user manager）。
// 用户要求 enable 一步到位，所以这里自动执行并复查，不再只打印提示。
//
// 全部外部命令走既有 kfAutostartRunner 注入点，测试里不真跑。

import (
	"fmt"
	"io"
	"os"
	"os/user"
	"runtime"
	"strings"
)

// kfAutostartDegraded 是 kfEnableAutostart() 的静默降级返回值：loginctl
// 不存在（容器 / 无 systemd）时维持现状——不报错、也不打印「✓ 已开机自启」，
// 因为那种环境下无法保证开机启动。用一个不可能与真实文案冲突的哨兵值，
// 避免为了传一个 bool 去改跨平台的函数签名。
const kfAutostartDegraded = "\x00kf-autostart-loginctl-unavailable"

// kfAutostartLoginOnly：XDG 兜底确实注册成功了，只是本环境无 systemd、无法
// 开机免登录启动。与 kfAutostartDegraded（命令失败、静默）分开，避免
// 「注册成功却一个字都不打印」的静默成功。
const kfAutostartLoginOnly = "\x00kf-autostart-login-only"

// kfLingerQuery 返回 (state, available)：state 是 "yes"/"no"；loginctl 缺失、
// 查询失败或输出非预期值时 available=false（调用方据此静默降级）。
func kfLingerQuery() (string, bool) {
	u, err := user.Current()
	if err != nil {
		return "", false
	}
	out, err := kfAutostartRunner("loginctl", "show-user", "--value", "-p", "Linger", u.Username)
	if err != nil {
		return "", false
	}
	state := strings.TrimSpace(out)
	if state != "yes" && state != "no" {
		return "", false
	}
	return state, true
}

// kfLingerUsername 返回当前用户名（文案里给完整 sudo 命令用）。
func kfLingerUsername() string {
	u, err := user.Current()
	if err != nil {
		return "<当前用户>"
	}
	return u.Username
}

// kfEnableLingerIfNeeded 让 enable 真正一步到位：
//   - linger 已 yes → 不重复执行，返回 ""（成功）
//   - linger=no → 执行 loginctl enable-linger，再复查：
//     yes → 返回 ""（成功）
//     no  → 返回「✗ 还差最后一步 + 完整 sudo 命令」文案（CLI 层不打印 ✓）
//   - loginctl 缺失/查询失败 → 返回 kfAutostartDegraded（静默降级）
func kfEnableLingerIfNeeded() string {
	state, available := kfLingerQuery()
	if !available {
		return kfAutostartDegraded
	}
	if state == "yes" {
		return ""
	}
	user := kfLingerUsername()
	if _, err := kfAutostartRunner("loginctl", "enable-linger", user); err != nil {
		// 执行失败：仍以复查为准（可能权限不够，复查会给出真实结论）。
		_ = err
	}
	state, available = kfLingerQuery()
	if !available || state != "yes" {
		return fmt.Sprintf(
			"✗ 还差最后一步：无法确认开机自启已生效（linger 仍为 %s）。请以 root 执行：sudo loginctl enable-linger %s，然后重跑 'xuangene daemon autostart enable'",
			state, user)
	}
	return ""
}

// kfEnableAutostartLinuxLingerStep 是 linux enable 分支的 linger 步骤，
// 单独抽出便于用例直接断言返回值（CLI 层据此决定打 ✓ / ✗ / 静默）。
func kfEnableAutostartLinuxLingerStep() string {
	return kfEnableLingerIfNeeded()
}

// kfAutostartStatusLinux 让 status 说真话：enabled 只认 default.target.wants
// 符号链接（systemctl --user enable 的产物），不再是「unit 文件存在即 enabled」。
// detail 保持单行 location；linger 提示由 kfPrintAutostartNote 在两处 CLI
// 输出点独占一行打印（共用 helper，不塞进括号）。
func kfAutostartStatusLinux(home string) (bool, string) {
	// detail 保持单行（只放 location）；linger 提示由
	// kfPrintAutostartNote 在 CLI 层独占一行打印，避免尾括号跨行难看。
	if kfSystemdUnitLinkedIn(home) {
		return true, "systemd user unit at " + kfSystemdUnitPathIn(home)
	}
	if _, err := os.Stat(kfXdgAutostartPathIn(home)); err == nil {
		return true, "XDG autostart entry at " + kfXdgAutostartPathIn(home)
	}
	// unit 文件存在但没 wants 链接（disable 后 / 从未 enable 成功）→ 不算 enabled。
	if _, err := os.Stat(kfSystemdUnitPathIn(home)); err == nil {
		return false, "not enabled (unit file present but not linked; rerun 'xuangene daemon autostart enable')"
	}
	return false, "not registered"
}

// kfAutostartStatusNote 供 status 输出追加一行：linger=no 时明确告知「本条
// 仅在登录后启动、重启后不会启动」，避免故障里的「status 谎报 enabled」。
// linger=yes 或 loginctl 不可用（无法断言）时返回空串。
func kfAutostartStatusNote() string {
	state, available := kfLingerQuery()
	if available && state == "no" {
		return "本条仅在登录后启动；无人登录的服务器重启后不会启动。修复：执行 'xuangene daemon autostart enable' 或 'sudo loginctl enable-linger " + kfLingerUsername() + "'"
	}
	return ""
}

// kfAutostartEnableMessage 把 kfEnableAutostart 的返回值翻译成 CLI 输出。
// 两处 status 之外，enable 命令也只调这一个入口，避免分散判断。
func kfAutostartEnableMessage(w string) (line string, isError bool) {
	switch w {
	case kfAutostartDegraded:
		return "", false // loginctl 缺失：静默降级
	case kfAutostartLoginOnly:
		return "✓ 已注册（仅在登录后启动；本环境无 systemd，无法做到开机免登录启动）", false
	case "":
		if runtime.GOOS == "linux" {
			return "✓ 已设置开机自启（重启后无需登录即启动）", false
		}
		return "✓ Daemon will start automatically at login.", false
	default:
		return w, true // 复查仍 no：✗ 文案作为错误，绝不打 ✓
	}
}

// kfPrintAutostartNote 让 linger 提示独占一行，autostart status 与
// daemon status 两处共用。仅在 linux 且自启「已注册」时打印：未注册的机器
// 「本条」不存在，提示会在每次 daemon status 上变成持续噪音。
func kfPrintAutostartNote(w io.Writer, linux, enabled bool) {
	if !linux || !enabled {
		return
	}
	if note := kfAutostartStatusNote(); note != "" {
		fmt.Fprintf(w, "Note: %s\n", note)
	}
}
