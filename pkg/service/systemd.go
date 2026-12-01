package service

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Systemd manages Linux user services and timers via systemctl --user.
type Systemd struct {
	sys System
}

// NewSystemd constructs a systemd user Backend using sys (or host OS defaults when nil).
func NewSystemd(sys *System) *Systemd {
	return &Systemd{sys: resolveSystem(sys)}
}

// Name returns "systemd".
func (*Systemd) Name() string { return BackendSystemd }

// Supports reports true for both ModeDaemon and ModeSchedule.
func (*Systemd) Supports(mode Mode) bool {
	return mode == ModeDaemon || mode == ModeSchedule
}

// Render produces the .service unit (and paired .timer unit for ModeSchedule)
// without writing to disk or invoking systemctl.
func (s *Systemd) Render(spec Spec) ([]Artifact, error) {
	if err := spec.Validate(); err != nil {
		return nil, err
	}
	dir, err := s.userDir()
	if err != nil {
		return nil, err
	}
	svcArtifact := Artifact{
		Path:    filepath.Join(dir, spec.Name+".service"),
		Content: renderSystemdService(spec),
		Mode:    0o644,
	}
	if spec.Mode == ModeDaemon {
		return []Artifact{svcArtifact}, nil
	}
	timerContent, err := renderSystemdTimer(spec)
	if err != nil {
		return nil, err
	}
	return []Artifact{
		svcArtifact,
		{
			Path:    filepath.Join(dir, spec.Name+".timer"),
			Content: timerContent,
			Mode:    0o644,
		},
	}, nil
}

// Install writes unit files atomically (only when changed), reloads the user
// manager, and enables/starts the primary unit unless opts.NoLoad is true.
func (s *Systemd) Install(ctx context.Context, spec Spec, opts InstallOptions) (InstallResult, error) {
	artifacts, err := s.Render(spec)
	if err != nil {
		return InstallResult{}, err
	}
	changed := false
	for _, art := range artifacts {
		c, err := writeIfChanged(s.sys.FS, art.Path, []byte(art.Content), art.Mode)
		if err != nil {
			return InstallResult{}, err
		}
		if c {
			changed = true
		}
	}
	if opts.NoLoad {
		return InstallResult{
			Backend:   BackendSystemd,
			Artifacts: artifacts,
			Changed:   changed,
			Loaded:    false,
		}, nil
	}
	if err := s.daemonReload(ctx); err != nil {
		return InstallResult{}, err
	}
	primary := spec.Name + ".service"
	if spec.Mode == ModeSchedule {
		primary = spec.Name + ".timer"
	}
	stdout, stderr, err := s.sys.Runner.Run(ctx, "systemctl", []string{"--user", "enable", "--now", primary}, nil)
	if err != nil {
		return InstallResult{}, formatCmdError("systemctl --user enable --now "+primary, err, stdout, stderr)
	}
	return InstallResult{
		Backend:   BackendSystemd,
		Artifacts: artifacts,
		Changed:   changed,
		Loaded:    true,
	}, nil
}

// Uninstall disables and stops the unit, removes its files, and reloads systemd.
func (s *Systemd) Uninstall(ctx context.Context, name string) error {
	primary, paths, installed, err := s.resolveUnits(name)
	if err != nil {
		return err
	}
	if !installed {
		return nil
	}
	stdout, stderr, err := s.sys.Runner.Run(ctx, "systemctl", []string{"--user", "disable", "--now", primary}, nil)
	if err != nil {
		return formatCmdError("systemctl --user disable --now "+primary, err, stdout, stderr)
	}
	for _, p := range paths {
		if err := s.sys.FS.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("remove unit %s: %w", p, err)
		}
	}
	return s.daemonReload(ctx)
}

// Start runs systemctl --user start on the resolved unit.
func (s *Systemd) Start(ctx context.Context, name string) error {
	return s.runUnitAction(ctx, "start", name)
}

// Stop runs systemctl --user stop on the resolved unit.
func (s *Systemd) Stop(ctx context.Context, name string) error {
	return s.runUnitAction(ctx, "stop", name)
}

// Restart runs systemctl --user restart on the resolved unit.
func (s *Systemd) Restart(ctx context.Context, name string) error {
	return s.runUnitAction(ctx, "restart", name)
}

// Status inspects unit files on disk and queries systemctl --user show.
func (s *Systemd) Status(ctx context.Context, name string) (Status, error) {
	primary, paths, installed, err := s.resolveUnits(name)
	if err != nil {
		return Status{}, err
	}
	st := Status{
		Backend:   BackendSystemd,
		Installed: installed,
		UnitPaths: paths,
	}
	if !installed {
		st.Detail = "not installed"
		return st, nil
	}
	stdout, stderr, err := s.sys.Runner.Run(ctx, "systemctl", []string{
		"--user", "show", "--no-pager",
		"--property=LoadState,UnitFileState,ActiveState,SubState,MainPID,ExecMainStatus",
		primary,
	}, nil)
	if err != nil {
		return Status{}, formatCmdError("systemctl --user show "+primary, err, stdout, stderr)
	}
	parseSystemctlShow(string(stdout), &st)
	return st, nil
}

func (s *Systemd) runUnitAction(ctx context.Context, action, name string) error {
	primary, _, _, err := s.resolveUnits(name)
	if err != nil {
		return err
	}
	stdout, stderr, err := s.sys.Runner.Run(ctx, "systemctl", []string{"--user", action, primary}, nil)
	if err != nil {
		return formatCmdError("systemctl --user "+action+" "+primary, err, stdout, stderr)
	}
	return nil
}

func (s *Systemd) daemonReload(ctx context.Context) error {
	stdout, stderr, err := s.sys.Runner.Run(ctx, "systemctl", []string{"--user", "daemon-reload"}, nil)
	if err != nil {
		return formatCmdError("systemctl --user daemon-reload", err, stdout, stderr)
	}
	return nil
}

func (s *Systemd) userDir() (string, error) {
	if xdg := s.sys.Env.Getenv("XDG_CONFIG_HOME"); xdg != "" {
		return filepath.Join(xdg, "systemd", "user"), nil
	}
	home := s.sys.Env.Getenv("HOME")
	if home == "" {
		return "", errors.New("HOME is not set and XDG_CONFIG_HOME is empty")
	}
	return filepath.Join(home, ".config", "systemd", "user"), nil
}

func (s *Systemd) resolveUnits(name string) (primary string, paths []string, installed bool, err error) {
	base := name
	explicitSuffix := ""
	switch {
	case strings.HasSuffix(name, ".service"):
		base = strings.TrimSuffix(name, ".service")
		explicitSuffix = ".service"
	case strings.HasSuffix(name, ".timer"):
		base = strings.TrimSuffix(name, ".timer")
		explicitSuffix = ".timer"
	}
	if !nameRE.MatchString(base) {
		return "", nil, false, fmt.Errorf("invalid service name %q", name)
	}
	dir, err := s.userDir()
	if err != nil {
		return "", nil, false, err
	}

	svcPath := filepath.Join(dir, base+".service")
	timerPath := filepath.Join(dir, base+".timer")
	hasSvc, err := s.fileExists(svcPath)
	if err != nil {
		return "", nil, false, err
	}
	hasTimer, err := s.fileExists(timerPath)
	if err != nil {
		return "", nil, false, err
	}

	if hasSvc {
		paths = append(paths, svcPath)
	}
	if hasTimer {
		paths = append(paths, timerPath)
	}
	installed = len(paths) > 0

	switch {
	case explicitSuffix != "":
		primary = base + explicitSuffix
	case hasTimer:
		primary = base + ".timer"
	default:
		primary = base + ".service"
	}
	if !installed {
		paths = []string{filepath.Join(dir, primary)}
	}
	return primary, paths, installed, nil
}

func (s *Systemd) fileExists(path string) (bool, error) {
	_, err := s.sys.FS.Stat(path)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return false, fmt.Errorf("stat %s: %w", path, err)
}

func renderSystemdService(spec Spec) string {
	desc := spec.Description
	if desc == "" {
		desc = spec.Name
	}

	var b strings.Builder
	b.WriteString("[Unit]\n")
	b.WriteString("Description=" + escapeSystemdSpecifiers(desc) + "\n")
	if len(spec.After) > 0 {
		joined := strings.Join(spec.After, " ")
		b.WriteString("After=" + joined + "\n")
		b.WriteString("Wants=" + joined + "\n")
	}

	b.WriteString("\n[Service]\n")
	if spec.Mode == ModeSchedule {
		b.WriteString("Type=oneshot\n")
	}
	if spec.WorkDir != "" {
		b.WriteString("WorkingDirectory=" + systemdValue(spec.WorkDir) + "\n")
	}
	if len(spec.PreStart) > 0 {
		b.WriteString("ExecStartPre=" + systemdExecLine(spec.PreStart) + "\n")
	}
	b.WriteString("ExecStart=" + systemdExecLine(spec.Args) + "\n")

	if spec.Mode == ModeDaemon {
		b.WriteString("Restart=" + systemdRestartValue(spec.EffectiveRestart()) + "\n")
		if spec.RestartSec > 0 {
			secs := max(int(math.Ceil(spec.RestartSec.Seconds())), 1)
			fmt.Fprintf(&b, "RestartSec=%d\n", secs)
		}
	}
	if spec.StdoutPath != "" {
		b.WriteString("StandardOutput=append:" + escapeSystemdSpecifiers(spec.StdoutPath) + "\n")
	}
	if spec.StderrPath != "" {
		b.WriteString("StandardError=append:" + escapeSystemdSpecifiers(spec.StderrPath) + "\n")
	}
	for _, kv := range spec.Env {
		b.WriteString("Environment=" + systemdEnvEntry(kv[0], kv[1]) + "\n")
	}

	if spec.Mode == ModeDaemon {
		b.WriteString("\n[Install]\nWantedBy=default.target\n")
	}
	return b.String()
}

func renderSystemdTimer(spec Spec) (string, error) {
	desc := spec.Description
	if desc == "" {
		desc = spec.Name
	}
	var b strings.Builder
	b.WriteString("[Unit]\n")
	b.WriteString("Description=" + escapeSystemdSpecifiers(desc) + " (timer)\n")
	b.WriteString("\n[Timer]\n")
	if spec.Interval > 0 {
		dur := formatSystemdDuration(spec.Interval)
		b.WriteString("OnActiveSec=" + dur + "\n")
		b.WriteString("OnUnitActiveSec=" + dur + "\n")
	} else {
		parsed, err := parseCronExpr(spec.Cron)
		if err != nil {
			return "", err
		}
		for _, cal := range parsed.systemdOnCalendar() {
			b.WriteString("OnCalendar=" + cal + "\n")
		}
	}
	b.WriteString("Persistent=true\n")
	b.WriteString("Unit=" + spec.Name + ".service\n")
	b.WriteString("\n[Install]\nWantedBy=timers.target\n")
	return b.String(), nil
}

func systemdRestartValue(p RestartPolicy) string {
	switch p {
	case RestartAlways:
		return "always"
	case RestartNever:
		return "no"
	default:
		return "on-failure"
	}
}

func formatSystemdDuration(d time.Duration) string {
	secs := int64(d / time.Second)
	switch {
	case secs%3600 == 0:
		return fmt.Sprintf("%dh", secs/3600)
	case secs%60 == 0:
		return fmt.Sprintf("%dm", secs/60)
	default:
		return fmt.Sprintf("%ds", secs)
	}
}

func systemdExecLine(args []string) string {
	quoted := make([]string, len(args))
	for i, arg := range args {
		quoted[i] = systemdValue(arg)
	}
	return strings.Join(quoted, " ")
}

func systemdEnvEntry(key, val string) string {
	pair := key + "=" + val
	return systemdValue(pair)
}

func systemdValue(s string) string {
	if s == "" {
		return `""`
	}
	escaped := escapeSystemdSpecifiers(s)
	for _, r := range escaped {
		if !isSystemdPlain(r) {
			return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(escaped) + `"`
		}
	}
	return escaped
}

func escapeSystemdSpecifiers(s string) string {
	return strings.ReplaceAll(s, "%", "%%")
}

func isSystemdPlain(r rune) bool {
	switch {
	case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		return true
	default:
		return strings.ContainsRune("/._:@+-=", r)
	}
}

func parseSystemctlShow(out string, st *Status) {
	props := make(map[string]string)
	for _, line := range strings.Split(out, "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), "=")
		if ok {
			props[k] = v
		}
	}
	switch props["UnitFileState"] {
	case "enabled", "enabled-runtime", "static":
		st.Enabled = true
	}
	active := props["ActiveState"]
	sub := props["SubState"]
	if active == "active" || active == "activating" || active == "reloading" {
		st.Running = true
	}
	if pidStr := props["MainPID"]; pidStr != "" {
		if pid, err := strconv.Atoi(pidStr); err == nil && pid > 0 {
			st.PID = pid
		}
	}
	if codeStr, ok := props["ExecMainStatus"]; ok && codeStr != "" {
		if code, err := strconv.Atoi(codeStr); err == nil {
			st.LastExitCode = &code
		}
	}
	switch {
	case active != "" && sub != "":
		st.Detail = fmt.Sprintf("%s (%s)", active, sub)
	case active != "":
		st.Detail = active
	}
}
