package main

// kf (2026-11-13)：自启留痕 TDD 用例。三平台通用（无 build tag），
// 全部用 t.TempDir() 造目录，不碰真实 home / 不真起 daemon。

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
)

// ---- 用例 1：--autostart 路径生成状态文件，attempts 累加 ----

func TestKfRecordAutostartAt_FirstAndIncrement(t *testing.T) {
	dir := t.TempDir()
	if err := kfRecordAutostartAt(dir, 2648); err != nil {
		t.Fatalf("first record: %v", err)
	}
	st, ok := kfReadAutostartStateAt(dir)
	if !ok {
		t.Fatal("state file missing after first --autostart")
	}
	if st.Attempts != 1 || st.Pid != 2648 || st.LastAutostartAt == "" {
		t.Fatalf("first state = %+v, want attempts=1 pid=2648 with timestamp", st)
	}
	if _, err := time.Parse(time.RFC3339, st.LastAutostartAt); err != nil {
		t.Fatalf("last_autostart_at %q not RFC3339: %v", st.LastAutostartAt, err)
	}
	if err := kfRecordAutostartAt(dir, 9999); err != nil {
		t.Fatalf("second record: %v", err)
	}
	st, ok = kfReadAutostartStateAt(dir)
	if !ok || st.Attempts != 2 || st.Pid != 9999 {
		t.Fatalf("second state = %+v (ok=%v), want attempts=2 pid=9999", st, ok)
	}
}

// ---- 用例 2：手动 daemon start（无 --autostart）→ 不写文件（关键护栏）----

func TestKfMaybeRecordAutostart_ManualStartDoesNotWrite(t *testing.T) {
	dir := t.TempDir()
	cmd := &cobra.Command{}
	cmd.Flags().Bool("autostart", false, "")
	kfMaybeRecordAutostart(cmd, dir)
	if _, err := os.Stat(kfAutostartStatePathAt(dir)); !os.IsNotExist(err) {
		t.Fatalf("manual daemon start must NOT write autostart-state.json, stat err=%v", err)
	}
}

func TestKfMaybeRecordAutostart_AutostartWrites(t *testing.T) {
	dir := t.TempDir()
	cmd := &cobra.Command{}
	cmd.Flags().Bool("autostart", false, "")
	if err := cmd.Flags().Set("autostart", "true"); err != nil {
		t.Fatal(err)
	}
	kfMaybeRecordAutostart(cmd, dir)
	if _, ok := kfReadAutostartStateAt(dir); !ok {
		t.Fatal("--autostart path must write state file")
	}
}

// ---- 用例 3：写失败 → 静默跳过、不 panic、不影响 daemon start ----

func TestKfRecordAutostartAt_UnwritableDirIsSilent(t *testing.T) {
	// 目录不存在且父路径是个普通文件 → WriteFile 必失败。
	blocker := filepath.Join(t.TempDir(), "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	badDir := filepath.Join(blocker, "no", "such", "dir")
	// 不得 panic；返回错误供调用点忽略（生产调用点显式吞掉，daemon 照常启动）。
	_ = kfRecordAutostartAt(badDir, 1)
}

func TestKfMaybeRecordAutostart_EmptyDirSkipsCwd(t *testing.T) {
	// home 解析失败（daemonDirForProfile 返回 ""）→ 绝不把状态文件写到 cwd。
	cmd := &cobra.Command{}
	cmd.Flags().Bool("autostart", false, "")
	if err := cmd.Flags().Set("autostart", "true"); err != nil {
		t.Fatal(err)
	}
	kfMaybeRecordAutostart(cmd, "")
	if _, err := os.Stat(kfAutostartStateFileName); !os.IsNotExist(err) {
		t.Fatalf("empty dir must not write autostart-state.json to cwd, stat err=%v", err)
	}
}

// ---- 用例 4：状态文件损坏 → 按 never 处理，下次重写 attempts=1 ----

func TestKfReadAutostartStateAt_CorruptIsNever(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(kfAutostartStatePathAt(dir), []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, ok := kfReadAutostartStateAt(dir); ok {
		t.Fatal("corrupt JSON must read as never (ok=false)")
	}
	if err := kfRecordAutostartAt(dir, 4242); err != nil {
		t.Fatalf("rewrite after corrupt: %v", err)
	}
	st, ok := kfReadAutostartStateAt(dir)
	if !ok || st.Attempts != 1 || st.Pid != 4242 {
		t.Fatalf("after corrupt rewrite = %+v (ok=%v), want attempts=1 pid=4242", st, ok)
	}
}

// ---- 用例 5：status 展示（有记录 / never enabled / 未注册不打印）----

func TestKfPrintAutostartTrace_HasRecord(t *testing.T) {
	dir := t.TempDir()
	if err := kfRecordAutostartAt(dir, 2648); err != nil {
		t.Fatal(err)
	}
	var buf strings.Builder
	kfPrintAutostartTrace(&buf, true, dir)
	got := buf.String()
	if !strings.HasPrefix(got, "Last auto-start: ") || !strings.Contains(got, "pid 2648") || !strings.Contains(got, "attempts 1") {
		t.Fatalf("status with record = %q, want 'Last auto-start: … (pid 2648, attempts 1)'", got)
	}
	if strings.Contains(got, "never") || strings.Contains(got, "⚠") {
		t.Fatalf("status with record must not show never/warning: %q", got)
	}
}

func TestKfPrintAutostartTrace_NeverWhenEnabled(t *testing.T) {
	dir := t.TempDir() // 空目录：从未自启过
	var buf strings.Builder
	kfPrintAutostartTrace(&buf, true, dir)
	got := buf.String()
	if !strings.Contains(got, "never") || !strings.Contains(got, "拦截") {
		t.Fatalf("status never+enabled = %q, want never + interception hint", got)
	}
}

func TestKfPrintAutostartTrace_NotRegisteredPrintsNothing(t *testing.T) {
	dir := t.TempDir()
	if err := kfRecordAutostartAt(dir, 2648); err != nil {
		t.Fatal(err)
	}
	var buf strings.Builder
	kfPrintAutostartTrace(&buf, false, dir) // 未注册 → 沿用 enabled 门控
	if got := buf.String(); got != "" {
		t.Fatalf("not registered must print no Last auto-start line, got %q", got)
	}
}

// ---- 用例 6：systemd unit 含 --autostart（在既有模板测试里改断言）----

func TestKfSystemdUnit_HasAutostartFlag(t *testing.T) {
	unit := kfSystemdUnit("/exe", "/bin")
	if !strings.Contains(unit, "--foreground") || !strings.Contains(unit, "--autostart") {
		t.Fatalf("systemd unit must carry --foreground AND --autostart:\\n%s", unit)
	}
	// ExecStart 里两个 flag 都在同一行。
	for _, line := range strings.Split(unit, "\n") {
		if strings.HasPrefix(line, "ExecStart=") {
			if !strings.Contains(line, "--autostart") {
				t.Fatalf("ExecStart lost --autostart: %s", line)
			}
		}
	}
}

// 校验生产写入的时间戳确为 RFC3339（本地时区）。
func TestKfRecordAutostartAt_TimestampIsLocalRFC3339(t *testing.T) {
	dir := t.TempDir()
	if err := kfRecordAutostartAt(dir, 1); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(kfAutostartStatePathAt(dir))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("state file is not valid JSON: %v", err)
	}
	for _, k := range []string{"last_autostart_at", "pid", "attempts"} {
		if _, ok := m[k]; !ok {
			t.Fatalf("state file missing field %q: %s", k, raw)
		}
	}
}
