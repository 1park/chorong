//go:build darwin

package daemon

import (
	"fmt"

	"golang.org/x/sys/unix"
)

func peerCredSyscall(fd int) (peerCred, error) {
	pid, err := unix.GetsockoptInt(fd, unix.SOL_LOCAL, unix.LOCAL_PEERPID)
	if err != nil {
		return peerCred{}, fmt.Errorf("local peer pid: %w", err)
	}
	return peerCred{PID: pid}, nil
}
