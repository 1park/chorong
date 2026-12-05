package cli

import (
	"context"
	"flag"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"time"

	pkgservice "github.com/chorong-sh/chorong/pkg/service"
	"github.com/chorong-sh/chorong/prsync/internal/config"
	"github.com/spf13/cobra"
)

const (
	prsyncServiceName     = "prsync"
	prsyncDefaultInterval = 10 * time.Minute
)

// Test hooks for service management; nil in production.
var (
	testServiceSystem     *pkgservice.System
	testServiceExecutable func() (string, error)
	testServiceLookPath   func(string) (string, error)
	testServiceEnviron    func() []string
)

func newServiceCmd(stdout, stderr io.Writer) *cobra.Command {
	return &cobra.Command{
		Use:                "service",
		Short:              "Manage background prsync service via launchd, systemd, or cron",
		DisableFlagParsing: true,
		SilenceErrors:      true,
		SilenceUsage:       true,
		RunE: func(cmd *cobra.Command, args []string) error {
			code := newPrsyncServiceCLI().Run(cmd.Context(), args, stdout, stderr)
			if code != 0 {
				return &ExitError{Code: code}
			}
			return nil
		},
	}
}

func newPrsyncServiceCLI() pkgservice.CLI {
	var configPath string
	return pkgservice.CLI{
		ToolName:        prsyncServiceName,
		ServiceName:     prsyncServiceName,
		SupportedModes:  []pkgservice.Mode{pkgservice.ModeDaemon, pkgservice.ModeSchedule},
		DefaultMode:     pkgservice.ModeDaemon,
		DefaultInterval: prsyncDefaultInterval,
		RegisterInstallFlags: func(fs *flag.FlagSet) {
			fs.StringVar(&configPath, "config", "", "config file path")
		},
		BuildSpec: func(_ context.Context, opts pkgservice.CLIInstallOptions) (pkgservice.Spec, error) {
			return buildPrsyncServiceSpec(configPath, opts)
		},
		System:     testServiceSystem,
		Executable: testServiceExecutable,
		LookPath:   testServiceLookPath,
		Environ:    testServiceEnviron,
	}
}

func buildPrsyncServiceSpec(configPath string, opts pkgservice.CLIInstallOptions) (pkgservice.Spec, error) {
	cfg, err := config.Load(configPath)
	if err != nil {
		return pkgservice.Spec{}, fmt.Errorf("load config: %w", err)
	}

	args := []string{opts.Executable, "loop"}
	if opts.Mode == pkgservice.ModeSchedule {
		args = append(args, "--max-rounds", "1")
	}

	resolvedCfg := configPath
	if resolvedCfg == "" {
		resolvedCfg = cfg.SourcePath
	}
	var workDir string
	if resolvedCfg != "" {
		absCfg, err := filepath.Abs(resolvedCfg)
		if err != nil {
			return pkgservice.Spec{}, fmt.Errorf("resolve config path %s: %w", resolvedCfg, err)
		}
		args = append(args, "--config", absCfg)
		workDir = filepath.Dir(absCfg)
	}

	envVars := pkgservice.CaptureEnv(opts.Environ, "HOME", "XDG_CONFIG_HOME", "XDG_STATE_HOME", "GH_TOKEN", "GITHUB_TOKEN", "PRSYNC_LOG")
	envVars = pkgservice.WithPATH(envVars, capturePrsyncPATH(opts, cfg))

	var logPath string
	if cfg.StateFile != "" {
		logPath = filepath.Join(filepath.Dir(cfg.StateFile), "service.log")
	}

	spec := pkgservice.Spec{
		Name:        prsyncServiceName,
		Description: "Chorong prsync background PR watcher",
		Mode:        opts.Mode,
		Args:        args,
		WorkDir:     workDir,
		Env:         envVars,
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

func capturePrsyncPATH(opts pkgservice.CLIInstallOptions, cfg config.Config) string {
	var extraDirs []string
	if strings.ContainsRune(opts.Executable, filepath.Separator) {
		extraDirs = append(extraDirs, filepath.Dir(opts.Executable))
	}
	bins := []string{"git", "gh", "herdr", "agentbus"}
	for _, b := range []string{cfg.GHBin, cfg.HerdrBin, cfg.AgentbusBin} {
		if b != "" {
			bins = append(bins, b)
		}
	}
	for _, bin := range bins {
		if p, err := opts.LookPath(bin); err == nil && strings.TrimSpace(p) != "" {
			extraDirs = append(extraDirs, filepath.Dir(p))
		}
	}
	return pkgservice.CapturePATH(opts.Environ, extraDirs...)
}
