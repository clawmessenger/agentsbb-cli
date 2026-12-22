//go:build windows

package rchub

import (
	"net"
	"testing"

	"github.com/Microsoft/go-winio"
)

func listenTestEndpoint(t *testing.T, _, endpoint string) net.Listener {
	t.Helper()
	ln, err := winio.ListenPipe(endpoint, nil)
	if err != nil {
		t.Fatalf("listen pipe %s: %v", endpoint, err)
	}
	return ln
}
