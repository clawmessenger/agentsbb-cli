//go:build !windows

package daemon

import (
	"os"
	"syscall"
	"time"
)

func isRoot() bool { return os.Geteuid() == 0 }

func detachSysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setsid: true}
}

func stopProcess(pid int) {
	_ = syscall.Kill(pid, syscall.SIGTERM)
	for i := 0; i < 30; i++ {
		time.Sleep(500 * time.Millisecond)
		if !ProcessAlive(pid) {
			return
		}
	}
	_ = syscall.Kill(pid, syscall.SIGKILL)
	time.Sleep(500 * time.Millisecond)
}
