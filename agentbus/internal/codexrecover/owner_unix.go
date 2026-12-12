//go:build darwin || linux

package codexrecover

import (
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"syscall"
)

func ownedSocketFile(info fs.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && currentOwner(st.Uid, os.Geteuid())
}

func currentOwner(uid uint32, euid int) bool {
	return int64(uid) == int64(euid)
}

func checkPeer(conn net.Conn) error {
	unix, ok := conn.(*net.UnixConn)
	if !ok {
		return errors.New("managed peer is not a Unix connection")
	}
	raw, err := unix.SyscallConn()
	if err != nil {
		return fmt.Errorf("check managed peer: %w", err)
	}
	var uid uint32
	var peerErr error
	if err := raw.Control(func(fd uintptr) {
		uid, peerErr = peerUID(int(fd))
	}); err != nil {
		return fmt.Errorf("check managed peer: %w", err)
	}
	if peerErr != nil {
		return fmt.Errorf("get managed peer UID: %w", peerErr)
	}
	if !currentOwner(uid, os.Geteuid()) {
		return errors.New("managed peer is not owned by the current user")
	}
	return nil
}
