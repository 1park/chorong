//go:build !darwin && !linux

package daemon

import "errors"

func peerCredFromFD(int) (peerCred, error) {
	return peerCred{}, errors.New("peer cred is not supported")
}
