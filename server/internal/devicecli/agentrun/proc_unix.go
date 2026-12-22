//go:build !windows

package agentrun

import (
	"os"
	"os/exec"
	"syscall"
	"time"
)

func hiddenWindowAttr() *syscall.SysProcAttr { return nil }

func killProcessTree(cmd *exec.Cmd) {
	if cmd.Process == nil {
		return
	}
	_ = cmd.Process.Signal(os.Interrupt)
	go func() {
		time.Sleep(300 * time.Millisecond)
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
		}
	}()
}
