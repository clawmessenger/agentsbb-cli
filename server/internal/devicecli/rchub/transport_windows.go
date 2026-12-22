//go:build windows

package rchub

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"time"

	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"
)

// DefaultHubRootDir returns %LOCALAPPDATA%\agentsbb\rc-hub.
func DefaultHubRootDir() string {
	if local := strings.TrimSpace(os.Getenv("LOCALAPPDATA")); local != "" {
		return filepath.Join(local, "agentsbb", "rc-hub")
	}
	if dir, err := os.UserCacheDir(); err == nil && dir != "" {
		return filepath.Join(dir, "agentsbb", "rc-hub")
	}
	return filepath.Join(os.TempDir(), "agentsbb", "rc-hub")
}

func currentUserSID() (*windows.SID, string, error) {
	tok := windows.GetCurrentProcessToken()
	tu, err := tok.GetTokenUser()
	if err != nil {
		return nil, "", err
	}
	sidStr := tu.User.Sid.String()
	sid, err := windows.StringToSid(sidStr)
	if err != nil {
		return nil, "", err
	}
	return sid, sidStr, nil
}

func applyUserOnlyDACL(path string, inherit bool) error {
	sid, _, err := currentUserSID()
	if err != nil {
		return err
	}
	var pinner runtime.Pinner
	pinner.Pin(sid)
	defer pinner.Unpin()
	inheritance := uint32(windows.NO_INHERITANCE)
	if inherit {
		inheritance = windows.SUB_CONTAINERS_AND_OBJECTS_INHERIT
	}
	entry := windows.EXPLICIT_ACCESS{
		AccessPermissions: windows.GENERIC_ALL,
		AccessMode:        windows.GRANT_ACCESS,
		Inheritance:       inheritance,
		Trustee: windows.TRUSTEE{
			TrusteeForm:  windows.TRUSTEE_IS_SID,
			TrusteeType:  windows.TRUSTEE_IS_USER,
			TrusteeValue: windows.TrusteeValueFromSID(sid),
		},
	}
	acl, err := windows.ACLFromEntries([]windows.EXPLICIT_ACCESS{entry}, nil)
	if err != nil {
		return err
	}
	return windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION,
		nil, nil, acl, nil)
}

// PrepareAccountDir creates the directory and sets a current-user-only DACL.
func PrepareAccountDir(dir string) error {
	info, err := os.Lstat(dir)
	switch {
	case err == nil:
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("rchub: refusing symlink directory: %s", dir)
		}
		if !info.IsDir() {
			return fmt.Errorf("rchub: not a directory: %s", dir)
		}
	default:
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
	}
	return hardenPrivateDir(dir)
}

func hardenPrivateDir(path string) error  { return applyUserOnlyDACL(path, true) }
func hardenPrivateFile(path string) error { return applyUserOnlyDACL(path, false) }

// ValidatePrivateDir rejects symlinks and non-directories.
func ValidatePrivateDir(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("rchub: not a private directory: %s", path)
	}
	return nil
}

// ValidatePrivateFile rejects symlinks and non-regular files.
func ValidatePrivateFile(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return fmt.Errorf("rchub: not a private file: %s", path)
	}
	return nil
}

// ResolveEndpoint returns the named pipe for the accountKey.
func ResolveEndpoint(accountDir, accountKey string) (string, error) {
	return `\\.\pipe\agentsbb-rc-hub-` + accountKey, nil
}

type winLock struct {
	handle windows.Handle
}

func (l *winLock) Release() error {
	if l.handle == 0 || l.handle == windows.InvalidHandle {
		return nil
	}
	var ol windows.Overlapped
	_ = windows.UnlockFileEx(l.handle, 0, 1, 0, &ol)
	err := windows.CloseHandle(l.handle)
	l.handle = windows.InvalidHandle
	return err
}

// AcquireHubLock takes a non-blocking exclusive LockFileEx on hub.lock.
func AcquireHubLock(accountDir string) (LockHandle, error) {
	path := filepath.Join(accountDir, HubLockName)
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(p,
		windows.GENERIC_READ|windows.GENERIC_WRITE,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_ALWAYS, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return nil, err
	}
	if err := hardenPrivateFile(path); err != nil {
		_ = windows.CloseHandle(h)
		return nil, err
	}
	var ol windows.Overlapped
	if err := windows.LockFileEx(h, windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &ol); err != nil {
		_ = windows.CloseHandle(h)
		if errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
			return nil, ErrLockHeld
		}
		return nil, err
	}
	return &winLock{handle: h}, nil
}

type pipeHandleConn interface {
	Fd() uintptr
}

// Injectable Windows identity probes; tests replace them to cover failures.
var (
	pipeClientPID = func(h windows.Handle) (uint32, error) {
		var pid uint32
		if err := windows.GetNamedPipeClientProcessId(h, &pid); err != nil {
			return 0, err
		}
		return pid, nil
	}
	processTokenUserSID = func(pid uint32) (string, error) {
		ph, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
		if err != nil {
			return "", err
		}
		defer func() { _ = windows.CloseHandle(ph) }()
		var tok windows.Token
		if err := windows.OpenProcessToken(ph, windows.TOKEN_QUERY, &tok); err != nil {
			return "", err
		}
		defer func() { _ = tok.Close() }()
		tu, err := tok.GetTokenUser()
		if err != nil {
			return "", err
		}
		return tu.User.Sid.String(), nil
	}
)

// verifyNamedPipeClient resolves the pipe client's process and checks its
// token user SID matches the hub's. A PID-based check works for every pipe
// client (go-winio's DialPipe uses SECURITY_ANONYMOUS, which makes
// ImpersonateNamedPipeClient fail with ERROR_CANT_OPEN_ANONYMOUS).
// Any failure fails closed and rejects the connection.
func verifyNamedPipeClient(c net.Conn) error {
	hc, ok := c.(pipeHandleConn)
	if !ok {
		return errors.New("rchub: named pipe connection has no handle")
	}
	pid, err := pipeClientPID(windows.Handle(hc.Fd()))
	if err != nil {
		return fmt.Errorf("rchub: resolved pipe client pid failed: %w", err)
	}
	clientSID, err := processTokenUserSID(pid)
	if err != nil {
		return fmt.Errorf("rchub: pipe client pid=%d token SID failed: %w", pid, err)
	}
	_, currentSID, err := currentUserSID()
	if err != nil {
		return fmt.Errorf("rchub: hub token SID failed: %w", err)
	}
	if clientSID != currentSID {
		return fmt.Errorf("rchub: pipe client pid=%d is a different user", pid)
	}
	return nil
}

type winListener struct {
	ln       net.Listener
	endpoint string
	logf     func(string, ...any)
	closed   atomic.Bool
}

func (l *winListener) reject(err error) {
	if l.logf != nil {
		l.logf("named pipe client rejected: %v", err)
	}
}

func (l *winListener) Accept() (Conn, error) {
	for {
		if l.closed.Load() {
			return nil, net.ErrClosed
		}
		c, err := l.ln.Accept()
		if err != nil {
			return nil, err
		}
		if err := verifyNamedPipeClient(c); err != nil {
			l.reject(err)
			_ = c.Close()
			continue
		}
		return c, nil
	}
}

func (l *winListener) Close() error {
	l.closed.Store(true)
	// go-winio's Close can block indefinitely when it races with a pending
	// Accept request; bound the wait, since the listener handle is released
	// when the hub process exits.
	done := make(chan error, 1)
	go func() { done <- l.ln.Close() }()
	select {
	case err := <-done:
		return err
	case <-time.After(500 * time.Millisecond):
		return nil
	}
}

func (l *winListener) Endpoint() string { return l.endpoint }

// ListenHub creates a named pipe whose DACL grants only the current user SID.
// An optional logf records rejected clients (pid only, never SIDs or tokens).
func ListenHub(endpoint string, logf ...func(string, ...any)) (HubListener, error) {
	_, sidStr, err := currentUserSID()
	if err != nil {
		return nil, err
	}
	sddl := "D:P(A;;FA;;;" + sidStr + ")"
	ln, err := winio.ListenPipe(endpoint, &winio.PipeConfig{SecurityDescriptor: sddl})
	if err != nil {
		return nil, err
	}
	var logger func(string, ...any)
	if len(logf) > 0 {
		logger = logf[0]
	}
	return &winListener{ln: ln, endpoint: endpoint, logf: logger}, nil
}

// DialHub connects to the named pipe.
func DialHub(endpoint string, timeout time.Duration) (Conn, error) {
	if timeout <= 0 {
		timeout = 2 * time.Second
	}
	c, err := winio.DialPipe(endpoint, &timeout)
	if err != nil {
		return nil, err
	}
	return c, nil
}

// RemoveEndpoint is a no-op on Windows (named pipes disappear with the process).
func RemoveEndpoint(endpoint string) error { return nil }
