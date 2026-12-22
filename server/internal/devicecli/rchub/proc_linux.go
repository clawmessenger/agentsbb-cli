//go:build linux

package rchub

import "syscall"

// DetachedProcessAttr puts the child in its own process group and asks the
// kernel to SIGKILL it when the spawning thread dies. On Linux callers must
// keep the spawning goroutine pinned with runtime.LockOSThread() for the
// lifetime of the child (the signal is delivered on creating-thread death).
func DetachedProcessAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
}
