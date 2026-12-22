package main

// D-2026-11-13 daemon autostart 真正开机自启：TDD 用例。
// 全部通过既有 kfAutostartRunner 注入点伪造 loginctl / systemctl，
// 不真跑系统命令、不碰真实 home。

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// ---- 用例 7：转义 + 前台 unit + PATH 快照（改掉旧「不加引号」错误断言） ----

func TestKfSystemdUnit_ForegroundPathEnvAndEscaping(t *testing.T) {
	unit := kfSystemdUnit("/path with space/xuangene", "/usr/local/bin:/usr/bin")
	wants := []string{
		`ExecStart="/path with space/xuangene" daemon start --foreground`,
		`Environment="PATH=/usr/local/bin:/usr/bin"`,
		"Restart=on-failure",
		"RestartSec=10",
		"StartLimitIntervalSec=120",
		"StartLimitBurst=5",
		"WantedBy=default.target",
	}
	for _, want := range wants {
		if !strings.Contains(unit, want) {
			t.Errorf("unit missing %q:\n%s", want, unit)
		}
	}
	// P2：systemd unit 现在也要带 --autostart（自启留痕），与另三个模板一致。
	if !strings.Contains(unit, "--foreground") || !strings.Contains(unit, "--autostart") {
		t.Errorf("unit must use --foreground AND --autostart:\n%s", unit)
	}
}

func TestKfSystemdExecArg(t *testing.T) {
	cases := []struct{ in, want string }{
		{"plain", "plain"},
		{"/a b/x", `"/a b/x"`},
		{"100%", "100%%"},
		{"", `""`},
		{`a"b`, `"a\"b"`},
	}
	for _, c := range cases {
		if got := kfSystemdExecArg(c.in); got != c.want {
			t.Errorf("kfSystemdExecArg(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// ---- 用例 1：旧 unit 重写（升级后重跑 enable 就能修好） ----

func TestKfEnableAutostartSystemdAt_RewritesStaleUnit(t *testing.T) {
	home := t.TempDir()
	unitPath := filepath.Join(home, ".config", "systemd", "user", "xuangene-daemon.service")
	stale := kfAutostartManagedComment + "\n[Unit]\nDescription=Xuangene CLI daemon\n\n[Service]\nType=simple\nExecStart=/old/xuangene daemon start --autostart\nRestart=on-failure\n\n[Install]\nWantedBy=default.target\n"
	writeTestFile(t, unitPath, stale)

	var calls []string
	withFakeAutostartRunner(t, &calls, func([]string) (string, error) { return "", nil })

	warn, changed := kfEnableAutostartSystemdAt(home, "/exe", "/usr/bin:/bin")
	if warn != "" || !changed {
		t.Fatalf("enable over stale unit = (%q, %v), want rewritten", warn, changed)
	}
	got := readTestFile(t, unitPath)
	// 旧 unit 用「daemon start --autostart」后台启动器；新版是
	// 「daemon start --foreground --autostart」——两个 flag 都在，但旧连续子串消失。
	if strings.Contains(got, "daemon start --autostart") || !strings.Contains(got, "daemon start --foreground") {
		t.Fatalf("stale unit was NOT rewritten to foreground:\n%s", got)
	}
	if !strings.Contains(got, `Environment="PATH=/usr/bin:/bin"`) {
		t.Fatalf("rewritten unit lost PATH snapshot:\n%s", got)
	}
}

// ---- 用例 2/3/4：linger 自动开启 + 复查 ----

func TestKfEnableLingerIfNeeded_WhenNo(t *testing.T) {
	// 首次查询 no → 执行 enable-linger → 复查 yes → 成功（空串）
	var calls []string
	withFakeAutostartRunner(t, &calls, func(args []string) (string, error) {
		joined := strings.Join(args, " ")
		if strings.Contains(joined, "show-user") {
			if len(calls) <= 2 { // 第一次查询
				return "no\n", nil
			}
			return "yes\n", nil
		}
		return "", nil
	})
	got := kfEnableLingerIfNeeded()
	if got != "" {
		t.Fatalf("linger no→enable→yes should succeed, got %q", got)
	}
	joined := strings.Join(calls, "; ")
	if !strings.Contains(joined, "enable-linger") {
		t.Fatalf("enable-linger was not called: %s", joined)
	}
}

func TestKfEnableLingerIfNeeded_RecheckStillNo(t *testing.T) {
	// 复查仍 no → 返回 ✗ 文案 + 完整命令（含 sudo + 用户名），不含 ✓
	withFakeAutostartRunner(t, nil, func(args []string) (string, error) {
		if strings.Contains(strings.Join(args, " "), "show-user") {
			return "no\n", nil
		}
		return "", nil
	})
	got := kfEnableLingerIfNeeded()
	if !strings.Contains(got, "✗") || strings.Contains(got, "✓") {
		t.Fatalf("recheck=no must yield ✗ without ✓, got %q", got)
	}
	if !strings.Contains(got, "sudo") || !strings.Contains(got, "loginctl enable-linger") {
		t.Fatalf("✗ message must include full sudo command, got %q", got)
	}
}

func TestKfEnableLingerIfNeeded_AlreadyYesIsIdempotent(t *testing.T) {
	var calls []string
	withFakeAutostartRunner(t, &calls, func(args []string) (string, error) {
		if strings.Contains(strings.Join(args, " "), "show-user") {
			return "yes\n", nil
		}
		return "", nil
	})
	if got := kfEnableLingerIfNeeded(); got != "" {
		t.Fatalf("linger already yes should succeed, got %q", got)
	}
	for _, c := range calls {
		if strings.Contains(c, "enable-linger") {
			t.Fatalf("linger=yes must NOT call enable-linger: %v", calls)
		}
	}
}

func TestKfEnableLingerIfNeeded_LoginctlMissingDegrades(t *testing.T) {
	// loginctl 不存在 → 静默降级（degraded 标记），不报错、不输出 ✓
	withFakeAutostartRunner(t, nil, func(args []string) (string, error) {
		return "", &exitErrStub{}
	})
	if got := kfEnableLingerIfNeeded(); got != kfAutostartDegraded {
		t.Fatalf("loginctl missing should degrade silently, got %q", got)
	}
}

// ---- 用例 5/6：status 说真话 ----

func TestKfSystemdUnitLinkedIn_RequiresWantsSymlink(t *testing.T) {
	home := t.TempDir()
	unitPath := kfSystemdUnitPathIn(home)
	writeTestFile(t, unitPath, kfSystemdUnit("/exe", "/bin"))
	if kfSystemdUnitLinkedIn(home) {
		t.Fatal("unit file alone must NOT count as enabled")
	}
	// Windows 上 os.Symlink 需要管理员权限，用一个普通文件作为 wants 项的
	// 替身（Linux 上 systemctl enable 放的是 symlink，判定口径都是「wants 项存在」）。
	wantsDir := filepath.Join(home, ".config", "systemd", "user", "default.target.wants")
	if err := os.MkdirAll(wantsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wantsDir, "xuangene-daemon.service"), []byte(unitPath), 0o644); err != nil {
		t.Fatal(err)
	}
	if !kfSystemdUnitLinkedIn(home) {
		t.Fatal("wants entry must count as enabled")
	}
}

func TestKfAutostartStatusLinux_UnitWithoutWantsLinkIsNotEnabled(t *testing.T) {
	home := t.TempDir()
	writeTestFile(t, kfSystemdUnitPathIn(home), kfSystemdUnit("/exe", "/bin"))
	enabled, _ := kfAutostartStatusLinux(home)
	if enabled {
		t.Fatal("unit file present but no wants link must report NOT enabled")
	}
}

func TestKfAutostartStatusNote_LingerNo(t *testing.T) {
	withFakeAutostartRunner(t, nil, func(args []string) (string, error) {
		if strings.Contains(strings.Join(args, " "), "show-user") {
			return "no\n", nil
		}
		return "", nil
	})
	note := kfAutostartStatusNote()
	if !strings.Contains(note, "重启后不会启动") || !strings.Contains(note, "xuangene daemon autostart enable") {
		t.Fatalf("linger=no must warn about no boot start, got %q", note)
	}
}

func TestKfAutostartStatusNote_LingerYes(t *testing.T) {
	withFakeAutostartRunner(t, nil, func(args []string) (string, error) {
		if strings.Contains(strings.Join(args, " "), "show-user") {
			return "yes\n", nil
		}
		return "", nil
	})
	if note := kfAutostartStatusNote(); note != "" {
		t.Fatalf("linger=yes must not warn, got %q", note)
	}
}

// ---- 用例：enable 的 linux 分支把 linger 结果透传给 CLI ----

func TestKfEnableAutostartLinux_PropagatesLingerFailure(t *testing.T) {
	// 直接测纯函数：复查 no → 返回 ✗ 文案（CLI 层据此不打 ✓）
	withFakeAutostartRunner(t, nil, func(args []string) (string, error) {
		if strings.Contains(strings.Join(args, " "), "show-user") {
			return "no\n", nil
		}
		return "", nil
	})
	got := kfEnableAutostartLinuxLingerStep()
	if !strings.Contains(got, "✗") || strings.Contains(got, "✓") {
		t.Fatalf("linux enable must surface ✗ on linger failure, got %q", got)
	}
}

// ---- 跟进 commit 必补 1：XDG 登录-only 诚实输出 vs loginctl 缺失静默 ----

func TestKfAutostartEnableMessage_XDGLoginOnlyHasOutput(t *testing.T) {
	line, isError := kfAutostartEnableMessage(kfAutostartLoginOnly)
	if isError {
		t.Fatal("login-only must not be an error")
	}
	if line == "" {
		t.Fatal("XDG login-only path must print something honest (not silent success)")
	}
	if !strings.Contains(line, "✓") || !strings.Contains(line, "仅在登录后启动") {
		t.Fatalf("login-only message must state it only starts after login, got %q", line)
	}
}

func TestKfAutostartEnableMessage_LoginctlMissingIsSilent(t *testing.T) {
	line, isError := kfAutostartEnableMessage(kfAutostartDegraded)
	if isError || line != "" {
		t.Fatalf("loginctl missing must degrade silently, got (%q, %v)", line, isError)
	}
}

func TestKfAutostartEnableMessage_RecheckNoIsError(t *testing.T) {
	line, isError := kfAutostartEnableMessage("✗ 还差最后一步：sudo loginctl enable-linger root")
	if !isError || !strings.Contains(line, "✗") || strings.Contains(line, "✓") {
		t.Fatalf("recheck=no must be an error without ✓, got (%q, %v)", line, isError)
	}
}

// ---- 跟进 commit 必补 2：note 独占一行、detail 保持单行 ----

func TestKfAutostartStatusLinux_DetailStaysSingleLine(t *testing.T) {
	home := t.TempDir()
	writeTestFile(t, kfSystemdUnitPathIn(home), kfSystemdUnit("/exe", "/bin"))
	wantsDir := filepath.Join(home, ".config", "systemd", "user", "default.target.wants")
	if err := os.MkdirAll(wantsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wantsDir, "xuangene-daemon.service"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	withFakeAutostartRunner(t, nil, func(args []string) (string, error) {
		if strings.Contains(strings.Join(args, " "), "show-user") {
			return "no\n", nil
		}
		return "", nil
	})
	_, detail := kfAutostartStatusLinux(home)
	if strings.Contains(detail, "\n") {
		t.Fatalf("status detail must stay single-line (note is printed separately): %q", detail)
	}
	if !strings.Contains(detail, "systemd user unit at") {
		t.Fatalf("status detail lost the location: %q", detail)
	}
}

func TestKfPrintAutostartNote_OwnLine(t *testing.T) {
	withFakeAutostartRunner(t, nil, func(args []string) (string, error) {
		if strings.Contains(strings.Join(args, " "), "show-user") {
			return "no\n", nil
		}
		return "", nil
	})
	var buf strings.Builder
	kfPrintAutostartNote(&buf, true, true) // 已注册 + linger=no → 打印
	got := buf.String()
	if !strings.HasPrefix(got, "Note: ") || !strings.HasSuffix(got, "\n") {
		t.Fatalf("note must be its own 'Note: …' line, got %q", got)
	}
	if strings.Count(got, "\n") != 1 {
		t.Fatalf("note must be exactly one line, got %q", got)
	}
	if !strings.Contains(got, "重启后不会启动") {
		t.Fatalf("note text lost the warning, got %q", got)
	}
}

func TestKfPrintAutostartNote_NotRegisteredNoOutput(t *testing.T) {
	// 从没 enable 过的 Linux 机器（linger=no 是默认）：「本条」不存在，
	// 不能每次 daemon status 都提示「本条仅在登录后启动」。
	var calls []string
	withFakeAutostartRunner(t, &calls, func(args []string) (string, error) {
		if strings.Contains(strings.Join(args, " "), "show-user") {
			return "no\n", nil
		}
		return "", nil
	})
	var buf strings.Builder
	kfPrintAutostartNote(&buf, true, false) // 未注册 + linger=no → 不打印
	if got := buf.String(); got != "" {
		t.Fatalf("not registered must print no Note, got %q", got)
	}
	if len(calls) != 0 {
		t.Fatalf("not registered must not even query loginctl, got %v", calls)
	}
}
