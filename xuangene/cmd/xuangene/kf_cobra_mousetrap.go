package main

import "github.com/spf13/cobra"

// kf (2026-11-13)：Windows 上 cobra 的 mousetrap 会在「父进程是 explorer.exe」时
// 打印 "This is a command line tool..." 并 os.Exit(1)，且发生在 ExecuteC 内部、
// 我们任何业务代码之前。开机自启（HKCU Run 键）和桌面快捷方式都由 explorer 拉起，
// 所以 Windows 的开机自启从来没能启动 daemon。
//
// 有参数时关闭 mousetrap：真实命令必须能跑；双击不带参数的 exe 仍保留原有友好提示
// （那是它唯一有价值的场景）。非 Windows 上 cobra 的 preExecHookFn 恒为 nil，
// 这个变量根本没人读，赋值无副作用。
func kfDisableMousetrapWhenInvokedWithArgs(args []string) {
	if len(args) > 1 {
		cobra.MousetrapHelpText = ""
	}
}
