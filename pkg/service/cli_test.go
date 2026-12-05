package service

import (
	"context"
	"errors"
	"flag"
	"strings"
	"testing"
	"time"
)

func TestCLIConformanceAndFlags(t *testing.T) {
	t.Run("dual_mode_tool", func(t *testing.T) {
		RunCLIConformance(t, ConformanceConfig{
			SupportsDaemon:   true,
			SupportsSchedule: true,
			Run: func(sys *System, args []string) (string, string, int) {
				cli := CLI{
					ToolName:        "demo",
					ServiceName:     "demo",
					SupportedModes:  []Mode{ModeDaemon, ModeSchedule},
					DefaultMode:     ModeDaemon,
					DefaultInterval: 5 * time.Minute,
					System:          sys,
					Executable:      func() (string, error) { return "/usr/local/bin/demo", nil },
					Environ:         func() []string { return []string{"HOME=/home/tester", "PATH=/usr/bin:/bin"} },
					BuildSpec: func(_ context.Context, opts CLIInstallOptions) (Spec, error) {
						spec := Spec{
							Name:        "demo",
							Description: "demo service",
							Mode:        opts.Mode,
							Args:        []string{opts.Executable, "run"},
							Interval:    opts.Interval,
							Cron:        opts.Cron,
						}
						if opts.Mode == ModeDaemon {
							spec.Restart = RestartOnFailure
							spec.RestartSec = 5 * time.Second
						}
						return spec, nil
					},
				}
				return RunCLIHelper(cli, args)
			},
		})
	})

	t.Run("daemon_only_tool", func(t *testing.T) {
		RunCLIConformance(t, ConformanceConfig{
			SupportsDaemon:   true,
			SupportsSchedule: false,
			Run: func(sys *System, args []string) (string, string, int) {
				cli := CLI{
					ToolName:       "demod",
					ServiceName:    "demod",
					SupportedModes: []Mode{ModeDaemon},
					System:         sys,
					Executable:     func() (string, error) { return "/usr/local/bin/demod", nil },
					BuildSpec: func(_ context.Context, opts CLIInstallOptions) (Spec, error) {
						return Spec{
							Name:       "demod",
							Mode:       ModeDaemon,
							Args:       []string{opts.Executable, "serve"},
							Restart:    RestartOnFailure,
							RestartSec: 5 * time.Second,
						}, nil
					},
				}
				return RunCLIHelper(cli, args)
			},
		})
	})

	t.Run("schedule_only_tool", func(t *testing.T) {
		RunCLIConformance(t, ConformanceConfig{
			SupportsDaemon:   false,
			SupportsSchedule: true,
			Run: func(sys *System, args []string) (string, string, int) {
				cli := CLI{
					ToolName:        "democron",
					ServiceName:     "democron",
					SupportedModes:  []Mode{ModeSchedule},
					DefaultInterval: time.Hour,
					System:          sys,
					Executable:      func() (string, error) { return "/usr/local/bin/democron", nil },
					BuildSpec: func(_ context.Context, opts CLIInstallOptions) (Spec, error) {
						return Spec{
							Name:     "democron",
							Mode:     ModeSchedule,
							Args:     []string{opts.Executable, "tick"},
							Interval: opts.Interval,
							Cron:     opts.Cron,
						}, nil
					},
				}
				return RunCLIHelper(cli, args)
			},
		})
	})
}

func TestCLILeadingFlagsPreservedAcrossCommonFlags(t *testing.T) {
	sys, _, _ := newConformanceSystem("darwin")

	var unit string
	cli := CLI{
		ToolName: "multi",
		System:   sys,
		RegisterCommonFlags: func(fs *flag.FlagSet) {
			fs.StringVar(&unit, "unit", "alpha", "unit selector")
		},
		ResolveTarget: func() (string, string, error) {
			if unit != "alpha" && unit != "beta" {
				return "", "", UsageError(errors.New("unknown unit"))
			}
			return "multi-" + unit, "", nil
		},
		SupportedModesFor: func() []Mode {
			if unit == "beta" {
				return []Mode{ModeDaemon}
			}
			return []Mode{ModeDaemon, ModeSchedule}
		},
		Executable: func() (string, error) { return "/usr/local/bin/multi", nil },
		BuildSpec: func(_ context.Context, opts CLIInstallOptions) (Spec, error) {
			return Spec{
				Name:     "multi-" + unit,
				Mode:     opts.Mode,
				Args:     []string{opts.Executable, unit},
				Interval: opts.Interval,
				Cron:     opts.Cron,
			}, nil
		},
	}

	// Leading --backend and --unit before subcommand must survive subcommand parsing.
	stdout, stderr, code := RunCLIHelper(cli, []string{"--backend", "launchd", "--unit", "beta", "install", "--dry-run"})
	if code != 0 || stderr != "" {
		t.Fatalf("leading flags: code=%d stderr=%q stdout=%q", code, stderr, stdout)
	}
	if !strings.Contains(stdout, "sh.chorong.multi-beta.plist") {
		t.Fatalf("expected multi-beta plist, got:\n%s", stdout)
	}

	// --unit beta rejects --mode schedule.
	_, stderr, code = RunCLIHelper(cli, []string{"install", "--unit", "beta", "--mode", "schedule", "--dry-run"})
	if code != 2 || !strings.Contains(stderr, "not supported") {
		t.Fatalf("beta schedule: code=%d stderr=%q", code, stderr)
	}

	// Leading --unit with invalid value exits 2.
	_, stderr, code = RunCLIHelper(cli, []string{"--unit", "nope", "status"})
	if code != 2 || !strings.Contains(stderr, "unknown unit") {
		t.Fatalf("invalid unit: code=%d stderr=%q", code, stderr)
	}
}

func TestCLIValidationErrors(t *testing.T) {
	sys, _, _ := newConformanceSystem("linux")
	makeCLI := func() CLI {
		return CLI{
			ToolName:       "demo",
			ServiceName:    "demo",
			SupportedModes: []Mode{ModeDaemon, ModeSchedule},
			DefaultMode:    ModeSchedule,
			System:         sys,
			Executable:     func() (string, error) { return "/usr/local/bin/demo", nil },
			BuildSpec: func(_ context.Context, opts CLIInstallOptions) (Spec, error) {
				return Spec{
					Name:     "demo",
					Mode:     opts.Mode,
					Args:     []string{opts.Executable},
					Interval: opts.Interval,
					Cron:     opts.Cron,
				}, nil
			},
		}
	}

	tests := []struct {
		name     string
		args     []string
		wantCode int
		wantErr  string
	}{
		{
			name:     "no subcommand",
			args:     nil,
			wantCode: 2,
			wantErr:  "expected subcommand",
		},
		{
			name:     "interval and cron together",
			args:     []string{"install", "--interval", "5m", "--cron", "*/5 * * * *"},
			wantCode: 2,
			wantErr:  "found both",
		},
		{
			name:     "cron in daemon mode",
			args:     []string{"install", "--mode", "daemon", "--cron", "*/5 * * * *"},
			wantCode: 2,
			wantErr:  "cannot be set in daemon mode",
		},
		{
			name:     "interval below 1m in schedule mode",
			args:     []string{"install", "--mode", "schedule", "--interval", "30s"},
			wantCode: 2,
			wantErr:  ">= 1m",
		},
		{
			name:     "cron backend with daemon mode",
			args:     []string{"install", "--backend", "cron", "--mode", "daemon"},
			wantCode: 1,
			wantErr:  "does not support mode",
		},
		{
			name:     "empty backend",
			args:     []string{"status", "--backend="},
			wantCode: 2,
			wantErr:  "found empty",
		},
		{
			name:     "unknown backend",
			args:     []string{"status", "--backend", "supervisord"},
			wantCode: 2,
			wantErr:  "unknown service backend",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, stderr, code := RunCLIHelper(makeCLI(), tc.args)
			if code != tc.wantCode || !strings.Contains(stderr, tc.wantErr) {
				t.Fatalf("args=%v: code=%d (want %d), stderr=%q (want %q)", tc.args, code, tc.wantCode, stderr, tc.wantErr)
			}
		})
	}
}
