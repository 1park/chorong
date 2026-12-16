//go:build !darwin && !linux

package sandbox

func detectOS([]string) (bool, string) {
	return false, ""
}
