package daemon

import (
	"net"
)

// peerCred holds kernel-reported peer credentials of a local unix socket
// connection. The client does not supply these values.
type peerCred struct {
	PID    int
	UID    int
	HasUID bool
}

// peerCredFromConn reads the process credentials on the other end of a unix
// connection. Zero means they could not be read.
func peerCredFromConn(conn net.Conn) peerCred {
	uc, ok := conn.(*net.UnixConn)
	if !ok {
		return peerCred{}
	}
	raw, err := uc.SyscallConn()
	if err != nil {
		return peerCred{}
	}
	var cred peerCred
	controlErr := raw.Control(func(fd uintptr) {
		got, credErr := peerCredFromFD(int(fd)) //nolint:gosec // G115: a file descriptor fits in int
		if credErr == nil {
			cred = got
		}
	})
	if controlErr != nil {
		return peerCred{}
	}
	return cred
}
