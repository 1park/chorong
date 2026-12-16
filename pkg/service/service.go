package service

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"strings"
	"time"
)

// Mode identifies how a service is executed by the host supervisor.
type Mode string

const (
	// ModeDaemon runs a long-lived background process supervised for restarts.
	ModeDaemon Mode = "daemon"
	// ModeSchedule runs a command periodically on an interval or cron schedule.
	ModeSchedule Mode = "schedule"
)

// RestartPolicy controls when a daemon process is restarted after exit.
type RestartPolicy string

const (
	// RestartAlways restarts the daemon regardless of exit status.
	RestartAlways RestartPolicy = "always"
	// RestartOnFailure restarts the daemon only on a non-zero exit status.
	RestartOnFailure RestartPolicy = "on-failure"
	// RestartNever disables automatic restarts after exit.
	RestartNever RestartPolicy = "never"
)

// Built-in backend names accepted by Config.Backend and ResolveOptions.Backend.
const (
	BackendAuto    = "auto"
	BackendLaunchd = "launchd"
	BackendSystemd = "systemd"
	BackendCron    = "cron"
)

// Sentinel errors returned by Backend implementations and Resolve.
var (
	// ErrNoBackend indicates no compatible service manager could be detected.
	ErrNoBackend = errors.New("no compatible service backend found")
	// ErrUnsupportedMode indicates a backend does not support the requested Mode.
	ErrUnsupportedMode = errors.New("service mode not supported by backend")
	// ErrUnsupportedOperation indicates a backend does not support a lifecycle operation.
	ErrUnsupportedOperation = errors.New("operation not supported by backend")
)

var (
	nameRE   = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*$`)
	labelRE  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
	envKeyRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	unitRE   = regexp.MustCompile(`^[A-Za-z0-9._@:-]+$`)
)

// Spec declaratively describes a user-level daemon or scheduled job.
type Spec struct {
	// Identity.
	Name        string
	Label       string
	Description string

	// Mode selects ModeDaemon or ModeSchedule.
	Mode Mode

	// Execution.
	Args       []string
	WorkDir    string
	Env        [][2]string
	PreStart   []string
	StdoutPath string
	StderrPath string
	// MaxLogBytes rotates StdoutPath and StderrPath to <path>.1 on start when
	// at or above this size (0 disables rotation).
	MaxLogBytes int64

	// Daemon options (ModeDaemon).
	Restart RestartPolicy
	//lint:ignore ST1011 Field name matches systemd RestartSec per package spec.
	RestartSec time.Duration
	After      []string

	// Schedule options (ModeSchedule; Interval and Cron are mutually exclusive).
	Interval time.Duration
	Cron     string
}

// EffectiveLabel returns Spec.Label if set, or the default reverse-DNS label
// "sh.chorong." + Spec.Name.
func (s Spec) EffectiveLabel() string {
	if s.Label != "" {
		return s.Label
	}
	return "sh.chorong." + s.Name
}

// EffectiveRestart returns Spec.Restart if set, or RestartOnFailure as the
// default daemon restart policy.
func (s Spec) EffectiveRestart() RestartPolicy {
	if s.Restart != "" {
		return s.Restart
	}
	return RestartOnFailure
}

// Validate checks that s is well-formed and internally consistent.
func (s Spec) Validate() error {
	if !nameRE.MatchString(s.Name) {
		return fmt.Errorf("invalid service name %q: must match ^[a-z0-9][a-z0-9._-]*$", s.Name)
	}
	if s.Label != "" && !labelRE.MatchString(s.Label) {
		return fmt.Errorf("invalid launchd label %q: must match ^[A-Za-z0-9][A-Za-z0-9._-]*$", s.Label)
	}
	if hasControlLineBreak(s.Description) {
		return errors.New("description must not contain newlines or NUL bytes")
	}
	if len(s.Args) == 0 {
		return errors.New("args must not be empty")
	}
	if strings.TrimSpace(s.Args[0]) == "" {
		return errors.New("args[0] (executable) must not be empty")
	}
	for i, arg := range s.Args {
		if hasControlLineBreak(arg) {
			return fmt.Errorf("args[%d] must not contain newlines or NUL bytes", i)
		}
	}
	if len(s.PreStart) > 0 {
		if strings.TrimSpace(s.PreStart[0]) == "" {
			return errors.New("pre-start executable must not be empty")
		}
		for i, arg := range s.PreStart {
			if hasControlLineBreak(arg) {
				return fmt.Errorf("pre-start[%d] must not contain newlines or NUL bytes", i)
			}
		}
	}
	if hasControlLineBreak(s.WorkDir) {
		return errors.New("work directory must not contain newlines or NUL bytes")
	}
	if hasControlLineBreak(s.StdoutPath) {
		return errors.New("stdout path must not contain newlines or NUL bytes")
	}
	if hasControlLineBreak(s.StderrPath) {
		return errors.New("stderr path must not contain newlines or NUL bytes")
	}
	if s.MaxLogBytes < 0 {
		return fmt.Errorf("max log bytes must be non-negative, got %d", s.MaxLogBytes)
	}
	for i, kv := range s.Env {
		if !envKeyRE.MatchString(kv[0]) {
			return fmt.Errorf("invalid env key %q at index %d", kv[0], i)
		}
		if hasControlLineBreak(kv[1]) {
			return fmt.Errorf("env value for %q must not contain newlines or NUL bytes", kv[0])
		}
	}
	for i, after := range s.After {
		if !unitRE.MatchString(after) {
			return fmt.Errorf("invalid after unit %q at index %d", after, i)
		}
	}

	switch s.Mode {
	case ModeDaemon:
		if s.Interval != 0 {
			return errors.New("interval cannot be set in daemon mode")
		}
		if strings.TrimSpace(s.Cron) != "" {
			return errors.New("cron cannot be set in daemon mode")
		}
		switch s.Restart {
		case "", RestartAlways, RestartOnFailure, RestartNever:
		default:
			return fmt.Errorf("invalid restart policy %q: want always, on-failure, or never", s.Restart)
		}
		if s.RestartSec < 0 {
			return fmt.Errorf("restart delay must be non-negative, got %s", s.RestartSec)
		}
	case ModeSchedule:
		if s.Restart != "" {
			return errors.New("restart policy cannot be set in schedule mode")
		}
		if s.RestartSec != 0 {
			return errors.New("restart delay cannot be set in schedule mode")
		}
		hasInterval := s.Interval != 0
		hasCron := strings.TrimSpace(s.Cron) != ""
		if !hasInterval && !hasCron {
			return errors.New("schedule mode requires either interval or cron")
		}
		if hasInterval && hasCron {
			return errors.New("interval and cron are mutually exclusive")
		}
		if hasInterval && s.Interval < time.Minute {
			return fmt.Errorf("schedule interval must be at least 1m, got %s", s.Interval)
		}
		if hasCron {
			if _, err := parseCronExpr(s.Cron); err != nil {
				return fmt.Errorf("invalid cron expression %q: %w", s.Cron, err)
			}
		}
	default:
		return fmt.Errorf("invalid mode %q: want %q or %q", s.Mode, ModeDaemon, ModeSchedule)
	}
	return nil
}

func hasControlLineBreak(s string) bool {
	return strings.ContainsAny(s, "\x00\r\n")
}

// Artifact is a rendered unit file, plist, or crontab block produced by Render.
type Artifact struct {
	Path    string
	Content string
	Mode    fs.FileMode
}

// InstallOptions controls how Backend.Install applies rendered artifacts.
type InstallOptions struct {
	// NoLoad writes files without loading, enabling, or starting them.
	NoLoad bool
}

// InstallResult summarizes the outcome of Backend.Install.
type InstallResult struct {
	Backend   string
	Artifacts []Artifact
	Changed   bool
	Loaded    bool
}

// Status reports the observed state of a managed service or schedule.
type Status struct {
	Backend      string   `json:"backend"`
	Installed    bool     `json:"installed"`
	Enabled      bool     `json:"enabled"`
	Running      bool     `json:"running"`
	PID          int      `json:"pid,omitempty"`
	LastExitCode *int     `json:"last_exit_code,omitempty"`
	UnitPaths    []string `json:"unit_paths,omitempty"`
	Detail       string   `json:"detail,omitempty"`
}

// Config holds user-facing service backend configuration suitable for
// embedding in tool configuration files.
type Config struct {
	Backend string `json:"backend,omitempty" toml:"backend,omitempty" yaml:"backend,omitempty"`
}

// Validate checks that Config.Backend is empty, "auto", or a known backend name.
func (c Config) Validate() error {
	switch strings.ToLower(strings.TrimSpace(c.Backend)) {
	case "", BackendAuto, BackendLaunchd, BackendSystemd, BackendCron:
		return nil
	default:
		return fmt.Errorf("unknown service backend %q: want auto, launchd, systemd, or cron", c.Backend)
	}
}

// Backend abstracts a host user-service or job-scheduler manager.
type Backend interface {
	Name() string
	Supports(mode Mode) bool
	Render(spec Spec) ([]Artifact, error)
	Install(ctx context.Context, spec Spec, opts InstallOptions) (InstallResult, error)
	Uninstall(ctx context.Context, name string) error
	Start(ctx context.Context, name string) error
	Stop(ctx context.Context, name string) error
	Restart(ctx context.Context, name string) error
	Status(ctx context.Context, name string) (Status, error)
}
