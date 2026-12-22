//go:build !windows && !linux && !darwin

package rchub

import (
	"errors"
	"net"
)

func connPeerUID(c net.Conn) (uint32, error) {
	return 0, errors.New("rchub: peer credential check unsupported on this platform")
}
