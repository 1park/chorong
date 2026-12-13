package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/chorong-sh/chorong/decide/web"
)

func TestWebRefusesOpenPublicBind(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	var stdout, stderr bytes.Buffer
	code := run([]string{"web", "--addr", "0.0.0.0:0"}, &stdout, &stderr)
	if code == 0 || !strings.Contains(stderr.String(), "allow-insecure-unauth") {
		t.Errorf("code = %d, stderr = %q", code, stderr.String())
	}
	if strings.Contains(stdout.String(), "listening") {
		t.Errorf("announced listening: %q", stdout.String())
	}
}

func TestWebRejectsArguments(t *testing.T) {
	var stderr bytes.Buffer
	if code := run([]string{"web", "extra"}, &bytes.Buffer{}, &stderr); code != 2 {
		t.Errorf("code = %d, want 2", code)
	}
}

func TestWebSetupRejectsArguments(t *testing.T) {
	var stderr bytes.Buffer
	if code := run([]string{"web", "setup", "extra"}, &bytes.Buffer{}, &stderr); code != 2 {
		t.Errorf("code = %d, want 2", code)
	}
}

func TestWebSetupDryRunCLI(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", home+"/.config")
	t.Setenv("PATH", t.TempDir())
	orig := newWebSetupEnv
	newWebSetupEnv = func(stdin io.Reader, stdout, stderr io.Writer) web.SetupEnv {
		return web.SetupEnv{
			Stdin:  stdin,
			Stdout: stdout,
			Stderr: stderr,
			RunCmd: func(context.Context, string, ...string) (string, string, error) {
				return "", "", errors.New("not loaded")
			},
		}
	}
	t.Cleanup(func() { newWebSetupEnv = orig })
	var stdout, stderr bytes.Buffer
	if code := run([]string{"web", "setup", "--dry-run"}, &stdout, &stderr); code != 0 {
		t.Fatalf("code = %d, stderr = %q", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "[dry-run]") {
		t.Errorf("expected dry-run output, got:\n%s", stdout.String())
	}
}
