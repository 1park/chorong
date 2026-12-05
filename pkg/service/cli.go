package service

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const defaultScheduleInterval = 10 * time.Minute

type cliUsageError struct {
	err error
}

func (e cliUsageError) Error() string {
	if e.err == nil {
		return "usage error"
	}
	return e.err.Error()
}

func (e cliUsageError) Unwrap() error { return e.err }

// UsageError wraps err so CLI.Run exits with status 2 (usage error) instead of 1.
func UsageError(err error) error {
	if err == nil {
		return nil
	}
	return cliUsageError{err: err}
}

// CLIInstallOptions holds the resolved standard flags passed to CLI.BuildSpec.
type CLIInstallOptions struct {
	Backend     string
	Mode        Mode
	Interval    time.Duration
	IntervalSet bool
	Cron        string
	DryRun      bool
	NoLoad      bool
	Executable  string
	Environ     []string
	LookPath    func(string) (string, error)
}

// CLI configures the standard `<tool> service` subcommand tree:
// install, uninstall, start, stop, restart, and status.
type CLI struct {
	// ToolName is the CLI binary name used in usage and error messages.
	ToolName string
	// ServiceName is the default service name when ResolveTarget is nil.
	ServiceName string
	// LaunchdLabel optionally overrides the default "sh.chorong.<name>" label
	// for launchd lifecycle commands when ResolveTarget is nil.
	LaunchdLabel string

	// SupportedModes lists the execution modes accepted by `service install`.
	// Defaults to []Mode{ModeDaemon} when both SupportedModes and
	// SupportedModesFor are empty.
	SupportedModes []Mode
	// SupportedModesFor optionally overrides SupportedModes per invocation after
	// common flags are parsed (for multi-unit tools such as decide).
	SupportedModesFor func() []Mode
	// DefaultMode selects the mode when --mode is omitted. Defaults to the first
	// supported mode.
	DefaultMode    Mode
	DefaultModeFor func() Mode
	// DefaultInterval is the default schedule interval when ModeSchedule is used
	// without --interval or --cron. Defaults to 10m if zero.
	DefaultInterval    time.Duration
	DefaultIntervalFor func() time.Duration
	// AllowDaemonInterval permits passing --interval in ModeDaemon (for daemons
	// whose internal loop takes a tick interval, such as decide follow).
	AllowDaemonInterval    bool
	AllowDaemonIntervalFor func() bool

	// DefaultBackend returns the backend configured by the tool when --backend
	// is omitted. An empty return value defaults to BackendAuto.
	DefaultBackend func() (string, error)

	// RegisterCommonFlags optionally registers tool-specific flags accepted
	// across all service subcommands (both before and after the subcommand name).
	RegisterCommonFlags func(fs *flag.FlagSet)
	// RegisterInstallFlags optionally registers tool-specific flags accepted by
	// `service install`.
	RegisterInstallFlags func(fs *flag.FlagSet)

	// ResolveTarget optionally resolves the service name and optional launchd
	// label after common flags are parsed.
	ResolveTarget func() (name, launchdLabel string, err error)

	// BuildSpec builds the Spec for `service install`.
	BuildSpec func(ctx context.Context, opts CLIInstallOptions) (Spec, error)

	// Optional dependency-injection hooks (default to live host implementations).
	System     *System
	Executable func() (string, error)
	LookPath   func(file string) (string, error)
	Environ    func() []string
}

// Run executes `<tool> service <args...>` and returns a process exit code:
// 0 on success or help, 2 on usage/flag errors, and 1 on operational errors.
func (c CLI) Run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if ctx == nil {
		ctx = context.Background()
	}
	tool := c.toolName()

	if len(args) > 0 && isHelpArg(args[0]) {
		c.writeUsage(stdout)
		return 0
	}

	var leadingBackend string
	leadingFS := flag.NewFlagSet(tool+" service", flag.ContinueOnError)
	leadingFS.SetOutput(stderr)
	leadingFS.StringVar(&leadingBackend, "backend", "", "service backend: auto, launchd, systemd, or cron")
	if c.RegisterCommonFlags != nil {
		c.RegisterCommonFlags(leadingFS)
	}
	if err := leadingFS.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			c.writeUsage(stdout)
			return 0
		}
		return 2
	}
	leadingSet := map[string]string{}
	leadingFS.Visit(func(f *flag.Flag) {
		leadingSet[f.Name] = f.Value.String()
	})

	rest := leadingFS.Args()
	if len(rest) == 0 {
		fmt.Fprintf(stderr, "%s service: expected subcommand (install, uninstall, start, stop, restart, or status)\n", tool)
		return 2
	}
	if isHelpArg(rest[0]) {
		c.writeUsage(stdout)
		return 0
	}
	sub, subArgs := rest[0], rest[1:]
	switch sub {
	case "install":
		return c.runInstall(ctx, leadingSet, subArgs, stdout, stderr)
	case "uninstall":
		return c.runLifecycle(ctx, "uninstall", "uninstalled", leadingSet, subArgs, stdout, stderr, func(b Backend, target string) error {
			return b.Uninstall(ctx, target)
		})
	case "start":
		return c.runLifecycle(ctx, "start", "started", leadingSet, subArgs, stdout, stderr, func(b Backend, target string) error {
			return b.Start(ctx, target)
		})
	case "stop":
		return c.runLifecycle(ctx, "stop", "stopped", leadingSet, subArgs, stdout, stderr, func(b Backend, target string) error {
			return b.Stop(ctx, target)
		})
	case "restart":
		return c.runLifecycle(ctx, "restart", "restarted", leadingSet, subArgs, stdout, stderr, func(b Backend, target string) error {
			return b.Restart(ctx, target)
		})
	case "status":
		return c.runStatus(ctx, leadingSet, subArgs, stdout, stderr)
	default:
		fmt.Fprintf(stderr, "%s service: unknown subcommand %q (want install, uninstall, start, stop, restart, or status)\n", tool, sub)
		return 2
	}
}

func (c CLI) runInstall(ctx context.Context, leadingSet map[string]string, args []string, stdout, stderr io.Writer) int {
	tool := c.toolName()
	prefix := tool + " service install"

	var (
		backendFlag string
		modeFlag    string
		interval    time.Duration
		cronExpr    string
		dryRun      bool
		noLoad      bool
	)
	fs := flag.NewFlagSet(prefix, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&backendFlag, "backend", "", "service backend: auto, launchd, systemd, or cron")
	fs.StringVar(&modeFlag, "mode", "", "execution mode: daemon or schedule")
	fs.DurationVar(&interval, "interval", 0, "schedule or tick interval (minimum 1m in schedule mode)")
	fs.StringVar(&cronExpr, "cron", "", "5-field cron expression for schedule mode")
	fs.BoolVar(&dryRun, "dry-run", false, "print rendered service artifacts without writing files or loading")
	fs.BoolVar(&noLoad, "no-load", false, "write service unit files without loading or starting")
	if c.RegisterCommonFlags != nil {
		c.RegisterCommonFlags(fs)
	}
	if c.RegisterInstallFlags != nil {
		c.RegisterInstallFlags(fs)
	}
	applyLeadingFlags(fs, leadingSet)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintf(stderr, "%s: expected no arguments, found %d\n", prefix, fs.NArg())
		return 2
	}

	visited := map[string]bool{}
	for name := range leadingSet {
		visited[name] = true
	}
	fs.Visit(func(f *flag.Flag) {
		visited[f.Name] = true
	})

	resolvedBackend, err := c.resolveBackendName(backendFlag, visited["backend"])
	if err != nil {
		return writeCLIError(stderr, prefix, err)
	}
	serviceName, _, err := c.resolveTarget()
	if err != nil {
		return writeCLIError(stderr, prefix, err)
	}

	supported := c.supportedModes()
	mode, err := c.resolveMode(modeFlag, visited["mode"], supported)
	if err != nil {
		return writeCLIError(stderr, prefix, err)
	}

	effInterval, effCron, err := c.resolveTiming(mode, interval, visited["interval"], cronExpr, visited["cron"], serviceName)
	if err != nil {
		return writeCLIError(stderr, prefix, err)
	}

	backend, err := Resolve(ctx, ResolveOptions{
		Backend: resolvedBackend,
		Mode:    mode,
		System:  c.System,
	})
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", prefix, err)
		return 1
	}

	if c.BuildSpec == nil {
		fmt.Fprintf(stderr, "%s: service spec builder is not configured\n", prefix)
		return 1
	}
	exe, err := c.resolveExecutable()
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", prefix, err)
		return 1
	}
	spec, err := c.BuildSpec(ctx, CLIInstallOptions{
		Backend:     backend.Name(),
		Mode:        mode,
		Interval:    effInterval,
		IntervalSet: visited["interval"],
		Cron:        effCron,
		DryRun:      dryRun,
		NoLoad:      noLoad,
		Executable:  exe,
		Environ:     c.environ(),
		LookPath:    c.lookPathFn(),
	})
	if err != nil {
		return writeCLIError(stderr, prefix, err)
	}
	if spec.Name == "" {
		spec.Name = serviceName
	}
	if spec.Mode == "" {
		spec.Mode = mode
	}

	if dryRun {
		artifacts, err := backend.Render(spec)
		if err != nil {
			fmt.Fprintf(stderr, "%s: %v\n", prefix, err)
			return 1
		}
		if err := WriteArtifacts(stdout, artifacts); err != nil {
			fmt.Fprintf(stderr, "%s: %v\n", prefix, err)
			return 1
		}
		return 0
	}

	if c.System == nil {
		for _, logPath := range []string{spec.StdoutPath, spec.StderrPath} {
			if logPath == "" {
				continue
			}
			if err := os.MkdirAll(filepath.Dir(logPath), 0o700); err != nil {
				fmt.Fprintf(stderr, "%s: create service log directory: %v\n", prefix, err)
				return 1
			}
		}
	}

	res, err := backend.Install(ctx, spec, InstallOptions{NoLoad: noLoad})
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", prefix, err)
		return 1
	}
	if err := WriteInstallSummary(stdout, spec.Name, spec.Mode, res); err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", prefix, err)
		return 1
	}
	return 0
}

func (c CLI) runLifecycle(
	ctx context.Context,
	sub, verb string,
	leadingSet map[string]string,
	args []string,
	stdout, stderr io.Writer,
	op func(Backend, string) error,
) int {
	tool := c.toolName()
	prefix := tool + " service " + sub

	var backendFlag string
	fs := flag.NewFlagSet(prefix, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&backendFlag, "backend", "", "service backend: auto, launchd, systemd, or cron")
	if c.RegisterCommonFlags != nil {
		c.RegisterCommonFlags(fs)
	}
	applyLeadingFlags(fs, leadingSet)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintf(stderr, "%s: expected no arguments, found %d\n", prefix, fs.NArg())
		return 2
	}

	backendSet := hasKey(leadingSet, "backend")
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "backend" {
			backendSet = true
		}
	})
	resolvedBackend, err := c.resolveBackendName(backendFlag, backendSet)
	if err != nil {
		return writeCLIError(stderr, prefix, err)
	}
	serviceName, launchdLabel, err := c.resolveTarget()
	if err != nil {
		return writeCLIError(stderr, prefix, err)
	}
	backend, err := Resolve(ctx, ResolveOptions{
		Backend: resolvedBackend,
		Mode:    c.lifecycleMode(),
		System:  c.System,
	})
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", prefix, err)
		return 1
	}
	target := serviceTarget(backend.Name(), serviceName, launchdLabel)
	if err := op(backend, target); err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", prefix, err)
		return 1
	}
	fmt.Fprintf(stdout, "%s %s service (%s)\n", verb, serviceName, backend.Name())
	return 0
}

func (c CLI) runStatus(ctx context.Context, leadingSet map[string]string, args []string, stdout, stderr io.Writer) int {
	tool := c.toolName()
	prefix := tool + " service status"

	var (
		backendFlag string
		asJSON      bool
	)
	fs := flag.NewFlagSet(prefix, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&backendFlag, "backend", "", "service backend: auto, launchd, systemd, or cron")
	fs.BoolVar(&asJSON, "json", false, "print service status as JSON")
	if c.RegisterCommonFlags != nil {
		c.RegisterCommonFlags(fs)
	}
	applyLeadingFlags(fs, leadingSet)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintf(stderr, "%s: expected no arguments, found %d\n", prefix, fs.NArg())
		return 2
	}

	backendSet := hasKey(leadingSet, "backend")
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "backend" {
			backendSet = true
		}
	})
	resolvedBackend, err := c.resolveBackendName(backendFlag, backendSet)
	if err != nil {
		return writeCLIError(stderr, prefix, err)
	}
	serviceName, launchdLabel, err := c.resolveTarget()
	if err != nil {
		return writeCLIError(stderr, prefix, err)
	}
	backend, err := Resolve(ctx, ResolveOptions{
		Backend: resolvedBackend,
		Mode:    c.lifecycleMode(),
		System:  c.System,
	})
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", prefix, err)
		return 1
	}
	target := serviceTarget(backend.Name(), serviceName, launchdLabel)
	st, err := backend.Status(ctx, target)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", prefix, err)
		return 1
	}
	if err := WriteStatus(stdout, st, asJSON); err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", prefix, err)
		return 1
	}
	return 0
}

func (c CLI) toolName() string {
	if c.ToolName != "" {
		return c.ToolName
	}
	if c.ServiceName != "" {
		return c.ServiceName
	}
	return "chorong"
}

func (c CLI) resolveTarget() (string, string, error) {
	if c.ResolveTarget != nil {
		name, label, err := c.ResolveTarget()
		if err != nil {
			return "", "", err
		}
		if name == "" {
			name = c.ServiceName
		}
		return name, label, nil
	}
	name := c.ServiceName
	if name == "" {
		name = c.ToolName
	}
	return name, c.LaunchdLabel, nil
}

func (c CLI) supportedModes() []Mode {
	if c.SupportedModesFor != nil {
		if modes := c.SupportedModesFor(); len(modes) > 0 {
			return modes
		}
	}
	if len(c.SupportedModes) > 0 {
		return c.SupportedModes
	}
	return []Mode{ModeDaemon}
}

// lifecycleMode constrains Resolve only when the tool supports a single mode
// (e.g., daemon-only tools should not auto-resolve to cron).
func (c CLI) lifecycleMode() Mode {
	modes := c.supportedModes()
	if len(modes) == 1 {
		return modes[0]
	}
	return ""
}

func (c CLI) defaultMode(supported []Mode) Mode {
	if c.DefaultModeFor != nil {
		if m := c.DefaultModeFor(); m != "" {
			return m
		}
	}
	if c.DefaultMode != "" {
		return c.DefaultMode
	}
	if len(supported) > 0 {
		return supported[0]
	}
	return ModeDaemon
}

func (c CLI) defaultInterval() time.Duration {
	if c.DefaultIntervalFor != nil {
		if d := c.DefaultIntervalFor(); d > 0 {
			return d
		}
	}
	if c.DefaultInterval > 0 {
		return c.DefaultInterval
	}
	return defaultScheduleInterval
}

func (c CLI) allowDaemonInterval() bool {
	if c.AllowDaemonIntervalFor != nil {
		return c.AllowDaemonIntervalFor()
	}
	return c.AllowDaemonInterval
}

func (c CLI) resolveBackendName(flagVal string, flagSet bool) (string, error) {
	if flagSet {
		val := strings.ToLower(strings.TrimSpace(flagVal))
		if val == "" {
			return "", UsageError(errors.New("--backend: expected auto, launchd, systemd, or cron, found empty"))
		}
		if err := (Config{Backend: val}).Validate(); err != nil {
			return "", UsageError(err)
		}
		return val, nil
	}
	if c.DefaultBackend != nil {
		val, err := c.DefaultBackend()
		if err != nil {
			return "", err
		}
		val = strings.ToLower(strings.TrimSpace(val))
		if val != "" {
			if err := (Config{Backend: val}).Validate(); err != nil {
				return "", err
			}
			return val, nil
		}
	}
	return BackendAuto, nil
}

func (c CLI) resolveMode(flagVal string, flagSet bool, supported []Mode) (Mode, error) {
	mode := c.defaultMode(supported)
	if flagSet {
		raw := Mode(strings.ToLower(strings.TrimSpace(flagVal)))
		if raw != ModeDaemon && raw != ModeSchedule {
			return "", UsageError(fmt.Errorf("--mode: expected %s, found %q", formatModes(supported), flagVal))
		}
		mode = raw
	}
	if !slices.Contains(supported, mode) {
		return "", UsageError(fmt.Errorf("--mode %q is not supported by %s (supported: %s)", mode, c.toolName(), formatModes(supported)))
	}
	return mode, nil
}

func (c CLI) resolveTiming(mode Mode, interval time.Duration, intervalSet bool, cronExpr string, cronSet bool, serviceName string) (time.Duration, string, error) {
	if intervalSet && cronSet {
		return 0, "", UsageError(errors.New("expected --interval or --cron, found both"))
	}
	if mode == ModeDaemon {
		if cronSet {
			return 0, "", UsageError(errors.New("--cron cannot be set in daemon mode"))
		}
		if intervalSet {
			if !c.allowDaemonInterval() {
				return 0, "", UsageError(errors.New("--interval cannot be set in daemon mode"))
			}
			if interval <= 0 {
				return 0, "", UsageError(fmt.Errorf("--interval: expected positive duration, found %s", interval))
			}
			return interval, "", nil
		}
		return 0, "", nil
	}

	// ModeSchedule.
	if cronSet {
		trimmed := strings.TrimSpace(cronExpr)
		if trimmed == "" {
			return 0, "", UsageError(errors.New("--cron: expected a 5-field cron expression, found empty"))
		}
		name := serviceName
		if name == "" {
			name = "service"
		}
		if err := (Spec{
			Name: name,
			Mode: ModeSchedule,
			Args: []string{name},
			Cron: trimmed,
		}).Validate(); err != nil {
			return 0, "", UsageError(fmt.Errorf("--cron: %w", err))
		}
		return 0, trimmed, nil
	}
	if intervalSet {
		if interval < time.Minute {
			return 0, "", UsageError(fmt.Errorf("--interval: expected duration >= 1m, found %s", interval))
		}
		return interval, "", nil
	}
	return c.defaultInterval(), "", nil
}

func (c CLI) resolveExecutable() (string, error) {
	exeFn := c.Executable
	if exeFn == nil {
		exeFn = os.Executable
	}
	if exe, err := exeFn(); err == nil && strings.TrimSpace(exe) != "" {
		if resolved, rerr := filepath.EvalSymlinks(exe); rerr == nil && resolved != "" {
			return resolved, nil
		}
		return exe, nil
	}
	lookFn := c.lookPathFn()
	if p, err := lookFn(c.toolName()); err == nil && strings.TrimSpace(p) != "" {
		return p, nil
	}
	return c.toolName(), nil
}

func (c CLI) lookPathFn() func(string) (string, error) {
	if c.LookPath != nil {
		return c.LookPath
	}
	return exec.LookPath
}

func (c CLI) environ() []string {
	if c.Environ != nil {
		return c.Environ()
	}
	return os.Environ()
}

func (c CLI) writeUsage(w io.Writer) {
	tool := c.toolName()
	modes := formatModes(c.supportedModes())
	fmt.Fprintf(w, `Usage:
  %s service install [--backend auto|launchd|systemd|cron] [--mode %s] [--interval <d> | --cron <expr>] [--dry-run] [--no-load]
  %s service uninstall [--backend auto|launchd|systemd|cron]
  %s service start [--backend auto|launchd|systemd|cron]
  %s service stop [--backend auto|launchd|systemd|cron]
  %s service restart [--backend auto|launchd|systemd|cron]
  %s service status [--backend auto|launchd|systemd|cron] [--json]
`, tool, modes, tool, tool, tool, tool, tool)
}

// WriteArtifacts formats rendered service artifacts as "# <path>\n<content>"
// sections separated by blank lines.
func WriteArtifacts(out io.Writer, artifacts []Artifact) error {
	for i, art := range artifacts {
		if i > 0 {
			if _, err := fmt.Fprintln(out); err != nil {
				return fmt.Errorf("write artifact separator: %w", err)
			}
		}
		if _, err := fmt.Fprintf(out, "# %s\n%s", art.Path, art.Content); err != nil {
			return fmt.Errorf("write artifact %s: %w", art.Path, err)
		}
		if !strings.HasSuffix(art.Content, "\n") {
			if _, err := fmt.Fprintln(out); err != nil {
				return fmt.Errorf("write artifact newline: %w", err)
			}
		}
	}
	return nil
}

// WriteStatus writes st to out either as indented JSON (when asJSON is true)
// or as canonical key: value lines.
func WriteStatus(out io.Writer, st Status, asJSON bool) error {
	if asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		if err := enc.Encode(st); err != nil {
			return fmt.Errorf("encode status json: %w", err)
		}
		return nil
	}
	if _, err := fmt.Fprintf(out, "backend: %s\ninstalled: %t\nenabled: %t\nrunning: %t\n",
		st.Backend, st.Installed, st.Enabled, st.Running); err != nil {
		return fmt.Errorf("write status: %w", err)
	}
	if st.PID > 0 {
		if _, err := fmt.Fprintf(out, "pid: %d\n", st.PID); err != nil {
			return fmt.Errorf("write status pid: %w", err)
		}
	}
	if st.LastExitCode != nil {
		if _, err := fmt.Fprintf(out, "last_exit_code: %d\n", *st.LastExitCode); err != nil {
			return fmt.Errorf("write status exit code: %w", err)
		}
	}
	if len(st.UnitPaths) > 0 {
		if _, err := fmt.Fprintf(out, "units: %s\n", strings.Join(st.UnitPaths, ", ")); err != nil {
			return fmt.Errorf("write status units: %w", err)
		}
	}
	if st.Detail != "" {
		if _, err := fmt.Fprintf(out, "detail: %s\n", st.Detail); err != nil {
			return fmt.Errorf("write status detail: %w", err)
		}
	}
	return nil
}

// WriteInstallSummary writes a consistent one-line summary for `service install`.
func WriteInstallSummary(out io.Writer, name string, mode Mode, res InstallResult) error {
	paths := make([]string, len(res.Artifacts))
	for i, art := range res.Artifacts {
		paths[i] = art.Path
	}
	if _, err := fmt.Fprintf(out, "installed %s service (%s, mode=%s, loaded=%t, changed=%t): %s\n",
		name, res.Backend, mode, res.Loaded, res.Changed, strings.Join(paths, ", ")); err != nil {
		return fmt.Errorf("write install summary: %w", err)
	}
	return nil
}

func serviceTarget(backendName, serviceName, launchdLabel string) string {
	if backendName == BackendLaunchd && launchdLabel != "" {
		return launchdLabel
	}
	return serviceName
}

func applyLeadingFlags(fs *flag.FlagSet, leadingSet map[string]string) {
	for name, val := range leadingSet {
		_ = fs.Set(name, val)
	}
}

func hasKey(m map[string]string, k string) bool {
	_, ok := m[k]
	return ok
}

func isHelpArg(s string) bool {
	return s == "-h" || s == "--help" || s == "help"
}

func formatModes(modes []Mode) string {
	parts := make([]string, len(modes))
	for i, m := range modes {
		parts[i] = string(m)
	}
	return strings.Join(parts, "|")
}

func writeCLIError(stderr io.Writer, prefix string, err error) int {
	fmt.Fprintf(stderr, "%s: %v\n", prefix, err)
	var ue cliUsageError
	if errors.As(err, &ue) {
		return 2
	}
	return 1
}
