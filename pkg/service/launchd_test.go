package service

import (
	"context"
	"encoding/xml"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func assertValidXML(t *testing.T, content string) {
	t.Helper()
	dec := xml.NewDecoder(strings.NewReader(content))
	for {
		_, err := dec.Token()
		if err == io.EOF {
			return
		}
		if err != nil {
			t.Fatalf("invalid XML plist: %v\n%s", err, content)
		}
	}
}

func TestLaunchdRenderDaemon(t *testing.T) {
	fsys := newFakeFS()
	runner := newFakeRunner()
	b := NewLaunchd(&System{
		Env:    &fakeEnv{goos: "darwin", uid: 501, vars: map[string]string{"HOME": "/Users/alice"}},
		FS:     fsys,
		Runner: runner,
	})

	if b.Name() != BackendLaunchd {
		t.Fatalf("Name() = %q, want %q", b.Name(), BackendLaunchd)
	}
	if !b.Supports(ModeDaemon) || !b.Supports(ModeSchedule) {
		t.Fatalf("launchd must support both daemon and schedule modes")
	}

	tests := []struct {
		name        string
		spec        Spec
		wantPath    string
		wantSubstrs []string
		denySubstrs []string
	}{
		{
			name: "daemon always with full options and xml escaping",
			spec: Spec{
				Name:       "agentbus",
				Mode:       ModeDaemon,
				Args:       []string{"/usr/local/bin/agentbusd", "--flag", "a&b<c>"},
				WorkDir:    "/Users/alice/work & play",
				Env:        [][2]string{{"HOME", "/Users/alice"}, {"FILTER", "x<1&y>2"}},
				PreStart:   []string{"/bin/mkdir", "-p", "/tmp/my dir's"},
				StdoutPath: "/tmp/out.log",
				StderrPath: "/tmp/err.log",
				Restart:    RestartAlways,
				RestartSec: 5 * time.Second,
			},
			wantPath: "/Users/alice/Library/LaunchAgents/sh.chorong.agentbus.plist",
			wantSubstrs: []string{
				"<key>Label</key>\n  <string>sh.chorong.agentbus</string>",
				"<string>/bin/sh</string>",
				"<string>-c</string>",
				"<string>/bin/mkdir -p &#39;/tmp/my dir&#39;\\&#39;&#39;s&#39; &amp;&amp; exec &#34;$@&#34;</string>",
				"<string>/usr/local/bin/agentbusd</string>",
				"<string>a&amp;b&lt;c&gt;</string>",
				"<key>WorkingDirectory</key>\n  <string>/Users/alice/work &amp; play</string>",
				"<key>RunAtLoad</key>\n  <true/>",
				"<key>KeepAlive</key>\n  <true/>",
				"<key>ThrottleInterval</key>\n  <integer>5</integer>",
				"<key>StandardOutPath</key>\n  <string>/tmp/out.log</string>",
				"<key>StandardErrorPath</key>\n  <string>/tmp/err.log</string>",
				"<key>FILTER</key>\n    <string>x&lt;1&amp;y&gt;2</string>",
			},
		},
		{
			name: "daemon on-failure default and custom label",
			spec: Spec{
				Name:  "agentbus",
				Label: "com.agentbus.agentbusd",
				Mode:  ModeDaemon,
				Args:  []string{"/usr/local/bin/agentbusd"},
			},
			wantPath: "/Users/alice/Library/LaunchAgents/com.agentbus.agentbusd.plist",
			wantSubstrs: []string{
				"<key>Label</key>\n  <string>com.agentbus.agentbusd</string>",
				"<key>RunAtLoad</key>\n  <true/>",
				"<key>KeepAlive</key>\n  <dict>\n    <key>SuccessfulExit</key>\n    <false/>\n  </dict>",
			},
		},
		{
			name: "daemon restart never omits KeepAlive",
			spec: Spec{
				Name:    "oneshot-daemon",
				Mode:    ModeDaemon,
				Args:    []string{"/usr/local/bin/job"},
				Restart: RestartNever,
			},
			wantPath: "/Users/alice/Library/LaunchAgents/sh.chorong.oneshot-daemon.plist",
			wantSubstrs: []string{
				"<key>RunAtLoad</key>\n  <true/>",
			},
			denySubstrs: []string{
				"<key>KeepAlive</key>",
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			arts, err := b.Render(tc.spec)
			if err != nil {
				t.Fatalf("Render() error = %v", err)
			}
			if len(arts) != 1 {
				t.Fatalf("Render() len = %d, want 1", len(arts))
			}
			if arts[0].Path != tc.wantPath {
				t.Errorf("Path = %q, want %q", arts[0].Path, tc.wantPath)
			}
			assertValidXML(t, arts[0].Content)
			for _, sub := range tc.wantSubstrs {
				if !strings.Contains(arts[0].Content, sub) {
					t.Errorf("plist missing %q\nfull plist:\n%s", sub, arts[0].Content)
				}
			}
			for _, deny := range tc.denySubstrs {
				if strings.Contains(arts[0].Content, deny) {
					t.Errorf("plist unexpectedly contains %q\nfull plist:\n%s", deny, arts[0].Content)
				}
			}
		})
	}

	if len(fsys.writes) != 0 {
		t.Errorf("Render touched filesystem: %v", fsys.writes)
	}
	if len(runner.calls) != 0 {
		t.Errorf("Render invoked commands: %v", runner.calls)
	}
}

func TestLaunchdRenderSchedule(t *testing.T) {
	b := NewLaunchd(&System{
		Env: &fakeEnv{goos: "darwin", uid: 501, vars: map[string]string{"HOME": "/Users/alice"}},
		FS:  newFakeFS(),
	})

	t.Run("interval", func(t *testing.T) {
		arts, err := b.Render(Spec{
			Name:     "factory-tick",
			Mode:     ModeSchedule,
			Args:     []string{"/usr/local/bin/factory", "tick", "--apply"},
			Interval: 5 * time.Minute,
		})
		if err != nil {
			t.Fatalf("Render() error = %v", err)
		}
		assertValidXML(t, arts[0].Content)
		for _, want := range []string{
			"<key>RunAtLoad</key>\n  <false/>",
			"<key>StartInterval</key>\n  <integer>300</integer>",
		} {
			if !strings.Contains(arts[0].Content, want) {
				t.Errorf("plist missing %q\n%s", want, arts[0].Content)
			}
		}
		if strings.Contains(arts[0].Content, "KeepAlive") {
			t.Errorf("scheduled plist must not set KeepAlive")
		}
	})

	t.Run("cron single calendar dict", func(t *testing.T) {
		arts, err := b.Render(Spec{
			Name: "daily",
			Mode: ModeSchedule,
			Args: []string{"/usr/local/bin/decide", "digest"},
			Cron: "30 9 * * *",
		})
		if err != nil {
			t.Fatalf("Render() error = %v", err)
		}
		assertValidXML(t, arts[0].Content)
		want := "<key>StartCalendarInterval</key>\n  <dict>\n    <key>Hour</key>\n    <integer>9</integer>\n    <key>Minute</key>\n    <integer>30</integer>\n  </dict>"
		if !strings.Contains(arts[0].Content, want) {
			t.Errorf("plist missing %q\n%s", want, arts[0].Content)
		}
	})

	t.Run("cron every minute wildcard dict", func(t *testing.T) {
		arts, err := b.Render(Spec{
			Name: "every-min",
			Mode: ModeSchedule,
			Args: []string{"/bin/true"},
			Cron: "* * * * *",
		})
		if err != nil {
			t.Fatalf("Render() error = %v", err)
		}
		assertValidXML(t, arts[0].Content)
		if !strings.Contains(arts[0].Content, "<key>StartCalendarInterval</key>\n  <dict/>") {
			t.Errorf("expected empty <dict/> for * * * * *\n%s", arts[0].Content)
		}
	})

	t.Run("cron multiple entries array", func(t *testing.T) {
		arts, err := b.Render(Spec{
			Name: "weekdays",
			Mode: ModeSchedule,
			Args: []string{"/bin/true"},
			Cron: "0 9 * * 1-5",
		})
		if err != nil {
			t.Fatalf("Render() error = %v", err)
		}
		assertValidXML(t, arts[0].Content)
		if !strings.Contains(arts[0].Content, "<key>StartCalendarInterval</key>\n  <array>") {
			t.Errorf("expected <array> for 1-5 weekdays\n%s", arts[0].Content)
		}
		if strings.Count(arts[0].Content, "<key>Weekday</key>") != 5 {
			t.Errorf("expected 5 Weekday dicts\n%s", arts[0].Content)
		}
	})

	t.Run("cron dom and dow OR semantics", func(t *testing.T) {
		arts, err := b.Render(Spec{
			Name: "dom-or-dow",
			Mode: ModeSchedule,
			Args: []string{"/bin/true"},
			Cron: "0 8 1 * 1",
		})
		if err != nil {
			t.Fatalf("Render() error = %v", err)
		}
		assertValidXML(t, arts[0].Content)
		if strings.Count(arts[0].Content, "<key>Day</key>") != 1 || strings.Count(arts[0].Content, "<key>Weekday</key>") != 1 {
			t.Errorf("expected separate Day and Weekday dicts\n%s", arts[0].Content)
		}
	})

	t.Run("missing HOME returns error", func(t *testing.T) {
		noHome := NewLaunchd(&System{Env: &fakeEnv{goos: "darwin", uid: 501}})
		if _, err := noHome.Render(Spec{Name: "svc", Mode: ModeDaemon, Args: []string{"/bin/true"}}); err == nil {
			t.Fatal("expected error when HOME is empty")
		}
	})
}

func TestLaunchdLifecycle(t *testing.T) {
	ctx := context.Background()
	fsys := newFakeFS()
	runner := newFakeRunner()
	b := NewLaunchd(&System{
		Env:    &fakeEnv{goos: "darwin", uid: 501, vars: map[string]string{"HOME": "/Users/alice"}},
		FS:     fsys,
		Runner: runner,
	})

	spec := Spec{
		Name: "agentbus",
		Mode: ModeDaemon,
		Args: []string{"/usr/local/bin/agentbusd"},
	}
	plistPath := "/Users/alice/Library/LaunchAgents/sh.chorong.agentbus.plist"

	// NoLoad writes file without invoking launchctl.
	res, err := b.Install(ctx, spec, InstallOptions{NoLoad: true})
	if err != nil {
		t.Fatalf("Install(NoLoad) error = %v", err)
	}
	if !res.Changed || res.Loaded {
		t.Fatalf("Install(NoLoad) = %+v, want Changed=true Loaded=false", res)
	}
	if len(runner.calls) != 0 {
		t.Fatalf("NoLoad called launchctl: %v", runner.calls)
	}

	// Second install with same spec does not rewrite file, but does load.
	res, err = b.Install(ctx, spec, InstallOptions{})
	if err != nil {
		t.Fatalf("Install() error = %v", err)
	}
	if res.Changed || !res.Loaded {
		t.Fatalf("second Install() = %+v, want Changed=false Loaded=true", res)
	}
	if fsys.writes[plistPath] != 1 {
		t.Fatalf("WriteFileAtomic count = %d, want 1", fsys.writes[plistPath])
	}
	if len(runner.calls) != 2 ||
		runner.calls[0].String() != "launchctl bootout gui/501 "+plistPath ||
		runner.calls[1].String() != "launchctl bootstrap gui/501 "+plistPath {
		t.Fatalf("unexpected install commands: %v", runner.calls)
	}

	// Status when running.
	runner.calls = nil
	runner.runFn = func(_ context.Context, _ string, args []string, _ []byte) ([]byte, []byte, error) {
		if len(args) >= 2 && args[0] == "print" {
			return []byte("gui/501/sh.chorong.agentbus = {\n\tstate = running\n\tpid = 4242\n\tlast exit code = 0\n}\n"), nil, nil
		}
		return nil, nil, nil
	}
	st, err := b.Status(ctx, "agentbus")
	if err != nil {
		t.Fatalf("Status() error = %v", err)
	}
	if !st.Installed || !st.Enabled || !st.Running || st.PID != 4242 || st.LastExitCode == nil || *st.LastExitCode != 0 {
		t.Fatalf("Status() = %+v", st)
	}

	// Start when already loaded uses kickstart.
	runner.calls = nil
	if err := b.Start(ctx, "agentbus"); err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	if len(runner.calls) != 2 || runner.calls[1].String() != "launchctl kickstart gui/501/sh.chorong.agentbus" {
		t.Fatalf("Start(loaded) calls = %v", runner.calls)
	}

	// Restart uses kickstart -k.
	runner.calls = nil
	if err := b.Restart(ctx, "agentbus"); err != nil {
		t.Fatalf("Restart() error = %v", err)
	}
	if len(runner.calls) != 1 || runner.calls[0].String() != "launchctl kickstart -k gui/501/sh.chorong.agentbus" {
		t.Fatalf("Restart() calls = %v", runner.calls)
	}

	// Stop uses bootout.
	runner.calls = nil
	if err := b.Stop(ctx, "agentbus"); err != nil {
		t.Fatalf("Stop() error = %v", err)
	}
	if len(runner.calls) != 1 || runner.calls[0].String() != "launchctl bootout gui/501/sh.chorong.agentbus" {
		t.Fatalf("Stop() calls = %v", runner.calls)
	}

	// Status when installed but not loaded.
	runner.runFn = func(_ context.Context, _ string, args []string, _ []byte) ([]byte, []byte, error) {
		if len(args) >= 1 && args[0] == "print" {
			return nil, []byte("Could not find service"), errFakeExit
		}
		return nil, nil, nil
	}
	st, err = b.Status(ctx, "agentbus")
	if err != nil {
		t.Fatalf("Status(unloaded) error = %v", err)
	}
	if !st.Installed || st.Enabled || st.Running {
		t.Fatalf("Status(unloaded) = %+v", st)
	}

	// Start when unloaded uses bootstrap.
	runner.calls = nil
	if err := b.Start(ctx, "agentbus"); err != nil {
		t.Fatalf("Start(unloaded) error = %v", err)
	}
	if len(runner.calls) != 2 || runner.calls[1].String() != "launchctl bootstrap gui/501 "+plistPath {
		t.Fatalf("Start(unloaded) calls = %v", runner.calls)
	}

	// Uninstall removes plist and is idempotent.
	runner.calls = nil
	if err := b.Uninstall(ctx, "agentbus"); err != nil {
		t.Fatalf("Uninstall() error = %v", err)
	}
	if _, err := fsys.Stat(plistPath); err == nil {
		t.Fatalf("plist still exists after Uninstall")
	}
	if err := b.Uninstall(ctx, "agentbus"); err != nil {
		t.Fatalf("second Uninstall() error = %v", err)
	}

	// Error path: bootstrap failure propagates stderr.
	runner.runFn = func(_ context.Context, _ string, args []string, _ []byte) ([]byte, []byte, error) {
		if len(args) >= 1 && args[0] == "bootstrap" {
			return nil, []byte("Bootstrap failed: 5: Input/output error"), errFakeExit
		}
		return nil, nil, nil
	}
	if _, err := b.Install(ctx, spec, InstallOptions{}); err == nil || !strings.Contains(err.Error(), "Bootstrap failed") {
		t.Fatalf("expected bootstrap error with detail, got %v", err)
	}

	// Custom reverse-DNS label lifecycle works when addressed by label.
	runner.runFn = nil
	customSpec := Spec{
		Name:  "agentbus",
		Label: "com.agentbus.agentbusd",
		Mode:  ModeDaemon,
		Args:  []string{"/usr/local/bin/agentbusd"},
	}
	if _, err := b.Install(ctx, customSpec, InstallOptions{NoLoad: true}); err != nil {
		t.Fatalf("Install(custom label) error = %v", err)
	}
	runner.calls = nil
	if err := b.Restart(ctx, "com.agentbus.agentbusd"); err != nil {
		t.Fatalf("Restart(custom label) error = %v", err)
	}
	if len(runner.calls) != 1 || runner.calls[0].String() != "launchctl kickstart -k gui/501/com.agentbus.agentbusd" {
		t.Fatalf("Restart(custom label) calls = %v", runner.calls)
	}
}

func TestLaunchdRenderMaxLogBytes(t *testing.T) {
	b := NewLaunchd(&System{
		Env:    &fakeEnv{goos: "darwin", uid: 501, vars: map[string]string{"HOME": "/Users/alice"}},
		FS:     newFakeFS(),
		Runner: newFakeRunner(),
	})

	tests := []struct {
		name        string
		spec        Spec
		wantSubstrs []string
	}{
		{
			name: "stderr rotation without prestart",
			spec: Spec{
				Name:        "agentbus-outbox",
				Mode:        ModeDaemon,
				Args:        []string{"/usr/local/bin/agentbus", "outbox", "flush", "--watch"},
				StderrPath:  "/state/agentbus/outbox.log",
				MaxLogBytes: 1 << 20,
				Restart:     RestartAlways,
			},
			wantSubstrs: []string{
				"<string>/bin/sh</string>",
				"<string>-c</string>",
				"mv -f /state/agentbus/outbox.log /state/agentbus/outbox.log.1",
				"exec 2&gt;&gt;/state/agentbus/outbox.log",
				"1048576",
				"<key>StandardErrorPath</key>\n  <string>/state/agentbus/outbox.log</string>",
				"<string>/usr/local/bin/agentbus</string>",
			},
		},
		{
			name: "stderr rotation with prestart",
			spec: Spec{
				Name:        "agentbus-tunnel",
				Mode:        ModeDaemon,
				PreStart:    []string{"/bin/mkdir", "-p", "/rt/agentbus"},
				Args:        []string{"/usr/bin/ssh", "-N", "me@hub"},
				StderrPath:  "/state/agentbus/tunnel.log",
				MaxLogBytes: 1 << 20,
				Restart:     RestartAlways,
			},
			wantSubstrs: []string{
				"<string>/bin/sh</string>",
				"mv -f /state/agentbus/tunnel.log /state/agentbus/tunnel.log.1",
				"/bin/mkdir -p /rt/agentbus",
				"<key>StandardErrorPath</key>\n  <string>/state/agentbus/tunnel.log</string>",
				"<string>/usr/bin/ssh</string>",
			},
		},
		{
			name: "combined stdout and stderr rotation",
			spec: Spec{
				Name:        "combined",
				Mode:        ModeDaemon,
				Args:        []string{"/usr/local/bin/svc"},
				StdoutPath:  "/state/my dir/svc.log",
				StderrPath:  "/state/my dir/svc.log",
				MaxLogBytes: 4096,
			},
			wantSubstrs: []string{
				"mv -f &#39;/state/my dir/svc.log&#39; &#39;/state/my dir/svc.log.1&#39;",
				"exec &gt;&gt;&#39;/state/my dir/svc.log&#39; 2&gt;&amp;1",
				"4096",
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			arts, err := b.Render(tc.spec)
			if err != nil {
				t.Fatalf("Render() error = %v", err)
			}
			assertValidXML(t, arts[0].Content)
			for _, sub := range tc.wantSubstrs {
				if !strings.Contains(arts[0].Content, sub) {
					t.Errorf("plist missing %q\nfull plist:\n%s", sub, arts[0].Content)
				}
			}
		})
	}
}

func TestLaunchdLogRotationExecution(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state dir")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(dir, "tunnel.log")
	backupPath := logPath + ".1"
	preDir := filepath.Join(dir, "sock dir")

	runOnce := func(msg string) {
		t.Helper()
		spec := Spec{
			Name:        "agentbus-tunnel",
			Mode:        ModeDaemon,
			PreStart:    []string{"/bin/mkdir", "-p", preDir},
			Args:        []string{"/bin/sh", "-c", `printf '%s\n' "$1" >&2`, "child", msg},
			StderrPath:  logPath,
			MaxLogBytes: 32,
		}
		argv := launchdProgramArguments(spec)
		// Simulate launchd opening StandardErrorPath in append mode before exec.
		f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(argv[0], argv[1:]...) //nolint:gosec // test executes generated launchd wrapper
		cmd.Stderr = f
		err = cmd.Run()
		_ = f.Close()
		if err != nil {
			t.Fatalf("runOnce(%q) failed: %v", msg, err)
		}
	}

	// Run 1: under the limit, appends to tunnel.log with no backup.
	runOnce("first-short-line")
	if _, err := os.Stat(preDir); err != nil {
		t.Fatalf("PreStart did not create %s: %v", preDir, err)
	}
	if _, err := os.Stat(backupPath); err == nil {
		t.Fatal("rotated before reaching MaxLogBytes")
	}

	// Run 2: still under 32 bytes at start, pushes file over 32 bytes.
	runOnce("second-line-pushes-over-32-bytes")
	if _, err := os.Stat(backupPath); err == nil {
		t.Fatal("rotated before log exceeded MaxLogBytes prior to start")
	}

	// Run 3: starts with log >= 32 bytes, rotates to .1 and writes to fresh tunnel.log.
	runOnce("third-after-rotate")
	gotCur, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(gotCur) != "third-after-rotate\n" {
		t.Fatalf("current log = %q, want %q", gotCur, "third-after-rotate\n")
	}
	gotBackup, err := os.ReadFile(backupPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(gotBackup), "first-short-line") || !strings.Contains(string(gotBackup), "second-line-pushes-over-32-bytes") {
		t.Fatalf("backup log = %q, want prior runs", gotBackup)
	}

	// Run 4 & 5: flap again past MaxLogBytes; .1 is replaced so disk stays bounded.
	runOnce("fourth-line-pushes-over-32-bytes-again")
	runOnce("fifth-fresh")
	gotCur, err = os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(gotCur) != "fifth-fresh\n" {
		t.Fatalf("current log after second rotation = %q, want %q", gotCur, "fifth-fresh\n")
	}
	gotBackup, err = os.ReadFile(backupPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(gotBackup), "first-short-line") || !strings.Contains(string(gotBackup), "fourth-line-pushes-over-32-bytes-again") {
		t.Fatalf("backup log after second rotation = %q, want replaced backup", gotBackup)
	}
}
