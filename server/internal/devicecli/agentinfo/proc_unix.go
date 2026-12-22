//go:build !windows

package agentinfo

import "syscall"

func hiddenProcAttr() *syscall.SysProcAttr { return nil }
