//go:build windows

package daemon

import (
	"os/exec"
	"syscall"
	"time"

	"golang.org/x/sys/windows"
)

func isRoot() bool { return false }

func detachSysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: windows.CREATE_NEW_PROCESS_GROUP | windows.DETACHED_PROCESS,
	}
}

func stopProcess(pid int) {
	_ = exec.Command("taskkill", "/PID", itoa(pid), "/T", "/F").Run()
	time.Sleep(500 * time.Millisecond)
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}
