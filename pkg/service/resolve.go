package service

import (
	"context"
	"fmt"
	"strings"
)

// ResolveOptions configures backend selection for Resolve.
type ResolveOptions struct {
	// Backend selects an explicit backend ("launchd", "systemd", "cron")
	// or auto-detection ("", "auto").
	Backend string
	// Mode optionally constrains selection to backends supporting ModeDaemon
	// or ModeSchedule.
	Mode Mode
	// System optionally overrides host OS, filesystem, and command execution.
	// When nil, the live host OS is used.
	System *System
}

// Resolve selects a Backend using explicit overrides or host auto-detection.
func Resolve(ctx context.Context, opts ResolveOptions) (Backend, error) {
	if opts.Mode != "" && opts.Mode != ModeDaemon && opts.Mode != ModeSchedule {
		return nil, fmt.Errorf("invalid mode %q: want %q or %q", opts.Mode, ModeDaemon, ModeSchedule)
	}

	name := strings.ToLower(strings.TrimSpace(opts.Backend))
	if name != "" && name != BackendAuto {
		b, err := newExplicitBackend(name, opts.System)
		if err != nil {
			return nil, err
		}
		if opts.Mode != "" && !b.Supports(opts.Mode) {
			return nil, fmt.Errorf("%w: backend %q does not support mode %q", ErrUnsupportedMode, b.Name(), opts.Mode)
		}
		return b, nil
	}

	sys := resolveSystem(opts.System)
	goos := sys.Env.GOOS()
	var probed []string

	switch goos {
	case "darwin":
		if _, err := sys.Runner.LookPath("launchctl"); err == nil {
			return NewLaunchd(&sys), nil
		}
		probed = append(probed, "launchd (launchctl not found)")

	case "linux":
		if _, err := sys.Runner.LookPath("systemctl"); err != nil {
			probed = append(probed, "systemd (systemctl not found)")
		} else {
			stdout, stderr, err := sys.Runner.Run(ctx, "systemctl", []string{"--user", "show-environment"}, nil)
			if err == nil {
				return NewSystemd(&sys), nil
			}
			probed = append(probed, "systemd ("+formatCmdError("systemctl --user unreachable", err, stdout, stderr).Error()+")")
		}
		if b, reason := probeCronFallback(sys, opts.Mode); b != nil {
			return b, nil
		} else if reason != "" {
			probed = append(probed, reason)
		}

	case "aix", "dragonfly", "freebsd", "illumos", "netbsd", "openbsd", "solaris":
		if b, reason := probeCronFallback(sys, opts.Mode); b != nil {
			return b, nil
		} else if reason != "" {
			probed = append(probed, reason)
		}

	default:
		probed = append(probed, fmt.Sprintf("os %q (no built-in service backend)", goos))
	}

	modeLabel := string(opts.Mode)
	if modeLabel == "" {
		modeLabel = "any"
	}
	return nil, fmt.Errorf(
		"%w for %s (mode=%s); probed: %s; set backend explicitly via config or --backend (launchd, systemd, cron) or run in the foreground",
		ErrNoBackend, goos, modeLabel, strings.Join(probed, "; "),
	)
}

func newExplicitBackend(name string, sys *System) (Backend, error) {
	switch name {
	case BackendLaunchd:
		return NewLaunchd(sys), nil
	case BackendSystemd:
		return NewSystemd(sys), nil
	case BackendCron:
		return NewCron(sys), nil
	default:
		return nil, fmt.Errorf("unknown service backend %q: want auto, launchd, systemd, or cron", name)
	}
}

func probeCronFallback(sys System, mode Mode) (*Cron, string) {
	if mode == ModeDaemon {
		return nil, "cron (skipped: supports schedule mode only, not daemon)"
	}
	if _, err := sys.Runner.LookPath("crontab"); err == nil {
		return NewCron(&sys), ""
	}
	return nil, "cron (crontab not found)"
}
