package codexrecover

import "golang.org/x/sys/unix"

func peerUID(fd int) (uint32, error) {
	cred, err := unix.GetsockoptUcred(fd, unix.SOL_SOCKET, unix.SO_PEERCRED)
	if err != nil {
		return 0, err //nolint:wrapcheck // the caller identifies the peer check
	}
	return cred.Uid, nil
}
