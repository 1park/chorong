//go:build linux

package daemon

import (
	"fmt"

	"golang.org/x/sys/unix"
)

func peerCredSyscall(fd int) (peerCred, error) {
	cred, err := unix.GetsockoptUcred(fd, unix.SOL_SOCKET, unix.SO_PEERCRED)
	if err != nil {
		return peerCred{}, fmt.Errorf("socket peer cred: %w", err)
	}
	return peerCred{
		PID:    int(cred.Pid), //nolint:gosec // G115: a pid fits in int
		UID:    int(cred.Uid), //nolint:gosec // G115: a uid fits in int
		HasUID: true,
	}, nil
}
