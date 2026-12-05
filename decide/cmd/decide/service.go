package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/chorong-sh/chorong/decide"
	pkgservice "github.com/chorong-sh/chorong/pkg/service"
)

const (
	decideUnitFollow = "follow"
	decideUnitWeb    = "web"
)

// Test hooks for decide service management; nil in production.
var (
	testDecideServiceSystem     *pkgservice.System
	testDecideServiceExecutable func() (string, error)
	testDecideServiceLookPath   func(string) (string, error)
	testDecideServiceEnviron    func() []string
)

func newDecideServiceCLI() *pkgservice.CLI {
	var (
		unit                string
		addr                string
		tokenFile           string
		allowInsecureUnauth bool
		noFollow            bool
	)
	cli := &pkgservice.CLI{
		ToolName: "decide",
		RegisterCommonFlags: func(fs *flag.FlagSet) {
			fs.StringVar(&unit, "unit", decideUnitFollow, "decide service unit: follow or web")
		},
		RegisterInstallFlags: func(fs *flag.FlagSet) {
			fs.StringVar(&addr, "addr", "", "listen address for --unit web")
			fs.StringVar(&tokenFile, "token-file", "", "token auth file path for --unit web")
			fs.BoolVar(&allowInsecureUnauth, "allow-insecure-unauth", false, "allow auth mode none on non-loopback address for --unit web")
			fs.BoolVar(&noFollow, "no-follow", false, "disable stale-answer follow-up inside --unit web")
		},
		ResolveTarget: func() (string, string, error) {
			switch strings.ToLower(strings.TrimSpace(unit)) {
			case "", decideUnitFollow:
				return "decide-follow", "", nil
			case decideUnitWeb:
				return "decide-web", "", nil
			default:
				return "", "", pkgservice.UsageError(fmt.Errorf("--unit: expected %q or %q, found %q", decideUnitFollow, decideUnitWeb, unit))
			}
		},
		SupportedModesFor: func() []pkgservice.Mode {
			if strings.EqualFold(strings.TrimSpace(unit), decideUnitWeb) {
				return []pkgservice.Mode{pkgservice.ModeDaemon}
			}
			return []pkgservice.Mode{pkgservice.ModeDaemon, pkgservice.ModeSchedule}
		},
		DefaultModeFor: func() pkgservice.Mode {
			return pkgservice.ModeDaemon
		},
		DefaultIntervalFor: func() time.Duration {
			return followEvery
		},
		AllowDaemonIntervalFor: func() bool {
			return !strings.EqualFold(strings.TrimSpace(unit), decideUnitWeb)
		},
		BuildSpec: func(_ context.Context, opts pkgservice.CLIInstallOptions) (pkgservice.Spec, error) {
			resolvedUnit := strings.ToLower(strings.TrimSpace(unit))
			if resolvedUnit == "" {
				resolvedUnit = decideUnitFollow
			}
			if resolvedUnit == decideUnitFollow {
				if addr != "" || tokenFile != "" || allowInsecureUnauth || noFollow {
					return pkgservice.Spec{}, pkgservice.UsageError(errors.New("--addr, --token-file, --allow-insecure-unauth, and --no-follow apply only to --unit web"))
				}
				return buildDecideFollowSpec(opts)
			}
			return buildDecideWebSpec(opts, addr, tokenFile, allowInsecureUnauth, noFollow)
		},
		System:     testDecideServiceSystem,
		Executable: testDecideServiceExecutable,
		LookPath:   testDecideServiceLookPath,
		Environ:    testDecideServiceEnviron,
	}
	return cli
}

func buildDecideFollowSpec(opts pkgservice.CLIInstallOptions) (pkgservice.Spec, error) {
	args := []string{opts.Executable, "follow"}
	if opts.Mode == pkgservice.ModeSchedule {
		args = append(args, "--once")
	} else if opts.IntervalSet {
		args = append(args, "--every", opts.Interval.String())
	}

	logPath := decideServiceLogPath(opts.Environ, "follow-service.log")
	spec := pkgservice.Spec{
		Name:        "decide-follow",
		Description: "Chorong decide stale-answer follow-up runner",
		Mode:        opts.Mode,
		Args:        args,
		Env:         captureDecideServiceEnv(opts),
		StdoutPath:  logPath,
		StderrPath:  logPath,
	}
	if opts.Mode == pkgservice.ModeDaemon {
		spec.Restart = pkgservice.RestartOnFailure
		spec.RestartSec = 5 * time.Second
	} else if opts.Cron != "" {
		spec.Cron = opts.Cron
	} else {
		spec.Interval = opts.Interval
	}
	return spec, nil
}

func buildDecideWebSpec(opts pkgservice.CLIInstallOptions, addr, tokenFile string, insecure, noFollow bool) (pkgservice.Spec, error) {
	args := []string{opts.Executable, "web"}
	if strings.TrimSpace(addr) != "" {
		args = append(args, "--addr", strings.TrimSpace(addr))
	}
	if strings.TrimSpace(tokenFile) != "" {
		absToken, err := filepath.Abs(tokenFile)
		if err != nil {
			return pkgservice.Spec{}, fmt.Errorf("resolve token-file %s: %w", tokenFile, err)
		}
		args = append(args, "--token-file", absToken)
	}
	if insecure {
		args = append(args, "--allow-insecure-unauth")
	}
	if noFollow {
		args = append(args, "--no-follow")
	}

	logPath := decideServiceLogPath(opts.Environ, "web-service.log")
	return pkgservice.Spec{
		Name:        "decide-web",
		Description: "Chorong decide web inbox server",
		Mode:        pkgservice.ModeDaemon,
		Args:        args,
		Env:         captureDecideServiceEnv(opts),
		StdoutPath:  logPath,
		StderrPath:  logPath,
		Restart:     pkgservice.RestartOnFailure,
		RestartSec:  5 * time.Second,
	}, nil
}

func captureDecideServiceEnv(opts pkgservice.CLIInstallOptions) [][2]string {
	var extraDirs []string
	if strings.ContainsRune(opts.Executable, filepath.Separator) {
		extraDirs = append(extraDirs, filepath.Dir(opts.Executable))
	}
	for _, bin := range []string{"agentbus", "herdr", "orgctl"} {
		if p, err := opts.LookPath(bin); err == nil && strings.TrimSpace(p) != "" {
			extraDirs = append(extraDirs, filepath.Dir(p))
		}
	}
	vars := pkgservice.CaptureEnv(opts.Environ, "HOME", "XDG_CONFIG_HOME", "XDG_STATE_HOME")
	return pkgservice.WithPATH(vars, pkgservice.CapturePATH(opts.Environ, extraDirs...))
}

func decideServiceLogPath(environ []string, name string) string {
	for _, kv := range pkgservice.CaptureEnv(environ, "XDG_STATE_HOME") {
		if kv[1] != "" {
			return filepath.Join(kv[1], "decide", name)
		}
	}
	for _, kv := range pkgservice.CaptureEnv(environ, "HOME") {
		if kv[1] != "" {
			return filepath.Join(kv[1], ".local", "state", "decide", name)
		}
	}
	if dir, err := decide.DefaultDir(); err == nil && dir != "" {
		return filepath.Join(dir, name)
	}
	return ""
}
