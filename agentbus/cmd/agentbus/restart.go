package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"time"

	"github.com/chorong-sh/chorong/agentbus/internal/config"
	"github.com/chorong-sh/chorong/agentbus/internal/daemon"
	"github.com/chorong-sh/chorong/agentbus/internal/hibernate"
)

// restartUsage is the usage line of agentbus restart.
const restartUsage = "agentbus restart <name> [--fresh | --resume] [--model M] [--machine <m>] [--handoff-timeout 10m] [--no-handoff] [--no-resend] [--dry-run]"

type restartArgs struct {
	target         string
	fresh          bool
	model          string
	machine        string
	handoffTimeout time.Duration
	noHandoff      bool
	noResend       bool
	dryRun         bool
}

// cmdRestart hands off, parks, relaunches, and accounts for messages of an agent.
func cmdRestart(ctx context.Context, args, env []string, stdout, stderr io.Writer) int {
	r, err := parseRestart(args, stderr)
	if err != nil {
		if !errors.Is(err, flag.ErrHelp) {
			fmt.Fprintf(stderr, "agentbus restart: %s\n", err)
			fmt.Fprintln(stderr, "agentbus restart: usage: "+restartUsage)
		}
		return 2
	}
	cfg, err := hubSettings(env)
	if err != nil {
		fmt.Fprintf(stderr, "agentbus restart: %s\n", err)
		return 1
	}
	resp, code := callDaemon(ctx, env, daemon.Request{
		Op:  "restart",
		Env: env,
		Restart: &daemon.RestartArgs{
			Target:         r.target,
			Fresh:          r.fresh,
			Model:          r.model,
			Machine:        r.machine,
			HandoffTimeout: r.handoffTimeout.String(),
			NoHandoff:      r.noHandoff,
			NoResend:       r.noResend,
			DryRun:         r.dryRun,
			CallerPane:     envGet(env, "HERDR_PANE_ID"),
			DialogRules:    cfg.DialogRules,
		},
	}, stderr)
	if code != 0 {
		return code
	}
	if resp.Restart != nil && resp.Restart.LaunchCommand != "" {
		fmt.Fprintf(stdout, "launch: %s\n", resp.Restart.LaunchCommand)
	}
	if !resp.OK {
		fmt.Fprintf(stderr, "agentbus restart: %s\n", resp.Error)
		if resp.Restart != nil && resp.Restart.Parked {
			fmt.Fprintf(stderr, "agentbus restart: %s stays parked; next: %s\n", resp.Restart.Name, resp.Restart.NextCommand)
		}
		if resp.State == daemon.UnknownTarget {
			return 2
		}
		return 1
	}
	if resp.Restart == nil {
		fmt.Fprintf(stdout, "restarted %s (%s)\n", r.target, resp.Handle)
		return 0
	}
	writeRestartReport(stdout, resp.Restart)
	return 0
}

func writeRestartReport(w io.Writer, rep *daemon.RestartReply) {
	if rep.DryRun {
		fmt.Fprintf(w, "dry-run: would restart %s (%s)\n", rep.Name, rep.OldHandle)
		return
	}
	fmt.Fprintf(w, "restarted %s: %s -> %s\n", rep.Name, rep.OldHandle, rep.NewHandle)
	fmt.Fprintln(w, "delivered to new holder:")
	if len(rep.Delivered) == 0 {
		fmt.Fprintln(w, "  (none)")
	} else {
		for _, m := range rep.Delivered {
			fmt.Fprintf(w, "  %s  from %s\n", m.ID, m.From)
		}
	}
	fmt.Fprintln(w, "resent:")
	if len(rep.Resent) == 0 {
		fmt.Fprintln(w, "  (none)")
	} else {
		for _, m := range rep.Resent {
			if rep.NoResend {
				fmt.Fprintf(w, "  %s  from %s (%s)\n", m.ID, m.From, m.State)
				continue
			}
			if m.OriginalID != "" && m.OriginalID != m.ID {
				fmt.Fprintf(w, "  %s -> %s  from %s (%s)\n", m.OriginalID, m.ID, m.From, m.State)
				continue
			}
			fmt.Fprintf(w, "  %s  from %s (%s)\n", m.ID, m.From, m.State)
		}
	}
	fmt.Fprintln(w, "still held:")
	if len(rep.StillHeld) == 0 {
		fmt.Fprintln(w, "  (none)")
	} else {
		for _, m := range rep.StillHeld {
			fmt.Fprintf(w, "  %s  from %s (%s)\n", m.ID, m.From, m.State)
		}
	}
}

func parseRestart(args []string, stderr io.Writer) (restartArgs, error) {
	var r restartArgs
	fs := flag.NewFlagSet("restart", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {}
	fresh := fs.Bool("fresh", false, "start a new session with configured launch flags, model, and start prompt")
	resume := fs.Bool("resume", false, "resume the existing session through the wake path (default)")
	fs.StringVar(&r.model, "model", "", "override the model for relaunch (\"keep\" keeps the original)")
	fs.StringVar(&r.machine, "machine", "", "target machine label (local for this machine)")
	fs.DurationVar(&r.handoffTimeout, "handoff-timeout", hibernate.DefaultHandoffTimeout, "how long to wait for the handoff reply")
	fs.BoolVar(&r.noHandoff, "no-handoff", false, "skip the handoff request and reply wait")
	fs.BoolVar(&r.noResend, "no-resend", false, "only list unread post-handoff messages without resending them")
	fs.BoolVar(&r.dryRun, "dry-run", false, "run park checks and print the resolved launch command without changing anything")
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return restartArgs{}, err
	}
	if *fresh && *resume {
		return restartArgs{}, errors.New("pass --fresh or --resume, not both")
	}
	r.fresh = *fresh
	modelSet := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "model" {
			modelSet = true
		}
	})
	if modelSet {
		if err := config.ValidateWakeModel(r.model); err != nil {
			return restartArgs{}, fmt.Errorf("model: %w", err)
		}
	}
	if r.handoffTimeout <= 0 {
		return restartArgs{}, errors.New("--handoff-timeout must be positive")
	}
	if len(pos) != 1 || pos[0] == "" {
		return restartArgs{}, errors.New("want one name, handle, or pane")
	}
	r.target = pos[0]
	return r, nil
}
