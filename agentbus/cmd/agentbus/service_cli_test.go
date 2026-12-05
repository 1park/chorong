package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	pkgservice "github.com/chorong-sh/chorong/pkg/service"
)

type fakeSvcEnv struct {
	goos string
	uid  int
	vars map[string]string
}

func (e fakeSvcEnv) Getenv(k string) string { return e.vars[k] }
func (e fakeSvcEnv) Getuid() int            { return e.uid }
func (e fakeSvcEnv) GOOS() string           { return e.goos }

type fakeSvcFS struct {
	files map[string][]byte
}

func (f *fakeSvcFS) ReadFile(path string) ([]byte, error) {
	data, ok := f.files[path]
	if !ok {
		return nil, fs.ErrNotExist
	}
	return append([]byte(nil), data...), nil
}

func (f *fakeSvcFS) WriteFileAtomic(path string, data []byte, _ fs.FileMode) error {
	f.files[path] = append([]byte(nil), data...)
	return nil
}

func (f *fakeSvcFS) Remove(path string) error {
	if _, ok := f.files[path]; !ok {
		return fs.ErrNotExist
	}
	delete(f.files, path)
	return nil
}

func (f *fakeSvcFS) Stat(path string) (fs.FileInfo, error) {
	if _, ok := f.files[path]; !ok {
		return nil, fs.ErrNotExist
	}
	return fakeSvcFileInfo{name: filepath.Base(path)}, nil
}

type fakeSvcFileInfo struct{ name string }

func (i fakeSvcFileInfo) Name() string       { return i.name }
func (i fakeSvcFileInfo) Size() int64        { return 0 }
func (i fakeSvcFileInfo) Mode() fs.FileMode  { return 0o644 }
func (i fakeSvcFileInfo) ModTime() time.Time { return time.Time{} }
func (i fakeSvcFileInfo) IsDir() bool        { return false }
func (i fakeSvcFileInfo) Sys() any           { return nil }

type svcCall struct {
	name string
	args []string
}

type fakeSvcRunner struct {
	bins  map[string]string
	calls []svcCall
	onRun func(name string, args []string) ([]byte, []byte, error)
}

func (r *fakeSvcRunner) LookPath(file string) (string, error) {
	if p, ok := r.bins[file]; ok {
		return p, nil
	}
	return "", errors.New("not found: " + file)
}

func (r *fakeSvcRunner) Run(_ context.Context, name string, args []string, _ []byte) ([]byte, []byte, error) {
	r.calls = append(r.calls, svcCall{name: name, args: slices.Clone(args)})
	if r.onRun != nil {
		return r.onRun(name, args)
	}
	return nil, nil, nil
}

type serviceHarness struct {
	fs     *fakeSvcFS
	runner *fakeSvcRunner
	env    []string
	ctx    context.Context
	binDir string
}

func newServiceHarness(t *testing.T, goos string, cfgTOML string) *serviceHarness {
	t.Helper()
	binDir := t.TempDir()
	for _, name := range []string{"agentbus", "agentbusd", "herdr"} {
		p := filepath.Join(binDir, name)
		if err := os.WriteFile(p, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil { //nolint:gosec // G306: test stub binary
			t.Fatal(err)
		}
	}
	home := t.TempDir()
	xdgCfg := filepath.Join(home, ".config")
	if cfgTOML != "" {
		dir := filepath.Join(xdgCfg, "agentbus")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(cfgTOML), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	runtimeDir := shortRuntime(t)
	stateDir := t.TempDir()
	env := []string{
		"HOME=" + home,
		"XDG_CONFIG_HOME=" + xdgCfg,
		"XDG_RUNTIME_DIR=" + runtimeDir,
		"XDG_STATE_HOME=" + stateDir,
		"PATH=" + binDir,
	}
	fsys := &fakeSvcFS{files: map[string][]byte{}}
	runner := &fakeSvcRunner{
		bins: map[string]string{
			"launchctl": "/bin/launchctl",
			"systemctl": "/usr/bin/systemctl",
		},
	}
	sys := &pkgservice.System{
		Env: fakeSvcEnv{
			goos: goos,
			uid:  501,
			vars: map[string]string{
				"HOME":            home,
				"XDG_CONFIG_HOME": xdgCfg,
				"XDG_RUNTIME_DIR": runtimeDir,
				"XDG_STATE_HOME":  stateDir,
			},
		},
		FS:     fsys,
		Runner: runner,
	}
	ctx := withCmdHooks(context.Background(), cmdHooks{
		serviceSystem:     sys,
		serviceExecutable: func() (string, error) { return filepath.Join(binDir, "agentbus"), nil },
	})
	return &serviceHarness{fs: fsys, runner: runner, env: env, ctx: ctx, binDir: binDir}
}

func (h *serviceHarness) run(args ...string) (int, string, string) {
	var stdout, stderr bytes.Buffer
	code := run(h.ctx, args, h.env, strings.NewReader(""), &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func TestServiceLocalLifecycleLaunchd(t *testing.T) {
	t.Parallel()
	h := newServiceHarness(t, "darwin", "")
	home := envGet(h.env, "HOME")
	plistPath := filepath.Join(home, "Library", "LaunchAgents", launchdLabel+".plist")

	// 1. --dry-run renders plist without writing disk or calling launchctl.
	code, stdout, stderr := h.run("service", "install", "--dry-run")
	if code != 0 || stderr != "" {
		t.Fatalf("dry-run: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if !strings.Contains(stdout, "# "+plistPath) || !strings.Contains(stdout, "<string>"+launchdLabel+"</string>") {
		t.Fatalf("dry-run stdout = %q", stdout)
	}
	if len(h.fs.files) != 0 || len(h.runner.calls) != 0 {
		t.Fatalf("dry-run touched fs=%v or runner=%v", h.fs.files, h.runner.calls)
	}

	// 2. --no-load writes plist without invoking launchctl.
	code, stdout, stderr = h.run("service", "install", "--no-load")
	if code != 0 || stderr != "" || !strings.Contains(stdout, "wrote "+plistPath) {
		t.Fatalf("no-load: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if _, ok := h.fs.files[plistPath]; !ok {
		t.Fatalf("plist missing from fake fs: %v", h.fs.files)
	}
	if len(h.runner.calls) != 0 {
		t.Fatalf("no-load invoked launchctl: %v", h.runner.calls)
	}

	// 3. install (with load) bootstraps via launchctl.
	code, stdout, stderr = h.run("service", "install")
	if code != 0 || stderr != "" || !strings.Contains(stdout, "installed "+plistPath) {
		t.Fatalf("install: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if len(h.runner.calls) != 2 || h.runner.calls[1].args[0] != "bootstrap" {
		t.Fatalf("install runner calls = %v", h.runner.calls)
	}

	// 4. status --json parses launchctl print output.
	h.runner.calls = nil
	h.runner.onRun = func(name string, args []string) ([]byte, []byte, error) {
		if name == "launchctl" && args[0] == "print" {
			return []byte("\tstate = running\n\tpid = 4242\n\tlast exit code = 0\n"), nil, nil
		}
		return nil, nil, nil
	}
	code, stdout, stderr = h.run("service", "status", "--json")
	if code != 0 || stderr != "" {
		t.Fatalf("status --json: code=%d stderr=%q", code, stderr)
	}
	var st pkgservice.Status
	if err := json.Unmarshal([]byte(stdout), &st); err != nil {
		t.Fatalf("decode status: %v (%q)", err, stdout)
	}
	if st.Backend != "launchd" || !st.Installed || !st.Enabled || !st.Running || st.PID != 4242 {
		t.Fatalf("status = %+v", st)
	}

	// 5. start, stop, restart, uninstall delegate to launchctl targeting com.agentbus.agentbusd.
	h.runner.calls = nil
	for _, tc := range []struct {
		sub  string
		verb string
	}{
		{"start", "started"},
		{"stop", "stopped"},
		{"restart", "restarted"},
		{"uninstall", "uninstalled"},
	} {
		code, stdout, stderr = h.run("service", tc.sub)
		if code != 0 || stderr != "" || !strings.Contains(stdout, tc.verb+" "+serviceName) {
			t.Fatalf("service %s: code=%d stdout=%q stderr=%q", tc.sub, code, stdout, stderr)
		}
	}
	if _, ok := h.fs.files[plistPath]; ok {
		t.Fatalf("uninstall left plist behind: %v", h.fs.files)
	}
	wantTarget := "gui/501/" + launchdLabel
	var sawKickstart, sawBootout, sawRestart bool
	for _, c := range h.runner.calls {
		if c.name != "launchctl" {
			continue
		}
		if slices.Equal(c.args, []string{"kickstart", wantTarget}) {
			sawKickstart = true
		}
		if slices.Equal(c.args, []string{"bootout", wantTarget}) {
			sawBootout = true
		}
		if slices.Equal(c.args, []string{"kickstart", "-k", wantTarget}) {
			sawRestart = true
		}
	}
	if !sawKickstart || !sawBootout || !sawRestart {
		t.Fatalf("launchctl calls missing expected operations: %v", h.runner.calls)
	}
}

func TestServiceLocalLifecycleSystemd(t *testing.T) {
	t.Parallel()
	h := newServiceHarness(t, "linux", "")
	xdgCfg := envGet(h.env, "XDG_CONFIG_HOME")
	unitPath := filepath.Join(xdgCfg, "systemd", "user", systemdUnitName)

	// --backend systemd works both before and after subcommand.
	code, stdout, stderr := h.run("service", "--backend", "systemd", "install", "--dry-run")
	if code != 0 || stderr != "" {
		t.Fatalf("dry-run: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if !strings.Contains(stdout, "# "+unitPath) || !strings.Contains(stdout, "ExecStart=") {
		t.Fatalf("dry-run stdout = %q", stdout)
	}

	code, stdout, stderr = h.run("service", "install", "--backend", "systemd")
	if code != 0 || stderr != "" || !strings.Contains(stdout, "installed "+unitPath) {
		t.Fatalf("install: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}

	h.runner.onRun = func(name string, args []string) ([]byte, []byte, error) {
		if name == "systemctl" && slices.Contains(args, "show") {
			return []byte("LoadState=loaded\nUnitFileState=enabled\nActiveState=active\nSubState=running\nMainPID=9001\nExecMainStatus=0\n"), nil, nil
		}
		return nil, nil, nil
	}
	code, stdout, stderr = h.run("service", "status", "--backend", "systemd", "--json")
	if code != 0 || stderr != "" {
		t.Fatalf("status --json: code=%d stderr=%q", code, stderr)
	}
	var st pkgservice.Status
	if err := json.Unmarshal([]byte(stdout), &st); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	if st.Backend != "systemd" || !st.Installed || !st.Enabled || !st.Running || st.PID != 9001 {
		t.Fatalf("status = %+v", st)
	}

	for _, sub := range []string{"start", "stop", "restart", "uninstall"} {
		code, _, stderr = h.run("service", sub, "--backend", "systemd")
		if code != 0 || stderr != "" {
			t.Fatalf("service %s: code=%d stderr=%q", sub, code, stderr)
		}
	}
	if _, ok := h.fs.files[unitPath]; ok {
		t.Fatalf("uninstall left unit behind: %v", h.fs.files)
	}
}

func TestServiceHubModeLifecycleManagesHubUnits(t *testing.T) {
	t.Parallel()
	cfg := `hub = "me@hub"
hub_socket = "/run/user/1000/agentbus/hub.sock"
ssh_identity_agent = "~/.ssh/agent.sock"
hibernate_policy = "dry-run"
hibernate_below = "1GiB"
`
	h := newServiceHarness(t, "linux", cfg)
	// Also put ssh on PATH via serviceLookPath hook for buildTunnelSpec.
	sshPath := filepath.Join(h.binDir, "ssh")
	if err := os.WriteFile(sshPath, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil { //nolint:gosec // G306: test stub binary
		t.Fatal(err)
	}
	h.ctx = withCmdHooks(h.ctx, cmdHooks{
		serviceLookPath: func(env []string, name string) (string, error) {
			if name == "ssh" {
				return sshPath, nil
			}
			return lookPathIn(env, name)
		},
	})

	// Dry-run renders tunnel, outbox, and hibernate-policy without touching disk.
	code, stdout, stderr := h.run("service", "install", "--dry-run", "--backend", "systemd")
	if code != 0 || stderr != "" {
		t.Fatalf("hub dry-run: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	for _, unit := range []string{tunnelUnitName, outboxUnitName, policyUnitName} {
		if !strings.Contains(stdout, unit) {
			t.Fatalf("hub dry-run missing %s:\n%s", unit, stdout)
		}
	}
	if len(h.fs.files) != 0 {
		t.Fatalf("hub dry-run wrote files: %v", h.fs.files)
	}

	// Install writes and enables all 3 units.
	code, stdout, stderr = h.run("service", "install", "--backend", "systemd")
	if code != 0 || stderr != "" {
		t.Fatalf("hub install: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if len(h.fs.files) != 3 {
		t.Fatalf("hub install wrote %d files, want 3: %v", len(h.fs.files), h.fs.files)
	}

	// Status --json reports all 3 hub units.
	h.runner.onRun = func(name string, args []string) ([]byte, []byte, error) {
		if name == "systemctl" && slices.Contains(args, "show") {
			return []byte("LoadState=loaded\nUnitFileState=enabled\nActiveState=active\nSubState=running\nMainPID=777\n"), nil, nil
		}
		return nil, nil, nil
	}
	code, stdout, stderr = h.run("service", "status", "--json", "--backend", "systemd")
	if code != 0 || stderr != "" {
		t.Fatalf("hub status --json: code=%d stderr=%q", code, stderr)
	}
	var multi multiServiceStatus
	if err := json.Unmarshal([]byte(stdout), &multi); err != nil {
		t.Fatalf("decode multi status: %v (%q)", err, stdout)
	}
	if multi.Backend != "systemd" || !multi.Installed || !multi.Running || len(multi.Services) != 3 {
		t.Fatalf("multi status = %+v", multi)
	}

	// Start/stop/restart/uninstall operate across all hub units.
	for _, sub := range []string{"start", "stop", "restart", "uninstall"} {
		code, _, stderr = h.run("service", sub, "--backend", "systemd")
		if code != 0 || stderr != "" {
			t.Fatalf("hub service %s: code=%d stderr=%q", sub, code, stderr)
		}
	}
	if len(h.fs.files) != 0 {
		t.Fatalf("hub uninstall left files: %v", h.fs.files)
	}
}

func TestServiceJobsRunnerLifecycle(t *testing.T) {
	t.Parallel()
	h := newServiceHarness(t, "linux", "")
	xdgCfg := envGet(h.env, "XDG_CONFIG_HOME")
	runnerUnit := filepath.Join(xdgCfg, "systemd", "user", "jobs-runner.service")

	code, stdout, stderr := h.run("service", "install", "--jobs-runner", "--dry-run", "--backend", "systemd")
	if code != 0 || stderr != "" {
		t.Fatalf("jobs-runner dry-run: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if !strings.Contains(stdout, "# "+runnerUnit) || !strings.Contains(stdout, "jobs runner --name jobs-runner") {
		t.Fatalf("jobs-runner dry-run stdout = %q", stdout)
	}

	code, stdout, stderr = h.run("service", "install", "--jobs-runner", "--backend", "systemd")
	if code != 0 || stderr != "" || !strings.Contains(stdout, "installed "+runnerUnit) {
		t.Fatalf("jobs-runner install: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if _, ok := h.fs.files[runnerUnit]; !ok {
		t.Fatalf("jobs-runner unit missing: %v", h.fs.files)
	}

	code, _, stderr = h.run("service", "uninstall", "--jobs-runner", "--backend", "systemd")
	if code != 0 || stderr != "" {
		t.Fatalf("jobs-runner uninstall: code=%d stderr=%q", code, stderr)
	}
	if _, ok := h.fs.files[runnerUnit]; ok {
		t.Fatalf("jobs-runner uninstall left file: %v", h.fs.files)
	}
}

func TestInstallAliasSupportsDryRunAndNoLoad(t *testing.T) {
	t.Parallel()
	h := newServiceHarness(t, "darwin", "")
	home := envGet(h.env, "HOME")
	plistPath := filepath.Join(home, "Library", "LaunchAgents", launchdLabel+".plist")

	code, stdout, stderr := h.run("install", "--dry-run")
	if code != 0 || stderr != "" || !strings.Contains(stdout, "# "+plistPath) {
		t.Fatalf("install --dry-run: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if len(h.fs.files) != 0 || len(h.runner.calls) != 0 {
		t.Fatalf("install --dry-run touched fs=%v or runner=%v", h.fs.files, h.runner.calls)
	}

	code, stdout, stderr = h.run("install", "--no-load")
	if code != 0 || stderr != "" || !strings.Contains(stdout, "wrote "+plistPath) {
		t.Fatalf("install --no-load: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if _, ok := h.fs.files[plistPath]; !ok || len(h.runner.calls) != 0 {
		t.Fatalf("install --no-load fs=%v runner=%v", h.fs.files, h.runner.calls)
	}
}

func TestServiceBadUsageExitsTwo(t *testing.T) {
	t.Parallel()
	h := newServiceHarness(t, "darwin", "")
	for _, argv := range [][]string{
		{"service"},
		{"service", "bogus"},
		{"service", "install", "--backend", "cron"},
		{"service", "install", "--backend", ""},
		{"service", "install", "extra"},
		{"service", "status", "extra"},
		{"service", "start", "extra"},
		{"service", "stop", "extra"},
		{"service", "restart", "extra"},
		{"service", "uninstall", "extra"},
		{"service", "--backend"},
		{"service", "install", "--mode", "schedule"},
	} {
		code, _, _ := h.run(argv...)
		if code != 2 {
			t.Errorf("%v: code=%d, want 2", argv, code)
		}
	}
}

func TestAgentbusServiceConformance(t *testing.T) {
	t.Parallel()
	pkgservice.RunCLIConformance(t, pkgservice.ConformanceConfig{
		SupportsDaemon:   true,
		SupportsSchedule: false,
		Run: func(sys *pkgservice.System, args []string) (string, string, int) {
			binDir := t.TempDir()
			for _, name := range []string{"agentbus", "agentbusd", "herdr"} {
				p := filepath.Join(binDir, name)
				if err := os.WriteFile(p, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil { //nolint:gosec // G306: test stub binary
					t.Fatal(err)
				}
			}
			env := []string{
				"HOME=" + sys.Env.Getenv("HOME"),
				"XDG_CONFIG_HOME=" + t.TempDir(),
				"XDG_RUNTIME_DIR=" + shortRuntime(t),
				"XDG_STATE_HOME=" + t.TempDir(),
				"PATH=" + binDir,
			}
			ctx := withCmdHooks(context.Background(), cmdHooks{
				serviceSystem:     sys,
				serviceExecutable: func() (string, error) { return filepath.Join(binDir, "agentbus"), nil },
			})
			var out, errBuf bytes.Buffer
			code := run(ctx, append([]string{"service"}, args...), env, strings.NewReader(""), &out, &errBuf)
			return out.String(), errBuf.String(), code
		},
	})
}
