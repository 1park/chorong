package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/chorong-sh/chorong/agentbus/internal/config"
	"github.com/chorong-sh/chorong/agentbus/internal/daemon"
	"github.com/chorong-sh/chorong/agentbus/internal/eventlog"
	"github.com/chorong-sh/chorong/agentbus/internal/lease"
	"github.com/chorong-sh/chorong/agentbus/internal/paths"
	"github.com/chorong-sh/chorong/pkg/hubcall"
	"github.com/chorong-sh/chorong/pkg/version"
)

const (
	defaultReportSince = "30m"
	reportBusTimeout   = 2 * time.Second
	redactedMarker     = "[redacted]"
)

type reportFailureOpts struct {
	msgID    string
	name     string
	sinceRaw string
	since    time.Time
	output   string
	bodies   bool
	cmdArgs  []string
}

type capturedCommand struct {
	hasCommand bool
	argv       []string
	exitCode   int
	startErr   string
	stdout     string
	stderr     string

	outputFile string
	captured   string
}

type failureReport struct {
	agentbusVersion string
	daemonRevision  string
	mode            string
	bodies          bool

	command capturedCommand
	health  string
	doctor  string
	leases  string

	msgID  string
	status string
	thread string

	sinceRaw string
	since    time.Time
	name     string
	logLines []string
	logNote  string
}

func cmdReportFailure(ctx context.Context, args, env []string, stdin io.Reader, stdout, stderr io.Writer) int {
	opts, ok := parseReportFailure(args, stderr)
	if !ok {
		return 2
	}
	captured, err := gatherFailureCommand(ctx, opts, env, stdin)
	if err != nil {
		fmt.Fprintf(stderr, "agentbus report-failure: %s\n", err)
		return 1
	}

	cfg, cfgErr := hubSettings(env)
	bus := openReportBus(ctx, cfg, cfgErr, env)
	mode := reportMode(cfg, cfgErr)

	info := version.ReadInfo()
	healthText, healthDown := bus.health(ctx)
	daemonRev := bus.daemonRevision(ctx, healthDown)
	doctorText := runReportDoctor(ctx, env)
	leasesText := bus.leases(ctx, healthDown)

	rep := failureReport{
		agentbusVersion: info.String(),
		daemonRevision:  daemonRev,
		mode:            mode,
		bodies:          opts.bodies,
		command:         captured,
		health:          healthText,
		doctor:          doctorText,
		leases:          leasesText,
		msgID:           opts.msgID,
		sinceRaw:        opts.sinceRaw,
		since:           opts.since,
		name:            opts.name,
	}

	var msgIDs []string
	if opts.msgID != "" {
		msgIDs = append(msgIDs, opts.msgID)
		rep.status = bus.status(ctx, opts.msgID)
		if resolved := extractStatusID(rep.status); resolved != "" && resolved != opts.msgID {
			msgIDs = append(msgIDs, resolved)
		}
		rep.thread = bus.thread(ctx, opts.msgID, opts.bodies)
	}
	rep.logLines, rep.logNote = bus.eventLog(ctx, opts.since, msgIDs, opts.name, opts.bodies)

	if _, err := io.WriteString(stdout, renderFailureReport(rep)); err != nil {
		fmt.Fprintf(stderr, "agentbus report-failure: %s\n", err)
		return 1
	}
	return 0
}

func parseReportFailure(args []string, stderr io.Writer) (reportFailureOpts, bool) {
	left, cmdArgs, hasDash := splitAtDoubleDash(args)
	fs := flag.NewFlagSet("report-failure", flag.ContinueOnError)
	fs.SetOutput(stderr)
	msgID := fs.String("msg", "", "include status, thread, and matching event-log lines for this message id")
	name := fs.String("name", "", "filter event-log lines to this name")
	sinceRaw := fs.String("since", defaultReportSince, "event-log window: duration ago (30m, 6h, 2d), RFC3339, or YYYY-MM-DD")
	output := fs.String("output", "", "read already-captured command output from this file (or - for stdin)")
	bodies := fs.Bool("bodies", false, "include message bodies instead of redacting them")
	if err := fs.Parse(left); err != nil {
		return reportFailureOpts{}, false
	}
	if len(fs.Args()) != 0 {
		fmt.Fprintln(stderr, "agentbus report-failure: unexpected arguments (use -- before a command)")
		return reportFailureOpts{}, false
	}
	if hasDash && len(cmdArgs) == 0 {
		fmt.Fprintln(stderr, "agentbus report-failure: command required after --")
		return reportFailureOpts{}, false
	}
	if *output != "" && len(cmdArgs) > 0 {
		fmt.Fprintln(stderr, "agentbus report-failure: pass --output or -- <command...>, not both")
		return reportFailureOpts{}, false
	}
	since, err := parseSince(*sinceRaw, logNow())
	if err != nil {
		fmt.Fprintf(stderr, "agentbus report-failure: --since %q: %s\n", *sinceRaw, err)
		return reportFailureOpts{}, false
	}
	return reportFailureOpts{
		msgID:    strings.TrimSpace(*msgID),
		name:     strings.TrimSpace(*name),
		sinceRaw: *sinceRaw,
		since:    since,
		output:   *output,
		bodies:   *bodies,
		cmdArgs:  cmdArgs,
	}, true
}

func splitAtDoubleDash(args []string) (left, right []string, found bool) {
	for i, arg := range args {
		if arg == "--" {
			return args[:i], args[i+1:], true
		}
	}
	return args, nil, false
}

func gatherFailureCommand(ctx context.Context, opts reportFailureOpts, env []string, stdin io.Reader) (capturedCommand, error) {
	if opts.output != "" {
		var data []byte
		var err error
		if opts.output == "-" {
			if stdin == nil {
				return capturedCommand{}, errors.New("read --output -: no stdin")
			}
			data, err = io.ReadAll(stdin)
		} else {
			data, err = os.ReadFile(opts.output) //nolint:gosec // user-requested output capture file
		}
		if err != nil {
			return capturedCommand{}, fmt.Errorf("read --output %s: %w", opts.output, err)
		}
		text := string(data)
		if !opts.bodies {
			text = redactStoredMessages(text)
		}
		return capturedCommand{outputFile: opts.output, captured: text}, nil
	}
	if len(opts.cmdArgs) == 0 {
		return capturedCommand{}, nil
	}
	exitCode, outText, errText, startErr := executeReportCommand(ctx, opts.cmdArgs, env)
	displayArgs := opts.cmdArgs
	if !opts.bodies {
		displayArgs = redactCommandArgs(displayArgs)
		outText = redactStoredMessages(outText)
	}
	return capturedCommand{
		hasCommand: true,
		argv:       displayArgs,
		exitCode:   exitCode,
		startErr:   startErr,
		stdout:     outText,
		stderr:     errText,
	}, nil
}

func executeReportCommand(ctx context.Context, argv, env []string) (exitCode int, stdout, stderr, startErr string) {
	var outBuf, errBuf bytes.Buffer
	if argv[0] == "agentbus" {
		code := run(ctx, argv[1:], env, strings.NewReader(""), &outBuf, &errBuf)
		return code, outBuf.String(), errBuf.String(), ""
	}
	// nosemgrep: go.lang.security.audit.dangerous-exec-command.dangerous-exec-command
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...) //nolint:gosec // G204: user explicitly passed failing command after --
	if len(env) > 0 {
		cmd.Env = env
	}
	cmd.Stdin = strings.NewReader("")
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	err := cmd.Run()
	if err == nil {
		return 0, outBuf.String(), errBuf.String(), ""
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode(), outBuf.String(), errBuf.String(), ""
	}
	return -1, outBuf.String(), errBuf.String(), err.Error()
}

type reportBus struct {
	cfg      config.Config
	cfgErr   error
	env      []string
	routed   context.Context
	tunneled bool
}

func openReportBus(ctx context.Context, cfg config.Config, cfgErr error, env []string) reportBus {
	b := reportBus{cfg: cfg, cfgErr: cfgErr, env: env, routed: ctx}
	if cfgErr == nil && cfg.Hub != "" {
		routed, ok, err := openTunnel(ctx, cfg, "report-failure", env, io.Discard)
		if err == nil && ok {
			b.routed = routed
			b.tunneled = true
		}
	}
	return b
}

func reportMode(cfg config.Config, cfgErr error) string {
	if cfgErr != nil {
		return "unknown (" + cfgErr.Error() + ")"
	}
	if cfg.Hub != "" {
		return "hub (" + cfg.Hub + ")"
	}
	return "local"
}

func (b reportBus) isHub() bool {
	return b.cfgErr == nil && b.cfg.Hub != ""
}

func (b reportBus) dial(ctx context.Context, req daemon.Request) (daemon.Response, error) {
	ctx, cancel := context.WithTimeout(ctx, reportBusTimeout)
	defer cancel()
	if b.isHub() {
		if !b.tunneled {
			return daemon.Response{}, errors.New("tunnel unavailable")
		}
		return dialBus(b.routed, b.env, req)
	}
	return dialBus(ctx, b.env, req)
}

func (b reportBus) runHubSSH(ctx context.Context, args ...string) (string, int, error) {
	hub := hookHub(agentHub(b.cfg, b.env), reportBusTimeout)
	ctx, cancel := context.WithTimeout(ctx, 2*reportBusTimeout)
	defer cancel()
	var stdout, stderr bytes.Buffer
	code, err := hub.Run(ctx, hubcall.Call{Args: args, Stdout: &stdout, Stderr: &stderr})
	if err != nil {
		return "", -1, sshHint(b.env, b.cfg, err)
	}
	if code < 0 {
		return "", -1, fmt.Errorf("hub %s: timed out", b.cfg.Hub)
	}
	out := stdout.String()
	if out == "" {
		out = stderr.String()
	}
	return out, code, nil
}

func (b reportBus) health(ctx context.Context) (string, bool) {
	var out, errBuf bytes.Buffer
	var code int
	if b.isHub() {
		code = hubHealth(ctx, b.cfg, []string{"health"}, b.env, &out, &errBuf)
	} else {
		code = cmdHealth(ctx, nil, b.env, &out, &errBuf)
	}
	text := strings.TrimSpace(out.String())
	if text == "" {
		text = strings.TrimSpace(errBuf.String())
	}
	down := code == healthDaemonDown
	if down && !strings.Contains(strings.ToLower(text), "daemon unreachable") {
		if text == "" {
			text = "daemon unreachable"
		} else {
			text = "daemon unreachable: " + text
		}
	}
	return text, down
}

func (b reportBus) daemonRevision(ctx context.Context, healthDown bool) string {
	if b.isHub() && !b.tunneled {
		if healthDown {
			return "daemon unreachable"
		}
		return "unknown"
	}
	resp, err := b.dial(ctx, daemon.Request{Op: "ping"})
	if err != nil {
		return "daemon unreachable"
	}
	if !resp.OK {
		return "daemon error: " + resp.Error
	}
	if resp.Revision != "" {
		return resp.Revision
	}
	if !b.isHub() {
		if home, err := homeFrom(b.env); err == nil {
			if facts := gatherDaemonFacts(ctx, home); facts.RunningBuild != "" {
				return facts.RunningBuild
			}
		}
	}
	return "unknown"
}

func (b reportBus) leases(ctx context.Context, healthDown bool) string {
	if healthDown {
		return ""
	}
	if b.isHub() && !b.tunneled {
		out, code, err := b.runHubSSH(ctx, "lease", "status", "--all")
		if err != nil || code != 0 {
			return ""
		}
		text := strings.TrimSpace(out)
		if text == "" || text == "takeover: log" || text == "takeover: on" {
			return ""
		}
		return text
	}
	resp, err := b.dial(ctx, daemon.Request{Op: "lease-status", Lease: &lease.Args{All: true}})
	if err != nil || !resp.OK || resp.Lease == nil || len(resp.Lease.Leases) == 0 {
		return ""
	}
	var buf bytes.Buffer
	printStatusReply(leaseFlags{all: true}, *resp.Lease, b.env, &buf)
	return strings.TrimSpace(buf.String())
}

func (b reportBus) status(ctx context.Context, msgID string) string {
	if b.isHub() && !b.tunneled {
		out, code, err := b.runHubSSH(ctx, "status", msgID)
		if err != nil {
			return "daemon unreachable"
		}
		if code != 0 && strings.TrimSpace(out) == "" {
			return "daemon unreachable"
		}
		return strings.TrimSpace(out)
	}
	resp, err := b.dial(ctx, daemon.Request{Op: "status", Name: msgID})
	if err != nil {
		return "daemon unreachable"
	}
	if !resp.OK {
		return resp.Error
	}
	return strings.TrimSpace(resp.Text)
}

func (b reportBus) thread(ctx context.Context, msgID string, includeBodies bool) string {
	if b.isHub() && !b.tunneled {
		out, code, err := b.runHubSSH(ctx, "thread", msgID)
		if err != nil {
			return "daemon unreachable"
		}
		if code != 0 && strings.TrimSpace(out) == "" {
			return "daemon unreachable"
		}
		if !includeBodies {
			out = redactStoredMessages(out)
		}
		return strings.TrimSpace(out)
	}
	resp, err := b.dial(ctx, daemon.Request{Op: "thread", Name: msgID, RedactBodies: !includeBodies})
	if err != nil {
		return "daemon unreachable"
	}
	if !resp.OK {
		return resp.Error
	}
	text := resp.Text
	if !includeBodies {
		text = redactStoredMessages(text)
	}
	return strings.TrimSpace(text)
}

func (b reportBus) eventLog(ctx context.Context, since time.Time, msgIDs []string, name string, includeBodies bool) ([]string, string) {
	if b.isHub() {
		lines, err := b.readHubLog(ctx, since)
		if err == nil {
			return filterAndFormatLog(lines, msgIDs, name, includeBodies), ""
		}
		localLines, localErr := readLocalLogRaw(b.env, since)
		if localErr == nil && len(localLines) > 0 {
			return filterAndFormatLog(localLines, msgIDs, name, includeBodies), "hub daemon unreachable; showing local event log"
		}
		return nil, "daemon unreachable"
	}
	raw, err := readLocalLogRaw(b.env, since)
	if err != nil {
		return nil, err.Error()
	}
	return filterAndFormatLog(raw, msgIDs, name, includeBodies), ""
}

func (b reportBus) readHubLog(ctx context.Context, since time.Time) ([]string, error) {
	if t, ok := tunnelFrom(b.routed); ok {
		ctx, cancel := context.WithTimeout(b.routed, reportBusTimeout)
		defer cancel()
		var raw []string
		err := t.streamLog(ctx, eventlog.Filter{Since: since}, false, func(line string) error {
			raw = append(raw, line)
			return nil
		})
		return raw, err
	}
	out, code, err := b.runHubSSH(ctx, "log", "--since", since.Format(time.RFC3339Nano), "--json")
	if err != nil {
		return nil, err
	}
	if code != 0 {
		return nil, fmt.Errorf("hub log exited %d", code)
	}
	var raw []string
	for _, line := range strings.Split(out, "\n") {
		if strings.TrimSpace(line) != "" {
			raw = append(raw, line)
		}
	}
	return raw, nil
}

func readLocalLogRaw(env []string, since time.Time) ([]string, error) {
	dir, err := paths.StateDir(env)
	if err != nil {
		return nil, fmt.Errorf("locate event log: %w", err)
	}
	lines, err := eventlog.Open(dir).Read(eventlog.Filter{Since: since})
	if err != nil {
		return nil, fmt.Errorf("read event log: %w", err)
	}
	return lines, nil
}

func filterAndFormatLog(raw []string, msgIDs []string, name string, includeBodies bool) []string {
	var out []string
	for _, line := range raw {
		ev, err := eventlog.Parse(line)
		if err != nil {
			continue
		}
		if !matchesLogFilter(ev, msgIDs, name) {
			continue
		}
		if !includeBodies && ev.Event == eventlog.EventBypass {
			ev.Detail = redactedMarker
		}
		out = append(out, eventlog.FormatEvent(ev))
	}
	return out
}

func matchesLogFilter(ev eventlog.Event, msgIDs []string, name string) bool {
	hasMsg := len(msgIDs) > 0
	hasName := name != ""
	switch {
	case hasMsg && hasName:
		return slices.Contains(msgIDs, ev.MsgID) || ev.Name == name
	case hasMsg:
		return slices.Contains(msgIDs, ev.MsgID)
	case hasName:
		return ev.Name == name
	default:
		return true
	}
}

func runReportDoctor(ctx context.Context, env []string) string {
	tool := newAgentbusToolWithEnv(env)
	tool.NoColor = true
	if home, err := homeFrom(env); err == nil && home != "" {
		tool.HomeDir = func() (string, error) { return home, nil }
	}
	var out, errBuf bytes.Buffer
	tool.Handle(ctx, []string{"doctor", "--offline"}, &out, &errBuf)
	text := strings.TrimSpace(out.String())
	if errText := strings.TrimSpace(errBuf.String()); errText != "" {
		if text != "" {
			text += "\n" + errText
		} else {
			text = errText
		}
	}
	return text
}

func extractStatusID(statusText string) string {
	for _, line := range strings.Split(statusText, "\n") {
		if id, ok := strings.CutPrefix(strings.TrimSpace(line), "id: "); ok && id != "" {
			return id
		}
	}
	return ""
}

// redactCommandArgs replaces positional body arguments of `agentbus send` and
// `agentbus reply` with "[redacted]" while preserving flags and target/id.
func redactCommandArgs(argv []string) []string {
	if len(argv) < 2 || filepath.Base(argv[0]) != "agentbus" {
		return argv
	}
	sub := argv[1]
	if sub != "send" && sub != "reply" {
		return argv
	}
	out := []string{argv[0], sub}
	rest := argv[2:]
	haveTarget := false
	redactedBody := false
	afterDash := false
	for i := 0; i < len(rest); i++ {
		arg := rest[i]
		if !afterDash && arg == "--" {
			afterDash = true
			out = append(out, arg)
			continue
		}
		if !afterDash && isSendValueFlag(sub, arg) {
			out = append(out, arg)
			if i+1 < len(rest) {
				i++
				out = append(out, rest[i])
			}
			continue
		}
		if !afterDash && isSendInlineOrBoolFlag(sub, arg) {
			out = append(out, arg)
			continue
		}
		if !haveTarget && !afterDash && !strings.HasPrefix(arg, "-") {
			haveTarget = true
			out = append(out, arg)
			continue
		}
		if !afterDash && !redactedBody && arg == "-" && i == len(rest)-1 {
			out = append(out, arg)
			continue
		}
		if !redactedBody {
			redactedBody = true
			out = append(out, redactedMarker)
		}
	}
	return out
}

func isSendValueFlag(sub, arg string) bool {
	switch arg {
	case "--file", "--client-id":
		return true
	case "--ttl":
		return sub == "send"
	default:
		return false
	}
}

func isSendInlineOrBoolFlag(sub, arg string) bool {
	if strings.HasPrefix(arg, "--file=") || strings.HasPrefix(arg, "--client-id=") {
		return true
	}
	if sub == "send" && strings.HasPrefix(arg, "--ttl=") {
		return true
	}
	switch arg {
	case "--json":
		return true
	case "--wait", "--expect-reply":
		return sub == "send"
	default:
		return false
	}
}

// redactStoredMessages replaces bodies inside `agentbus show` / `agentbus thread`
// blocks with "[redacted]" while leaving unrelated text unchanged.
func redactStoredMessages(text string) string {
	if !strings.Contains(text, "\nbody:\n") && !strings.HasPrefix(text, "body:\n") {
		return text
	}
	lines := strings.Split(text, "\n")
	out := make([]string, 0, len(lines))
	inHeader := false
	inBody := false
	hasSentAt := false
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		if inBody {
			if line == "" && i+1 < len(lines) && strings.HasPrefix(lines[i+1], "id: ") {
				inBody = false
				out = append(out, "")
			}
			continue
		}
		if strings.HasPrefix(line, "id: ") {
			inHeader = true
			hasSentAt = false
			out = append(out, line)
			continue
		}
		if inHeader {
			if strings.HasPrefix(line, "sent_at: ") {
				hasSentAt = true
				out = append(out, line)
				continue
			}
			if line == "body:" && hasSentAt {
				inHeader = false
				inBody = true
				out = append(out, "body:", redactedMarker)
				continue
			}
			if !isMessageHeaderLine(line) {
				inHeader = false
				hasSentAt = false
			}
		}
		out = append(out, line)
	}
	res := strings.Join(out, "\n")
	if strings.HasSuffix(text, "\n") && !strings.HasSuffix(res, "\n") {
		res += "\n"
	}
	return res
}

func isMessageHeaderLine(line string) bool {
	for _, prefix := range []string{"client_id: ", "from: ", "to: ", "re: ", "resend_of: ", "sent_at: "} {
		if strings.HasPrefix(line, prefix) {
			return true
		}
	}
	return false
}

func renderFailureReport(r failureReport) string {
	var b strings.Builder
	b.WriteString("# agentbus failure report\n\n")
	b.WriteString("## Environment\n\n")
	fmt.Fprintf(&b, "- agentbus: %s\n", r.agentbusVersion)
	fmt.Fprintf(&b, "- daemon revision: %s\n", r.daemonRevision)
	fmt.Fprintf(&b, "- mode: %s\n", r.mode)
	if r.bodies {
		b.WriteString("- bodies: included\n")
	} else {
		b.WriteString("- bodies: redacted\n")
	}

	if r.command.outputFile != "" {
		b.WriteString("\n## Command\n\n")
		fmt.Fprintf(&b, "- output file: `%s`\n\n", r.command.outputFile)
		writeCodeBlock(&b, "text", r.command.captured)
	} else if r.command.hasCommand {
		b.WriteString("\n## Command\n\n")
		fmt.Fprintf(&b, "- command: `%s`\n", formatArgv(r.command.argv))
		if r.command.startErr != "" {
			fmt.Fprintf(&b, "- error: %s\n", r.command.startErr)
		} else {
			fmt.Fprintf(&b, "- exit code: %d\n", r.command.exitCode)
		}
		b.WriteString("\n### stdout\n\n")
		writeCodeBlock(&b, "text", r.command.stdout)
		b.WriteString("\n### stderr\n\n")
		writeCodeBlock(&b, "text", r.command.stderr)
	}

	b.WriteString("\n## Health\n\n")
	writeCodeBlock(&b, "text", r.health)

	b.WriteString("\n## Doctor\n\n")
	writeCodeBlock(&b, "text", r.doctor)

	if r.leases != "" {
		b.WriteString("\n## Leases\n\n")
		writeCodeBlock(&b, "text", r.leases)
	}

	if r.msgID != "" {
		fmt.Fprintf(&b, "\n## Message `%s`\n\n", r.msgID)
		b.WriteString("### Status\n\n")
		writeCodeBlock(&b, "text", r.status)
		b.WriteString("\n### Thread\n\n")
		writeCodeBlock(&b, "text", r.thread)
	}

	b.WriteString("\n## Event log\n\n")
	fmt.Fprintf(&b, "Filter: since `%s` (`%s`)", r.sinceRaw, r.since.UTC().Format(time.RFC3339))
	if r.msgID != "" {
		fmt.Fprintf(&b, ", msg `%s`", r.msgID)
	}
	if r.name != "" {
		fmt.Fprintf(&b, ", name `%s`", r.name)
	}
	b.WriteString("\n\n")
	if r.logNote != "" {
		fmt.Fprintf(&b, "%s\n\n", r.logNote)
	}
	if len(r.logLines) == 0 {
		if r.logNote == "" {
			writeCodeBlock(&b, "text", "(no matching events)")
		}
	} else {
		writeCodeBlock(&b, "text", strings.Join(r.logLines, "\n"))
	}
	return b.String()
}

func writeCodeBlock(b *strings.Builder, lang, content string) {
	fence := codeFence(content)
	b.WriteString(fence)
	b.WriteString(lang)
	b.WriteByte('\n')
	trimmed := strings.TrimRight(content, "\n")
	if trimmed != "" {
		b.WriteString(trimmed)
		b.WriteByte('\n')
	}
	b.WriteString(fence)
	b.WriteByte('\n')
}

func codeFence(content string) string {
	maxRun := 0
	run := 0
	for i := 0; i < len(content); i++ {
		if content[i] == '`' {
			run++
			if run > maxRun {
				maxRun = run
			}
		} else {
			run = 0
		}
	}
	n := max(3, maxRun+1)
	return strings.Repeat("`", n)
}

func formatArgv(argv []string) string {
	parts := make([]string, len(argv))
	for i, arg := range argv {
		if arg == "" || strings.ContainsAny(arg, " \t\n\"'`$\\") {
			parts[i] = strconv.Quote(arg)
		} else {
			parts[i] = arg
		}
	}
	return strings.Join(parts, " ")
}
