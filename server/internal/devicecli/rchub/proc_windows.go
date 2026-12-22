//go:build windows

package rchub

import (
	"errors"
	"fmt"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// DetachedProcessAttr starts the child without a console window in its own
// process group.
func DetachedProcessAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: windows.CREATE_NEW_PROCESS_GROUP | windows.CREATE_NO_WINDOW,
	}
}

type winProcessTree struct {
	job windows.Handle
	pid int
}

// NewProcessTree assigns the process to a Job Object with KILL_ON_JOB_CLOSE so
// the whole tree dies when the hub exits or closes the job.
func NewProcessTree(pid int) (ProcessTree, error) {
	if pid <= 0 {
		return nil, errors.New("rchub: invalid pid")
	}
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil, err
	}
	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
		_ = windows.CloseHandle(job)
		return nil, err
	}
	h, err := windows.OpenProcess(
		windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE|windows.PROCESS_QUERY_LIMITED_INFORMATION,
		false, uint32(pid))
	if err != nil {
		_ = windows.CloseHandle(job)
		return nil, fmt.Errorf("rchub: open bridge pid %d for job: %w", pid, err)
	}
	defer func() { _ = windows.CloseHandle(h) }()
	if err := windows.AssignProcessToJobObject(job, h); err != nil {
		_ = windows.CloseHandle(job)
		return nil, fmt.Errorf("rchub: assign bridge pid %d to job: %w", pid, err)
	}
	return &winProcessTree{job: job, pid: pid}, nil
}

func (t *winProcessTree) Kill() error {
	if t.job == 0 {
		return nil
	}
	_ = windows.TerminateJobObject(t.job, 1)
	return nil
}

func (t *winProcessTree) Close() error {
	if t.job == 0 {
		return nil
	}
	err := windows.CloseHandle(t.job)
	t.job = 0
	return err
}
