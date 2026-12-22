package main

// kf (2026-11-13)：Windows 开机自启被 cobra mousetrap 拦截的修复用例。
// 三平台通用（无 build tag），只断言包级变量 MousetrapHelpText 的赋值行为。

import (
	"testing"

	"github.com/spf13/cobra"
)

func TestKfDisableMousetrap_WithArgs(t *testing.T) {
	orig := cobra.MousetrapHelpText
	defer func() { cobra.MousetrapHelpText = orig }()
	cobra.MousetrapHelpText = "This is a command line tool.\n"

	kfDisableMousetrapWhenInvokedWithArgs([]string{
		"xuangene.exe", "daemon", "start", "--foreground", "--autostart",
	})
	if cobra.MousetrapHelpText != "" {
		t.Fatalf("with args, mousetrap must be disabled, got %q", cobra.MousetrapHelpText)
	}
}

func TestKfDisableMousetrap_NoArgsKeepsText(t *testing.T) {
	orig := cobra.MousetrapHelpText
	defer func() { cobra.MousetrapHelpText = orig }()
	const want = "This is a command line tool.\n"
	cobra.MousetrapHelpText = want

	kfDisableMousetrapWhenInvokedWithArgs([]string{"xuangene.exe"})
	if cobra.MousetrapHelpText != want {
		t.Fatalf("no-args double-click must KEEP the friendly splash, got %q, want %q", cobra.MousetrapHelpText, want)
	}
}
