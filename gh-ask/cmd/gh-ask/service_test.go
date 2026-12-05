package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	pkgservice "github.com/chorong-sh/chorong/pkg/service"
)

func runGHAskServiceForTest(t *testing.T, sys *pkgservice.System, args []string) (string, string, int) {
	t.Helper()
	prevSys := testGHAskServiceSystem
	prevExe := testGHAskServiceExecutable
	prevLook := testGHAskServiceLookPath
	prevEnv := testGHAskServiceEnviron
	testGHAskServiceSystem = sys
	testGHAskServiceExecutable = func() (string, error) { return "/opt/chorong/bin/gh-ask", nil }
	testGHAskServiceLookPath = func(file string) (string, error) { return "/usr/local/bin/" + file, nil }
	testGHAskServiceEnviron = func() []string {
		return []string{
			"HOME=/home/tester",
			"XDG_STATE_HOME=/home/tester/.local/state",
			"PATH=/usr/bin:/bin",
		}
	}
	defer func() {
		testGHAskServiceSystem = prevSys
		testGHAskServiceExecutable = prevExe
		testGHAskServiceLookPath = prevLook
		testGHAskServiceEnviron = prevEnv
	}()
	var stdout, stderr bytes.Buffer
	code := run(append([]string{"service"}, args...), &stdout, &stderr, testGHAskServiceEnviron())
	return stdout.String(), stderr.String(), code
}

func TestGHAskServiceConformance(t *testing.T) {
	pkgservice.RunCLIConformance(t, pkgservice.ConformanceConfig{
		SupportsDaemon:   true,
		SupportsSchedule: false,
		Run: func(sys *pkgservice.System, args []string) (string, string, int) {
			return runGHAskServiceForTest(t, sys, args)
		},
	})
}

func TestGHAskServiceRenderWithConfig(t *testing.T) {
	t.Setenv("HOME", "/home/tester")
	t.Setenv("XDG_CONFIG_HOME", "")
	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	stdout, stderr, code := runGHAskServiceForTest(t, nil, []string{
		"install", "--backend", "systemd", "--config", cfgPath, "--dry-run",
	})
	if code != 0 || stderr != "" {
		t.Fatalf("code=%d stderr=%q stdout=%q", code, stderr, stdout)
	}
	for _, want := range []string{
		"# /home/tester/.config/systemd/user/gh-ask.service",
		"/opt/chorong/bin/gh-ask serve --config " + cfgPath,
		"Restart=on-failure",
	} {
		if !strings.Contains(stdout, want) {
			t.Fatalf("missing %q in:\n%s", want, stdout)
		}
	}
}

func TestGHAskServeSingletonLock(t *testing.T) {
	tmp := t.TempDir()
	cfgPath := filepath.Join(tmp, "config.toml")
	tokenPath := filepath.Join(tmp, "token")
	cfgBody := `
listen = "127.0.0.1:0"
repos = ["acme/widgets"]
ask_command = ["echo", "id-1"]
followup_command = ["echo", "id-1"]
id_pattern = "id-[0-9]+"
`
	if err := os.WriteFile(cfgPath, []byte(cfgBody), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tokenPath, []byte("secret-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	stateHome := filepath.Join(tmp, "state")
	lockPath := filepath.Join(stateHome, "gh-ask", "gh-ask.lock")
	held, err := pkgservice.AcquireLock(lockPath)
	if err != nil {
		t.Fatalf("AcquireLock: %v", err)
	}
	defer func() { _ = held.Close() }()

	env := []string{
		"HOME=" + tmp,
		"XDG_STATE_HOME=" + stateHome,
	}
	var stdout, stderr bytes.Buffer
	code := run([]string{"serve", "--config", cfgPath}, &stdout, &stderr, env)
	if code != 0 {
		t.Fatalf("locked serve code=%d, want 0, stderr=%q", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "already running") || !strings.Contains(stderr.String(), lockPath) {
		t.Fatalf("stderr = %q, want already running + lock path", stderr.String())
	}
}
