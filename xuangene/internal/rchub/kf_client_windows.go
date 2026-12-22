//go:build windows

package rchub

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"syscall"

	"github.com/Microsoft/go-winio"
)

func dialEndpoint(ctx context.Context, endpoint string) (net.Conn, error) {
	return winio.DialPipeContext(ctx, endpoint)
}

func endpointFor(_, accountKey string) (string, error) {
	if len(accountKey) != AccountKeyLen {
		return "", errors.New("invalid accountKey length")
	}
	return `\\.\pipe\agentsbb-rc-hub-` + accountKey, nil
}

// Windows named pipes rely on the per-user DACL and server-side
// ImpersonateNamedPipeClient (owned by S2 hub). The client still rejects
// non-regular files/symlinks for hub.token before reading it.
func checkPrivateDir(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("%s is not a directory", path)
	}
	return nil
}

func checkPrivateFile(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", path)
	}
	return nil
}

// Windows named pipe access is enforced by the per-user pipe DACL and
// server-side ImpersonateNamedPipeClient; there is no filesystem socket to
// stat on the client side.
func validateEndpoint(string) error { return nil }

func detachedSysProcAttr() *syscall.SysProcAttr {
	const createNewProcessGroup = 0x00000200
	const detachedProcess = 0x00000008
	return &syscall.SysProcAttr{CreationFlags: createNewProcessGroup | detachedProcess, HideWindow: true}
}
