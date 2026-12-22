package daemon

import (
	"fmt"
	"net"
	"os"
)

// SupervisorLockPort is the singleton lease port shared with the legacy CLI.
const SupervisorLockPort = 41307

// SupervisorLock holds the machine-wide supervisor lease. The listener stays
// open for the lifetime of the supervisor; the kernel releases the port if the
// process dies, which catches orphaned supervisors whose pid/state files were
// overwritten.
type SupervisorLock struct {
	listener net.Listener
	paths    Paths
	pid      int
}

func AcquireSupervisorLock(paths Paths, port int) (*SupervisorLock, error) {
	if port <= 0 {
		port = SupervisorLockPort
	}
	if err := os.MkdirAll(paths.StateDir, 0o755); err != nil {
		return nil, err
	}
	listener, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return nil, err
	}
	pid := os.Getpid()
	if err := os.WriteFile(paths.LockFile, []byte(fmt.Sprintf("%d\n", pid)), 0o600); err != nil {
		_ = listener.Close()
		return nil, err
	}
	return &SupervisorLock{listener: listener, paths: paths, pid: pid}, nil
}

func (l *SupervisorLock) Release() {
	if l == nil {
		return
	}
	if l.listener != nil {
		_ = l.listener.Close()
		l.listener = nil
	}
	ClearLock(l.paths, l.pid)
}
