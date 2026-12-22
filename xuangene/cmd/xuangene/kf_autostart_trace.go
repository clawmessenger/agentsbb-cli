package main

// kf (2026-11-13)：自启留痕。Run 键 / LaunchAgent / systemd 拉起的进程没有
// 控制台，被安全软件拦掉或启动即失败时什么痕迹都不留。这里在 --autostart
// 启动路径上写一个极小的状态文件，让 status 能回答「自启到底有没有被执行」。
//
// 硬约束：写失败 / 目录不存在 / home 解析失败 / 旧文件损坏一律静默跳过，
// 绝不影响 daemon start；只在 --autostart 路径写，手动 start 一个字都不写。
// 三平台通用（无 build tag），与 daemon.log 同目录、按 profile 隔离。

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/spf13/cobra"
)

const kfAutostartStateFileName = "autostart-state.json"

// kfAutostartState 是写进文件的最小集：attempts 累加，用于区分
// 「第一次就没起来」和「每次重启都试了但都失败」。
type kfAutostartState struct {
	LastAutostartAt string `json:"last_autostart_at"`
	Pid             int    `json:"pid"`
	Attempts        int    `json:"attempts"`
}

func kfAutostartStatePathAt(dir string) string {
	return filepath.Join(dir, kfAutostartStateFileName)
}

// kfAutostartStatePathForProfile 复用 daemonDirForProfile 的路径逻辑
// （空 profile → ~/.xuangene/，命名 profile → ~/.xuangene/profiles/<name>/）。
func kfAutostartStatePathForProfile(profile string) string {
	return kfAutostartStatePathAt(daemonDirForProfile(profile))
}

// kfReadAutostartStateAt 读不到 / 损坏 / 字段非法 → ok=false（当作从没自启过）。
func kfReadAutostartStateAt(dir string) (kfAutostartState, bool) {
	if dir == "" { // home 解析失败 → 当作从没自启过，不读 cwd
		return kfAutostartState{}, false
	}
	raw, err := os.ReadFile(kfAutostartStatePathAt(dir))
	if err != nil {
		return kfAutostartState{}, false
	}
	var st kfAutostartState
	if err := json.Unmarshal(raw, &st); err != nil || st.LastAutostartAt == "" || st.Attempts < 1 {
		return kfAutostartState{}, false
	}
	return st, true
}

func kfReadAutostartState(profile string) (kfAutostartState, bool) {
	return kfReadAutostartStateAt(daemonDirForProfile(profile))
}

// kfRecordAutostartAt 读旧记录 → attempts+1 → 直接覆盖写。任何失败都只返回
// error 给调用方忽略，不 panic、不创建目录（目录不存在就静默跳过）。
func kfRecordAutostartAt(dir string, pid int) error {
	if dir == "" {
		return os.ErrInvalid
	}
	attempts := 1
	if old, ok := kfReadAutostartStateAt(dir); ok {
		attempts = old.Attempts + 1
	}
	st := kfAutostartState{
		LastAutostartAt: time.Now().Format(time.RFC3339), // 本地时区
		Pid:             pid,
		Attempts:        attempts,
	}
	raw, err := json.Marshal(st)
	if err != nil {
		return err
	}
	return os.WriteFile(kfAutostartStatePathAt(dir), raw, 0o644)
}

// kfMaybeRecordAutostart 只在 --autostart 路径写；手动 daemon start 传进来的
// flag 为 false，直接返回。dir 由调用点传入（测试可注入 t.TempDir()）。
func kfMaybeRecordAutostart(cmd *cobra.Command, dir string) {
	autostart, _ := cmd.Flags().GetBool("autostart")
	if !autostart || dir == "" { // home 解析失败 → 静默跳过，绝不写到 cwd
		return
	}
	_ = kfRecordAutostartAt(dir, os.Getpid()) // 写失败静默跳过，不影响启动
}

// kfPrintAutostartTrace 是 status 展示的共用 helper：autostart status 与
// daemon status 两处都调它。沿用 enabled 门控——未注册时「本条」不存在，
// 不打印任何 Last auto-start 行。
func kfPrintAutostartTrace(w io.Writer, enabled bool, dir string) {
	if !enabled {
		return
	}
	st, ok := kfReadAutostartStateAt(dir)
	if !ok {
		fmt.Fprintf(w, "Last auto-start: never (⚠️ 注册后从未自动启动过；可能被安全软件/启动项管理拦截)\n")
		return
	}
	t, err := time.Parse(time.RFC3339, st.LastAutostartAt)
	display := st.LastAutostartAt // 时间格式异常时原样展示，不报错
	if err == nil {
		display = t.Format("2006-01-02 15:04:05")
	}
	fmt.Fprintf(w, "Last auto-start: %s (pid %d, attempts %d)\n", display, st.Pid, st.Attempts)
}
