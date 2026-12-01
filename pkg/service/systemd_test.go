package service

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestSystemdRender(t *testing.T) {
	fsys := newFakeFS()
	runner := newFakeRunner()
	b := NewSystemd(&System{
		Env: &fakeEnv{
			goos: "linux",
			uid:  1000,
			vars: map[string]string{
				"HOME":            "/home/alice",
				"XDG_CONFIG_HOME": "/home/alice/.xdg",
			},
		},
		FS:     fsys,
		Runner: runner,
	})

	if b.Name() != BackendSystemd {
		t.Fatalf("Name() = %q, want %q", b.Name(), BackendSystemd)
	}
	if !b.Supports(ModeDaemon) || !b.Supports(ModeSchedule) {
		t.Fatalf("systemd must support both daemon and schedule modes")
	}

	t.Run("daemon with XDG_CONFIG_HOME and full options", func(t *testing.T) {
		arts, err := b.Render(Spec{
			Name:        "agentbus",
			Description: "AgentBus daemon 100%",
			Mode:        ModeDaemon,
			Args:        []string{"/usr/local/bin/agentbusd", "--msg", `hello "world" %u`},
			WorkDir:     "/srv/my app",
			Env: [][2]string{
				{"HOME", "/home/alice"},
				{"GREETING", `hi "there" 50%`},
			},
			PreStart:   []string{"/bin/mkdir", "-p", "/run/user/1000/agent bus"},
			StdoutPath: "/var/log/agentbus.out",
			StderrPath: "/var/log/agentbus.err",
			Restart:    RestartAlways,
			RestartSec: 5 * time.Second,
			After:      []string{"network-online.target", "herdr.service"},
		})
		if err != nil {
			t.Fatalf("Render() error = %v", err)
		}
		if len(arts) != 1 {
			t.Fatalf("Render() len = %d, want 1", len(arts))
		}
		wantPath := "/home/alice/.xdg/systemd/user/agentbus.service"
		if arts[0].Path != wantPath {
			t.Errorf("Path = %q, want %q", arts[0].Path, wantPath)
		}
		for _, want := range []string{
			"Description=AgentBus daemon 100%%",
			"After=network-online.target herdr.service",
			"Wants=network-online.target herdr.service",
			`WorkingDirectory="/srv/my app"`,
			`ExecStartPre=/bin/mkdir -p "/run/user/1000/agent bus"`,
			`ExecStart=/usr/local/bin/agentbusd --msg "hello \"world\" %%u"`,
			"Restart=always",
			"RestartSec=5",
			"StandardOutput=append:/var/log/agentbus.out",
			"StandardError=append:/var/log/agentbus.err",
			"Environment=HOME=/home/alice",
			`Environment="GREETING=hi \"there\" 50%%"`,
			"[Install]\nWantedBy=default.target",
		} {
			if !strings.Contains(arts[0].Content, want) {
				t.Errorf("service unit missing %q\n%s", want, arts[0].Content)
			}
		}
	})

	t.Run("daemon restart never renders Restart=no", func(t *testing.T) {
		arts, err := b.Render(Spec{
			Name:    "svc",
			Mode:    ModeDaemon,
			Args:    []string{"/bin/true"},
			Restart: RestartNever,
		})
		if err != nil {
			t.Fatalf("Render() error = %v", err)
		}
		if !strings.Contains(arts[0].Content, "Restart=no\n") {
			t.Errorf("expected Restart=no\n%s", arts[0].Content)
		}
	})

	t.Run("schedule with interval pairs oneshot service and timer", func(t *testing.T) {
		homeOnly := NewSystemd(&System{
			Env: &fakeEnv{goos: "linux", vars: map[string]string{"HOME": "/home/bob"}},
		})
		arts, err := homeOnly.Render(Spec{
			Name:     "factory-tick",
			Mode:     ModeSchedule,
			Args:     []string{"/usr/local/bin/factory", "tick", "--apply"},
			Interval: 5 * time.Minute,
		})
		if err != nil {
			t.Fatalf("Render() error = %v", err)
		}
		if len(arts) != 2 {
			t.Fatalf("Render() len = %d, want 2", len(arts))
		}
		if arts[0].Path != "/home/bob/.config/systemd/user/factory-tick.service" {
			t.Errorf("service path = %q", arts[0].Path)
		}
		if arts[1].Path != "/home/bob/.config/systemd/user/factory-tick.timer" {
			t.Errorf("timer path = %q", arts[1].Path)
		}
		if !strings.Contains(arts[0].Content, "Type=oneshot\n") {
			t.Errorf("expected Type=oneshot\n%s", arts[0].Content)
		}
		if strings.Contains(arts[0].Content, "[Install]") {
			t.Errorf("scheduled .service should not contain [Install]\n%s", arts[0].Content)
		}
		for _, want := range []string{
			"OnActiveSec=5m",
			"OnUnitActiveSec=5m",
			"Persistent=true",
			"Unit=factory-tick.service",
			"WantedBy=timers.target",
		} {
			if !strings.Contains(arts[1].Content, want) {
				t.Errorf("timer unit missing %q\n%s", want, arts[1].Content)
			}
		}
	})

	t.Run("schedule with cron renders OnCalendar", func(t *testing.T) {
		arts, err := b.Render(Spec{
			Name: "weekday-digest",
			Mode: ModeSchedule,
			Args: []string{"/usr/local/bin/decide", "digest"},
			Cron: "30 9 * * 1-5",
		})
		if err != nil {
			t.Fatalf("Render() error = %v", err)
		}
		if !strings.Contains(arts[1].Content, "OnCalendar=Mon..Fri *-*-* 09:30:00\n") {
			t.Errorf("unexpected OnCalendar\n%s", arts[1].Content)
		}
	})

	t.Run("schedule with dom and dow emits two OnCalendar lines", func(t *testing.T) {
		arts, err := b.Render(Spec{
			Name: "dom-dow",
			Mode: ModeSchedule,
			Args: []string{"/bin/true"},
			Cron: "0 8 1,15 * 1",
		})
		if err != nil {
			t.Fatalf("Render() error = %v", err)
		}
		if !strings.Contains(arts[1].Content, "OnCalendar=*-*-01,15 08:00:00\n") ||
			!strings.Contains(arts[1].Content, "OnCalendar=Mon *-*-* 08:00:00\n") {
			t.Errorf("expected two OnCalendar lines for dom+dow OR semantics\n%s", arts[1].Content)
		}
	})

	if len(fsys.writes) != 0 || len(runner.calls) != 0 {
		t.Errorf("Render must not touch disk or commands: writes=%v calls=%v", fsys.writes, runner.calls)
	}
}

func TestSystemdLifecycle(t *testing.T) {
	ctx := context.Background()
	fsys := newFakeFS()
	runner := newFakeRunner()
	b := NewSystemd(&System{
		Env:    &fakeEnv{goos: "linux", uid: 1000, vars: map[string]string{"HOME": "/home/alice"}},
		FS:     fsys,
		Runner: runner,
	})

	schedSpec := Spec{
		Name:     "factory-tick",
		Mode:     ModeSchedule,
		Args:     []string{"/usr/local/bin/factory", "tick", "--apply"},
		Interval: 5 * time.Minute,
	}
	svcPath := "/home/alice/.config/systemd/user/factory-tick.service"
	timerPath := "/home/alice/.config/systemd/user/factory-tick.timer"

	// Install NoLoad.
	res, err := b.Install(ctx, schedSpec, InstallOptions{NoLoad: true})
	if err != nil {
		t.Fatalf("Install(NoLoad) error = %v", err)
	}
	if !res.Changed || res.Loaded || len(runner.calls) != 0 {
		t.Fatalf("Install(NoLoad) = %+v, calls = %v", res, runner.calls)
	}

	// Second install is idempotent on disk and loads timer unit.
	res, err = b.Install(ctx, schedSpec, InstallOptions{})
	if err != nil {
		t.Fatalf("Install() error = %v", err)
	}
	if res.Changed || !res.Loaded {
		t.Fatalf("second Install() = %+v, want Changed=false Loaded=true", res)
	}
	if fsys.writes[svcPath] != 1 || fsys.writes[timerPath] != 1 {
		t.Fatalf("unexpected write counts: %v", fsys.writes)
	}
	if len(runner.calls) != 2 ||
		runner.calls[0].String() != "systemctl --user daemon-reload" ||
		runner.calls[1].String() != "systemctl --user enable --now factory-tick.timer" {
		t.Fatalf("unexpected install commands: %v", runner.calls)
	}

	// Start/Stop/Restart target the .timer unit when present.
	runner.calls = nil
	if err := b.Start(ctx, "factory-tick"); err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	if err := b.Stop(ctx, "factory-tick"); err != nil {
		t.Fatalf("Stop() error = %v", err)
	}
	if err := b.Restart(ctx, "factory-tick"); err != nil {
		t.Fatalf("Restart() error = %v", err)
	}
	wantCalls := []string{
		"systemctl --user start factory-tick.timer",
		"systemctl --user stop factory-tick.timer",
		"systemctl --user restart factory-tick.timer",
	}
	if len(runner.calls) != len(wantCalls) {
		t.Fatalf("calls = %v, want %v", runner.calls, wantCalls)
	}
	for i, want := range wantCalls {
		if runner.calls[i].String() != want {
			t.Errorf("call[%d] = %q, want %q", i, runner.calls[i].String(), want)
		}
	}

	// Status parses systemctl show properties.
	runner.runFn = func(_ context.Context, _ string, args []string, _ []byte) ([]byte, []byte, error) {
		if len(args) >= 2 && args[1] == "show" {
			return []byte("LoadState=loaded\nUnitFileState=enabled\nActiveState=active\nSubState=waiting\nMainPID=0\nExecMainStatus=0\n"), nil, nil
		}
		return nil, nil, nil
	}
	st, err := b.Status(ctx, "factory-tick")
	if err != nil {
		t.Fatalf("Status() error = %v", err)
	}
	if !st.Installed || !st.Enabled || !st.Running || len(st.UnitPaths) != 2 || st.Detail != "active (waiting)" || st.LastExitCode == nil || *st.LastExitCode != 0 {
		t.Fatalf("Status() = %+v", st)
	}

	// Uninstall disables timer, deletes both files, and reloads daemon.
	runner.runFn = nil
	runner.calls = nil
	if err := b.Uninstall(ctx, "factory-tick"); err != nil {
		t.Fatalf("Uninstall() error = %v", err)
	}
	if len(runner.calls) != 2 ||
		runner.calls[0].String() != "systemctl --user disable --now factory-tick.timer" ||
		runner.calls[1].String() != "systemctl --user daemon-reload" {
		t.Fatalf("Uninstall() calls = %v", runner.calls)
	}
	if _, err := fsys.Stat(svcPath); err == nil {
		t.Fatalf("service file still exists")
	}
	if _, err := fsys.Stat(timerPath); err == nil {
		t.Fatalf("timer file still exists")
	}

	// Status when not installed does not invoke systemctl.
	runner.calls = nil
	st, err = b.Status(ctx, "factory-tick")
	if err != nil {
		t.Fatalf("Status(missing) error = %v", err)
	}
	if st.Installed || st.Running || len(runner.calls) != 0 {
		t.Fatalf("Status(missing) = %+v, calls = %v", st, runner.calls)
	}

	// Error path: daemon-reload failure surfaces stderr.
	runner.runFn = func(_ context.Context, _ string, args []string, _ []byte) ([]byte, []byte, error) {
		return nil, []byte("Failed to connect to bus"), errFakeExit
	}
	if _, err := b.Install(ctx, schedSpec, InstallOptions{}); err == nil || !strings.Contains(err.Error(), "Failed to connect to bus") {
		t.Fatalf("expected daemon-reload error, got %v", err)
	}
}
