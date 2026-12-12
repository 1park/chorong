package hibernate

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/chorong-sh/chorong/agentbus/internal/adapter"
	"github.com/chorong-sh/chorong/agentbus/internal/adapter/herdr"
	"github.com/chorong-sh/chorong/agentbus/internal/config"
	"github.com/chorong-sh/chorong/agentbus/internal/dialog"
	"github.com/chorong-sh/chorong/agentbus/internal/lease"
	"github.com/chorong-sh/chorong/agentbus/internal/memreport"
	"github.com/chorong-sh/chorong/pkg/procinfo"
)

// Restart defaults.
const (
	DefaultHandoffRequest = "write your handoff note, then reply done"
	DefaultHandoffTimeout = 10 * time.Minute
	DefaultRestartPrompt  = "read your brief and handoff note, then agentbus register <name>"
)

// RestartPanes are the handle-addressed pane calls restart makes on the
// agent's own machine (local or remote via `herdr --machine`).
type RestartPanes interface {
	WakePanes
	ReadScreen(ctx context.Context, handle string) (string, error)
	PaneSendText(ctx context.Context, handle, text string) error
	PaneSendKeys(ctx context.Context, handle string, keys ...string) error
}

// ParkCheckInput configures the hibernate --hold eligibility checks for
// one agent pane, local or remote.
type ParkCheckInput struct {
	Panes       RestartPanes
	Agent       adapter.Agent
	Handle      string
	Names       []string
	Leases      []lease.Status
	Exempt      []string
	DialogRules []dialog.Rule
	Local       bool
	Procs       func(context.Context) ([]procinfo.Process, error)
	Cwd         procinfo.CwdFunc
	Self        int
}

// ParkFacts are the facts gathered by CheckPark.
type ParkFacts struct {
	Codex   *CodexStopFence
	Proc    herdr.ForegroundProcess
	RSS     int64
	Reasons []string
}

// CheckPark runs the hibernate --hold checks on one agent pane and names
// every check that failed. On local panes it also checks background jobs
// and build tools from the local process table; on remote panes it checks
// state, process info, screen (dialog and composer), leases, and exempt.
func CheckPark(ctx context.Context, in ParkCheckInput) ParkFacts {
	var f ParkFacts
	if !resting(in.Agent.Status) {
		f.Reasons = append(f.Reasons, "agent is "+cmp.Or(in.Agent.Status, "in an unknown state"))
	}
	checkParkProcesses(ctx, in, &f)
	if in.Agent.Kind == "codex" {
		fence, err := codexStopFence(ctx, in.Panes, in.Agent, f.Proc, in.DialogRules)
		if err != nil {
			f.Reasons = append(f.Reasons, err.Error())
		} else {
			f.Codex = &fence
		}
	} else {
		checkParkScreen(ctx, in, &f)
	}
	f.Reasons = append(f.Reasons, LeaseReasons(in.Leases, in.Handle)...)
	if pattern, ok := matchExempt(in.Exempt, in.Handle, in.Agent.Handle, in.Names); ok {
		f.Reasons = append(f.Reasons, fmt.Sprintf("exempt by hibernate_exempt %q", pattern))
	}
	return f
}

func checkParkProcesses(ctx context.Context, in ParkCheckInput, f *ParkFacts) {
	info, err := in.Panes.PaneProcessInfo(ctx, in.Handle)
	if err != nil {
		f.Reasons = append(f.Reasons, "cannot read the pane's processes: "+err.Error())
		return
	}
	proc, ok := agentProcess(info)
	if !ok {
		f.Reasons = append(f.Reasons, "no foreground process in the pane")
		return
	}
	f.Proc = proc
	if proc.Cwd == "" {
		f.Reasons = append(f.Reasons, "cannot tell the agent's cwd")
		return
	}
	if !in.Local || in.Procs == nil {
		return
	}
	procs, err := in.Procs(ctx)
	if err != nil {
		f.Reasons = append(f.Reasons, "cannot read the process table: "+err.Error())
		return
	}
	roots := info.ForegroundPIDs()
	f.RSS = procinfo.SumRSS(procinfo.Tree(procs, roots))
	for _, j := range procinfo.Jobs(procs, roots, procinfo.DefaultJobMinAge, procinfo.DefaultHelpers) {
		f.Reasons = append(f.Reasons, fmt.Sprintf("background job pid %d %s", j.PID, procinfo.CommandLine(j)))
	}
	own := make(map[int]bool)
	treeRoots := roots
	if info.ShellPID > 0 {
		treeRoots = append([]int{info.ShellPID}, roots...)
	}
	for _, p := range procinfo.Tree(procs, treeRoots) {
		own[p.PID] = true
	}
	leases := memreport.LeasesOf(in.Leases, in.Handle)
	leaseNote := ""
	if len(leases) > 0 {
		leaseNote = "agent is queued for the lease"
		if slices.ContainsFunc(leases, func(l memreport.Lease) bool { return l.Role == memreport.RoleHolder }) {
			leaseNote = "agent holds the lease"
		}
	}
	skip := procinfo.Ancestors(procs, in.Self)
	for _, p := range procinfo.BuildTools(ctx, procs, procinfo.DefaultBuildTools, procinfo.DefaultBuildToolIgnore, skip, proc.Cwd, in.Cwd) {
		switch {
		case own[p.PID]:
			f.Reasons = append(f.Reasons, fmt.Sprintf("own build tool pid %d %s in %s", p.PID, procinfo.CommandLine(p), p.Cwd))
		case leaseNote != "":
			f.Reasons = append(f.Reasons, fmt.Sprintf("checkout build pid %d %s in %s (%s)", p.PID, procinfo.CommandLine(p), p.Cwd, leaseNote))
		}
	}
}

func checkParkScreen(ctx context.Context, in ParkCheckInput, f *ParkFacts) {
	if _, _, ok := herdr.ExitInput(in.Agent.Kind); !ok {
		f.Reasons = append(f.Reasons, fmt.Sprintf("no clean exit input for a %s agent", in.Agent.Kind))
	}
	screen, err := in.Panes.ReadScreen(ctx, in.Handle)
	if err != nil {
		f.Reasons = append(f.Reasons, "cannot read the screen: "+err.Error())
		return
	}
	if dlg, ok := dialog.Detect(in.Agent.Kind, screen, in.DialogRules); ok {
		f.Reasons = append(f.Reasons, "pending dialog: "+dlg.Rule)
		return
	}
	empty, ok := herdr.ComposerOf(in.Agent.Kind, screen)
	switch {
	case !ok:
		f.Reasons = append(f.Reasons, fmt.Sprintf("cannot read the composer of a %s agent", in.Agent.Kind))
	case !empty:
		f.Reasons = append(f.Reasons, "unsent text in the composer")
	}
}

func matchExempt(exempt []string, handle, agentHandle string, names []string) (string, bool) {
	keys := make([]string, 0, 2+len(names))
	keys = append(keys, handle)
	if agentHandle != "" && agentHandle != handle {
		keys = append(keys, agentHandle)
	}
	keys = append(keys, names...)
	for _, pattern := range exempt {
		re := procinfo.Glob(pattern, true)
		if slices.ContainsFunc(keys, re.MatchString) {
			return pattern, true
		}
	}
	return "", false
}

// StopPane sends the clean exit input for kind to handle's pane and waits
// until pid leaves the pane's foreground, up to timeout (DefaultStopTimeout
// when non-positive). It never kills the agent.
func StopPane(ctx context.Context, panes RestartPanes, clk Clock, handle, kind string, pid int, timeout time.Duration, codex *CodexStopFence) error {
	if kind == "codex" {
		if codex == nil || codex.agent.Handle != handle || codex.proc.PID != pid {
			return errors.New("missing Codex stop preflight")
		}
		current, err := codexStopFence(ctx, panes, codex.agent, codex.proc, codex.rules)
		if err != nil {
			return err
		}
		if current.Turn != codex.Turn || current.Settings != codex.Settings {
			return errors.New("the Codex turn or configuration changed after the stop preflight")
		}
	}
	text, keys, ok := herdr.ExitInput(kind)
	if !ok {
		return fmt.Errorf("no clean exit input for a %s agent", kind)
	}
	if text != "" {
		if err := panes.PaneSendText(ctx, handle, text); err != nil {
			return fmt.Errorf("send the exit input: %w", err)
		}
	}
	if err := panes.PaneSendKeys(ctx, handle, keys...); err != nil {
		return fmt.Errorf("send the exit input: %w", err)
	}
	if clk == nil {
		clk = RealClock{}
	}
	if timeout <= 0 {
		timeout = DefaultStopTimeout
	}
	deadline := clk.Now().Add(timeout)
	for {
		info, err := panes.PaneProcessInfo(ctx, handle)
		if err == nil && !slices.Contains(info.ForegroundPIDs(), pid) && (kind != "codex" || info.AtShell()) {
			return nil
		}
		if !clk.Now().Before(deadline) {
			return fmt.Errorf("agent pid %d did not exit within %s; record kept as %s, agent not killed", pid, timeout, StatusStopFailed)
		}
		if err := clk.Sleep(ctx, defaultPoll); err != nil {
			return fmt.Errorf("wait for the agent to exit: %w", err)
		}
	}
}

// NoteCommand returns the shell command that prints the hibernation or
// parked note in the pane's shell.
func NoteCommand(name string, hold bool) string {
	return noteCommand(name, hold)
}

// ResolveLaunchFlags returns the flags from the first matching rule in
// restart_launch. Exact rules (without glob wildcards) are checked before
// prefix/glob rules; within each group file order wins.
func ResolveLaunchFlags(rules []config.RestartLaunchRule, keys ...string) []string {
	for _, exactOnly := range []bool{true, false} {
		for _, rule := range rules {
			isGlob := strings.ContainsAny(rule.Pattern, "*?")
			if exactOnly && isGlob {
				continue
			}
			if !exactOnly && !isGlob {
				continue
			}
			re := procinfo.Glob(rule.Pattern, true)
			if slices.ContainsFunc(keys, re.MatchString) {
				return slices.Clone(rule.Flags)
			}
		}
	}
	return nil
}

// ResolveFreshModel resolves the model for `agentbus restart --fresh`:
// --model override, then wake_model_by_name, then the record's argv model.
// The value "keep" preserves the record's original model.
func ResolveFreshModel(override string, rules []config.WakeModelRule, rec Record, keys ...string) string {
	orig := ArgvModel(rec.Kind, rec.Argv)
	if override != "" {
		if override == WakeModelKeep {
			return orig
		}
		return override
	}
	for _, rule := range rules {
		re := procinfo.Glob(rule.Pattern, true)
		if slices.ContainsFunc(keys, re.MatchString) {
			if rule.Model == WakeModelKeep {
				return orig
			}
			return rule.Model
		}
	}
	return orig
}

// FormatRestartPrompt renders restart_prompt for name, falling back to
// DefaultRestartPrompt when tmpl is empty.
func FormatRestartPrompt(tmpl, name string) string {
	if strings.TrimSpace(tmpl) == "" {
		tmpl = DefaultRestartPrompt
	}
	if name == "" {
		return tmpl
	}
	return strings.ReplaceAll(tmpl, "<name>", name)
}

type freshArgSpec struct {
	boolFlags    map[string]bool
	droppedFlags map[string]bool
	promptFlag   string
}

var freshSpecs = map[string]freshArgSpec{
	"claude": {
		boolFlags: map[string]bool{
			"--dangerously-skip-permissions":       true,
			"--allow-dangerously-skip-permissions": true,
			"--verbose":                            true,
			"--debug":                              true,
			"--chrome":                             true,
			"--no-chrome":                          true,
			"--ide":                                true,
			"--bare":                               true,
			"--print":                              true,
			"-p":                                   true,
			"--continue":                           true,
			"-c":                                   true,
			"--strict-mcp-config":                  true,
			"--no-session-persistence":             true,
		},
		droppedFlags: map[string]bool{
			"--continue":   true,
			"-c":           true,
			"--resume":     true,
			"-r":           true,
			"--session-id": true,
			"--model":      true,
		},
	},
	"agy": {
		boolFlags: map[string]bool{
			"--dangerously-skip-permissions": true,
			"--new-project":                  true,
			"--remote-agent":                 true,
			"--remote-control":               true,
			"--sandbox":                      true,
			"--disable-slash-commands":       true,
			"--continue":                     true,
			"-c":                             true,
			"--print":                        true,
			"-p":                             true,
			"--prompt":                       true,
		},
		droppedFlags: map[string]bool{
			"--continue":           true,
			"-c":                   true,
			"--resume":             true,
			"-r":                   true,
			"--conversation":       true,
			"--model":              true,
			"--prompt-interactive": true,
			"-i":                   true,
			"--print":              true,
			"-p":                   true,
			"--prompt":             true,
		},
		promptFlag: "--prompt-interactive",
	},
}

// FreshArgv builds the argv to launch a new session for `agentbus restart
// --fresh`. It starts from recArgv[0], keeps non-session, non-model,
// non-overridden flags from recArgv, appends launchFlags, adds --model
// when set and supported, and passes prompt when non-empty.
func FreshArgv(kind string, recArgv, launchFlags []string, model, prompt string) ([]string, error) {
	if len(recArgv) == 0 || recArgv[0] == "" {
		return nil, errors.New("the record has no argv")
	}
	overridden := flagNames(launchFlags)
	out := []string{recArgv[0]}
	spec, ok := freshSpecs[kind]
	if ok {
		out = append(out, filterFreshArgs(recArgv[1:], overridden, spec.boolFlags, spec.droppedFlags)...)
	}
	out = append(out, launchFlags...)
	if model != "" && model != WakeModelKeep && SupportsWakeModel(kind) {
		out = append(out, "--model", model)
	}
	if prompt != "" {
		if spec.promptFlag != "" {
			out = append(out, spec.promptFlag)
		}
		out = append(out, prompt)
	}
	return out, nil
}

func flagNames(flags []string) map[string]bool {
	out := map[string]bool{}
	for _, f := range flags {
		if !strings.HasPrefix(f, "-") {
			continue
		}
		name, _, _ := strings.Cut(f, "=")
		out[name] = true
	}
	return out
}

func filterFreshArgs(rest []string, overridden, boolFlags, droppedFlags map[string]bool) []string {
	var out []string
	for i := 0; i < len(rest); i++ {
		arg := rest[i]
		if arg == "--" {
			break
		}
		if !strings.HasPrefix(arg, "-") {
			// Drop positional arguments (such as an earlier start prompt).
			continue
		}
		name, _, hasEq := strings.Cut(arg, "=")
		if droppedFlags[name] || overridden[name] {
			if !hasEq && !boolFlags[name] && i+1 < len(rest) && !strings.HasPrefix(rest[i+1], "-") {
				i++
			}
			continue
		}
		out = append(out, arg)
		if !hasEq && !boolFlags[name] && i+1 < len(rest) && !strings.HasPrefix(rest[i+1], "-") {
			out = append(out, rest[i+1])
			i++
		}
	}
	return out
}

// FreshCommand builds the shell command that starts a fresh session in
// rec.Cwd. Arguments starting with "~/" keep "~/" unquoted so the target
// machine's shell expands the home directory there.
func FreshCommand(rec Record, launchFlags []string, model, prompt string) (string, error) {
	argv, err := FreshArgv(rec.Kind, rec.Argv, launchFlags, model, prompt)
	if err != nil {
		return "", err
	}
	if rec.Cwd == "" {
		return "", errors.New("the record has no cwd")
	}
	quoted := make([]string, len(argv))
	for i, arg := range argv {
		quoted[i] = shellQuoteArg(arg)
	}
	return "cd " + shellQuote(rec.Cwd) + " && " + strings.Join(quoted, " "), nil
}

// shellQuoteArg quotes arg for a POSIX shell while leaving a leading "~/"
// unquoted so the target machine's shell expands HOME there.
func shellQuoteArg(arg string) string {
	if rest, ok := strings.CutPrefix(arg, "~/"); ok {
		if isSimplePath(rest) {
			return arg
		}
		return "~/" + shellQuote(rest)
	}
	return shellQuote(arg)
}

func isSimplePath(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			c == '/' || c == '.' || c == '_' || c == '-' {
			continue
		}
		return false
	}
	return true
}

// AgentProcess returns the foreground leader process of info, or false if none.
func AgentProcess(info herdr.ProcessInfo) (herdr.ForegroundProcess, bool) {
	return agentProcess(info)
}

// Resting reports whether status is idle or done.
func Resting(status string) bool {
	return resting(status)
}
