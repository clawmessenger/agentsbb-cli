//go:build !windows

package rchub

import (
	"errors"
	"syscall"
)

type unixProcessTree struct {
	pid int
}

func NewProcessTree(pid int) (ProcessTree, error) {
	if pid <= 0 {
		return nil, errors.New("rchub: invalid pid")
	}
	return &unixProcessTree{pid: pid}, nil
}

func (t *unixProcessTree) Kill() error {
	if t.pid <= 0 {
		return nil
	}
	// The child was started with Setpgid, so its process group id equals pid
	// and covers all descendants.
	_ = syscall.Kill(-t.pid, syscall.SIGKILL)
	_ = syscall.Kill(t.pid, syscall.SIGKILL)
	return nil
}

func (t *unixProcessTree) Close() error { return nil }
