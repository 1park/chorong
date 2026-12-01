package service

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestCronRender(t *testing.T) {
	runner := newFakeRunner()
	b := NewCron(&System{Runner: runner})

	if b.Name() != BackendCron {
		t.Fatalf("Name() = %q, want %q", b.Name(), BackendCron)
	}
	if b.Supports(ModeDaemon) {
		t.Fatal("cron must not support ModeDaemon")
	}
	if !b.Supports(ModeSchedule) {
		t.Fatal("cron must support ModeSchedule")
	}

	t.Run("rejects ModeDaemon with ErrUnsupportedMode", func(t *testing.T) {
		_, err := b.Render(Spec{
			Name: "agentbus",
			Mode: ModeDaemon,
			Args: []string{"/usr/local/bin/agentbusd"},
		})
		if !errors.Is(err, ErrUnsupportedMode) {
			t.Fatalf("Render(ModeDaemon) error = %v, want ErrUnsupportedMode", err)
		}
	})

	t.Run("renders interval and quotes args env workdir percent", func(t *testing.T) {
		arts, err := b.Render(Spec{
			Name:        "factory-tick",
			Description: "Run factory tick",
			Mode:        ModeSchedule,
			Args:        []string{"/usr/local/bin/factory", "tick", "--msg", "50% done; it's $HOME"},
			WorkDir:     "/srv/my repo's dir",
			Env:         [][2]string{{"PATH", "/opt/bin:/usr/bin"}, {"GREET", "hi `world`"}},
			StdoutPath:  "/var/log/my out.log",
			StderrPath:  "/var/log/my err.log",
			Interval:    5 * time.Minute,
		})
		if err != nil {
			t.Fatalf("Render() error = %v", err)
		}
		if len(arts) != 1 || arts[0].Path != "crontab:factory-tick" {
			t.Fatalf("Render() = %+v", arts)
		}
		want := strings.Join([]string{
			"# chorong-service:begin factory-tick",
			"# Run factory tick",
			`*/5 * * * * cd '/srv/my repo'\''s dir' && PATH=/opt/bin:/usr/bin GREET='hi ` + "`world`" + `' /usr/local/bin/factory tick --msg '50\% done; it'\''s $HOME' >>'/var/log/my out.log' 2>>'/var/log/my err.log'`,
			"# chorong-service:end factory-tick",
			"",
		}, "\n")
		if arts[0].Content != want {
			t.Errorf("Render() mismatch\ngot:\n%s\nwant:\n%s", arts[0].Content, want)
		}
	})

	t.Run("renders prestart with env and combined redirect", func(t *testing.T) {
		arts, err := b.Render(Spec{
			Name:       "with-pre",
			Mode:       ModeSchedule,
			PreStart:   []string{"/bin/mkdir", "-p", "/tmp/work"},
			Args:       []string{"/usr/local/bin/job"},
			Env:        [][2]string{{"FOO", "bar baz"}},
			StdoutPath: "/tmp/job.log",
			StderrPath: "/tmp/job.log",
			Cron:       "0   */2   *  *  *",
		})
		if err != nil {
			t.Fatalf("Render() error = %v", err)
		}
		wantLine := `0 */2 * * * { FOO='bar baz'; export FOO; /bin/mkdir -p /tmp/work && /usr/local/bin/job; } >>/tmp/job.log 2>&1`
		if !strings.Contains(arts[0].Content, wantLine) {
			t.Errorf("Render() missing %q\ngot:\n%s", wantLine, arts[0].Content)
		}
	})

	t.Run("rejects non-whole-minute interval", func(t *testing.T) {
		_, err := b.Render(Spec{
			Name:     "bad-interval",
			Mode:     ModeSchedule,
			Args:     []string{"/bin/true"},
			Interval: 90 * time.Second,
		})
		if err == nil {
			t.Fatal("expected error for 90s interval on cron")
		}
	})

	if len(runner.calls) != 0 {
		t.Errorf("Render must not invoke crontab: %v", runner.calls)
	}
}

func TestCronLifecycleAndPreservation(t *testing.T) {
	ctx := context.Background()
	crontab := "# user header comment\nMAILTO=alice@example.com\n0 3 * * * /usr/local/bin/backup.sh\n"
	hasCrontab := false

	runner := newFakeRunner()
	runner.runFn = func(_ context.Context, name string, args []string, stdin []byte) ([]byte, []byte, error) {
		if name != "crontab" {
			return nil, nil, errFakeExit
		}
		if len(args) == 1 && args[0] == "-l" {
			if !hasCrontab {
				return nil, []byte("crontab: no crontab for alice\n"), errFakeExit
			}
			return []byte(crontab), nil, nil
		}
		if len(args) == 1 && args[0] == "-" {
			crontab = string(stdin)
			hasCrontab = true
			return nil, nil, nil
		}
		return nil, nil, errFakeExit
	}

	b := NewCron(&System{Runner: runner})

	specA := Spec{
		Name:     "factory-tick",
		Mode:     ModeSchedule,
		Args:     []string{"/usr/local/bin/factory", "tick", "--apply"},
		Interval: 5 * time.Minute,
	}
	specB := Spec{
		Name: "daily-digest",
		Mode: ModeSchedule,
		Args: []string{"/usr/local/bin/decide", "digest"},
		Cron: "0 9 * * 1-5",
	}

	// NoLoad does not call crontab.
	res, err := b.Install(ctx, specA, InstallOptions{NoLoad: true})
	if err != nil {
		t.Fatalf("Install(NoLoad) error = %v", err)
	}
	if res.Changed || res.Loaded || len(runner.calls) != 0 {
		t.Fatalf("Install(NoLoad) = %+v calls=%v", res, runner.calls)
	}

	// Install on empty crontab ("no crontab for alice").
	res, err = b.Install(ctx, specA, InstallOptions{})
	if err != nil {
		t.Fatalf("Install(empty) error = %v", err)
	}
	if !res.Changed || !res.Loaded {
		t.Fatalf("Install(empty) = %+v", res)
	}

	// Seed unrelated user entries and install specB alongside specA.
	crontab = "# user header\nMAILTO=alice@example.com\n" + crontab + "0 3 * * * /usr/local/bin/backup.sh\n"
	res, err = b.Install(ctx, specB, InstallOptions{})
	if err != nil {
		t.Fatalf("Install(specB) error = %v", err)
	}
	if !res.Changed || !res.Loaded {
		t.Fatalf("Install(specB) = %+v", res)
	}

	// Idempotent re-install of specA does NOT invoke `crontab -`.
	runner.calls = nil
	res, err = b.Install(ctx, specA, InstallOptions{})
	if err != nil {
		t.Fatalf("re-Install(specA) error = %v", err)
	}
	if res.Changed || !res.Loaded {
		t.Fatalf("re-Install(specA) = %+v, want Changed=false Loaded=true", res)
	}
	if len(runner.calls) != 1 || runner.calls[0].String() != "crontab -l" {
		t.Fatalf("idempotent re-install should only call crontab -l, got %v", runner.calls)
	}

	// Update specA in-place without disturbing unrelated lines or specB.
	specAUpdated := specA
	specAUpdated.Interval = 10 * time.Minute
	res, err = b.Install(ctx, specAUpdated, InstallOptions{})
	if err != nil {
		t.Fatalf("update Install(specA) error = %v", err)
	}
	if !res.Changed {
		t.Fatalf("expected Changed=true on update")
	}
	for _, want := range []string{
		"# user header",
		"MAILTO=alice@example.com",
		"*/10 * * * * /usr/local/bin/factory tick --apply",
		"0 3 * * * /usr/local/bin/backup.sh",
		"0 9 * * 1-5 /usr/local/bin/decide digest",
	} {
		if !strings.Contains(crontab, want) {
			t.Errorf("crontab missing %q\n%s", want, crontab)
		}
	}
	if strings.Contains(crontab, "*/5 * * * *") {
		t.Errorf("old specA schedule still present\n%s", crontab)
	}

	// Status reports installed schedule.
	st, err := b.Status(ctx, "factory-tick")
	if err != nil {
		t.Fatalf("Status() error = %v", err)
	}
	if !st.Installed || !st.Enabled || st.Running || !strings.Contains(st.Detail, "*/10 * * * *") {
		t.Fatalf("Status() = %+v", st)
	}

	// Start/Stop/Restart return ErrUnsupportedOperation.
	for _, fn := range []func(context.Context, string) error{b.Start, b.Stop, b.Restart} {
		if err := fn(ctx, "factory-tick"); !errors.Is(err, ErrUnsupportedOperation) {
			t.Fatalf("expected ErrUnsupportedOperation, got %v", err)
		}
	}

	// Uninstall specA preserves user lines and specB.
	if err := b.Uninstall(ctx, "factory-tick"); err != nil {
		t.Fatalf("Uninstall(specA) error = %v", err)
	}
	if strings.Contains(crontab, "factory-tick") {
		t.Errorf("factory-tick still in crontab:\n%s", crontab)
	}
	for _, want := range []string{
		"# user header",
		"MAILTO=alice@example.com",
		"0 3 * * * /usr/local/bin/backup.sh",
		"# chorong-service:begin daily-digest",
		"0 9 * * 1-5 /usr/local/bin/decide digest",
		"# chorong-service:end daily-digest",
	} {
		if !strings.Contains(crontab, want) {
			t.Errorf("Uninstall disturbed unrelated line %q\n%s", want, crontab)
		}
	}

	// Status after uninstall.
	st, err = b.Status(ctx, "factory-tick")
	if err != nil {
		t.Fatalf("Status(uninstalled) error = %v", err)
	}
	if st.Installed || st.Enabled {
		t.Fatalf("Status(uninstalled) = %+v", st)
	}

	// Uninstall when already absent is a no-op (no crontab - write).
	runner.calls = nil
	if err := b.Uninstall(ctx, "factory-tick"); err != nil {
		t.Fatalf("second Uninstall() error = %v", err)
	}
	if len(runner.calls) != 1 || runner.calls[0].String() != "crontab -l" {
		t.Fatalf("Uninstall(absent) calls = %v", runner.calls)
	}

	// Malformed marker block returns error without writing crontab.
	crontab = "# chorong-service:begin broken\n*/5 * * * * /bin/true\n"
	runner.calls = nil
	if err := b.Uninstall(ctx, "broken"); err == nil || !strings.Contains(err.Error(), "unmatched begin marker") {
		t.Fatalf("expected unmatched marker error, got %v", err)
	}
	if len(runner.calls) != 1 {
		t.Fatalf("malformed crontab must not write back: %v", runner.calls)
	}

	// Error path: non-"no crontab" error from crontab -l is returned.
	runner.runFn = func(_ context.Context, _ string, _ []string, _ []byte) ([]byte, []byte, error) {
		return nil, []byte("You are not allowed to use this program (crontab)"), errFakeExit
	}
	if _, err := b.Status(ctx, "daily-digest"); err == nil || !strings.Contains(err.Error(), "not allowed") {
		t.Fatalf("expected permission error, got %v", err)
	}
}
