package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/chorong-sh/chorong/agentbus/internal/config"
	"github.com/chorong-sh/chorong/agentbus/internal/hibernate"
	pkgservice "github.com/chorong-sh/chorong/pkg/service"
)

const (
	jobsRunnerServiceName  = "jobs-runner"
	jobsRunnerLaunchdLabel = "jobs-runner"
)

type serviceUnit struct {
	serviceName  string
	launchdLabel string
}

func (u serviceUnit) target(backendName string) string {
	if backendName == pkgservice.BackendLaunchd {
		return u.launchdLabel
	}
	return u.serviceName
}

type namedServiceStatus struct {
	Name string `json:"name"`
	pkgservice.Status
}

type multiServiceStatus struct {
	Backend   string               `json:"backend"`
	Installed bool                 `json:"installed"`
	Enabled   bool                 `json:"enabled"`
	Running   bool                 `json:"running"`
	Services  []namedServiceStatus `json:"services"`
}

func cmdService(ctx context.Context, args, env []string, stdout, stderr io.Writer) int {
	leading, rest, code := extractServiceLeadingFlags(args, stderr)
	if code != 0 {
		return code
	}
	if len(rest) == 0 {
		fmt.Fprintln(stderr, "agentbus service: want a subcommand: install, uninstall, start, stop, restart, status")
		return 2
	}
	if isHelpFlag(rest[0]) {
		if cmd, ok := findCommand("service"); ok {
			printCommandHelp(stdout, cmd)
		}
		return 0
	}
	sub, subArgs := rest[0], rest[1:]
	if len(subArgs) > 0 && isHelpFlag(subArgs[0]) {
		if cmd, ok := findCommand("service"); ok {
			printCommandHelp(stdout, cmd)
		}
		return 0
	}
	switch sub {
	case "install":
		return cmdServiceInstall(ctx, leading, subArgs, env, stdout, stderr)
	case "uninstall":
		return cmdServiceLifecycle(ctx, "uninstall", "uninstalled", leading, subArgs, env, stdout, stderr, func(b pkgservice.Backend, target string) error {
			return b.Uninstall(ctx, target)
		})
	case "start":
		return cmdServiceLifecycle(ctx, "start", "started", leading, subArgs, env, stdout, stderr, func(b pkgservice.Backend, target string) error {
			return b.Start(ctx, target)
		})
	case "stop":
		return cmdServiceLifecycle(ctx, "stop", "stopped", leading, subArgs, env, stdout, stderr, func(b pkgservice.Backend, target string) error {
			return b.Stop(ctx, target)
		})
	case "restart":
		return cmdServiceLifecycle(ctx, "restart", "restarted", leading, subArgs, env, stdout, stderr, func(b pkgservice.Backend, target string) error {
			return b.Restart(ctx, target)
		})
	case "status":
		return cmdServiceStatus(ctx, leading, subArgs, env, stdout, stderr)
	default:
		fmt.Fprintf(stderr, "agentbus service: unknown subcommand %q (want install, uninstall, start, stop, restart, or status)\n", sub)
		return 2
	}
}

type serviceLeadingFlags struct {
	backend    string
	backendSet bool
	jobsRunner bool
}

func extractServiceLeadingFlags(args []string, stderr io.Writer) (serviceLeadingFlags, []string, int) {
	var out serviceLeadingFlags
	i := 0
	for i < len(args) {
		arg := args[i]
		if !strings.HasPrefix(arg, "-") {
			break
		}
		switch {
		case arg == "--backend" || arg == "-backend":
			if i+1 >= len(args) {
				fmt.Fprintln(stderr, "agentbus service: --backend needs a value (auto, launchd, or systemd)")
				return serviceLeadingFlags{}, nil, 2
			}
			out.backend = args[i+1]
			out.backendSet = true
			i += 2
		case strings.HasPrefix(arg, "--backend="):
			out.backend = strings.TrimPrefix(arg, "--backend=")
			out.backendSet = true
			i++
		case strings.HasPrefix(arg, "-backend="):
			out.backend = strings.TrimPrefix(arg, "-backend=")
			out.backendSet = true
			i++
		case arg == "--jobs-runner" || arg == "-jobs-runner":
			out.jobsRunner = true
			i++
		default:
			return out, args[i:], 0
		}
	}
	return out, args[i:], 0
}

func mergeLeadingInstallFlags(leading serviceLeadingFlags, subArgs []string, flags *installFlags, cmdName string, stderr io.Writer) int {
	if leading.backendSet {
		val := strings.ToLower(strings.TrimSpace(leading.backend))
		if val == "" {
			fmt.Fprintf(stderr, "agentbus %s: --backend must not be empty (want auto, launchd, or systemd)\n", cmdName)
			return 2
		}
		if err := config.ValidateServiceBackend(val); err != nil {
			fmt.Fprintf(stderr, "agentbus %s: %s\n", cmdName, err)
			return 2
		}
		if flags.backend == "" && !hasFlag(subArgs, "backend") {
			flags.backend = val
		}
	}
	if leading.jobsRunner {
		flags.jobsRunner = true
	}
	return 0
}

func hasFlag(args []string, name string) bool {
	for _, a := range args {
		if a == "--" {
			return false
		}
		if a == "--"+name || a == "-"+name || strings.HasPrefix(a, "--"+name+"=") || strings.HasPrefix(a, "-"+name+"=") {
			return true
		}
	}
	return false
}

func cmdServiceInstall(ctx context.Context, leading serviceLeadingFlags, args, env []string, stdout, stderr io.Writer) int {
	flags, code := parseInstallFlags("service install", args, true, stderr)
	if code != 0 {
		return code
	}
	if code := mergeLeadingInstallFlags(leading, args, &flags, "service install", stderr); code != 0 {
		return code
	}
	cfg, err := hubSettings(env)
	if err != nil {
		fmt.Fprintf(stderr, "agentbus service install: %s\n", err)
		return 1
	}
	if flags.jobsRunner {
		return installJobsRunner(ctx, "agentbus service install", cfg, flags, env, stdout, stderr)
	}
	if cfg.Hub != "" {
		return installTunnelSpecs(ctx, "agentbus service install", cfg, flags, env, stdout, stderr)
	}
	return installLocalDaemon(ctx, "agentbus service install", cfg, flags, env, stdout, stderr)
}

func installJobsRunner(ctx context.Context, prefix string, cfg config.Config, flags installFlags, env []string, stdout, stderr io.Writer) int {
	if _, err := homeFrom(env); err != nil {
		fmt.Fprintf(stderr, "%s: %s\n", prefix, err)
		return 1
	}
	exe, err := serviceExecutableFn(ctx)()
	if err != nil {
		fmt.Fprintf(stderr, "%s: cannot find this executable: %s\n", prefix, err)
		return 1
	}
	noLoad := flags.noLoad || envFlag(env, "AGENTBUS_INSTALL_NO_LOAD")
	backend, err := resolveServiceBackend(ctx, runtime.GOOS, selectedBackend(flags.backend, cfg), noLoad || flags.dryRun, env)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %s\n", prefix, err)
		return 1
	}
	spec := jobsRunnerSpec(backend.Name(), exe, env)
	if flags.dryRun {
		if err := renderAndPrintSpecs(backend, []pkgservice.Spec{spec}, stdout); err != nil {
			fmt.Fprintf(stderr, "%s: %s\n", prefix, err)
			return 1
		}
		return 0
	}
	res, wrotePath, err := installSpec(ctx, backend, spec, noLoad)
	if err != nil {
		if wrotePath != "" {
			fmt.Fprintf(stderr, "%s: wrote %s\n%s\n", prefix, wrotePath, err)
		} else {
			fmt.Fprintf(stderr, "%s: %s\n", prefix, err)
		}
		return 1
	}
	printInstallOutcome(stdout, res)
	return 0
}

func jobsRunnerSpec(backendName, exe string, env []string) pkgservice.Spec {
	vars := supervisorEnv(env)
	pathVal := envGet(env, "PATH")
	if pathVal != "" {
		vars = pkgservice.WithPATH(vars, pathVal)
	}
	var stderrPath string
	if backendName == pkgservice.BackendLaunchd {
		if home := envGet(env, "HOME"); home != "" {
			stderrPath = filepath.Join(home, "Library", "Logs", jobsRunnerServiceName+".log")
		}
	}
	return pkgservice.Spec{
		Name:        jobsRunnerServiceName,
		Label:       jobsRunnerLaunchdLabel,
		Description: "agentbus jobs runner",
		Mode:        pkgservice.ModeDaemon,
		Args:        []string{exe, "jobs", "runner", "--name", jobsRunnerServiceName},
		Env:         vars,
		StderrPath:  stderrPath,
		Restart:     pkgservice.RestartOnFailure,
		RestartSec:  30 * time.Second,
	}
}

func parseServiceActionFlags(cmdName string, leading serviceLeadingFlags, args []string, withJSON bool, stderr io.Writer) (backend string, jobsRunner, asJSON bool, code int) {
	fs := flag.NewFlagSet(cmdName, flag.ContinueOnError)
	fs.SetOutput(stderr)
	backendFlag := fs.String("backend", "", "service backend: auto, launchd, or systemd")
	jobsRunnerFlag := fs.Bool("jobs-runner", false, "manage the agentbus jobs runner unit")
	var jsonFlag *bool
	if withJSON {
		jsonFlag = fs.Bool("json", false, "print service status as JSON")
	}
	if err := fs.Parse(args); err != nil {
		return "", false, false, 2
	}
	if len(fs.Args()) != 0 {
		fmt.Fprintf(stderr, "agentbus %s: unexpected arguments\n", cmdName)
		return "", false, false, 2
	}
	flags := installFlags{
		backend:    strings.ToLower(strings.TrimSpace(*backendFlag)),
		jobsRunner: *jobsRunnerFlag,
	}
	set := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "backend" {
			set = true
		}
	})
	if set {
		if flags.backend == "" {
			fmt.Fprintf(stderr, "agentbus %s: --backend must not be empty (want auto, launchd, or systemd)\n", cmdName)
			return "", false, false, 2
		}
		if err := config.ValidateServiceBackend(flags.backend); err != nil {
			fmt.Fprintf(stderr, "agentbus %s: %s\n", cmdName, err)
			return "", false, false, 2
		}
	}
	if code := mergeLeadingInstallFlags(leading, args, &flags, cmdName, stderr); code != 0 {
		return "", false, false, code
	}
	if jsonFlag != nil {
		asJSON = *jsonFlag
	}
	return flags.backend, flags.jobsRunner, asJSON, 0
}

func cmdServiceLifecycle(ctx context.Context, sub, verb string, leading serviceLeadingFlags, args, env []string, stdout, stderr io.Writer, op func(pkgservice.Backend, string) error) int {
	cmdName := "service " + sub
	flagBackend, jobsRunner, _, code := parseServiceActionFlags(cmdName, leading, args, false, stderr)
	if code != 0 {
		return code
	}
	cfg, err := hubSettings(env)
	if err != nil {
		fmt.Fprintf(stderr, "agentbus %s: %s\n", cmdName, err)
		return 1
	}
	backend, err := resolveServiceBackend(ctx, runtime.GOOS, selectedBackend(flagBackend, cfg), false, env)
	if err != nil {
		fmt.Fprintf(stderr, "agentbus %s: %s\n", cmdName, err)
		return 1
	}
	units := serviceUnitsFor(ctx, backend, cfg, jobsRunner, sub == "uninstall")
	for _, u := range units {
		if err := op(backend, u.target(backend.Name())); err != nil {
			fmt.Fprintf(stderr, "agentbus %s: %s\n", cmdName, err)
			return 1
		}
		fmt.Fprintf(stdout, "%s %s (%s)\n", verb, u.serviceName, backend.Name())
	}
	return 0
}

func cmdServiceStatus(ctx context.Context, leading serviceLeadingFlags, args, env []string, stdout, stderr io.Writer) int {
	flagBackend, jobsRunner, asJSON, code := parseServiceActionFlags("service status", leading, args, true, stderr)
	if code != 0 {
		return code
	}
	cfg, err := hubSettings(env)
	if err != nil {
		fmt.Fprintf(stderr, "agentbus service status: %s\n", err)
		return 1
	}
	backend, err := resolveServiceBackend(ctx, runtime.GOOS, selectedBackend(flagBackend, cfg), false, env)
	if err != nil {
		fmt.Fprintf(stderr, "agentbus service status: %s\n", err)
		return 1
	}
	units := serviceUnitsFor(ctx, backend, cfg, jobsRunner, false)
	if len(units) == 1 {
		st, err := backend.Status(ctx, units[0].target(backend.Name()))
		if err != nil {
			fmt.Fprintf(stderr, "agentbus service status: %s\n", err)
			return 1
		}
		if asJSON {
			if err := encodeIndentedJSON(stdout, st); err != nil {
				fmt.Fprintf(stderr, "agentbus service status: %s\n", err)
				return 1
			}
			return 0
		}
		printServiceStatus(stdout, st)
		return 0
	}

	multi := multiServiceStatus{
		Backend:   backend.Name(),
		Installed: true,
		Enabled:   true,
		Running:   true,
		Services:  make([]namedServiceStatus, 0, len(units)),
	}
	for _, u := range units {
		st, err := backend.Status(ctx, u.target(backend.Name()))
		if err != nil {
			fmt.Fprintf(stderr, "agentbus service status: %s\n", err)
			return 1
		}
		multi.Installed = multi.Installed && st.Installed
		multi.Enabled = multi.Enabled && st.Enabled
		multi.Running = multi.Running && st.Running
		multi.Services = append(multi.Services, namedServiceStatus{Name: u.serviceName, Status: st})
	}
	if asJSON {
		if err := encodeIndentedJSON(stdout, multi); err != nil {
			fmt.Fprintf(stderr, "agentbus service status: %s\n", err)
			return 1
		}
		return 0
	}
	for i, s := range multi.Services {
		if i > 0 {
			fmt.Fprintln(stdout)
		}
		fmt.Fprintf(stdout, "service: %s\n", s.Name)
		printServiceStatus(stdout, s.Status)
	}
	return 0
}

func serviceUnitsFor(ctx context.Context, backend pkgservice.Backend, cfg config.Config, jobsRunner, includePolicyAlways bool) []serviceUnit {
	if jobsRunner {
		return []serviceUnit{{serviceName: jobsRunnerServiceName, launchdLabel: jobsRunnerLaunchdLabel}}
	}
	if cfg.Hub != "" {
		units := []serviceUnit{
			{serviceName: tunnelServiceName, launchdLabel: tunnelLaunchdLabel},
			{serviceName: outboxServiceName, launchdLabel: outboxLaunchdLabel},
		}
		policyUnit := serviceUnit{serviceName: policyServiceName, launchdLabel: policyLaunchdLabel}
		if includePolicyAlways || cfg.Policy().Mode != hibernate.PolicyOff {
			units = append(units, policyUnit)
		} else if st, err := backend.Status(ctx, policyUnit.target(backend.Name())); err == nil && st.Installed {
			units = append(units, policyUnit)
		}
		return units
	}
	return []serviceUnit{{serviceName: serviceName, launchdLabel: launchdLabel}}
}

func renderAndPrintSpecs(backend pkgservice.Backend, specs []pkgservice.Spec, stdout io.Writer) error {
	var all []pkgservice.Artifact
	for _, spec := range specs {
		artifacts, err := backend.Render(spec)
		if err != nil {
			return err //nolint:wrapcheck // pkg/service error already carries context
		}
		all = append(all, artifacts...)
	}
	return writeServiceArtifacts(stdout, all)
}

func writeServiceArtifacts(out io.Writer, artifacts []pkgservice.Artifact) error {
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

func printServiceStatus(out io.Writer, st pkgservice.Status) {
	fmt.Fprintf(out, "backend: %s\ninstalled: %t\nenabled: %t\nrunning: %t\n",
		st.Backend, st.Installed, st.Enabled, st.Running)
	if st.PID > 0 {
		fmt.Fprintf(out, "pid: %d\n", st.PID)
	}
	if st.LastExitCode != nil {
		fmt.Fprintf(out, "last_exit_code: %d\n", *st.LastExitCode)
	}
	if len(st.UnitPaths) > 0 {
		fmt.Fprintf(out, "units: %s\n", strings.Join(st.UnitPaths, ", "))
	}
	if st.Detail != "" {
		fmt.Fprintf(out, "detail: %s\n", st.Detail)
	}
}

func encodeIndentedJSON(out io.Writer, v any) error {
	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return fmt.Errorf("encode json: %w", err)
	}
	return nil
}
