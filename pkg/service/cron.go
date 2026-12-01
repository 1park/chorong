package service

import (
	"context"
	"fmt"
	"strings"
)

const (
	cronBeginPrefix = "# chorong-service:begin "
	cronEndPrefix   = "# chorong-service:end "
)

// Cron manages periodic scheduled jobs as marker-delimited blocks in the
// user's crontab via `crontab -l` and `crontab -`.
type Cron struct {
	sys System
}

// NewCron constructs a cron Backend using sys (or host OS defaults when nil).
func NewCron(sys *System) *Cron {
	return &Cron{sys: resolveSystem(sys)}
}

// Name returns "cron".
func (*Cron) Name() string { return BackendCron }

// Supports reports true only for ModeSchedule.
func (*Cron) Supports(mode Mode) bool {
	return mode == ModeSchedule
}

// Render produces the marker-delimited crontab block without touching the live crontab.
func (*Cron) Render(spec Spec) ([]Artifact, error) {
	if spec.Mode == ModeDaemon {
		return nil, fmt.Errorf("%w: cron backend supports scheduled jobs (%s) only, not long-running daemons (%s)", ErrUnsupportedMode, ModeSchedule, ModeDaemon)
	}
	if err := spec.Validate(); err != nil {
		return nil, err
	}
	block, err := renderCronBlock(spec)
	if err != nil {
		return nil, err
	}
	return []Artifact{{
		Path:    "crontab:" + spec.Name,
		Content: block,
	}}, nil
}

// Install upserts the marker-delimited block in the user's crontab without
// modifying unrelated entries. When opts.NoLoad is true, the crontab is not modified.
func (c *Cron) Install(ctx context.Context, spec Spec, opts InstallOptions) (InstallResult, error) {
	artifacts, err := c.Render(spec)
	if err != nil {
		return InstallResult{}, err
	}
	if opts.NoLoad {
		return InstallResult{
			Backend:   BackendCron,
			Artifacts: artifacts,
			Changed:   false,
			Loaded:    false,
		}, nil
	}
	existing, err := c.readCrontab(ctx)
	if err != nil {
		return InstallResult{}, err
	}
	updated, changed, err := upsertCrontabBlock(existing, spec.Name, artifacts[0].Content)
	if err != nil {
		return InstallResult{}, err
	}
	if changed {
		if err := c.writeCrontab(ctx, updated); err != nil {
			return InstallResult{}, err
		}
	}
	return InstallResult{
		Backend:   BackendCron,
		Artifacts: artifacts,
		Changed:   changed,
		Loaded:    true,
	}, nil
}

// Uninstall removes the named marker-delimited block from the user's crontab
// while preserving all unrelated entries.
func (c *Cron) Uninstall(ctx context.Context, name string) error {
	if !nameRE.MatchString(name) {
		return fmt.Errorf("invalid service name %q", name)
	}
	existing, err := c.readCrontab(ctx)
	if err != nil {
		return err
	}
	updated, removed, err := removeCrontabBlock(existing, name)
	if err != nil {
		return err
	}
	if !removed {
		return nil
	}
	return c.writeCrontab(ctx, updated)
}

// Start is unsupported by cron because scheduled entries are managed via Install/Uninstall.
func (*Cron) Start(_ context.Context, _ string) error {
	return fmt.Errorf("%w: cron backend does not support start; use install/uninstall to manage scheduled entries", ErrUnsupportedOperation)
}

// Stop is unsupported by cron because scheduled entries are managed via Install/Uninstall.
func (*Cron) Stop(_ context.Context, _ string) error {
	return fmt.Errorf("%w: cron backend does not support stop; use install/uninstall to manage scheduled entries", ErrUnsupportedOperation)
}

// Restart is unsupported by cron because scheduled entries are managed via Install/Uninstall.
func (*Cron) Restart(_ context.Context, _ string) error {
	return fmt.Errorf("%w: cron backend does not support restart; use install/uninstall to manage scheduled entries", ErrUnsupportedOperation)
}

// Status reports whether the named marker block is installed in the user's crontab.
func (c *Cron) Status(ctx context.Context, name string) (Status, error) {
	if !nameRE.MatchString(name) {
		return Status{}, fmt.Errorf("invalid service name %q", name)
	}
	existing, err := c.readCrontab(ctx)
	if err != nil {
		return Status{}, err
	}
	block, found, err := findCrontabBlock(existing, name)
	if err != nil {
		return Status{}, err
	}
	if !found {
		return Status{
			Backend:   BackendCron,
			Installed: false,
			Detail:    "not installed",
		}, nil
	}
	detail := "scheduled"
	for _, line := range strings.Split(block, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed != "" && !strings.HasPrefix(trimmed, "#") {
			detail = trimmed
			break
		}
	}
	return Status{
		Backend:   BackendCron,
		Installed: true,
		Enabled:   true,
		Running:   false,
		UnitPaths: []string{"crontab:" + name},
		Detail:    detail,
	}, nil
}

func (c *Cron) readCrontab(ctx context.Context) (string, error) {
	stdout, stderr, err := c.sys.Runner.Run(ctx, "crontab", []string{"-l"}, nil)
	if err != nil {
		combined := strings.ToLower(string(stderr) + "\n" + string(stdout))
		if strings.Contains(combined, "no crontab for") {
			return "", nil
		}
		return "", formatCmdError("crontab -l", err, stdout, stderr)
	}
	return string(stdout), nil
}

func (c *Cron) writeCrontab(ctx context.Context, content string) error {
	stdout, stderr, err := c.sys.Runner.Run(ctx, "crontab", []string{"-"}, []byte(content))
	if err != nil {
		return formatCmdError("crontab -", err, stdout, stderr)
	}
	return nil
}

func renderCronBlock(spec Spec) (string, error) {
	var schedule string
	if spec.Interval > 0 {
		var err error
		schedule, err = intervalToCron(spec.Interval)
		if err != nil {
			return "", err
		}
	} else {
		parsed, err := parseCronExpr(spec.Cron)
		if err != nil {
			return "", err
		}
		schedule = parsed.normalized()
	}

	cmd := buildCronCommand(spec)
	// In crontab(5), unescaped % is translated into a newline.
	cmd = strings.ReplaceAll(cmd, "%", `\%`)

	var b strings.Builder
	b.WriteString(cronBeginPrefix + spec.Name + "\n")
	if spec.Description != "" {
		b.WriteString("# " + spec.Description + "\n")
	}
	b.WriteString(schedule + " " + cmd + "\n")
	b.WriteString(cronEndPrefix + spec.Name + "\n")
	return b.String(), nil
}

func buildCronCommand(spec Spec) string {
	argsCmd := joinShellArgs(spec.Args)
	redirs := buildCronRedirects(spec.StdoutPath, spec.StderrPath)

	var body string
	switch {
	case len(spec.PreStart) == 0 && len(spec.Env) == 0:
		body = argsCmd + redirs
	case len(spec.PreStart) == 0 && len(spec.Env) > 0:
		body = buildEnvAssignments(spec.Env) + " " + argsCmd + redirs
	case len(spec.PreStart) > 0 && len(spec.Env) == 0:
		body = joinShellArgs(spec.PreStart) + " && " + argsCmd + redirs
	default:
		keys := make([]string, len(spec.Env))
		for i, kv := range spec.Env {
			keys[i] = kv[0]
		}
		body = "{ " + buildEnvAssignments(spec.Env) + "; export " + strings.Join(keys, " ") + "; " +
			joinShellArgs(spec.PreStart) + " && " + argsCmd + "; }" + redirs
	}

	if spec.WorkDir != "" {
		return "cd " + shellQuote(spec.WorkDir) + " && " + body
	}
	return body
}

func joinShellArgs(args []string) string {
	quoted := make([]string, len(args))
	for i, arg := range args {
		quoted[i] = shellQuote(arg)
	}
	return strings.Join(quoted, " ")
}

func buildEnvAssignments(env [][2]string) string {
	parts := make([]string, len(env))
	for i, kv := range env {
		parts[i] = kv[0] + "=" + shellQuote(kv[1])
	}
	return strings.Join(parts, " ")
}

func buildCronRedirects(stdoutPath, stderrPath string) string {
	switch {
	case stdoutPath != "" && stderrPath != "" && stdoutPath == stderrPath:
		return " >>" + shellQuote(stdoutPath) + " 2>&1"
	case stdoutPath != "" && stderrPath != "":
		return " >>" + shellQuote(stdoutPath) + " 2>>" + shellQuote(stderrPath)
	case stdoutPath != "":
		return " >>" + shellQuote(stdoutPath)
	case stderrPath != "":
		return " 2>>" + shellQuote(stderrPath)
	default:
		return ""
	}
}

func locateCrontabBlock(lines []string, name string) (start, end int, found bool, err error) {
	beginMarker := cronBeginPrefix + name
	endMarker := cronEndPrefix + name
	start = -1
	for i, line := range lines {
		if line == beginMarker {
			if start >= 0 {
				return 0, 0, false, fmt.Errorf("crontab has duplicate begin marker for %q", name)
			}
			start = i
			continue
		}
		if line == endMarker {
			if start < 0 {
				return 0, 0, false, fmt.Errorf("crontab has unmatched end marker for %q", name)
			}
			return start, i, true, nil
		}
	}
	if start >= 0 {
		return 0, 0, false, fmt.Errorf("crontab has unmatched begin marker for %q", name)
	}
	return 0, 0, false, nil
}

func splitCrontabLines(content string) []string {
	if content == "" {
		return nil
	}
	trimmed := strings.TrimSuffix(content, "\n")
	if trimmed == "" {
		return nil
	}
	return strings.Split(trimmed, "\n")
}

func joinCrontabLines(lines []string) string {
	if len(lines) == 0 {
		return ""
	}
	return strings.Join(lines, "\n") + "\n"
}

func findCrontabBlock(existing, name string) (string, bool, error) {
	lines := splitCrontabLines(existing)
	start, end, found, err := locateCrontabBlock(lines, name)
	if err != nil || !found {
		return "", false, err
	}
	return joinCrontabLines(lines[start : end+1]), true, nil
}

func upsertCrontabBlock(existing, name, block string) (string, bool, error) {
	lines := splitCrontabLines(existing)
	blockLines := splitCrontabLines(block)

	start, end, found, err := locateCrontabBlock(lines, name)
	if err != nil {
		return "", false, err
	}

	var outLines []string
	if found {
		outLines = make([]string, 0, len(lines)-(end-start+1)+len(blockLines))
		outLines = append(outLines, lines[:start]...)
		outLines = append(outLines, blockLines...)
		outLines = append(outLines, lines[end+1:]...)
	} else {
		outLines = make([]string, 0, len(lines)+len(blockLines))
		outLines = append(outLines, lines...)
		outLines = append(outLines, blockLines...)
	}

	updated := joinCrontabLines(outLines)
	if updated == existing {
		return existing, false, nil
	}
	return updated, true, nil
}

func removeCrontabBlock(existing, name string) (string, bool, error) {
	lines := splitCrontabLines(existing)
	start, end, found, err := locateCrontabBlock(lines, name)
	if err != nil || !found {
		return existing, false, err
	}
	outLines := make([]string, 0, len(lines)-(end-start+1))
	outLines = append(outLines, lines[:start]...)
	outLines = append(outLines, lines[end+1:]...)
	return joinCrontabLines(outLines), true, nil
}
