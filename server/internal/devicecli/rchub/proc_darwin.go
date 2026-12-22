//go:build darwin

package rchub

import "syscall"

func DetachedProcessAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setpgid: true}
}
