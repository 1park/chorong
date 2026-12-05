package main

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chorong-sh/chorong/orgctl"
	pkgservice "github.com/chorong-sh/chorong/pkg/service"
)

func runOrgctlServiceForTest(t *testing.T, sys *pkgservice.System, args []string) (string, string, int) {
	t.Helper()
	prevSys := testOrgctlServiceSystem
	prevExe := testOrgctlServiceExecutable
	prevLook := testOrgctlServiceLookPath
	prevEnv := testOrgctlServiceEnviron
	testOrgctlServiceSystem = sys
	testOrgctlServiceExecutable = func() (string, error) { return "/opt/chorong/bin/orgctl", nil }
	testOrgctlServiceLookPath = func(file string) (string, error) { return "/usr/local/bin/" + file, nil }
	testOrgctlServiceEnviron = func() []string {
		return []string{
			"HOME=/home/tester",
			"XDG_STATE_HOME=/home/tester/.local/state",
			"PATH=/usr/bin:/bin",
		}
	}
	defer func() {
		testOrgctlServiceSystem = prevSys
		testOrgctlServiceExecutable = prevExe
		testOrgctlServiceLookPath = prevLook
		testOrgctlServiceEnviron = prevEnv
	}()
	var stdout, stderr bytes.Buffer
	code := runIO(append([]string{"service"}, args...), &stdout, &stderr, nil)
	return stdout.String(), stderr.String(), code
}

func TestOrgctlServiceConformance(t *testing.T) {
	specPath := filepath.Join(t.TempDir(), "org.json")
	pkgservice.RunCLIConformance(t, pkgservice.ConformanceConfig{
		SupportsDaemon:   false,
		SupportsSchedule: true,
		ExtraInstallArgs: []string{"--spec", specPath},
		Run: func(sys *pkgservice.System, args []string) (string, string, int) {
			return runOrgctlServiceForTest(t, sys, args)
		},
	})
}

func TestOrgctlServiceRenderAndValidation(t *testing.T) {
	specPath := filepath.Join(t.TempDir(), "org.json")

	t.Run("renders drift with --agents-only", func(t *testing.T) {
		stdout, stderr, code := runOrgctlServiceForTest(t, nil, []string{
			"install", "--backend", "cron", "--cron", "0 * * * *", "--spec", specPath, "--command", "drift", "--agents-only", "--dry-run",
		})
		if code != 0 || stderr != "" {
			t.Fatalf("code=%d stderr=%q stdout=%q", code, stderr, stdout)
		}
		for _, want := range []string{
			"# crontab:orgctl",
			"0 * * * *",
			"/opt/chorong/bin/orgctl drift --agents-only " + specPath,
		} {
			if !strings.Contains(stdout, want) {
				t.Fatalf("missing %q in:\n%s", want, stdout)
			}
		}
	})

	t.Run("missing --spec exits 2", func(t *testing.T) {
		_, stderr, code := runOrgctlServiceForTest(t, nil, []string{
			"install", "--backend", "cron", "--dry-run",
		})
		if code != 2 || !strings.Contains(stderr, "--spec is required") {
			t.Fatalf("code=%d stderr=%q", code, stderr)
		}
	})

	t.Run("agents-only rejected for plan", func(t *testing.T) {
		_, stderr, code := runOrgctlServiceForTest(t, nil, []string{
			"install", "--backend", "cron", "--spec", specPath, "--command", "plan", "--agents-only", "--dry-run",
		})
		if code != 2 || !strings.Contains(stderr, "--agents-only") {
			t.Fatalf("code=%d stderr=%q", code, stderr)
		}
	})

	t.Run("unknown command exits 2", func(t *testing.T) {
		_, stderr, code := runOrgctlServiceForTest(t, nil, []string{
			"install", "--backend", "cron", "--spec", specPath, "--command", "bogus", "--dry-run",
		})
		if code != 2 || !strings.Contains(stderr, "--command") {
			t.Fatalf("code=%d stderr=%q", code, stderr)
		}
	})
}

func TestOrgctlPlanAndDriftSingletonLock(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	specPath := writeSpec(t, `{"roles":{"desk/clerk":{"machine":"local","workspace":"front","tab":"clerk","cwd":"/work/desk"}}}`)
	failLoad := func(orgctl.Spec) (orgctl.Live, error) {
		t.Fatal("load should not run while singleton lock is held")
		return orgctl.Live{}, nil
	}

	for _, cmdName := range []string{"plan", "drift"} {
		t.Run(cmdName, func(t *testing.T) {
			lockPath := orgctlLockPath(cmdName, specPath)
			held, err := pkgservice.AcquireLock(lockPath)
			if err != nil {
				t.Fatalf("AcquireLock(%s): %v", lockPath, err)
			}
			defer func() { _ = held.Close() }()

			var stdout, stderr bytes.Buffer
			if code := runIO([]string{cmdName, specPath}, &stdout, &stderr, failLoad); code != 0 {
				t.Fatalf("locked %s code=%d, want 0, stderr=%q", cmdName, code, stderr.String())
			}
			if !strings.Contains(stderr.String(), "already running") || !strings.Contains(stderr.String(), lockPath) {
				t.Fatalf("stderr = %q, want already running + lock path", stderr.String())
			}
		})
	}
}
