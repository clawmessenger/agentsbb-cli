//go:build !windows

package rchub

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// DefaultHubRootDir returns ${XDG_RUNTIME_DIR:-$HOME/.cache}/agentsbb/rc-hub.
func DefaultHubRootDir() string {
	if xdg := strings.TrimSpace(os.Getenv("XDG_RUNTIME_DIR")); xdg != "" {
		return filepath.Join(xdg, "agentsbb", "rc-hub")
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		home = os.TempDir()
	}
	return filepath.Join(home, ".cache", "agentsbb", "rc-hub")
}

func validateOwner(info os.FileInfo) error {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return errors.New("rchub: unsupported stat type")
	}
	if int(st.Uid) != os.Getuid() {
		return fmt.Errorf("rchub: %s owned by uid %d, want %d", info.Name(), st.Uid, os.Getuid())
	}
	return nil
}

// PrepareAccountDir creates or validates a 0700 directory owned by the current uid.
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
		if err := validateOwner(info); err != nil {
			return err
		}
		return os.Chmod(dir, 0o700)
	case errors.Is(err, os.ErrNotExist):
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
		return os.Chmod(dir, 0o700)
	default:
		return err
	}
}

func hardenPrivateDir(path string) error  { return os.Chmod(path, 0o700) }
func hardenPrivateFile(path string) error { return os.Chmod(path, 0o600) }

// ValidatePrivateDir requires the path to be a real 0700 directory owned by the current uid.
func ValidatePrivateDir(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("rchub: not a private directory: %s", path)
	}
	if err := validateOwner(info); err != nil {
		return err
	}
	if info.Mode().Perm() != 0o700 {
		return fmt.Errorf("rchub: directory mode %04o, want 0700: %s", info.Mode().Perm(), path)
	}
	return nil
}

// ValidatePrivateFile requires the path to be a real 0600 regular file owned by the current uid.
func ValidatePrivateFile(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return fmt.Errorf("rchub: not a private file: %s", path)
	}
	if err := validateOwner(info); err != nil {
		return err
	}
	if info.Mode().Perm() != 0o600 {
		return fmt.Errorf("rchub: file mode %04o, want 0600: %s", info.Mode().Perm(), path)
	}
	return nil
}

// ensureOwnedPrivateDir creates or tightens dir and requires it to be a real
// 0700 directory owned by the current uid.
func ensureOwnedPrivateDir(dir string) error {
	info, err := os.Lstat(dir)
	switch {
	case err == nil:
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("rchub: refusing symlink directory: %s", dir)
		}
		if !info.IsDir() {
			return fmt.Errorf("rchub: not a directory: %s", dir)
		}
		if err := validateOwner(info); err != nil {
			return err
		}
		if info.Mode().Perm() != 0o700 {
			if err := os.Chmod(dir, 0o700); err != nil {
				return err
			}
		}
	case errors.Is(err, os.ErrNotExist):
		if err := os.Mkdir(dir, 0o700); err != nil {
			return err
		}
		if err := os.Chmod(dir, 0o700); err != nil {
			return err
		}
	default:
		return err
	}
	return ValidatePrivateDir(dir)
}

// ResolveEndpoint returns <accountDir>/hub.sock, falling back to
// ${TMPDIR:-/tmp}/agentsbb-rc-hub-<uid>/<accountKey>/hub.sock when the
// primary path exceeds 100 bytes. Both the intermediate uid directory and
// the per-account directory must be real 0700 directories owned by this uid
// (no symlinks, no pre-created foreign paths).
func ResolveEndpoint(accountDir, accountKey string) (string, error) {
	primary := filepath.Join(accountDir, UnixSocketName)
	if len(primary) <= MaxUnixSocketPathBytes {
		return primary, nil
	}
	base := os.TempDir()
	if tmp := strings.TrimSpace(os.Getenv("TMPDIR")); tmp != "" {
		base = tmp
	}
	uidDir := filepath.Join(base, fmt.Sprintf("agentsbb-rc-hub-%d", os.Getuid()))
	if err := ensureOwnedPrivateDir(uidDir); err != nil {
		return "", err
	}
	dir := filepath.Join(uidDir, accountKey)
	if err := ensureOwnedPrivateDir(dir); err != nil {
		return "", err
	}
	sock := filepath.Join(dir, UnixSocketName)
	if len(sock) > MaxUnixSocketPathBytes {
		return "", fmt.Errorf("rchub: unix socket path too long (%d bytes)", len(sock))
	}
	return sock, nil
}

type unixLock struct {
	f *os.File
}

func (l *unixLock) Release() error {
	if l.f == nil {
		return nil
	}
	_ = syscall.Flock(int(l.f.Fd()), syscall.LOCK_UN)
	err := l.f.Close()
	l.f = nil
	return err
}

// AcquireHubLock takes a non-blocking exclusive flock on hub.lock.
func AcquireHubLock(accountDir string) (LockHandle, error) {
	path := filepath.Join(accountDir, HubLockName)
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	if err := hardenPrivateFile(path); err != nil {
		_ = f.Close()
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			return nil, ErrLockHeld
		}
		return nil, err
	}
	return &unixLock{f: f}, nil
}

type unixListener struct {
	ln       net.Listener
	endpoint string
	logf     func(string, ...any)
}

func (l *unixListener) Accept() (Conn, error) {
	for {
		c, err := l.ln.Accept()
		if err != nil {
			return nil, err
		}
		uid, err := connPeerUID(c)
		if err != nil || uid != uint32(os.Getuid()) {
			if l.logf != nil {
				l.logf("unix socket client rejected: peer uid mismatch or unavailable")
			}
			_ = c.Close()
			continue
		}
		return c, nil
	}
}

func (l *unixListener) Close() error     { return l.ln.Close() }
func (l *unixListener) Endpoint() string { return l.endpoint }

// ListenHub creates a 0600 unix socket; callers must hold hub.lock first.
// An optional logf records rejected clients (no uids or secrets).
func ListenHub(endpoint string, logf ...func(string, ...any)) (HubListener, error) {
	_ = os.Remove(endpoint) // stale socket cleanup is only done while holding the lock
	ln, err := net.Listen("unix", endpoint)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(endpoint, 0o600); err != nil {
		_ = ln.Close()
		_ = os.Remove(endpoint)
		return nil, err
	}
	var logger func(string, ...any)
	if len(logf) > 0 {
		logger = logf[0]
	}
	return &unixListener{ln: ln, endpoint: endpoint, logf: logger}, nil
}

// DialHub connects to the unix socket and verifies the server uid matches ours.
func DialHub(endpoint string, timeout time.Duration) (Conn, error) {
	if timeout <= 0 {
		timeout = 2 * time.Second
	}
	c, err := net.DialTimeout("unix", endpoint, timeout)
	if err != nil {
		return nil, err
	}
	uid, err := connPeerUID(c)
	if err != nil || uid != uint32(os.Getuid()) {
		_ = c.Close()
		return nil, errors.New("rchub: hub peer uid mismatch")
	}
	return c, nil
}

// RemoveEndpoint removes the unix socket path (callers hold the hub lock).
func RemoveEndpoint(endpoint string) error {
	return RemoveFileIfExists(endpoint)
}
