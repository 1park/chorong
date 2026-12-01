package service

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

func TestResolveExplicitOverrides(t *testing.T) {
	ctx := context.Background()

	tests := []struct {
		name        string
		opts        ResolveOptions
		wantBackend string
		wantErrIs   error
		wantErrSub  string
	}{
		{
			name:        "explicit launchd on linux",
			opts:        ResolveOptions{Backend: "launchd", Mode: ModeDaemon, System: &System{Env: &fakeEnv{goos: "linux"}}},
			wantBackend: BackendLaunchd,
		},
		{
			name:        "explicit systemd on darwin",
			opts:        ResolveOptions{Backend: "systemd", Mode: ModeSchedule, System: &System{Env: &fakeEnv{goos: "darwin"}}},
			wantBackend: BackendSystemd,
		},
		{
			name:        "explicit cron for schedule",
			opts:        ResolveOptions{Backend: "cron", Mode: ModeSchedule, System: &System{Env: &fakeEnv{goos: "darwin"}}},
			wantBackend: BackendCron,
		},
		{
			name:        "explicit cron with empty mode",
			opts:        ResolveOptions{Backend: "cron", System: &System{Env: &fakeEnv{goos: "linux"}}},
			wantBackend: BackendCron,
		},
		{
			name:       "explicit cron rejects daemon mode",
			opts:       ResolveOptions{Backend: "cron", Mode: ModeDaemon, System: &System{Env: &fakeEnv{goos: "linux"}}},
			wantErrIs:  ErrUnsupportedMode,
			wantErrSub: "cron",
		},
		{
			name:       "unknown backend",
			opts:       ResolveOptions{Backend: "runit", Mode: ModeDaemon},
			wantErrSub: "unknown service backend",
		},
		{
			name:       "invalid mode",
			opts:       ResolveOptions{Backend: "auto", Mode: Mode("bogus")},
			wantErrSub: "invalid mode",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			b, err := Resolve(ctx, tc.opts)
			if tc.wantErrSub != "" || tc.wantErrIs != nil {
				if err == nil {
					t.Fatalf("Resolve() = %v, want error", b)
				}
				if tc.wantErrIs != nil && !errors.Is(err, tc.wantErrIs) {
					t.Errorf("Resolve() error = %v, want errors.Is(%v)", err, tc.wantErrIs)
				}
				if tc.wantErrSub != "" && !strings.Contains(strings.ToLower(err.Error()), strings.ToLower(tc.wantErrSub)) {
					t.Errorf("Resolve() error = %q, want substring %q", err.Error(), tc.wantErrSub)
				}
				return
			}
			if err != nil {
				t.Fatalf("Resolve() unexpected error = %v", err)
			}
			if b.Name() != tc.wantBackend {
				t.Errorf("Resolve().Name() = %q, want %q", b.Name(), tc.wantBackend)
			}
		})
	}
}

func TestResolveAutoDetection(t *testing.T) {
	ctx := context.Background()

	t.Run("darwin selects launchd when launchctl present", func(t *testing.T) {
		r := newFakeRunner()
		r.bins["launchctl"] = "/bin/launchctl"
		b, err := Resolve(ctx, ResolveOptions{
			Backend: BackendAuto,
			Mode:    ModeDaemon,
			System:  &System{Env: &fakeEnv{goos: "darwin"}, Runner: r},
		})
		if err != nil {
			t.Fatalf("Resolve() error = %v", err)
		}
		if b.Name() != BackendLaunchd {
			t.Fatalf("Name() = %q, want launchd", b.Name())
		}
	})

	t.Run("darwin errors with probed detail when launchctl missing", func(t *testing.T) {
		r := newFakeRunner()
		_, err := Resolve(ctx, ResolveOptions{
			Mode:   ModeDaemon,
			System: &System{Env: &fakeEnv{goos: "darwin"}, Runner: r},
		})
		if !errors.Is(err, ErrNoBackend) {
			t.Fatalf("Resolve() error = %v, want ErrNoBackend", err)
		}
		for _, sub := range []string{"launchd", "launchctl", "--backend", "foreground"} {
			if !strings.Contains(err.Error(), sub) {
				t.Errorf("error missing %q: %s", sub, err.Error())
			}
		}
	})

	t.Run("linux selects systemd when user manager reachable", func(t *testing.T) {
		r := newFakeRunner()
		r.bins["systemctl"] = "/usr/bin/systemctl"
		b, err := Resolve(ctx, ResolveOptions{
			Mode:   ModeDaemon,
			System: &System{Env: &fakeEnv{goos: "linux"}, Runner: r},
		})
		if err != nil {
			t.Fatalf("Resolve() error = %v", err)
		}
		if b.Name() != BackendSystemd {
			t.Fatalf("Name() = %q, want systemd", b.Name())
		}
		if len(r.calls) != 1 || r.calls[0].String() != "systemctl --user show-environment" {
			t.Fatalf("unexpected probe calls: %v", r.calls)
		}
	})

	t.Run("linux falls back to cron for ModeSchedule when systemd unreachable", func(t *testing.T) {
		r := newFakeRunner()
		r.bins["systemctl"] = "/usr/bin/systemctl"
		r.bins["crontab"] = "/usr/bin/crontab"
		r.runFn = func(_ context.Context, _ string, _ []string, _ []byte) ([]byte, []byte, error) {
			return nil, []byte("Failed to connect to bus"), errFakeExit
		}
		b, err := Resolve(ctx, ResolveOptions{
			Mode:   ModeSchedule,
			System: &System{Env: &fakeEnv{goos: "linux"}, Runner: r},
		})
		if err != nil {
			t.Fatalf("Resolve() error = %v", err)
		}
		if b.Name() != BackendCron {
			t.Fatalf("Name() = %q, want cron", b.Name())
		}
	})

	t.Run("linux ModeDaemon fails cleanly when systemd unreachable even if crontab exists", func(t *testing.T) {
		r := newFakeRunner()
		r.bins["systemctl"] = "/usr/bin/systemctl"
		r.bins["crontab"] = "/usr/bin/crontab"
		r.runFn = func(_ context.Context, _ string, _ []string, _ []byte) ([]byte, []byte, error) {
			return nil, []byte("Failed to connect to bus"), errFakeExit
		}
		_, err := Resolve(ctx, ResolveOptions{
			Mode:   ModeDaemon,
			System: &System{Env: &fakeEnv{goos: "linux"}, Runner: r},
		})
		if !errors.Is(err, ErrNoBackend) {
			t.Fatalf("Resolve() error = %v, want ErrNoBackend", err)
		}
		for _, sub := range []string{"systemd", "Failed to connect to bus", "cron", "--backend", "foreground"} {
			if !strings.Contains(err.Error(), sub) {
				t.Errorf("error missing %q: %s", sub, err.Error())
			}
		}
	})

	t.Run("linux container without systemd or cron lists both probed", func(t *testing.T) {
		r := newFakeRunner()
		_, err := Resolve(ctx, ResolveOptions{
			Mode:   ModeSchedule,
			System: &System{Env: &fakeEnv{goos: "linux"}, Runner: r},
		})
		if !errors.Is(err, ErrNoBackend) {
			t.Fatalf("Resolve() error = %v, want ErrNoBackend", err)
		}
		for _, sub := range []string{"systemd", "cron", "crontab"} {
			if !strings.Contains(err.Error(), sub) {
				t.Errorf("error missing %q: %s", sub, err.Error())
			}
		}
	})

	t.Run("freebsd selects cron for ModeSchedule and rejects ModeDaemon", func(t *testing.T) {
		r := newFakeRunner()
		r.bins["crontab"] = "/usr/bin/crontab"
		b, err := Resolve(ctx, ResolveOptions{
			Mode:   ModeSchedule,
			System: &System{Env: &fakeEnv{goos: "freebsd"}, Runner: r},
		})
		if err != nil {
			t.Fatalf("Resolve(freebsd, schedule) error = %v", err)
		}
		if b.Name() != BackendCron {
			t.Fatalf("Name() = %q, want cron", b.Name())
		}

		_, err = Resolve(ctx, ResolveOptions{
			Mode:   ModeDaemon,
			System: &System{Env: &fakeEnv{goos: "freebsd"}, Runner: r},
		})
		if !errors.Is(err, ErrNoBackend) {
			t.Fatalf("Resolve(freebsd, daemon) error = %v, want ErrNoBackend", err)
		}
	})

	t.Run("unsupported OS returns actionable error", func(t *testing.T) {
		_, err := Resolve(ctx, ResolveOptions{
			Mode:   ModeDaemon,
			System: &System{Env: &fakeEnv{goos: "windows"}, Runner: newFakeRunner()},
		})
		if !errors.Is(err, ErrNoBackend) {
			t.Fatalf("Resolve(windows) error = %v, want ErrNoBackend", err)
		}
		if !strings.Contains(err.Error(), "windows") {
			t.Errorf("error should name OS: %s", err.Error())
		}
	})
}

func TestWriteIfChangedOSFS(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "nested", "unit.service")
	fsys := osFS{}

	changed, err := writeIfChanged(fsys, path, []byte("hello\n"), 0o644)
	if err != nil || !changed {
		t.Fatalf("first writeIfChanged() = (%v, %v), want (true, nil)", changed, err)
	}
	changed, err = writeIfChanged(fsys, path, []byte("hello\n"), 0o644)
	if err != nil || changed {
		t.Fatalf("second writeIfChanged() = (%v, %v), want (false, nil)", changed, err)
	}
	changed, err = writeIfChanged(fsys, path, []byte("updated\n"), 0o644)
	if err != nil || !changed {
		t.Fatalf("third writeIfChanged() = (%v, %v), want (true, nil)", changed, err)
	}
	got, err := fsys.ReadFile(path)
	if err != nil || string(got) != "updated\n" {
		t.Fatalf("ReadFile() = (%q, %v), want (%q, nil)", string(got), err, "updated\n")
	}
}
