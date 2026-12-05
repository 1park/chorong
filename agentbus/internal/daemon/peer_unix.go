//go:build darwin || linux

package daemon

import (
	"fmt"
)

func peerCredFromFD(fd int) (peerCred, error) {
	cred, err := peerCredSyscall(fd)
	if err != nil {
		return peerCred{}, fmt.Errorf("peer cred: %w", err)
	}
	return cred, nil
}
