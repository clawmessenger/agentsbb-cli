//go:build !windows

package modelcatalog

import "syscall"

func hiddenProcAttr() *syscall.SysProcAttr { return nil }
