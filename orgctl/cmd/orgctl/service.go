package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	pkgservice "github.com/chorong-sh/chorong/pkg/service"
)

// Test hooks for orgctl service management; nil in production.
var (
	testOrgctlServiceSystem     *pkgservice.System
	testOrgctlServiceExecutable func() (string, error)
	testOrgctlServiceLookPath   func(string) (string, error)
	testOrgctlServiceEnviron    func() []string
)

type orgctlServiceInstallFlags struct {
	specPath     string
	command      string
	machine      string
	role         string
	agentsMDRoot string
	cronStateDir string
	agentsOnly   bool
}

func newOrgctlServiceCLI() *pkgservice.CLI {
	var flags orgctlServiceInstallFlags
	return &pkgservice.CLI{
		ToolName:        "orgctl",
		ServiceName:     "orgctl",
		SupportedModes:  []pkgservice.Mode{pkgservice.ModeSchedule},
		DefaultMode:     pkgservice.ModeSchedule,
		DefaultInterval: time.Hour,
		RegisterInstallFlags: func(fs *flag.FlagSet) {
			fs.StringVar(&flags.specPath, "spec", "", "path to rendered org SPEC.json (required)")
			fs.StringVar(&flags.command, "command", "plan", "periodic command to schedule: plan or drift")
			fs.StringVar(&flags.machine, "machine", "", "machine filter for plan")
			fs.StringVar(&flags.role, "role", "", "role filter for plan")
			fs.StringVar(&flags.agentsMDRoot, "agents-md-root", "", "directory root where AGENTS.md files are rendered")
			fs.StringVar(&flags.cronStateDir, "cron-state-dir", "", "directory containing published session crons (plan only)")
			fs.BoolVar(&flags.agentsOnly, "agents-only", false, "skip undeclared tabs that run no agent (drift only)")
		},
		BuildSpec: func(_ context.Context, opts pkgservice.CLIInstallOptions) (pkgservice.Spec, error) {
			return buildOrgctlServiceSpec(flags, opts)
		},
		System:     testOrgctlServiceSystem,
		Executable: testOrgctlServiceExecutable,
		LookPath:   testOrgctlServiceLookPath,
		Environ:    testOrgctlServiceEnviron,
	}
}

func buildOrgctlServiceSpec(flags orgctlServiceInstallFlags, opts pkgservice.CLIInstallOptions) (pkgservice.Spec, error) {
	specPath := strings.TrimSpace(flags.specPath)
	if specPath == "" {
		return pkgservice.Spec{}, pkgservice.UsageError(errors.New("--spec is required"))
	}
	absSpec, err := filepath.Abs(specPath)
	if err != nil {
		return pkgservice.Spec{}, fmt.Errorf("resolve spec path %s: %w", specPath, err)
	}

	cmdName := strings.ToLower(strings.TrimSpace(flags.command))
	if cmdName == "" {
		cmdName = "plan"
	}
	switch cmdName {
	case "plan":
		if flags.agentsOnly {
			return pkgservice.Spec{}, pkgservice.UsageError(errors.New("--agents-only applies only to --command drift"))
		}
	case "drift":
		if flags.machine != "" || flags.role != "" || flags.cronStateDir != "" {
			return pkgservice.Spec{}, pkgservice.UsageError(errors.New("--machine, --role, and --cron-state-dir apply only to --command plan"))
		}
	default:
		return pkgservice.Spec{}, pkgservice.UsageError(fmt.Errorf("--command: expected \"plan\" or \"drift\", found %q", flags.command))
	}

	args := []string{opts.Executable, cmdName}
	if flags.machine != "" {
		args = append(args, "--machine", flags.machine)
	}
	if flags.role != "" {
		args = append(args, "--role", flags.role)
	}
	if flags.agentsMDRoot != "" {
		absRoot, err := filepath.Abs(flags.agentsMDRoot)
		if err != nil {
			return pkgservice.Spec{}, fmt.Errorf("resolve --agents-md-root %s: %w", flags.agentsMDRoot, err)
		}
		args = append(args, "--agents-md-root", absRoot)
	}
	if flags.cronStateDir != "" {
		absCronDir, err := filepath.Abs(flags.cronStateDir)
		if err != nil {
			return pkgservice.Spec{}, fmt.Errorf("resolve --cron-state-dir %s: %w", flags.cronStateDir, err)
		}
		args = append(args, "--cron-state-dir", absCronDir)
	}
	if flags.agentsOnly {
		args = append(args, "--agents-only")
	}
	args = append(args, absSpec)

	var extraDirs []string
	if strings.ContainsRune(opts.Executable, filepath.Separator) {
		extraDirs = append(extraDirs, filepath.Dir(opts.Executable))
	}
	for _, bin := range []string{"herdr", "agentbus"} {
		if p, err := opts.LookPath(bin); err == nil && strings.TrimSpace(p) != "" {
			extraDirs = append(extraDirs, filepath.Dir(p))
		}
	}
	vars := pkgservice.CaptureEnv(opts.Environ, "HOME", "XDG_CONFIG_HOME", "XDG_STATE_HOME")
	vars = pkgservice.WithPATH(vars, pkgservice.CapturePATH(opts.Environ, extraDirs...))

	logPath := orgctlServiceLogPath(opts.Environ)
	spec := pkgservice.Spec{
		Name:        "orgctl",
		Description: "Chorong orgctl periodic drift/plan check",
		Mode:        pkgservice.ModeSchedule,
		Args:        args,
		WorkDir:     filepath.Dir(absSpec),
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

func orgctlServiceLogPath(environ []string) string {
	for _, kv := range pkgservice.CaptureEnv(environ, "XDG_STATE_HOME") {
		if kv[1] != "" {
			return filepath.Join(kv[1], "orgctl", "service.log")
		}
	}
	for _, kv := range pkgservice.CaptureEnv(environ, "HOME") {
		if kv[1] != "" {
			return filepath.Join(kv[1], ".local", "state", "orgctl", "service.log")
		}
	}
	return ""
}

func orgctlLockPath(cmdName, specPath string) string {
	stateRoot := strings.TrimSpace(os.Getenv("XDG_STATE_HOME"))
	if stateRoot == "" {
		home := strings.TrimSpace(os.Getenv("HOME"))
		if home == "" {
			return ""
		}
		stateRoot = filepath.Join(home, ".local", "state")
	}
	norm := specPath
	if abs, err := filepath.Abs(specPath); err == nil {
		if resolved, rerr := filepath.EvalSymlinks(abs); rerr == nil {
			norm = filepath.Clean(resolved)
		} else {
			norm = filepath.Clean(abs)
		}
	}
	sum := sha256.Sum256([]byte(norm))
	return filepath.Join(stateRoot, "orgctl", fmt.Sprintf("%s-%s.lock", cmdName, hex.EncodeToString(sum[:6])))
}

func acquireOrgctlLock(cmdName, specPath string, stderr io.Writer) (*pkgservice.InstanceLock, bool, error) {
	lockPath := orgctlLockPath(cmdName, specPath)
	if lockPath == "" {
		return nil, false, nil
	}
	lock, err := pkgservice.AcquireLock(lockPath)
	if err != nil {
		if errors.Is(err, pkgservice.ErrAlreadyRunning) {
			fmt.Fprintf(stderr, "orgctl %s: %v\n", cmdName, err)
			return nil, true, nil
		}
		return nil, false, fmt.Errorf("acquire lock: %w", err)
	}
	return lock, false, nil
}
