package main

import (
	"context"
	"flag"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	ghask "github.com/chorong-sh/chorong/gh-ask"
	pkgservice "github.com/chorong-sh/chorong/pkg/service"
)

// Test hooks for gh-ask service management; nil in production.
var (
	testGHAskServiceSystem     *pkgservice.System
	testGHAskServiceExecutable func() (string, error)
	testGHAskServiceLookPath   func(string) (string, error)
	testGHAskServiceEnviron    func() []string
)

func newGHAskServiceCLI(env []string) *pkgservice.CLI {
	var configPath string
	envFn := testGHAskServiceEnviron
	if envFn == nil && len(env) > 0 {
		envFn = func() []string { return env }
	}
	return &pkgservice.CLI{
		ToolName:       "gh-ask",
		ServiceName:    "gh-ask",
		SupportedModes: []pkgservice.Mode{pkgservice.ModeDaemon},
		DefaultMode:    pkgservice.ModeDaemon,
		RegisterInstallFlags: func(fs *flag.FlagSet) {
			fs.StringVar(&configPath, "config", "", "path to gh-ask config.toml")
		},
		BuildSpec: func(_ context.Context, opts pkgservice.CLIInstallOptions) (pkgservice.Spec, error) {
			return buildGHAskServiceSpec(configPath, opts)
		},
		System:     testGHAskServiceSystem,
		Executable: testGHAskServiceExecutable,
		LookPath:   testGHAskServiceLookPath,
		Environ:    envFn,
	}
}

func buildGHAskServiceSpec(configPath string, opts pkgservice.CLIInstallOptions) (pkgservice.Spec, error) {
	args := []string{opts.Executable, "serve"}
	var workDir string
	if strings.TrimSpace(configPath) != "" {
		absCfg, err := filepath.Abs(configPath)
		if err != nil {
			return pkgservice.Spec{}, fmt.Errorf("resolve config path %s: %w", configPath, err)
		}
		args = append(args, "--config", absCfg)
		workDir = filepath.Dir(absCfg)
	}

	var extraDirs []string
	if strings.ContainsRune(opts.Executable, filepath.Separator) {
		extraDirs = append(extraDirs, filepath.Dir(opts.Executable))
	}
	vars := pkgservice.CaptureEnv(opts.Environ, "HOME", "XDG_CONFIG_HOME", "XDG_STATE_HOME")
	vars = pkgservice.WithPATH(vars, pkgservice.CapturePATH(opts.Environ, extraDirs...))

	var logPath string
	if statePath, err := ghask.DefaultStatePath(opts.Environ); err == nil && statePath != "" {
		logPath = filepath.Join(filepath.Dir(statePath), "service.log")
	}

	return pkgservice.Spec{
		Name:        "gh-ask",
		Description: "Chorong gh-ask loopback PR question server",
		Mode:        pkgservice.ModeDaemon,
		Args:        args,
		WorkDir:     workDir,
		Env:         vars,
		StdoutPath:  logPath,
		StderrPath:  logPath,
		Restart:     pkgservice.RestartOnFailure,
		RestartSec:  5 * time.Second,
	}, nil
}
