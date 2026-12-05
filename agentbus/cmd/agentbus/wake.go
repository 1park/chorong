package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/chorong-sh/chorong/agentbus/internal/config"
	"github.com/chorong-sh/chorong/agentbus/internal/daemon"
	"golang.org/x/sys/unix"
)

// wakeUsage is the usage line of agentbus wake.
const wakeUsage = "agentbus wake [--if-hibernated] [--wait] [--machine <m>] [--model <m>] <name|handle|pane>"

// wakeArgs are the parsed arguments of agentbus wake.
type wakeArgs struct {
	target string
	// machine makes target a herdr pane id on that machine.
	machine      string
	model        string
	ifHibernated bool
}

// cmdWake asks the daemon to relaunch a hibernated agent now and waits
// until it is ready. In hub mode it runs on the hub, whose daemon holds
// the record and reaches the agent's pane with `herdr --machine`.
//
// It exits 0 when the agent is awake, or with --if-hibernated when it
// was not hibernated; 1 when the wake failed; 2 for an unknown name or
// handle, or bad usage.
func cmdWake(ctx context.Context, args, env []string, stdout, stderr io.Writer) int {
	w, err := parseWake(args, stderr)
	if err != nil {
		fmt.Fprintln(stderr, "agentbus wake: usage: "+wakeUsage)
		return 2
	}
	resp, code := callDaemon(ctx, env, daemon.Request{
		Op:         "wake",
		Name:       w.target,
		Machine:    w.machine,
		Model:      w.model,
		CallerPane: envGet(env, "HERDR_PANE_ID"),
	}, stderr)
	if code != 0 {
		return code
	}
	if !resp.OK {
		if w.ifHibernated && notHibernated(resp) {
			return 0
		}
		fmt.Fprintf(stderr, "agentbus wake: %s\n", resp.Error)
		if resp.State == daemon.WakeUnknown || resp.State == daemon.SendOnlyService {
			return 2
		}
		return 1
	}
	if resp.State == daemon.WakeInPlace && resp.Wake != nil {
		if err := wakeExecFn(ctx)(resp.Wake.Cwd, resp.Wake.Argv, env); err != nil {
			fmt.Fprintf(stderr, "agentbus wake: %s\n", err)
			return 1
		}
		return 0
	}
	fmt.Fprintf(stdout, "woke %s (%s)\n", w.target, resp.Handle)
	return 0
}

// execInPlace replaces the current CLI process with the resumed agent
// in cwd so an in-pane `agentbus wake` does not ask the daemon to type
// into the CLI's own waiting terminal.
func execInPlace(cwd string, argv, env []string) error {
	if len(argv) == 0 || argv[0] == "" {
		return errors.New("in-place wake: empty resume command")
	}
	if err := os.Chdir(cwd); err != nil {
		return fmt.Errorf("chdir %s: %w", cwd, err)
	}
	bin, err := lookPathEnv(argv[0], env)
	if err != nil {
		return fmt.Errorf("find %s: %w", argv[0], err)
	}
	if err := unix.Exec(bin, argv, setEnv(env, "PWD", cwd)); err != nil {
		return fmt.Errorf("exec %s: %w", bin, err)
	}
	return nil
}

func lookPathEnv(file string, env []string) (string, error) {
	if strings.ContainsRune(file, os.PathSeparator) {
		if err := findExecutable(file); err != nil {
			return "", err
		}
		return file, nil
	}
	pathVal := envGet(env, "PATH")
	if pathVal == "" {
		return exec.LookPath(file) //nolint:wrapcheck // caller adds context
	}
	for _, dir := range filepath.SplitList(pathVal) {
		if dir == "" {
			dir = "."
		}
		candidate := filepath.Join(dir, file)
		if err := findExecutable(candidate); err == nil {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("%q: executable file not found in $PATH", file)
}

func findExecutable(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("stat %s: %w", path, err)
	}
	if info.IsDir() {
		return fmt.Errorf("%s is a directory", path)
	}
	if info.Mode()&0o111 == 0 {
		return fmt.Errorf("%s is not executable", path)
	}
	return nil
}

func setEnv(env []string, key, val string) []string {
	out := make([]string, 0, len(env)+1)
	prefix := key + "="
	replaced := false
	for _, kv := range env {
		if strings.HasPrefix(kv, prefix) {
			if !replaced {
				out = append(out, prefix+val)
				replaced = true
			}
			continue
		}
		out = append(out, kv)
	}
	if !replaced {
		out = append(out, prefix+val)
	}
	return out
}

// notHibernated reports whether a failed wake found its agent running.
// A daemon that predates the wake States says so only in its error.
func notHibernated(resp daemon.Response) bool {
	if resp.State != "" {
		return resp.State == daemon.WakeNotHibernated
	}
	return strings.HasSuffix(resp.Error, " is not hibernated")
}

// parseWake is the one name, handle, or pane in args and the flags. A
// flag may follow the target, and "--" lets a name start with "-".
// --wait is accepted for callers that spell it out: a wake always waits
// for the agent to be ready.
func parseWake(args []string, stderr io.Writer) (wakeArgs, error) {
	var w wakeArgs
	fs := flag.NewFlagSet("wake", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {}
	fs.BoolVar(&w.ifHibernated, "if-hibernated", false, "exit 0 quietly when the target is not hibernated")
	wait := fs.Bool("wait", true, "return once the agent is ready")
	fs.StringVar(&w.machine, "machine", "", "the target is a herdr pane id on this machine")
	fs.StringVar(&w.model, "model", "", "override wake_model for this wake (\"keep\" keeps the original)")
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return wakeArgs{}, err
	}
	modelSet := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "model" {
			modelSet = true
		}
	})
	if modelSet {
		if err := config.ValidateWakeModel(w.model); err != nil {
			return wakeArgs{}, fmt.Errorf("model: %w", err)
		}
	}
	if !*wait {
		return wakeArgs{}, errors.New("a wake always waits for the agent")
	}
	if len(pos) != 1 {
		return wakeArgs{}, errors.New("want one name, handle, or pane")
	}
	w.target = pos[0]
	return w, nil
}
