//go:build !darwin && !linux

package codexrecover

import (
	"errors"
	"io/fs"
	"net"
)

func ownedSocketFile(fs.FileInfo) bool { return false }

func checkPeer(net.Conn) error {
	return errors.New("managed Unix peers are unsupported on this platform")
}
