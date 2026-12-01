package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/chorong-sh/chorong/factory/internal/config"
	"github.com/chorong-sh/chorong/factory/internal/store"
	"github.com/chorong-sh/chorong/pkg/notify"
	pkgservice "github.com/chorong-sh/chorong/pkg/service"
)

const factoryServiceName = "factory"

// Test hooks for service management; nil in production.
var (
	testServiceSystem     *pkgservice.System
	testServiceExecutable func() (string, error)
	testServiceLookPath   func(string) (string, error)
	testServiceEnviron    func() []string
)

func newServiceCmd(ctx context.Context) *cobra.Command {
	var backendFlag string
	cmd := &cobra.Command{
		Use:           "service",
		Short:         "Manage background factory service via launchd, systemd, or cron",
		SilenceErrors: true,
		SilenceUsage:  true,
	}
	cmd.PersistentFlags().StringVar(&backendFlag, "backend", "", "service backend: auto, launchd, systemd, or cron")

	cmd.AddCommand(newServiceInstallCmd(ctx))
	cmd.AddCommand(newServiceUninstallCmd(ctx))
	cmd.AddCommand(newServiceStartCmd(ctx))
	cmd.AddCommand(newServiceStopCmd(ctx))
	cmd.AddCommand(newServiceRestartCmd(ctx))
	cmd.AddCommand(newServiceStatusCmd(ctx))
	return cmd
}

type serviceInstallFlags struct {
	mode     string
	interval time.Duration
	cron     string
	source   string
	all      bool
	dryRun   bool
	noLoad   bool
}

func newServiceInstallCmd(ctx context.Context) *cobra.Command {
	var flags serviceInstallFlags
	cmd := &cobra.Command{
		Use:           "install",
		Short:         "Render and install the background service",
		SilenceErrors: true,
		SilenceUsage:  true,
		Args:          noArgs("service install"),
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runServiceInstall(ctx, cmd, flags)
		},
	}
	cmd.Flags().StringVar(&flags.mode, "mode", "", "execution mode: schedule or daemon")
	cmd.Flags().DurationVar(&flags.interval, "interval", 0, "tick/run interval (minimum 1m)")
	cmd.Flags().StringVar(&flags.cron, "cron", "", "5-field cron expression for schedule mode")
	cmd.Flags().StringVar(&flags.source, "source", "", "limit service runs to this source key (kind:name)")
	cmd.Flags().BoolVar(&flags.all, "all", false, "run service across every configured source")
	cmd.Flags().BoolVar(&flags.dryRun, "dry-run", false, "print rendered service artifacts without writing files or loading")
	cmd.Flags().BoolVar(&flags.noLoad, "no-load", false, "write service unit files without loading or starting")
	return cmd
}

func newServiceUninstallCmd(ctx context.Context) *cobra.Command {
	return &cobra.Command{
		Use:           "uninstall",
		Short:         "Unload and remove the background service",
		SilenceErrors: true,
		SilenceUsage:  true,
		Args:          noArgs("service uninstall"),
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runServiceLifecycle(ctx, cmd, "uninstalled", func(b pkgservice.Backend) error {
				return b.Uninstall(ctx, factoryServiceName)
			})
		},
	}
}

func newServiceStartCmd(ctx context.Context) *cobra.Command {
	return &cobra.Command{
		Use:           "start",
		Short:         "Start the installed background service",
		SilenceErrors: true,
		SilenceUsage:  true,
		Args:          noArgs("service start"),
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runServiceLifecycle(ctx, cmd, "started", func(b pkgservice.Backend) error {
				return b.Start(ctx, factoryServiceName)
			})
		},
	}
}

func newServiceStopCmd(ctx context.Context) *cobra.Command {
	return &cobra.Command{
		Use:           "stop",
		Short:         "Stop the installed background service",
		SilenceErrors: true,
		SilenceUsage:  true,
		Args:          noArgs("service stop"),
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runServiceLifecycle(ctx, cmd, "stopped", func(b pkgservice.Backend) error {
				return b.Stop(ctx, factoryServiceName)
			})
		},
	}
}

func newServiceRestartCmd(ctx context.Context) *cobra.Command {
	return &cobra.Command{
		Use:           "restart",
		Short:         "Restart the installed background service",
		SilenceErrors: true,
		SilenceUsage:  true,
		Args:          noArgs("service restart"),
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runServiceLifecycle(ctx, cmd, "restarted", func(b pkgservice.Backend) error {
				return b.Restart(ctx, factoryServiceName)
			})
		},
	}
}

func newServiceStatusCmd(ctx context.Context) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:           "status",
		Short:         "Show the installed background service status",
		SilenceErrors: true,
		SilenceUsage:  true,
		Args:          noArgs("service status"),
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runServiceStatus(ctx, cmd, asJSON)
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print service status as JSON")
	return cmd
}

func noArgs(name string) cobra.PositionalArgs {
	return func(_ *cobra.Command, args []string) error {
		if len(args) != 0 {
			return usageError{err: fmt.Errorf("%s: expected no arguments, found %d", name, len(args))}
		}
		return nil
	}
}

func runServiceInstall(ctx context.Context, cmd *cobra.Command, flags serviceInstallFlags) error {
	if ctx == nil {
		return errors.New("service install: expected a context, found nil")
	}
	cfg, err := loadConfig(cmd)
	if err != nil {
		return err
	}
	resolved, err := resolveServiceOptions(cmd, cfg, flags)
	if err != nil {
		return err
	}
	backend, err := pkgservice.Resolve(ctx, pkgservice.ResolveOptions{
		Backend: resolved.Backend,
		Mode:    pkgservice.Mode(resolved.Mode),
		System:  testServiceSystem,
	})
	if err != nil {
		return err //nolint:wrapcheck // pkg/service error already carries context
	}
	spec, err := buildServiceSpec(cfg, resolved)
	if err != nil {
		return err
	}
	if flags.dryRun {
		artifacts, err := backend.Render(spec)
		if err != nil {
			return err //nolint:wrapcheck // pkg/service error already carries context
		}
		return writeServiceArtifacts(cmd, artifacts)
	}
	if testServiceSystem == nil && spec.StdoutPath != "" {
		if err := os.MkdirAll(filepath.Dir(spec.StdoutPath), 0o700); err != nil {
			return fmt.Errorf("create service log directory: %w", err)
		}
	}
	res, err := backend.Install(ctx, spec, pkgservice.InstallOptions{NoLoad: flags.noLoad})
	if err != nil {
		return err //nolint:wrapcheck // pkg/service error already carries context
	}
	paths := make([]string, len(res.Artifacts))
	for i, art := range res.Artifacts {
		paths[i] = art.Path
	}
	_, err = fmt.Fprintf(cmd.OutOrStdout(), "installed factory service (%s, mode=%s, loaded=%t, changed=%t): %s\n",
		res.Backend, resolved.Mode, res.Loaded, res.Changed, strings.Join(paths, ", "))
	return err
}

func runServiceLifecycle(ctx context.Context, cmd *cobra.Command, verb string, op func(pkgservice.Backend) error) error {
	if ctx == nil {
		return fmt.Errorf("service %s: expected a context, found nil", cmd.Name())
	}
	backendName, err := resolveBackendOnly(cmd)
	if err != nil {
		return err
	}
	backend, err := pkgservice.Resolve(ctx, pkgservice.ResolveOptions{
		Backend: backendName,
		System:  testServiceSystem,
	})
	if err != nil {
		return err //nolint:wrapcheck // pkg/service error already carries context
	}
	if err := op(backend); err != nil {
		return err //nolint:wrapcheck // pkg/service error already carries context
	}
	_, err = fmt.Fprintf(cmd.OutOrStdout(), "%s factory service (%s)\n", verb, backend.Name())
	return err
}

func runServiceStatus(ctx context.Context, cmd *cobra.Command, asJSON bool) error {
	if ctx == nil {
		return errors.New("service status: expected a context, found nil")
	}
	backendName, err := resolveBackendOnly(cmd)
	if err != nil {
		return err
	}
	backend, err := pkgservice.Resolve(ctx, pkgservice.ResolveOptions{
		Backend: backendName,
		System:  testServiceSystem,
	})
	if err != nil {
		return err //nolint:wrapcheck // pkg/service error already carries context
	}
	st, err := backend.Status(ctx, factoryServiceName)
	if err != nil {
		return err //nolint:wrapcheck // pkg/service error already carries context
	}
	if asJSON {
		enc := json.NewEncoder(cmd.OutOrStdout())
		enc.SetIndent("", "  ")
		return enc.Encode(st)
	}
	out := cmd.OutOrStdout()
	if _, err := fmt.Fprintf(out, "backend: %s\ninstalled: %t\nenabled: %t\nrunning: %t\n",
		st.Backend, st.Installed, st.Enabled, st.Running); err != nil {
		return err
	}
	if st.PID > 0 {
		if _, err := fmt.Fprintf(out, "pid: %d\n", st.PID); err != nil {
			return err
		}
	}
	if st.LastExitCode != nil {
		if _, err := fmt.Fprintf(out, "last_exit_code: %d\n", *st.LastExitCode); err != nil {
			return err
		}
	}
	if len(st.UnitPaths) > 0 {
		if _, err := fmt.Fprintf(out, "units: %s\n", strings.Join(st.UnitPaths, ", ")); err != nil {
			return err
		}
	}
	if st.Detail != "" {
		if _, err := fmt.Fprintf(out, "detail: %s\n", st.Detail); err != nil {
			return err
		}
	}
	return nil
}

func resolveBackendOnly(cmd *cobra.Command) (string, error) {
	backendFlag, err := readServiceBackendFlag(cmd)
	if err != nil {
		return "", err
	}
	if backendFlag != "" {
		return backendFlag, nil
	}
	cfg, cfgErr := loadConfig(cmd)
	if cfgErr == nil && cfg != nil {
		return cfg.Service.Backend, nil
	}
	if configFlagChanged(cmd) {
		return "", cfgErr
	}
	return pkgservice.BackendAuto, nil
}

func readServiceBackendFlag(cmd *cobra.Command) (string, error) {
	if cmd == nil {
		return "", nil
	}
	f := cmd.Flag("backend")
	if f == nil || !f.Changed {
		return "", nil
	}
	val := strings.ToLower(strings.TrimSpace(f.Value.String()))
	if val == "" {
		return "", usageError{err: errors.New("service --backend: expected auto, launchd, systemd, or cron, found empty")}
	}
	if err := (pkgservice.Config{Backend: val}).Validate(); err != nil {
		return "", usageError{err: err}
	}
	return val, nil
}

func resolveServiceOptions(cmd *cobra.Command, cfg *config.Config, flags serviceInstallFlags) (config.Service, error) {
	resolved := cfg.Service

	if backendFlag, err := readServiceBackendFlag(cmd); err != nil {
		return config.Service{}, err
	} else if backendFlag != "" {
		resolved.Backend = backendFlag
	}

	if cmd.Flags().Changed("mode") {
		mode := strings.ToLower(strings.TrimSpace(flags.mode))
		switch mode {
		case config.ServiceModeSchedule, config.ServiceModeDaemon:
			resolved.Mode = mode
		default:
			return config.Service{}, usageError{err: fmt.Errorf("service --mode: expected %q or %q, found %q", config.ServiceModeSchedule, config.ServiceModeDaemon, flags.mode)}
		}
	}

	intervalChanged := cmd.Flags().Changed("interval")
	cronChanged := cmd.Flags().Changed("cron")
	if intervalChanged && cronChanged {
		return config.Service{}, usageError{err: errors.New("service install: expected --interval or --cron, found both")}
	}
	if intervalChanged {
		if flags.interval < time.Minute {
			return config.Service{}, usageError{err: fmt.Errorf("service --interval: expected duration >= 1m, found %s", flags.interval)}
		}
		resolved.Interval = flags.interval
		resolved.Cron = ""
	}
	if cronChanged {
		cron := strings.TrimSpace(flags.cron)
		if cron == "" {
			return config.Service{}, usageError{err: errors.New("service --cron: expected a 5-field cron expression, found empty")}
		}
		if err := (pkgservice.Spec{
			Name: factoryServiceName,
			Mode: pkgservice.ModeSchedule,
			Args: []string{factoryServiceName},
			Cron: cron,
		}).Validate(); err != nil {
			return config.Service{}, usageError{err: fmt.Errorf("service --cron: %w", err)}
		}
		resolved.Cron = cron
	}
	if resolved.Cron != "" && resolved.Mode == config.ServiceModeDaemon {
		return config.Service{}, usageError{err: errors.New("service: cron cannot be set in daemon mode")}
	}

	allChanged := cmd.Flags().Changed("all")
	sourceChanged := cmd.Flags().Changed("source")
	if allChanged && sourceChanged {
		return config.Service{}, usageError{err: errors.New("service install: expected --all or --source, found both")}
	}
	if allChanged {
		resolved.All = flags.all
		if resolved.All {
			resolved.Source = ""
		}
	}
	if sourceChanged {
		src := strings.TrimSpace(flags.source)
		if src == "" {
			return config.Service{}, usageError{err: errors.New("service --source: expected a non-empty source key, found empty")}
		}
		resolved.Source = src
		resolved.All = false
	}
	if resolved.All && resolved.Source != "" {
		return config.Service{}, usageError{err: errors.New("service: expected --all or --source, found both")}
	}
	if resolved.Source != "" {
		if _, err := sourcesFor(cfg, resolved.Source); err != nil {
			return config.Service{}, err
		}
	}
	return resolved, nil
}

func buildServiceSpec(cfg *config.Config, svc config.Service) (pkgservice.Spec, error) {
	exe, err := resolveFactoryExecutable()
	if err != nil {
		return pkgservice.Spec{}, err
	}

	args := []string{exe}
	if svc.Mode == config.ServiceModeDaemon {
		args = append(args, "run", "--interval", svc.Interval.String(), "--apply")
	} else {
		args = append(args, "tick", "--apply")
	}

	workDir := ""
	if cfg != nil && cfg.Path != "" {
		absCfg, err := filepath.Abs(cfg.Path)
		if err != nil {
			return pkgservice.Spec{}, fmt.Errorf("resolve config path %s: %w", cfg.Path, err)
		}
		args = append(args, "--config", absCfg)
		workDir = filepath.Dir(absCfg)
	}
	if svc.All {
		args = append(args, "--all")
	} else if svc.Source != "" {
		args = append(args, "--source", svc.Source)
	}

	environ := serviceEnviron()
	capturedPATH := captureServicePATH(environ, exe, cfg)
	envVars := pkgservice.CaptureEnv(environ, "HOME", "XDG_CONFIG_HOME", "XDG_STATE_HOME", "GH_BIN")
	envVars = pkgservice.WithPATH(envVars, capturedPATH)

	logPath := ""
	if dbPath, err := defaultServiceDBPath(); err == nil && dbPath != "" {
		logPath = filepath.Join(filepath.Dir(dbPath), "service.log")
	}

	spec := pkgservice.Spec{
		Name:        factoryServiceName,
		Description: "Chorong factory background runner",
		Mode:        pkgservice.Mode(svc.Mode),
		Args:        args,
		WorkDir:     workDir,
		Env:         envVars,
		StdoutPath:  logPath,
		StderrPath:  logPath,
	}
	if svc.Mode == config.ServiceModeDaemon {
		spec.Restart = pkgservice.RestartOnFailure
		spec.RestartSec = 5 * time.Second
	} else if svc.Cron != "" {
		spec.Cron = svc.Cron
	} else {
		spec.Interval = svc.Interval
	}
	return spec, nil
}

func resolveFactoryExecutable() (string, error) {
	exeFn := os.Executable
	if testServiceExecutable != nil {
		exeFn = testServiceExecutable
	}
	if exe, err := exeFn(); err == nil && strings.TrimSpace(exe) != "" {
		return exe, nil
	}
	lookFn := exec.LookPath
	if testServiceLookPath != nil {
		lookFn = testServiceLookPath
	}
	if p, err := lookFn(factoryServiceName); err == nil && strings.TrimSpace(p) != "" {
		return p, nil
	}
	return factoryServiceName, nil
}

func captureServicePATH(environ []string, exe string, cfg *config.Config) string {
	lookFn := exec.LookPath
	if testServiceLookPath != nil {
		lookFn = testServiceLookPath
	}
	var extraDirs []string
	if strings.ContainsRune(exe, filepath.Separator) {
		extraDirs = append(extraDirs, filepath.Dir(exe))
	}
	bins := []string{"git", "gh", "herdr", "agentbus"}
	if cfg != nil {
		if cfg.GHBin != "" && cfg.GHBin != "gh" {
			bins = append(bins, cfg.GHBin)
		}
		for _, sink := range cfg.Notify {
			switch sink.Kind {
			case notify.KindAgentbus:
				if sink.Bin != "" {
					bins = append(bins, sink.Bin)
				}
			case notify.KindDecide:
				if sink.Bin != "" {
					bins = append(bins, sink.Bin)
				} else {
					bins = append(bins, "decide")
				}
			case notify.KindCommand:
				if len(sink.Argv) > 0 && sink.Argv[0] != "" {
					bins = append(bins, sink.Argv[0])
				}
			}
		}
	}
	for _, bin := range bins {
		if p, err := lookFn(bin); err == nil && strings.TrimSpace(p) != "" {
			extraDirs = append(extraDirs, filepath.Dir(p))
		}
	}
	return pkgservice.CapturePATH(environ, extraDirs...)
}

func serviceEnviron() []string {
	if testServiceEnviron != nil {
		return testServiceEnviron()
	}
	return os.Environ()
}

func defaultServiceDBPath() (string, error) {
	if testServiceSystem != nil {
		env := testServiceSystem.Env
		if xdg := env.Getenv("XDG_STATE_HOME"); xdg != "" {
			return filepath.Join(xdg, "factory", "factory.db"), nil
		}
		if home := env.Getenv("HOME"); home != "" {
			return filepath.Join(home, ".local", "state", "factory", "factory.db"), nil
		}
		return "", nil
	}
	return store.DefaultPath(config.OSEnv()), nil
}

func writeServiceArtifacts(cmd *cobra.Command, artifacts []pkgservice.Artifact) error {
	out := cmd.OutOrStdout()
	for i, art := range artifacts {
		if i > 0 {
			if _, err := fmt.Fprintln(out); err != nil {
				return err
			}
		}
		if _, err := fmt.Fprintf(out, "# %s\n%s", art.Path, art.Content); err != nil {
			return err
		}
		if !strings.HasSuffix(art.Content, "\n") {
			if _, err := fmt.Fprintln(out); err != nil {
				return err
			}
		}
	}
	return nil
}
