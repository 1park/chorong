package herdr

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
)

// ErrManagedCodexBinding means the requested identity is no longer bound.
var ErrManagedCodexBinding = errors.New("managed Codex binding changed")

// CheckManagedCodex confirms a local Codex TUI in the exact session, with
// the requested opt-in server in its argv. At readiness it also checks the composer.
func (a *Adapter) CheckManagedCodex(ctx context.Context, raw, thread, socket string, readiness bool) error {
	machine, session, pane, err := parseHandle(raw)
	if err != nil || machine != localMachine || session == "" || session != thread {
		return fmt.Errorf("%w: recovery requires a local Herdr handle for the exact thread", ErrManagedCodexBinding)
	}
	agents, err := a.agents(ctx, machine)
	if err != nil {
		return fmt.Errorf("verify managed session: %w", err)
	}
	for _, ag := range agents {
		if ag.PaneID != pane {
			continue
		}
		if ag.Session.Value == "" || ag.Agent == "" {
			return errors.New("managed Codex session is not currently observable")
		}
		if ag.Session.Value != session || ag.Agent != "codex" {
			return fmt.Errorf("%w: pane reports a different agent or session", ErrManagedCodexBinding)
		}
		if readiness && ag.Status != "idle" && ag.Status != "done" {
			return errors.New("managed Codex pane is active, blocked, or unreadable")
		}
		info, err := a.ProcessInfo(ctx, pane)
		if err != nil {
			return fmt.Errorf("verify managed process: %w", err)
		}
		for _, process := range info.ForegroundProcesses {
			if len(process.Argv) != 0 && filepath.Base(process.Argv[0]) == "codex" {
				endpoint := codexRemote(process.Argv[1:])
				if endpoint != "unix://"+socket {
					return fmt.Errorf("%w: Codex foreground process reports a different endpoint", ErrManagedCodexBinding)
				}
				if !readiness {
					return nil
				}
				empty, reason, err := a.ComposerEmpty(ctx, raw)
				if err != nil {
					return fmt.Errorf("verify Codex composer: %w", err)
				}
				if !empty {
					return fmt.Errorf("managed Codex composer is not clear: %s", reason)
				}
				return nil
			}
		}
	}
	return errors.New("managed Codex foreground process is not currently observable")
}

func codexRemote(args []string) string {
	var endpoint string
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "--":
			return endpoint
		case args[i] == "--remote" && i+1 < len(args):
			i++
			endpoint = args[i]
		case strings.HasPrefix(args[i], "--remote="):
			endpoint = strings.TrimPrefix(args[i], "--remote=")
		}
	}
	return endpoint
}
