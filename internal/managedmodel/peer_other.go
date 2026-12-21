//go:build !darwin && !linux

package managedmodel

import (
	"errors"
	"net"
)

func peerUID(*net.UnixConn) (uint32, error) {
	return 0, errors.New("model service peer authentication is unavailable on this system")
}
