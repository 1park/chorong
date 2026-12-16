package sandbox

import (
	"strconv"
	"strings"
)

const fullUIDRange = 4294967295

// detectLinuxConfinement inspects /proc/self/status and /proc/self/uid_map
// text for active seccomp filtering or unprivileged user-namespace confinement
// (e.g. bubblewrap). Mere NoNewPrivs without seccomp/userns returns false.
func detectLinuxConfinement(procStatus, uidMap string) (bool, string) {
	seccomp := parseProcStatusSeccomp(procStatus) > 0
	userNS := isUnprivilegedUIDMap(uidMap)
	switch {
	case seccomp && userNS:
		return true, "Linux seccomp+userns"
	case seccomp:
		return true, "Linux seccomp"
	case userNS:
		return true, "Linux userns"
	default:
		return false, ""
	}
}

func parseProcStatusSeccomp(text string) int {
	for _, line := range strings.Split(text, "\n") {
		val, ok := strings.CutPrefix(line, "Seccomp:")
		if !ok {
			continue
		}
		n, err := strconv.Atoi(strings.TrimSpace(val))
		if err != nil {
			return 0
		}
		return n
	}
	return 0
}

func isUnprivilegedUIDMap(text string) bool {
	hasValidLine := false
	for _, line := range strings.Split(text, "\n") {
		fields := strings.Fields(line)
		if len(fields) != 3 {
			continue
		}
		inside, err1 := strconv.ParseUint(fields[0], 10, 64)
		outside, err2 := strconv.ParseUint(fields[1], 10, 64)
		length, err3 := strconv.ParseUint(fields[2], 10, 64)
		if err1 != nil || err2 != nil || err3 != nil {
			continue
		}
		hasValidLine = true
		if inside == 0 && outside == 0 && length >= fullUIDRange {
			return false
		}
	}
	return hasValidLine
}
