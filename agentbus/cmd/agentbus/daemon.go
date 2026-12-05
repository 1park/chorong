package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/chorong-sh/chorong/agentbus/internal/config"
	"github.com/chorong-sh/chorong/agentbus/internal/daemon"
	"github.com/chorong-sh/chorong/agentbus/internal/daemonrun"
	"github.com/chorong-sh/chorong/agentbus/internal/paths"
	"golang.org/x/sys/unix"
)

type daemonStatusReport struct {
	Running  bool   `json:"running"`
	LockHeld bool   `json:"lock_held"`
	PID      int    `json:"pid,omitempty"`
	Socket   string `json:"socket"`
	StateDir string `json:"state_dir"`
	Revision string `json:"revision,omitempty"`
	Hub      string `json:"hub,omitempty"`
	Detail   string `json:"detail,omitempty"`
}

func cmdDaemon(ctx context.Context, args, env []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return cmdDaemonRun(ctx, args, env, stdout, stderr)
	}
	switch args[0] {
	case "run":
		return cmdDaemonRun(ctx, args[1:], env, stdout, stderr)
	case "status":
		return cmdDaemonStatus(args[1:], env, stdout, stderr)
	case "stop":
		return cmdDaemonStop(ctx, args[1:], env, stdout, stderr)
	default:
		fmt.Fprintf(stderr, "agentbus daemon: unknown subcommand %q (want run, status, or stop)\n", args[0])
		return 2
	}
}

func cmdDaemonRun(ctx context.Context, args, env []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("daemon", flag.ContinueOnError)
	fs.SetOutput(stderr)
	sshAgentFlag := fs.String("ssh-agent-socket", "", "SSH agent socket for remote ssh/herdr calls")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			if cmd, ok := findCommand("daemon"); ok {
				printCommandHelp(stdout, cmd)
			}
			return 0
		}
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "agentbus daemon: unexpected arguments\n")
		return 2
	}
	return daemonrun.Run(ctx, daemonrun.Options{
		Prefix:         "agentbus daemon",
		SSHAgentSocket: *sshAgentFlag,
	}, env, stderr)
}

func cmdDaemonStatus(args, env []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("daemon status", flag.ContinueOnError)
	fs.SetOutput(stderr)
	asJSON := fs.Bool("json", false, "print daemon status as JSON")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			if cmd, ok := findCommand("daemon"); ok {
				printCommandHelp(stdout, cmd)
			}
			return 0
		}
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "agentbus daemon status: unexpected arguments\n")
		return 2
	}
	dirs, err := paths.FromEnv(env)
	if err != nil {
		fmt.Fprintf(stderr, "agentbus daemon status: %s\n", err)
		return 1
	}
	st, checkErr := daemon.CheckInstance(dirs)
	if checkErr != nil && !st.LockHeld && st.Detail == "" {
		fmt.Fprintf(stderr, "agentbus daemon status: %s\n", checkErr)
		return 1
	}
	report := daemonStatusReport{
		Running:  st.Running,
		LockHeld: st.LockHeld,
		PID:      st.PID,
		Socket:   dirs.SocketPath,
		StateDir: dirs.StateDir,
		Revision: st.Revision,
		Detail:   st.Detail,
	}
	if cfg, cfgErr := hubSettings(env); cfgErr == nil && cfg.Hub != "" {
		report.Hub = cfg.Hub
	}
	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(report); err != nil {
			fmt.Fprintf(stderr, "agentbus daemon status: %s\n", err)
			return 1
		}
		return 0
	}
	fmt.Fprintf(stdout, "running: %t\nlock_held: %t\n", report.Running, report.LockHeld)
	if report.PID > 0 {
		fmt.Fprintf(stdout, "pid: %d\n", report.PID)
	}
	fmt.Fprintf(stdout, "socket: %s\nstate_dir: %s\n", report.Socket, report.StateDir)
	if report.Revision != "" {
		fmt.Fprintf(stdout, "revision: %s\n", report.Revision)
	}
	if report.Hub != "" {
		fmt.Fprintf(stdout, "hub: %s\n", report.Hub)
	}
	if report.Detail != "" {
		fmt.Fprintf(stdout, "detail: %s\n", report.Detail)
	}
	return 0
}

func cmdDaemonStop(ctx context.Context, args, env []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("daemon stop", flag.ContinueOnError)
	fs.SetOutput(stderr)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			if cmd, ok := findCommand("daemon"); ok {
				printCommandHelp(stdout, cmd)
			}
			return 0
		}
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "agentbus daemon stop: unexpected arguments\n")
		return 2
	}
	if cfg, err := hubSettings(env); err != nil {
		fmt.Fprintf(stderr, "agentbus daemon stop: %s\n", err)
		return 1
	} else if cfg.Hub != "" {
		fmt.Fprintf(stderr, "agentbus daemon stop: %s\n", config.RefuseHubDaemon(cfg.Hub))
		return 1
	}
	dirs, err := paths.FromEnv(env)
	if err != nil {
		fmt.Fprintf(stderr, "agentbus daemon stop: %s\n", err)
		return 1
	}
	st, checkErr := daemon.CheckInstance(dirs)
	if checkErr != nil {
		fmt.Fprintf(stderr, "agentbus daemon stop: %s\n", checkErr)
		return 1
	}
	if !st.Running {
		fmt.Fprintln(stdout, "agentbus daemon: not running")
		return 0
	}
	if st.PID <= 0 {
		fmt.Fprintln(stderr, "agentbus daemon stop: cannot determine daemon pid")
		return 1
	}
	if err := unix.Kill(st.PID, unix.SIGTERM); err != nil && !errors.Is(err, unix.ESRCH) {
		fmt.Fprintf(stderr, "agentbus daemon stop: signal pid %d: %s\n", st.PID, err)
		return 1
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		cur, err := daemon.CheckInstance(dirs)
		if err == nil && !cur.Running && !cur.LockHeld {
			fmt.Fprintf(stdout, "stopped agentbusd (pid %d)\n", st.PID)
			return 0
		}
		if ctx.Err() != nil {
			fmt.Fprintf(stderr, "agentbus daemon stop: %s\n", ctx.Err())
			return 1
		}
		if time.Now().After(deadline) {
			fmt.Fprintf(stderr, "agentbus daemon stop: pid %d did not exit within 5s\n", st.PID)
			return 1
		}
		timer := time.NewTimer(25 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			fmt.Fprintf(stderr, "agentbus daemon stop: %s\n", ctx.Err())
			return 1
		case <-timer.C:
		}
	}
}
