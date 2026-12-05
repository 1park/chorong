package main

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	pkgservice "github.com/chorong-sh/chorong/pkg/service"
)

func runGHNudgeServiceForTest(t *testing.T, sys *pkgservice.System, args []string) (string, string, int) {
	t.Helper()
	prevSys := testGHNudgeServiceSystem
	prevExe := testGHNudgeServiceExecutable
	prevLook := testGHNudgeServiceLookPath
	prevEnv := testGHNudgeServiceEnviron
	testGHNudgeServiceSystem = sys
	testGHNudgeServiceExecutable = func() (string, error) { return "/opt/chorong/bin/gh-nudge", nil }
	testGHNudgeServiceLookPath = func(file string) (string, error) { return "/usr/local/bin/" + file, nil }
	testGHNudgeServiceEnviron = func() []string {
		return []string{
			"HOME=/home/tester",
			"XDG_STATE_HOME=/home/tester/.local/state",
			"PATH=/usr/bin:/bin",
		}
	}
	defer func() {
		testGHNudgeServiceSystem = prevSys
		testGHNudgeServiceExecutable = prevExe
		testGHNudgeServiceLookPath = prevLook
		testGHNudgeServiceEnviron = prevEnv
	}()
	var stdout, stderr bytes.Buffer
	code := run(append([]string{"service"}, args...), &stdout, &stderr)
	return stdout.String(), stderr.String(), code
}

func TestGHNudgeServiceConformance(t *testing.T) {
	pkgservice.RunCLIConformance(t, pkgservice.ConformanceConfig{
		SupportsDaemon:   false,
		SupportsSchedule: true,
		Run: func(sys *pkgservice.System, args []string) (string, string, int) {
			return runGHNudgeServiceForTest(t, sys, args)
		},
	})
}

func TestGHNudgeServiceRenderOptions(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	stdout, stderr, code := runGHNudgeServiceForTest(t, nil, []string{
		"install", "--backend", "cron", "--cron", "0 9 * * 1-5", "--config", cfgPath, "--verbose", "--dry-run",
	})
	if code != 0 || stderr != "" {
		t.Fatalf("code=%d stderr=%q stdout=%q", code, stderr, stdout)
	}
	for _, want := range []string{
		"# crontab:gh-nudge",
		"0 9 * * 1-5",
		"/opt/chorong/bin/gh-nudge --config " + cfgPath + " --verbose",
	} {
		if !strings.Contains(stdout, want) {
			t.Fatalf("missing %q in:\n%s", want, stdout)
		}
	}
}

func TestGHNudgeSingletonLock(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	lockPath := filepath.Join(dir, "gh-nudge.lock")

	held, err := pkgservice.AcquireLock(lockPath)
	if err != nil {
		t.Fatalf("AcquireLock: %v", err)
	}
	defer func() { _ = held.Close() }()

	var stdout, stderr bytes.Buffer
	code := run([]string{"--config", cfgPath, "--dry-run"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("locked gh-nudge code=%d, want 0, stderr=%q", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "already running") || !strings.Contains(stderr.String(), lockPath) {
		t.Fatalf("stderr = %q, want already running + lock path", stderr.String())
	}
}
