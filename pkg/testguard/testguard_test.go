package testguard_test

import (
	"strings"
	"testing"

	"github.com/chorong-sh/chorong/pkg/testguard"
)

func TestForbidInTestPanicsWithOpAndFix(t *testing.T) {
	t.Parallel()

	defer func() {
		r := recover()
		if r == nil {
			t.Fatal("expected ForbidInTest to panic during tests")
		}
		msg, ok := r.(string)
		if !ok {
			t.Fatalf("panic value type = %T, want string", r)
		}
		if !strings.Contains(msg, "live launchctl") || !strings.Contains(msg, "inject fake Runner") {
			t.Fatalf("panic message = %q, want op and fix", msg)
		}
	}()

	testguard.ForbidInTest("live launchctl", "inject fake Runner")
}

func TestForbidInTestWithoutFix(t *testing.T) {
	t.Parallel()

	defer func() {
		r := recover()
		if r == nil {
			t.Fatal("expected ForbidInTest to panic during tests")
		}
		msg, ok := r.(string)
		if !ok {
			t.Fatalf("panic value type = %T, want string", r)
		}
		want := "testguard: live daemon is forbidden during tests"
		if msg != want {
			t.Fatalf("panic message = %q, want %q", msg, want)
		}
	}()

	testguard.ForbidInTest("live daemon", "")
}
