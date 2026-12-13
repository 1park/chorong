// Package testguard prevents Go tests from accidentally interacting with live
// host daemons, service supervisors, host process tables, or user keychains.
package testguard

import (
	"fmt"
	"testing"
)

// ForbidInTest panics when called inside a Go test binary (testing.Testing()).
// Call it at real host boundaries (launchctl/systemctl runners, detached daemon
// spawners, host-wide process probes, keychain loaders) so tests that forget to
// inject a fake fail loudly instead of talking to the live host.
//
// In non-test binaries, testing.Testing() is always false and ForbidInTest is a
// no-op.
func ForbidInTest(op, fix string) {
	if !testing.Testing() {
		return
	}
	if fix != "" {
		panic(fmt.Sprintf("testguard: %s is forbidden during tests (%s)", op, fix))
	}
	panic(fmt.Sprintf("testguard: %s is forbidden during tests", op))
}
