package main

import (
	"strings"
	"testing"
)

func TestKfLaunchAgentPlist(t *testing.T) {
	plist := kfLaunchAgentPlist("/path with space/xuangene")
	for _, want := range []string{"Label", "com.xuangene.daemon", "RunAtLoad", "/path with space/xuangene", "daemon", "start", "--autostart"} {
		if !strings.Contains(plist, want) {
			t.Fatalf("plist missing %q:\n%s", want, plist)
		}
	}
	if strings.Contains(plist, "KeepAlive") {
		t.Fatal("plist must not use KeepAlive")
	}
}

func TestKfSystemdUnit(t *testing.T) {
	// 旧断言曾要求「路径含空格不加引号」——那是错误行为（systemd 装到带空格
	// 路径会直接起不来）。改为对齐上游转义 + 前台 daemon + PATH 快照。
	unit := kfSystemdUnit("/path with space/xuangene", "/usr/bin:/bin")
	for _, want := range []string{
		`ExecStart="/path with space/xuangene" daemon start --foreground`,
		"Restart=on-failure", "RestartSec=10", "xuangene-daemon.service",
		`Environment="PATH=/usr/bin:/bin"`,
	} {
		if !strings.Contains(unit, want) {
			t.Fatalf("unit missing %q:\n%s", want, unit)
		}
	}
	// 新版是「daemon start --foreground --autostart」；这里禁止的是旧的
	// 后台启动器写法（--autostart 紧跟 daemon start、没有 --foreground）。
	if strings.Contains(unit, "daemon start --autostart") {
		t.Fatalf("unit must not use the background launcher:\n%s", unit)
	}
}
