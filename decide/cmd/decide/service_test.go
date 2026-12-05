package main

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	pkgservice "github.com/chorong-sh/chorong/pkg/service"
)

func runDecideServiceForTest(t *testing.T, sys *pkgservice.System, args []string) (string, string, int) {
	t.Helper()
	prevSys := testDecideServiceSystem
	prevExe := testDecideServiceExecutable
	prevLook := testDecideServiceLookPath
	prevEnv := testDecideServiceEnviron
	testDecideServiceSystem = sys
	testDecideServiceExecutable = func() (string, error) { return "/opt/chorong/bin/decide", nil }
	testDecideServiceLookPath = func(file string) (string, error) { return "/usr/local/bin/" + file, nil }
	testDecideServiceEnviron = func() []string {
		return []string{
			"HOME=/home/tester",
			"XDG_STATE_HOME=/home/tester/.local/state",
			"PATH=/usr/bin:/bin",
		}
	}
	defer func() {
		testDecideServiceSystem = prevSys
		testDecideServiceExecutable = prevExe
		testDecideServiceLookPath = prevLook
		testDecideServiceEnviron = prevEnv
	}()
	var stdout, stderr bytes.Buffer
	code := run(append([]string{"service"}, args...), &stdout, &stderr)
	return stdout.String(), stderr.String(), code
}

func TestDecideServiceConformance(t *testing.T) {
	t.Run("follow_unit", func(t *testing.T) {
		pkgservice.RunCLIConformance(t, pkgservice.ConformanceConfig{
			SupportsDaemon:   true,
			SupportsSchedule: true,
			Run: func(sys *pkgservice.System, args []string) (string, string, int) {
				return runDecideServiceForTest(t, sys, args)
			},
		})
	})

	t.Run("web_unit", func(t *testing.T) {
		pkgservice.RunCLIConformance(t, pkgservice.ConformanceConfig{
			SupportsDaemon:   true,
			SupportsSchedule: false,
			ExtraCommonArgs:  []string{"--unit", "web"},
			Run: func(sys *pkgservice.System, args []string) (string, string, int) {
				return runDecideServiceForTest(t, sys, args)
			},
		})
	})
}

func TestDecideServiceRenderOptions(t *testing.T) {
	t.Run("follow schedule uses --once", func(t *testing.T) {
		stdout, stderr, code := runDecideServiceForTest(t, nil, []string{
			"install", "--backend", "cron", "--mode", "schedule", "--cron", "*/5 * * * *", "--dry-run",
		})
		if code != 0 || stderr != "" {
			t.Fatalf("code=%d stderr=%q stdout=%q", code, stderr, stdout)
		}
		for _, want := range []string{
			"# crontab:decide-follow",
			"*/5 * * * *",
			"/opt/chorong/bin/decide follow --once",
		} {
			if !strings.Contains(stdout, want) {
				t.Fatalf("missing %q in:\n%s", want, stdout)
			}
		}
	})

	t.Run("follow daemon forwards --every", func(t *testing.T) {
		stdout, stderr, code := runDecideServiceForTest(t, nil, []string{
			"install", "--backend", "systemd", "--mode", "daemon", "--interval", "2m", "--dry-run",
		})
		if code != 0 || stderr != "" {
			t.Fatalf("code=%d stderr=%q stdout=%q", code, stderr, stdout)
		}
		if !strings.Contains(stdout, "/opt/chorong/bin/decide follow --every 2m0s") {
			t.Fatalf("missing follow --every in:\n%s", stdout)
		}
	})

	t.Run("web daemon forwards flags", func(t *testing.T) {
		stdout, stderr, code := runDecideServiceForTest(t, nil, []string{
			"install", "--unit", "web", "--backend", "systemd", "--addr", "127.0.0.1:9090", "--no-follow", "--dry-run",
		})
		if code != 0 || stderr != "" {
			t.Fatalf("code=%d stderr=%q stdout=%q", code, stderr, stdout)
		}
		for _, want := range []string{
			"decide-web.service",
			"/opt/chorong/bin/decide web --addr 127.0.0.1:9090 --no-follow",
		} {
			if !strings.Contains(stdout, want) {
				t.Fatalf("missing %q in:\n%s", want, stdout)
			}
		}
	})

	t.Run("web flags rejected for follow unit", func(t *testing.T) {
		_, stderr, code := runDecideServiceForTest(t, nil, []string{
			"install", "--backend", "systemd", "--addr", "127.0.0.1:9090", "--dry-run",
		})
		if code != 2 || !strings.Contains(stderr, "--unit web") {
			t.Fatalf("code=%d stderr=%q, want 2 with --unit web error", code, stderr)
		}
	})
}

func TestDecideFollowAndWebSingletonLock(t *testing.T) {
	stateHome := t.TempDir()
	t.Setenv("XDG_STATE_HOME", stateHome)
	t.Setenv("HOME", t.TempDir())
	dir := filepath.Join(stateHome, "decide")

	t.Run("follow skips cleanly when follow.lock held", func(t *testing.T) {
		lockPath := filepath.Join(dir, "follow.lock")
		held, err := pkgservice.AcquireLock(lockPath)
		if err != nil {
			t.Fatalf("AcquireLock: %v", err)
		}
		defer func() { _ = held.Close() }()

		var stdout, stderr bytes.Buffer
		if code := run([]string{"follow", "--once"}, &stdout, &stderr); code != 0 {
			t.Fatalf("follow --once code=%d, want 0, stderr=%q", code, stderr.String())
		}
		if !strings.Contains(stderr.String(), "already running") || !strings.Contains(stderr.String(), lockPath) {
			t.Fatalf("stderr = %q, want already running + lock path", stderr.String())
		}
	})

	t.Run("web skips cleanly when web.lock held", func(t *testing.T) {
		lockPath := filepath.Join(dir, "web.lock")
		held, err := pkgservice.AcquireLock(lockPath)
		if err != nil {
			t.Fatalf("AcquireLock: %v", err)
		}
		defer func() { _ = held.Close() }()

		var stdout, stderr bytes.Buffer
		if code := run([]string{"web", "--addr", "127.0.0.1:0"}, &stdout, &stderr); code != 0 {
			t.Fatalf("web code=%d, want 0, stderr=%q", code, stderr.String())
		}
		if !strings.Contains(stderr.String(), "already running") || !strings.Contains(stderr.String(), lockPath) {
			t.Fatalf("stderr = %q, want already running + lock path", stderr.String())
		}
	})
}
