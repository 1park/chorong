package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// ConformanceConfig configures RunCLIConformance for a tool's `service` subcommand.
type ConformanceConfig struct {
	// Run invokes `<tool> service <args...>` against the provided fake System
	// and returns stdout, stderr, and exit code.
	Run func(sys *System, args []string) (stdout, stderr string, code int)
	// ExtraInstallArgs are optional tool-specific flags required for `service install`
	// (e.g. `[]string{"--spec", specPath}` for orgctl or `[]string{"--config", cfgPath}`).
	ExtraInstallArgs []string
	// ExtraCommonArgs are optional flags appended to every subcommand (e.g.
	// `[]string{"--unit", "web"}` for decide).
	ExtraCommonArgs []string
	// SupportsDaemon indicates whether the tool supports `--mode daemon`.
	SupportsDaemon bool
	// SupportsSchedule indicates whether the tool supports `--mode schedule`.
	SupportsSchedule bool
}

type conformanceEnv struct {
	goos string
	uid  int
	vars map[string]string
}

func (e conformanceEnv) Getenv(k string) string { return e.vars[k] }
func (e conformanceEnv) Getuid() int            { return e.uid }
func (e conformanceEnv) GOOS() string           { return e.goos }

type conformanceFS struct {
	files map[string][]byte
}

func (f *conformanceFS) ReadFile(path string) ([]byte, error) {
	data, ok := f.files[path]
	if !ok {
		return nil, fs.ErrNotExist
	}
	return append([]byte(nil), data...), nil
}

func (f *conformanceFS) WriteFileAtomic(path string, data []byte, _ fs.FileMode) error {
	f.files[path] = append([]byte(nil), data...)
	return nil
}

func (f *conformanceFS) Remove(path string) error {
	if _, ok := f.files[path]; !ok {
		return fs.ErrNotExist
	}
	delete(f.files, path)
	return nil
}

func (f *conformanceFS) Stat(path string) (fs.FileInfo, error) {
	if _, ok := f.files[path]; !ok {
		return nil, fs.ErrNotExist
	}
	return conformanceFileInfo{name: filepath.Base(path)}, nil
}

type conformanceFileInfo struct{ name string }

func (i conformanceFileInfo) Name() string       { return i.name }
func (i conformanceFileInfo) Size() int64        { return 0 }
func (i conformanceFileInfo) Mode() fs.FileMode  { return 0o644 }
func (i conformanceFileInfo) ModTime() time.Time { return time.Time{} }
func (i conformanceFileInfo) IsDir() bool        { return false }
func (i conformanceFileInfo) Sys() any           { return nil }

type conformanceCall struct {
	name string
	args []string
}

type conformanceRunner struct {
	bins  map[string]string
	calls []conformanceCall
	onRun func(name string, args []string, stdin []byte) ([]byte, []byte, error)
}

func (r *conformanceRunner) LookPath(file string) (string, error) {
	if p, ok := r.bins[file]; ok {
		return p, nil
	}
	return "", errors.New("not found: " + file)
}

func (r *conformanceRunner) Run(_ context.Context, name string, args []string, stdin []byte) ([]byte, []byte, error) {
	r.calls = append(r.calls, conformanceCall{name: name, args: append([]string(nil), args...)})
	if r.onRun != nil {
		return r.onRun(name, args, stdin)
	}
	return nil, nil, nil
}

func newConformanceSystem(goos string) (*System, *conformanceFS, *conformanceRunner) {
	fsys := &conformanceFS{files: map[string][]byte{}}
	runner := &conformanceRunner{
		bins: map[string]string{
			"launchctl": "/bin/launchctl",
			"systemctl": "/usr/bin/systemctl",
			"crontab":   "/usr/bin/crontab",
		},
	}
	sys := &System{
		Env: conformanceEnv{
			goos: goos,
			uid:  501,
			vars: map[string]string{
				"HOME":            "/home/tester",
				"XDG_CONFIG_HOME": "/home/tester/.config",
				"XDG_DATA_HOME":   "/home/tester/.local/share",
				"XDG_STATE_HOME":  "/home/tester/.local/state",
			},
		},
		FS:     fsys,
		Runner: runner,
	}
	return sys, fsys, runner
}

// RunCLIConformance verifies that a tool's `service` subcommand adheres to the
// shared chorong CLI contract for --dry-run, --no-load, --backend, status --json,
// lifecycle operations, and validation errors.
func RunCLIConformance(t *testing.T, cfg ConformanceConfig) {
	t.Helper()

	withArgs := func(base []string, extra ...[]string) []string {
		out := append([]string(nil), base...)
		out = append(out, cfg.ExtraCommonArgs...)
		for _, e := range extra {
			out = append(out, e...)
		}
		return out
	}

	t.Run("dry_run_launchd", func(t *testing.T) {
		sys, fsys, runner := newConformanceSystem("darwin")
		stdout, stderr, code := cfg.Run(sys, withArgs([]string{"install", "--backend", "launchd", "--dry-run"}, cfg.ExtraInstallArgs))
		if code != 0 || stderr != "" {
			t.Fatalf("dry-run launchd: code=%d stderr=%q stdout=%q", code, stderr, stdout)
		}
		if len(fsys.files) != 0 || len(runner.calls) != 0 {
			t.Fatalf("dry-run touched fs (%d) or runner (%d)", len(fsys.files), len(runner.calls))
		}
		if !strings.Contains(stdout, "# /home/tester/Library/LaunchAgents/") || !strings.Contains(stdout, "<plist") {
			t.Fatalf("dry-run launchd output missing plist:\n%s", stdout)
		}
	})

	t.Run("dry_run_systemd", func(t *testing.T) {
		sys, fsys, runner := newConformanceSystem("linux")
		stdout, stderr, code := cfg.Run(sys, withArgs([]string{"install", "--backend", "systemd", "--dry-run"}, cfg.ExtraInstallArgs))
		if code != 0 || stderr != "" {
			t.Fatalf("dry-run systemd: code=%d stderr=%q stdout=%q", code, stderr, stdout)
		}
		if len(fsys.files) != 0 || len(runner.calls) != 0 {
			t.Fatalf("dry-run touched fs (%d) or runner (%d)", len(fsys.files), len(runner.calls))
		}
		if !strings.Contains(stdout, "# /home/tester/.config/systemd/user/") || !strings.Contains(stdout, "[Service]") {
			t.Fatalf("dry-run systemd output missing unit:\n%s", stdout)
		}
	})

	if cfg.SupportsSchedule {
		t.Run("dry_run_cron", func(t *testing.T) {
			sys, fsys, runner := newConformanceSystem("linux")
			stdout, stderr, code := cfg.Run(sys, withArgs([]string{"install", "--backend", "cron", "--mode", "schedule", "--cron", "*/15 * * * *", "--dry-run"}, cfg.ExtraInstallArgs))
			if code != 0 || stderr != "" {
				t.Fatalf("dry-run cron: code=%d stderr=%q stdout=%q", code, stderr, stdout)
			}
			if len(fsys.files) != 0 || len(runner.calls) != 0 {
				t.Fatalf("dry-run touched fs (%d) or runner (%d)", len(fsys.files), len(runner.calls))
			}
			if !strings.Contains(stdout, "# crontab:") || !strings.Contains(stdout, "*/15 * * * *") {
				t.Fatalf("dry-run cron output missing crontab block:\n%s", stdout)
			}
		})
	} else {
		t.Run("rejects_schedule_mode", func(t *testing.T) {
			sys, _, _ := newConformanceSystem("linux")
			_, stderr, code := cfg.Run(sys, withArgs([]string{"install", "--backend", "systemd", "--mode", "schedule", "--dry-run"}, cfg.ExtraInstallArgs))
			if code != 2 {
				t.Fatalf("daemon-only tool accepted --mode schedule: code=%d stderr=%q", code, stderr)
			}
		})
	}

	if !cfg.SupportsDaemon {
		t.Run("rejects_daemon_mode", func(t *testing.T) {
			sys, _, _ := newConformanceSystem("linux")
			_, stderr, code := cfg.Run(sys, withArgs([]string{"install", "--backend", "systemd", "--mode", "daemon", "--dry-run"}, cfg.ExtraInstallArgs))
			if code != 2 {
				t.Fatalf("schedule-only tool accepted --mode daemon: code=%d stderr=%q", code, stderr)
			}
		})
	}

	t.Run("no_load_and_lifecycle_launchd", func(t *testing.T) {
		sys, fsys, runner := newConformanceSystem("darwin")
		stdout, stderr, code := cfg.Run(sys, withArgs([]string{"install", "--backend", "launchd", "--no-load"}, cfg.ExtraInstallArgs))
		if code != 0 || stderr != "" {
			t.Fatalf("no-load install: code=%d stderr=%q stdout=%q", code, stderr, stdout)
		}
		if len(fsys.files) == 0 {
			t.Fatal("no-load install wrote no files")
		}
		if len(runner.calls) != 0 {
			t.Fatalf("no-load install ran commands: %+v", runner.calls)
		}

		stdout, stderr, code = cfg.Run(sys, withArgs([]string{"install", "--backend", "launchd"}, cfg.ExtraInstallArgs))
		if code != 0 || stderr != "" {
			t.Fatalf("install: code=%d stderr=%q stdout=%q", code, stderr, stdout)
		}
		if len(runner.calls) == 0 {
			t.Fatal("install did not invoke launchctl")
		}

		for _, sub := range []string{"start", "stop", "restart"} {
			stdout, stderr, code = cfg.Run(sys, withArgs([]string{sub, "--backend", "launchd"}))
			if code != 0 || stderr != "" {
				t.Fatalf("%s: code=%d stderr=%q stdout=%q", sub, code, stderr, stdout)
			}
		}

		runner.onRun = func(name string, args []string, _ []byte) ([]byte, []byte, error) {
			if name == "launchctl" && len(args) > 0 && args[0] == "print" {
				return []byte("state = running\npid = 4242\nlast exit code = 0\n"), nil, nil
			}
			return nil, nil, nil
		}
		stdout, stderr, code = cfg.Run(sys, withArgs([]string{"status", "--backend", "launchd", "--json"}))
		if code != 0 || stderr != "" {
			t.Fatalf("status --json: code=%d stderr=%q stdout=%q", code, stderr, stdout)
		}
		var st Status
		if err := json.Unmarshal([]byte(stdout), &st); err != nil {
			t.Fatalf("decode status json: %v\n%s", err, stdout)
		}
		if st.Backend != BackendLaunchd || !st.Installed || !st.Running || st.PID != 4242 {
			t.Fatalf("status = %+v", st)
		}

		stdout, stderr, code = cfg.Run(sys, withArgs([]string{"uninstall", "--backend", "launchd"}))
		if code != 0 || stderr != "" {
			t.Fatalf("uninstall: code=%d stderr=%q stdout=%q", code, stderr, stdout)
		}
		if len(fsys.files) != 0 {
			t.Fatalf("files remained after uninstall: %v", fsys.files)
		}
	})

	t.Run("bad_usage_exits_2", func(t *testing.T) {
		sys, _, _ := newConformanceSystem("darwin")
		if _, _, code := cfg.Run(sys, []string{"bogus"}); code != 2 {
			t.Fatalf("unknown subcommand code=%d, want 2", code)
		}
		if _, _, code := cfg.Run(sys, withArgs([]string{"status", "extra"})); code != 2 {
			t.Fatalf("extra arg code=%d, want 2", code)
		}
	})
}

// RunCLIHelper is a small test convenience that executes c.Run and returns
// captured stdout, stderr, and exit code strings.
func RunCLIHelper(c CLI, args []string) (stdout, stderr string, code int) {
	var outBuf, errBuf bytes.Buffer
	code = c.Run(context.Background(), args, &outBuf, &errBuf)
	return outBuf.String(), errBuf.String(), code
}
