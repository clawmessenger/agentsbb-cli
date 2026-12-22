//go:build !windows

package agentrun

import (
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
)

func startSuperWagieDetached(exe string) error {
	quoted := strings.ReplaceAll(exe, `"`, `\"`)
	cmd := exec.Command("sh", "-c", "\""+quoted+"\" >/dev/null 2>&1 &")
	cmd.Dir = filepath.Dir(exe)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}
