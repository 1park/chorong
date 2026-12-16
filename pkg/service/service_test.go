package service

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestSpecValidate(t *testing.T) {
	tests := []struct {
		name    string
		spec    Spec
		wantErr string
	}{
		{
			name: "valid daemon minimal",
			spec: Spec{
				Name: "agentbus",
				Mode: ModeDaemon,
				Args: []string{"/usr/local/bin/agentbusd"},
			},
		},
		{
			name: "valid daemon full",
			spec: Spec{
				Name:        "chorong-factory.v1_test",
				Label:       "sh.chorong.factory",
				Description: "Factory runner",
				Mode:        ModeDaemon,
				Args:        []string{"/usr/local/bin/factory", "run", "--apply"},
				WorkDir:     "/srv/chorong",
				Env:         [][2]string{{"HOME", "/home/alice"}, {"PATH", "/usr/local/bin:/usr/bin:/bin"}},
				PreStart:    []string{"/bin/mkdir", "-p", "/tmp/run"},
				StdoutPath:  "/tmp/factory.out",
				StderrPath:  "/tmp/factory.err",
				MaxLogBytes: 1 << 20,
				Restart:     RestartAlways,
				RestartSec:  5 * time.Second,
				After:       []string{"network-online.target", "herdr.service"},
			},
		},
		{
			name: "valid daemon restart on-failure",
			spec: Spec{
				Name:    "svc",
				Mode:    ModeDaemon,
				Args:    []string{"/bin/true"},
				Restart: RestartOnFailure,
			},
		},
		{
			name: "valid daemon restart never",
			spec: Spec{
				Name:    "svc",
				Mode:    ModeDaemon,
				Args:    []string{"/bin/true"},
				Restart: RestartNever,
			},
		},
		{
			name: "valid schedule with interval",
			spec: Spec{
				Name:     "factory-tick",
				Mode:     ModeSchedule,
				Args:     []string{"/usr/local/bin/factory", "tick", "--apply"},
				Interval: 5 * time.Minute,
			},
		},
		{
			name: "valid schedule with exact 1m interval",
			spec: Spec{
				Name:     "factory-tick",
				Mode:     ModeSchedule,
				Args:     []string{"/usr/local/bin/factory", "tick"},
				Interval: time.Minute,
			},
		},
		{
			name: "valid schedule with cron",
			spec: Spec{
				Name: "daily-digest",
				Mode: ModeSchedule,
				Args: []string{"/usr/local/bin/decide", "digest"},
				Cron: "0 9 * * 1-5",
			},
		},
		{
			name: "valid schedule with complex cron",
			spec: Spec{
				Name: "complex-cron",
				Mode: ModeSchedule,
				Args: []string{"/bin/echo", "hi"},
				Cron: "*/15 8-18 1,15 1-12/3 0,7",
			},
		},
		{
			name: "valid schedule with named months and weekdays",
			spec: Spec{
				Name: "named-cron",
				Mode: ModeSchedule,
				Args: []string{"/bin/echo", "hi"},
				Cron: "30 6 * jan,jun mon-fri",
			},
		},
		{
			name: "empty name",
			spec: Spec{
				Mode: ModeDaemon,
				Args: []string{"/bin/true"},
			},
			wantErr: "name",
		},
		{
			name: "invalid name uppercase",
			spec: Spec{
				Name: "BadName",
				Mode: ModeDaemon,
				Args: []string{"/bin/true"},
			},
			wantErr: "name",
		},
		{
			name: "invalid name leading dot",
			spec: Spec{
				Name: ".hidden",
				Mode: ModeDaemon,
				Args: []string{"/bin/true"},
			},
			wantErr: "name",
		},
		{
			name: "invalid name leading hyphen",
			spec: Spec{
				Name: "-dash",
				Mode: ModeDaemon,
				Args: []string{"/bin/true"},
			},
			wantErr: "name",
		},
		{
			name: "invalid name slash",
			spec: Spec{
				Name: "a/b",
				Mode: ModeDaemon,
				Args: []string{"/bin/true"},
			},
			wantErr: "name",
		},
		{
			name: "invalid label with slash",
			spec: Spec{
				Name:  "good",
				Label: "com/bad",
				Mode:  ModeDaemon,
				Args:  []string{"/bin/true"},
			},
			wantErr: "label",
		},
		{
			name: "empty args",
			spec: Spec{
				Name: "good",
				Mode: ModeDaemon,
			},
			wantErr: "args",
		},
		{
			name: "empty executable arg",
			spec: Spec{
				Name: "good",
				Mode: ModeDaemon,
				Args: []string{"   ", "arg1"},
			},
			wantErr: "args",
		},
		{
			name: "newline in arg",
			spec: Spec{
				Name: "good",
				Mode: ModeDaemon,
				Args: []string{"/bin/echo", "bad\nline"},
			},
			wantErr: "args",
		},
		{
			name: "empty prestart executable",
			spec: Spec{
				Name:     "good",
				Mode:     ModeDaemon,
				Args:     []string{"/bin/true"},
				PreStart: []string{""},
			},
			wantErr: "pre-start",
		},
		{
			name: "invalid env key",
			spec: Spec{
				Name: "good",
				Mode: ModeDaemon,
				Args: []string{"/bin/true"},
				Env:  [][2]string{{"BAD=KEY", "val"}},
			},
			wantErr: "env",
		},
		{
			name: "newline in env value",
			spec: Spec{
				Name: "good",
				Mode: ModeDaemon,
				Args: []string{"/bin/true"},
				Env:  [][2]string{{"FOO", "bar\nbaz"}},
			},
			wantErr: "env",
		},
		{
			name: "newline in workdir",
			spec: Spec{
				Name:    "good",
				Mode:    ModeDaemon,
				Args:    []string{"/bin/true"},
				WorkDir: "/tmp/a\nb",
			},
			wantErr: "work",
		},
		{
			name: "negative max log bytes",
			spec: Spec{
				Name:        "good",
				Mode:        ModeDaemon,
				Args:        []string{"/bin/true"},
				StderrPath:  "/tmp/err.log",
				MaxLogBytes: -1,
			},
			wantErr: "max log bytes",
		},
		{
			name: "missing mode",
			spec: Spec{
				Name: "good",
				Args: []string{"/bin/true"},
			},
			wantErr: "mode",
		},
		{
			name: "unknown mode",
			spec: Spec{
				Name: "good",
				Mode: Mode("oneshot"),
				Args: []string{"/bin/true"},
			},
			wantErr: "mode",
		},
		{
			name: "daemon with interval",
			spec: Spec{
				Name:     "good",
				Mode:     ModeDaemon,
				Args:     []string{"/bin/true"},
				Interval: 5 * time.Minute,
			},
			wantErr: "interval",
		},
		{
			name: "daemon with cron",
			spec: Spec{
				Name: "good",
				Mode: ModeDaemon,
				Args: []string{"/bin/true"},
				Cron: "*/5 * * * *",
			},
			wantErr: "cron",
		},
		{
			name: "daemon with invalid restart policy",
			spec: Spec{
				Name:    "good",
				Mode:    ModeDaemon,
				Args:    []string{"/bin/true"},
				Restart: RestartPolicy("sometimes"),
			},
			wantErr: "restart",
		},
		{
			name: "daemon with negative restart sec",
			spec: Spec{
				Name:       "good",
				Mode:       ModeDaemon,
				Args:       []string{"/bin/true"},
				RestartSec: -time.Second,
			},
			wantErr: "restart",
		},
		{
			name: "schedule without interval or cron",
			spec: Spec{
				Name: "good",
				Mode: ModeSchedule,
				Args: []string{"/bin/true"},
			},
			wantErr: "interval or cron",
		},
		{
			name: "schedule with both interval and cron",
			spec: Spec{
				Name:     "good",
				Mode:     ModeSchedule,
				Args:     []string{"/bin/true"},
				Interval: 5 * time.Minute,
				Cron:     "*/5 * * * *",
			},
			wantErr: "mutually exclusive",
		},
		{
			name: "schedule with interval below 1m",
			spec: Spec{
				Name:     "good",
				Mode:     ModeSchedule,
				Args:     []string{"/bin/true"},
				Interval: 59 * time.Second,
			},
			wantErr: "1m",
		},
		{
			name: "schedule with negative interval",
			spec: Spec{
				Name:     "good",
				Mode:     ModeSchedule,
				Args:     []string{"/bin/true"},
				Interval: -5 * time.Minute,
			},
			wantErr: "1m",
		},
		{
			name: "schedule with restart policy",
			spec: Spec{
				Name:     "good",
				Mode:     ModeSchedule,
				Args:     []string{"/bin/true"},
				Interval: 5 * time.Minute,
				Restart:  RestartAlways,
			},
			wantErr: "restart",
		},
		{
			name: "schedule with restart sec",
			spec: Spec{
				Name:       "good",
				Mode:       ModeSchedule,
				Args:       []string{"/bin/true"},
				Interval:   5 * time.Minute,
				RestartSec: 5 * time.Second,
			},
			wantErr: "restart",
		},
		{
			name: "cron too few fields",
			spec: Spec{
				Name: "good",
				Mode: ModeSchedule,
				Args: []string{"/bin/true"},
				Cron: "* * * *",
			},
			wantErr: "5 fields",
		},
		{
			name: "cron too many fields",
			spec: Spec{
				Name: "good",
				Mode: ModeSchedule,
				Args: []string{"/bin/true"},
				Cron: "0 * * * * *",
			},
			wantErr: "5 fields",
		},
		{
			name: "cron minute out of range",
			spec: Spec{
				Name: "good",
				Mode: ModeSchedule,
				Args: []string{"/bin/true"},
				Cron: "60 * * * *",
			},
			wantErr: "minute",
		},
		{
			name: "cron hour out of range",
			spec: Spec{
				Name: "good",
				Mode: ModeSchedule,
				Args: []string{"/bin/true"},
				Cron: "0 24 * * *",
			},
			wantErr: "hour",
		},
		{
			name: "cron dom zero",
			spec: Spec{
				Name: "good",
				Mode: ModeSchedule,
				Args: []string{"/bin/true"},
				Cron: "0 0 0 * *",
			},
			wantErr: "day-of-month",
		},
		{
			name: "cron month 13",
			spec: Spec{
				Name: "good",
				Mode: ModeSchedule,
				Args: []string{"/bin/true"},
				Cron: "0 0 1 13 *",
			},
			wantErr: "month",
		},
		{
			name: "cron dow 8",
			spec: Spec{
				Name: "good",
				Mode: ModeSchedule,
				Args: []string{"/bin/true"},
				Cron: "0 0 * * 8",
			},
			wantErr: "day-of-week",
		},
		{
			name: "cron zero step",
			spec: Spec{
				Name: "good",
				Mode: ModeSchedule,
				Args: []string{"/bin/true"},
				Cron: "*/0 * * * *",
			},
			wantErr: "step",
		},
		{
			name: "cron reversed range",
			spec: Spec{
				Name: "good",
				Mode: ModeSchedule,
				Args: []string{"/bin/true"},
				Cron: "10-5 * * * *",
			},
			wantErr: "range",
		},
		{
			name: "cron trailing comma",
			spec: Spec{
				Name: "good",
				Mode: ModeSchedule,
				Args: []string{"/bin/true"},
				Cron: "1,2, * * * *",
			},
			wantErr: "minute",
		},
		{
			name: "invalid after unit with space",
			spec: Spec{
				Name:  "good",
				Mode:  ModeDaemon,
				Args:  []string{"/bin/true"},
				After: []string{"bad unit.service"},
			},
			wantErr: "after",
		},
		{
			name: "newline in stdout path",
			spec: Spec{
				Name:       "good",
				Mode:       ModeDaemon,
				Args:       []string{"/bin/true"},
				StdoutPath: "/tmp/a\nb.log",
			},
			wantErr: "stdout",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.spec.Validate()
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("Validate() unexpected error = %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("Validate() = nil, want error containing %q", tc.wantErr)
			}
			if !strings.Contains(strings.ToLower(err.Error()), strings.ToLower(tc.wantErr)) {
				t.Errorf("Validate() error = %q, want substring %q", err.Error(), tc.wantErr)
			}
		})
	}
}

func TestSpecDefaults(t *testing.T) {
	s := Spec{Name: "chorong-factory", Mode: ModeDaemon, Args: []string{"/bin/true"}}
	if got := s.EffectiveLabel(); got != "sh.chorong.chorong-factory" {
		t.Errorf("EffectiveLabel() = %q, want %q", got, "sh.chorong.chorong-factory")
	}
	s.Label = "com.example.custom"
	if got := s.EffectiveLabel(); got != "com.example.custom" {
		t.Errorf("EffectiveLabel() = %q, want %q", got, "com.example.custom")
	}
	if got := s.EffectiveRestart(); got != RestartOnFailure {
		t.Errorf("EffectiveRestart() = %q, want %q", got, RestartOnFailure)
	}
	s.Restart = RestartAlways
	if got := s.EffectiveRestart(); got != RestartAlways {
		t.Errorf("EffectiveRestart() = %q, want %q", got, RestartAlways)
	}
}

func TestConfigValidate(t *testing.T) {
	tests := []struct {
		name    string
		backend string
		wantErr bool
	}{
		{name: "empty", backend: ""},
		{name: "auto", backend: "auto"},
		{name: "launchd", backend: "launchd"},
		{name: "systemd", backend: "systemd"},
		{name: "cron", backend: "cron"},
		{name: "case insensitive", backend: "Systemd"},
		{name: "unknown", backend: "upstart", wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := (Config{Backend: tc.backend}).Validate()
			if (err != nil) != tc.wantErr {
				t.Fatalf("Config{%q}.Validate() error = %v, wantErr %v", tc.backend, err, tc.wantErr)
			}
		})
	}
}

func TestEnvHelpers(t *testing.T) {
	t.Run("BuildPATH deduplicates and appends fallbacks", func(t *testing.T) {
		got := BuildPATH("/opt/homebrew/bin::/usr/bin:/opt/homebrew/bin", "/Users/alice/go/bin", "/usr/bin")
		want := "/Users/alice/go/bin:/usr/bin:/opt/homebrew/bin:/usr/local/bin:/bin:/usr/sbin:/sbin"
		if got != want {
			t.Errorf("BuildPATH() = %q, want %q", got, want)
		}
	})

	t.Run("CapturePATH reads caller PATH from env", func(t *testing.T) {
		env := []string{"HOME=/Users/alice", "PATH=/opt/homebrew/bin:/usr/bin"}
		got := CapturePATH(env, "/Users/alice/.local/bin")
		want := "/Users/alice/.local/bin:/opt/homebrew/bin:/usr/bin:/usr/local/bin:/bin:/usr/sbin:/sbin"
		if got != want {
			t.Errorf("CapturePATH() = %q, want %q", got, want)
		}
	})

	t.Run("CaptureEnv extracts named keys in order", func(t *testing.T) {
		env := []string{"HOME=/home/a", "EMPTY=", "XDG_CONFIG_HOME=/home/a/.cfg", "OTHER=1"}
		got := CaptureEnv(env, "HOME", "EMPTY", "MISSING", "XDG_CONFIG_HOME")
		want := [][2]string{{"HOME", "/home/a"}, {"XDG_CONFIG_HOME", "/home/a/.cfg"}}
		if len(got) != len(want) {
			t.Fatalf("CaptureEnv() len = %d, want %d (%v)", len(got), len(want), got)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Errorf("CaptureEnv()[%d] = %v, want %v", i, got[i], want[i])
			}
		}
	})

	t.Run("WithPATH replaces existing PATH or appends new", func(t *testing.T) {
		base := [][2]string{{"HOME", "/home/a"}, {"PATH", "/bin"}}
		updated := WithPATH(base, "/custom:/bin")
		if base[1][1] != "/bin" {
			t.Fatalf("WithPATH mutated input slice")
		}
		if len(updated) != 2 || updated[1] != [2]string{"PATH", "/custom:/bin"} {
			t.Errorf("WithPATH(replace) = %v", updated)
		}

		appended := WithPATH([][2]string{{"HOME", "/home/a"}}, "/custom:/bin")
		if len(appended) != 2 || appended[1] != [2]string{"PATH", "/custom:/bin"} {
			t.Errorf("WithPATH(append) = %v", appended)
		}
	})
}

func TestIntervalToCronAndLaunchdCap(t *testing.T) {
	tests := []struct {
		interval time.Duration
		want     string
		wantErr  bool
	}{
		{interval: time.Minute, want: "* * * * *"},
		{interval: 5 * time.Minute, want: "*/5 * * * *"},
		{interval: time.Hour, want: "0 * * * *"},
		{interval: 2 * time.Hour, want: "0 */2 * * *"},
		{interval: 24 * time.Hour, want: "0 0 * * *"},
		{interval: 48 * time.Hour, want: "0 0 */2 * *"},
		{interval: 90 * time.Second, wantErr: true},
		{interval: 90 * time.Minute, wantErr: true},
	}
	for _, tc := range tests {
		got, err := intervalToCron(tc.interval)
		if (err != nil) != tc.wantErr {
			t.Fatalf("intervalToCron(%s) err = %v, wantErr %v", tc.interval, err, tc.wantErr)
		}
		if got != tc.want {
			t.Errorf("intervalToCron(%s) = %q, want %q", tc.interval, got, tc.want)
		}
	}

	// Excessively large Cartesian product is rejected cleanly for launchd.
	parsed, err := parseCronExpr("0-59 0-23 * * *")
	if err != nil {
		t.Fatalf("parseCronExpr() error = %v", err)
	}
	if _, err := parsed.launchdCalendarIntervals(); err == nil {
		t.Fatal("expected error for 1440-entry launchd calendar expansion")
	}
}

func TestOSRunnerForbiddenInTests(t *testing.T) {
	t.Parallel()

	expectPanic := func(t *testing.T, fn func()) {
		t.Helper()
		defer func() {
			r := recover()
			if r == nil {
				t.Fatal("expected testguard panic")
			}
			if msg, ok := r.(string); !ok || !strings.Contains(msg, "testguard:") {
				t.Fatalf("unexpected panic %v", r)
			}
		}()
		fn()
	}

	t.Run("LookPath", func(t *testing.T) {
		t.Parallel()
		expectPanic(t, func() {
			_, _ = (osRunner{}).LookPath("launchctl")
		})
	})
	t.Run("Run", func(t *testing.T) {
		t.Parallel()
		expectPanic(t, func() {
			_, _, _ = (osRunner{}).Run(context.Background(), "launchctl", []string{"print"}, nil)
		})
	})
}
