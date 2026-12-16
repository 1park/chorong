package service

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"path/filepath"
	"strconv"
	"strings"
)

// Launchd manages macOS user LaunchAgents via launchctl.
type Launchd struct {
	sys System
}

// NewLaunchd constructs a launchd Backend using sys (or host OS defaults when nil).
func NewLaunchd(sys *System) *Launchd {
	return &Launchd{sys: resolveSystem(sys)}
}

// Name returns "launchd".
func (*Launchd) Name() string { return BackendLaunchd }

// Supports reports true for both ModeDaemon and ModeSchedule.
func (*Launchd) Supports(mode Mode) bool {
	return mode == ModeDaemon || mode == ModeSchedule
}

// Render produces the LaunchAgent XML plist without modifying disk or invoking launchctl.
func (l *Launchd) Render(spec Spec) ([]Artifact, error) {
	if err := spec.Validate(); err != nil {
		return nil, err
	}
	plistPath, err := l.plistPath(spec.EffectiveLabel())
	if err != nil {
		return nil, err
	}
	body, err := renderLaunchdPlist(spec)
	if err != nil {
		return nil, err
	}
	return []Artifact{{
		Path:    plistPath,
		Content: body,
		Mode:    0o644,
	}}, nil
}

// Install writes the plist atomically (when changed) and loads it via launchctl
// unless opts.NoLoad is true.
func (l *Launchd) Install(ctx context.Context, spec Spec, opts InstallOptions) (InstallResult, error) {
	artifacts, err := l.Render(spec)
	if err != nil {
		return InstallResult{}, err
	}
	art := artifacts[0]
	changed, err := writeIfChanged(l.sys.FS, art.Path, []byte(art.Content), art.Mode)
	if err != nil {
		return InstallResult{}, err
	}
	if opts.NoLoad {
		return InstallResult{
			Backend:   BackendLaunchd,
			Artifacts: artifacts,
			Changed:   changed,
			Loaded:    false,
		}, nil
	}
	domain := l.domainTarget()
	// Unload any previous instance before bootstrapping the updated plist.
	_, _, _ = l.sys.Runner.Run(ctx, "launchctl", []string{"bootout", domain, art.Path}, nil)
	stdout, stderr, err := l.sys.Runner.Run(ctx, "launchctl", []string{"bootstrap", domain, art.Path}, nil)
	if err != nil {
		return InstallResult{}, formatCmdError("launchctl bootstrap", err, stdout, stderr)
	}
	return InstallResult{
		Backend:   BackendLaunchd,
		Artifacts: artifacts,
		Changed:   changed,
		Loaded:    true,
	}, nil
}

// Uninstall unloads the agent (best-effort) and removes its plist file.
func (l *Launchd) Uninstall(ctx context.Context, name string) error {
	label, plistPath, err := l.resolveName(name)
	if err != nil {
		return err
	}
	if _, statErr := l.sys.FS.Stat(plistPath); statErr == nil {
		_, _, _ = l.sys.Runner.Run(ctx, "launchctl", []string{"bootout", l.domainTarget(), plistPath}, nil)
	} else {
		_, _, _ = l.sys.Runner.Run(ctx, "launchctl", []string{"bootout", l.serviceTarget(label)}, nil)
	}
	if err := l.sys.FS.Remove(plistPath); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("remove plist %s: %w", plistPath, err)
	}
	return nil
}

// Start bootstraps the agent if unloaded or kickstarts it if already loaded.
func (l *Launchd) Start(ctx context.Context, name string) error {
	label, plistPath, err := l.resolveName(name)
	if err != nil {
		return err
	}
	target := l.serviceTarget(label)
	if _, _, printErr := l.sys.Runner.Run(ctx, "launchctl", []string{"print", target}, nil); printErr == nil {
		stdout, stderr, err := l.sys.Runner.Run(ctx, "launchctl", []string{"kickstart", target}, nil)
		if err != nil {
			return formatCmdError("launchctl kickstart", err, stdout, stderr)
		}
		return nil
	}
	stdout, stderr, err := l.sys.Runner.Run(ctx, "launchctl", []string{"bootstrap", l.domainTarget(), plistPath}, nil)
	if err != nil {
		return formatCmdError("launchctl bootstrap", err, stdout, stderr)
	}
	return nil
}

// Stop unloads the running agent via launchctl bootout.
func (l *Launchd) Stop(ctx context.Context, name string) error {
	label, _, err := l.resolveName(name)
	if err != nil {
		return err
	}
	target := l.serviceTarget(label)
	stdout, stderr, err := l.sys.Runner.Run(ctx, "launchctl", []string{"bootout", target}, nil)
	if err != nil {
		return formatCmdError("launchctl bootout", err, stdout, stderr)
	}
	return nil
}

// Restart restarts the agent via launchctl kickstart -k.
func (l *Launchd) Restart(ctx context.Context, name string) error {
	label, _, err := l.resolveName(name)
	if err != nil {
		return err
	}
	target := l.serviceTarget(label)
	stdout, stderr, err := l.sys.Runner.Run(ctx, "launchctl", []string{"kickstart", "-k", target}, nil)
	if err != nil {
		return formatCmdError("launchctl kickstart -k", err, stdout, stderr)
	}
	return nil
}

// Status inspects the plist file and queries launchctl print.
func (l *Launchd) Status(ctx context.Context, name string) (Status, error) {
	label, plistPath, err := l.resolveName(name)
	if err != nil {
		return Status{}, err
	}
	st := Status{
		Backend:   BackendLaunchd,
		UnitPaths: []string{plistPath},
	}
	if _, statErr := l.sys.FS.Stat(plistPath); statErr == nil {
		st.Installed = true
	} else if !errors.Is(statErr, fs.ErrNotExist) {
		return Status{}, fmt.Errorf("stat plist %s: %w", plistPath, statErr)
	}

	stdout, _, err := l.sys.Runner.Run(ctx, "launchctl", []string{"print", l.serviceTarget(label)}, nil)
	if err != nil {
		if st.Installed {
			st.Detail = "installed but not loaded"
		} else {
			st.Detail = "not installed"
		}
		return st, nil
	}

	st.Enabled = true
	parseLaunchctlPrint(string(stdout), &st)
	return st, nil
}

func (l *Launchd) domainTarget() string {
	return "gui/" + strconv.Itoa(l.sys.Env.Getuid())
}

func (l *Launchd) serviceTarget(label string) string {
	return l.domainTarget() + "/" + label
}

func (l *Launchd) plistPath(label string) (string, error) {
	home := l.sys.Env.Getenv("HOME")
	if home == "" {
		return "", errors.New("HOME is not set")
	}
	return filepath.Join(home, "Library", "LaunchAgents", label+".plist"), nil
}

// resolveName accepts either a canonical service Name (e.g. "agentbus") or a
// full reverse-DNS label (e.g. "sh.chorong.agentbus" or "com.example.foo").
func (l *Launchd) resolveName(name string) (string, string, error) {
	if !labelRE.MatchString(name) {
		return "", "", fmt.Errorf("invalid service name or label %q", name)
	}
	directPath, err := l.plistPath(name)
	if err != nil {
		return "", "", err
	}
	if strings.HasPrefix(name, "sh.chorong.") {
		return name, directPath, nil
	}
	if _, err := l.sys.FS.Stat(directPath); err == nil {
		return name, directPath, nil
	}
	defaultLabel := "sh.chorong." + name
	defaultPath, err := l.plistPath(defaultLabel)
	if err != nil {
		return "", "", err
	}
	if _, err := l.sys.FS.Stat(defaultPath); err == nil {
		return defaultLabel, defaultPath, nil
	}
	if strings.Count(name, ".") >= 2 {
		return name, directPath, nil
	}
	return defaultLabel, defaultPath, nil
}

func renderLaunchdPlist(spec Spec) (string, error) {
	label, err := xmlEscape(spec.EffectiveLabel())
	if err != nil {
		return "", err
	}
	progArgs := launchdProgramArguments(spec)

	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key>
  <string>` + label + `</string>
  <key>ProgramArguments</key>
  <array>
`)
	for _, arg := range progArgs {
		esc, err := xmlEscape(arg)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&b, "    <string>%s</string>\n", esc)
	}
	b.WriteString("  </array>\n")

	if spec.WorkDir != "" {
		esc, err := xmlEscape(spec.WorkDir)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&b, "  <key>WorkingDirectory</key>\n  <string>%s</string>\n", esc)
	}

	switch spec.Mode {
	case ModeDaemon:
		b.WriteString("  <key>RunAtLoad</key>\n  <true/>\n")
		switch spec.EffectiveRestart() {
		case RestartAlways:
			b.WriteString("  <key>KeepAlive</key>\n  <true/>\n")
		case RestartOnFailure:
			b.WriteString("  <key>KeepAlive</key>\n  <dict>\n    <key>SuccessfulExit</key>\n    <false/>\n  </dict>\n")
		case RestartNever:
			// Omit KeepAlive so launchd does not respawn the process.
		}
		if spec.RestartSec > 0 {
			secs := max(int(math.Ceil(spec.RestartSec.Seconds())), 1)
			fmt.Fprintf(&b, "  <key>ThrottleInterval</key>\n  <integer>%d</integer>\n", secs)
		}
	case ModeSchedule:
		b.WriteString("  <key>RunAtLoad</key>\n  <false/>\n")
		if spec.Interval > 0 {
			secs := int(spec.Interval.Seconds())
			fmt.Fprintf(&b, "  <key>StartInterval</key>\n  <integer>%d</integer>\n", secs)
		} else {
			parsed, err := parseCronExpr(spec.Cron)
			if err != nil {
				return "", err
			}
			intervals, err := parsed.launchdCalendarIntervals()
			if err != nil {
				return "", err
			}
			writeLaunchdCalendarIntervals(&b, intervals)
		}
	}

	if spec.StdoutPath != "" {
		esc, err := xmlEscape(spec.StdoutPath)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&b, "  <key>StandardOutPath</key>\n  <string>%s</string>\n", esc)
	}
	if spec.StderrPath != "" {
		esc, err := xmlEscape(spec.StderrPath)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&b, "  <key>StandardErrorPath</key>\n  <string>%s</string>\n", esc)
	}
	if len(spec.Env) > 0 {
		b.WriteString("  <key>EnvironmentVariables</key>\n  <dict>\n")
		for _, kv := range spec.Env {
			k, err := xmlEscape(kv[0])
			if err != nil {
				return "", err
			}
			v, err := xmlEscape(kv[1])
			if err != nil {
				return "", err
			}
			fmt.Fprintf(&b, "    <key>%s</key>\n    <string>%s</string>\n", k, v)
		}
		b.WriteString("  </dict>\n")
	}

	b.WriteString("</dict>\n</plist>\n")
	return b.String(), nil
}

func launchdProgramArguments(spec Spec) []string {
	rotations := launchdLogRotations(spec)
	if len(spec.PreStart) == 0 && len(rotations) == 0 {
		return spec.Args
	}
	var tail string
	if len(spec.PreStart) > 0 {
		preParts := make([]string, len(spec.PreStart))
		for i, arg := range spec.PreStart {
			preParts[i] = shellQuote(arg)
		}
		tail = strings.Join(preParts, " ") + ` && exec "$@"`
	} else {
		tail = `exec "$@"`
	}
	script := tail
	if len(rotations) > 0 {
		script = strings.Join(rotations, "; ") + "; " + tail
	}
	out := make([]string, 0, 4+len(spec.Args))
	out = append(out, "/bin/sh", "-c", script, "sh")
	out = append(out, spec.Args...)
	return out
}

func launchdLogRotations(spec Spec) []string {
	if spec.MaxLogBytes <= 0 {
		return nil
	}
	if spec.StdoutPath != "" && spec.StdoutPath == spec.StderrPath {
		q := shellQuote(spec.StdoutPath)
		return []string{launchdRotateLog(spec.StdoutPath, ">>"+q+" 2>&1", spec.MaxLogBytes)}
	}
	var out []string
	if spec.StdoutPath != "" {
		q := shellQuote(spec.StdoutPath)
		out = append(out, launchdRotateLog(spec.StdoutPath, ">>"+q, spec.MaxLogBytes))
	}
	if spec.StderrPath != "" {
		q := shellQuote(spec.StderrPath)
		out = append(out, launchdRotateLog(spec.StderrPath, "2>>"+q, spec.MaxLogBytes))
	}
	return out
}

func launchdRotateLog(path, redir string, maxBytes int64) string {
	q := shellQuote(path)
	qBackup := shellQuote(path + ".1")
	return fmt.Sprintf(
		`if [ -f %s ] && [ "$(($(wc -c < %s 2>/dev/null || printf 0)))" -ge %d ]; then mv -f %s %s && exec %s; fi`,
		q, q, maxBytes, q, qBackup, redir,
	)
}

func writeLaunchdCalendarIntervals(b *strings.Builder, intervals []calendarInterval) {
	b.WriteString("  <key>StartCalendarInterval</key>\n")
	if len(intervals) == 1 {
		writeLaunchdCalendarDict(b, intervals[0], "  ")
		return
	}
	b.WriteString("  <array>\n")
	for _, iv := range intervals {
		writeLaunchdCalendarDict(b, iv, "    ")
	}
	b.WriteString("  </array>\n")
}

func writeLaunchdCalendarDict(b *strings.Builder, iv calendarInterval, indent string) {
	if iv.Month == nil && iv.Day == nil && iv.Weekday == nil && iv.Hour == nil && iv.Minute == nil {
		fmt.Fprintf(b, "%s<dict/>\n", indent)
		return
	}
	fmt.Fprintf(b, "%s<dict>\n", indent)
	inner := indent + "  "
	if iv.Month != nil {
		fmt.Fprintf(b, "%s<key>Month</key>\n%s<integer>%d</integer>\n", inner, inner, *iv.Month)
	}
	if iv.Day != nil {
		fmt.Fprintf(b, "%s<key>Day</key>\n%s<integer>%d</integer>\n", inner, inner, *iv.Day)
	}
	if iv.Weekday != nil {
		fmt.Fprintf(b, "%s<key>Weekday</key>\n%s<integer>%d</integer>\n", inner, inner, *iv.Weekday)
	}
	if iv.Hour != nil {
		fmt.Fprintf(b, "%s<key>Hour</key>\n%s<integer>%d</integer>\n", inner, inner, *iv.Hour)
	}
	if iv.Minute != nil {
		fmt.Fprintf(b, "%s<key>Minute</key>\n%s<integer>%d</integer>\n", inner, inner, *iv.Minute)
	}
	fmt.Fprintf(b, "%s</dict>\n", indent)
}

func parseLaunchctlPrint(out string, st *Status) {
	var state string
	for _, line := range strings.Split(out, "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		switch k {
		case "state":
			state = v
			if v == "running" {
				st.Running = true
			}
		case "pid":
			if pid, err := strconv.Atoi(v); err == nil && pid > 0 {
				st.PID = pid
				st.Running = true
			}
		case "last exit code":
			if code, err := strconv.Atoi(v); err == nil {
				st.LastExitCode = &code
			}
		}
	}
	if state != "" {
		st.Detail = state
	}
}

func xmlEscape(s string) (string, error) {
	var b bytes.Buffer
	if err := xml.EscapeText(&b, []byte(s)); err != nil {
		return "", fmt.Errorf("escape xml: %w", err)
	}
	return b.String(), nil
}
