//go:build linux

package sandbox

import (
	"errors"
	"os"
	"strings"

	"golang.org/x/sys/unix"
)

// detectOS checks for active Linux seccomp/bubblewrap confinement combined
// with a denied/read-only HOME write probe, avoiding false positives on
// systemd units that merely set NoNewPrivileges=yes.
func detectOS(env []string) (bool, string) {
	statusData, _ := os.ReadFile("/proc/self/status")
	uidMapData, _ := os.ReadFile("/proc/self/uid_map")
	confined, kind := detectLinuxConfinement(string(statusData), string(uidMapData))
	if !confined {
		return false, ""
	}
	home := strings.TrimSpace(envGet(env, "HOME"))
	if home == "" {
		return false, ""
	}
	if err := unix.Access(home, unix.W_OK); isLinuxProbeDenied(err) {
		return true, kind + " confinement with read-only/denied " + home
	}
	return false, ""
}

func isLinuxProbeDenied(err error) bool {
	return errors.Is(err, unix.EPERM) || errors.Is(err, unix.EACCES) || errors.Is(err, unix.EROFS)
}
