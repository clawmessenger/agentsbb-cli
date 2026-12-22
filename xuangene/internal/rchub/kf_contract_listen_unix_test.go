//go:build !windows

package rchub

import (
	"net"
	"os"
	"testing"
)

func listenTestEndpoint(t *testing.T, _, endpoint string) net.Listener {
	t.Helper()
	ln, err := net.Listen("unix", endpoint)
	if err != nil {
		t.Fatalf("listen unix %s: %v", endpoint, err)
	}
	if err := os.Chmod(endpoint, 0o600); err != nil {
		ln.Close()
		t.Fatalf("chmod socket: %v", err)
	}
	return ln
}
