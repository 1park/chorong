//go:build darwin

package sandbox

import (
	"errors"
	"strings"

	"golang.org/x/sys/unix"
)

// detectOS probes whether macOS Seatbelt denies write access to HOME with
// EPERM. Normal POSIX read-only permissions return EACCES, and a missing HOME
// returns ENOENT, so only Seatbelt MAC denial triggers this probe.
func detectOS(env []string) (bool, string) {
	home := strings.TrimSpace(envGet(env, "HOME"))
	if home == "" {
		return false, ""
	}
	if err := unix.Access(home, unix.W_OK); errors.Is(err, unix.EPERM) {
		return true, "macOS Seatbelt sandbox denied write probe on " + home
	}
	return false, ""
}
