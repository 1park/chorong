package hostexec_test

import (
	"testing"

	"github.com/chorong-sh/chorong/tools/lint/hostexec"
	"github.com/chorong-sh/chorong/tools/lint/internal/testtimeutil"
)

func TestAnalyzer(t *testing.T) {
	files := map[string]string{
		"go.mod": "module github.com/chorong-sh/chorong\n\ngo 1.26.0\n",
		"pkg/testguard/testguard.go": `package testguard

func ForbidInTest(op, fix string) {}
`,
		"sample/sample.go": `package sample

import (
	"context"
	"os/exec"

	"github.com/chorong-sh/chorong/pkg/testguard"
)

const sysctlBin = "systemctl"

func UnguardedLaunchctl(ctx context.Context) {
	_ = exec.Command("launchctl", "print", "gui/501/foo") // want "unguarded live host command \"launchctl\""
	_ = exec.CommandContext(ctx, sysctlBin, "--user", "show", "foo") // want "unguarded live host command \"systemctl\""
	_ = exec.CommandContext(ctx, "/usr/bin/security", "find-generic-password") // want "unguarded live host command \"/usr/bin/security\""
	_ = exec.Command("agentbusd") // want "unguarded live host command \"agentbusd\""
}

func GuardedLaunchctl(ctx context.Context) {
	testguard.ForbidInTest("live launchctl", "inject fake runner")
	_ = exec.CommandContext(ctx, "launchctl", "print", "gui/501/foo")
	_ = exec.Command("systemctl", "--user", "show", "foo")
}

func GuardAfterCallIsRejected(ctx context.Context) {
	_ = exec.CommandContext(ctx, "launchctl", "print", "gui/501/foo") // want "unguarded live host command \"launchctl\""
	testguard.ForbidInTest("too late", "must come first")
}

func GuardInsideNestedClosureDoesNotProtectOuter() {
	_ = func() {
		testguard.ForbidInTest("nested only", "does not protect outer")
	}
	_ = exec.Command("launchctl", "print", "gui/501/foo") // want "unguarded live host command \"launchctl\""
}

func GuardedClosure() func() {
	return func() {
		testguard.ForbidInTest("live launchctl", "inject fake runner")
		_ = exec.Command("launchctl", "print", "gui/501/foo")
	}
}

func NonHostCommandIsAllowed() {
	_ = exec.Command("git", "status")
}

func SuppressedCall() {
	_ = exec.Command("launchctl", "print", "gui/501/foo") //nolint:hostexec // intentional
}
`,
		"sample/sample_test.go": `package sample

import (
	"context"
	"os/exec"
	"testing"

	"github.com/chorong-sh/chorong/pkg/testguard"
)

func TestDirectSupervisorForbidden(t *testing.T) {
	_ = exec.Command("launchctl", "print", "gui/501/foo") // want "avoid executing live host command \"launchctl\" in tests"
	_ = exec.CommandContext(context.Background(), "systemctl", "--user", "status") // want "avoid executing live host command \"systemctl\" in tests"
	testguard.ForbidInTest("even with guard", "tests must not call it directly")
	_ = exec.Command("agentbusd") // want "avoid executing live host command \"agentbusd\" in tests"
	_ = exec.Command("git", "status")
	_ = exec.Command("launchctl", "print", "gui/501/foo") //nolint:hostexec // test override
}
`,
	}

	testtimeutil.RunModuleTests(t, hostexec.Analyzer, files, "./sample")
}
