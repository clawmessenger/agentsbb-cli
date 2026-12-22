//go:build !windows

package supervisor

import "syscall"

func hiddenWindowAttr() *syscall.SysProcAttr { return nil }

func relaunchSysProcAttr() *syscall.SysProcAttr { return &syscall.SysProcAttr{Setsid: true} }
