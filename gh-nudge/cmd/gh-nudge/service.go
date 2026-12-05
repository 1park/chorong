package main

import (
	"context"
	"flag"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	pkgservice "github.com/chorong-sh/chorong/pkg/service"
)

// Test hooks for gh-nudge service management; nil in production.
var (
	testGHNudgeServiceSystem     *pkgservice.System
	testGHNudgeServiceExecutable func() (string, error)
	testGHNudgeServiceLookPath   func(string) (string, error)
	testGHNudgeServiceEnviron    func() []string
)

func newGHNudgeServiceCLI() *pkgservice.CLI {
	var (
		configPath string
		verbose    bool
	)
	return &pkgservice.CLI{
		ToolName:        "gh-nudge",
		ServiceName:     "gh-nudge",
		SupportedModes:  []pkgservice.Mode{pkgservice.ModeSchedule},
		DefaultMode:     pkgservice.ModeSchedule,
		DefaultInterval: time.Hour,
		RegisterInstallFlags: func(fs *flag.FlagSet) {
			fs.StringVar(&configPath, "config", "", "path to gh-nudge config file")
			fs.BoolVar(&verbose, "verbose", false, "enable verbose logging on scheduled runs")
		},
		BuildSpec: func(_ context.Context, opts pkgservice.CLIInstallOptions) (pkgservice.Spec, error) {
			return buildGHNudgeServiceSpec(configPath, verbose, opts)
		},
		System:     testGHNudgeServiceSystem,
		Executable: testGHNudgeServiceExecutable,
		LookPath:   testGHNudgeServiceLookPath,
		Environ:    testGHNudgeServiceEnviron,
	}
}

func buildGHNudgeServiceSpec(configPath string, verbose bool, opts pkgservice.CLIInstallOptions) (pkgservice.Spec, error) {
	args := []string{opts.Executable}
	var workDir string
	if strings.TrimSpace(configPath) != "" {
		absCfg, err := filepath.Abs(configPath)
		if err != nil {
			return pkgservice.Spec{}, fmt.Errorf("resolve config path %s: %w", configPath, err)
		}
		args = append(args, "--config", absCfg)
		workDir = filepath.Dir(absCfg)
	}
	if verbose {
		args = append(args, "--verbose")
	}

	var extraDirs []string
	if strings.ContainsRune(opts.Executable, filepath.Separator) {
		extraDirs = append(extraDirs, filepath.Dir(opts.Executable))
	}
	for _, bin := range []string{"gh", "pkl"} {
		if p, err := opts.LookPath(bin); err == nil && strings.TrimSpace(p) != "" {
			extraDirs = append(extraDirs, filepath.Dir(p))
		}
	}
	vars := pkgservice.CaptureEnv(opts.Environ, "HOME", "XDG_CONFIG_HOME", "XDG_STATE_HOME", "GH_TOKEN", "GITHUB_TOKEN", "SLACK_TOKEN")
	vars = pkgservice.WithPATH(vars, pkgservice.CapturePATH(opts.Environ, extraDirs...))

	logPath := ghNudgeServiceLogPath(opts.Environ)
	spec := pkgservice.Spec{
		Name:        "gh-nudge",
		Description: "Chorong gh-nudge periodic PR review reminder",
		Mode:        pkgservice.ModeSchedule,
		Args:        args,
		WorkDir:     workDir,
		Env:         vars,
		StdoutPath:  logPath,
		StderrPath:  logPath,
	}
	if opts.Cron != "" {
		spec.Cron = opts.Cron
	} else {
		spec.Interval = opts.Interval
	}
	return spec, nil
}

func ghNudgeServiceLogPath(environ []string) string {
	for _, kv := range pkgservice.CaptureEnv(environ, "XDG_STATE_HOME") {
		if kv[1] != "" {
			return filepath.Join(kv[1], "gh-nudge", "service.log")
		}
	}
	for _, kv := range pkgservice.CaptureEnv(environ, "HOME") {
		if kv[1] != "" {
			return filepath.Join(kv[1], ".local", "state", "gh-nudge", "service.log")
		}
	}
	return ""
}
