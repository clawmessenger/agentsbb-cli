package daemon

import (
	"net"
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

func freeTCPPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen free port: %v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port
}

func TestAcquireSupervisorLockIsSingletonAndReleases(t *testing.T) {
	dir := t.TempDir()
	paths := Paths{
		StateDir:  filepath.Join(dir, ".agentsbb"),
		LogDir:    filepath.Join(dir, ".agentsbb", "logs"),
		PidFile:   filepath.Join(dir, ".agentsbb", "supervisor.pid"),
		StateFile: filepath.Join(dir, ".agentsbb", "supervisor.json"),
		LockFile:  filepath.Join(dir, ".agentsbb", "supervisor.lock"),
	}
	port := freeTCPPort(t)
	lock, err := AcquireSupervisorLock(paths, port)
	if err != nil {
		t.Fatalf("first acquire: %v", err)
	}
	if got := ReadPID(paths.LockFile); got != os.Getpid() {
		t.Fatalf("lock owner = %d, want %d", got, os.Getpid())
	}
	data, err := os.ReadFile(paths.LockFile)
	if err != nil || string(data) != strconv.Itoa(os.Getpid())+"\n" {
		t.Fatalf("lock file = %q, %v", string(data), err)
	}
	if second, err := AcquireSupervisorLock(paths, port); err == nil {
		second.Release()
		t.Fatal("second acquire unexpectedly succeeded")
	}
	lock.Release()
	if _, err := os.Stat(paths.LockFile); !os.IsNotExist(err) {
		t.Fatalf("lock file still exists after release: %v", err)
	}
	again, err := AcquireSupervisorLock(paths, port)
	if err != nil {
		t.Fatalf("re-acquire after release: %v", err)
	}
	again.Release()
}
