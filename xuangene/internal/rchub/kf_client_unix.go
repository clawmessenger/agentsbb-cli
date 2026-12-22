//go:build !windows

package rchub

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
)

func dialEndpoint(ctx context.Context, endpoint string) (net.Conn, error) {
	var d net.Dialer
	return d.DialContext(ctx, "unix", endpoint)
}

func endpointFor(accountDir, accountKey string) (string, error) {
	primary := filepath.Join(accountDir, "hub.sock")
	if len(primary) <= 100 {
		return primary, nil
	}
	tmp := os.TempDir()
	fallback := filepath.Join(tmp, "agentsbb-rc-hub-"+strconv.Itoa(os.Getuid()), accountKey, "hub.sock")
	if len(fallback) > 100 {
		return "", errors.New("unix socket path exceeds 100 bytes even after fallback")
	}
	return fallback, nil
}

// checkPrivateDir enforces owner=current uid and mode 0700 (contract §1.1).
func checkPrivateDir(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("%s is not a directory", path)
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return errors.New("cannot read directory ownership")
	}
	if int(st.Uid) != os.Getuid() {
		return errors.New("directory is not owned by current user")
	}
	if info.Mode().Perm() != 0o700 {
		return fmt.Errorf("directory permissions are %04o, want 0700", info.Mode().Perm())
	}
	return nil
}

// checkPrivateFile enforces owner=current uid and mode 0600.
func checkPrivateFile(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", path)
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return errors.New("cannot read file ownership")
	}
	if int(st.Uid) != os.Getuid() {
		return errors.New("file is not owned by current user")
	}
	if info.Mode().Perm() != 0o600 {
		return fmt.Errorf("file permissions are %04o, want 0600", info.Mode().Perm())
	}
	return nil
}

// validateEndpoint enforces the socket's parent directory (owner=uid, 0700)
// and the socket itself (owner=uid, mode 0600) before the client sends the
// RongCloud token in hello. Applies to both the primary and /tmp fallback.
func validateEndpoint(endpoint string) error {
	if err := checkPrivateDir(filepath.Dir(endpoint)); err != nil {
		return fmt.Errorf("endpoint directory: %w", err)
	}
	info, err := os.Lstat(endpoint)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSocket == 0 {
		return fmt.Errorf("%s is not a socket", endpoint)
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return errors.New("cannot read socket ownership")
	}
	if int(st.Uid) != os.Getuid() {
		return errors.New("socket is not owned by current user")
	}
	if info.Mode().Perm() != 0o600 {
		return fmt.Errorf("socket permissions are %04o, want 0600", info.Mode().Perm())
	}
	return nil
}

func detachedSysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setsid: true}
}
