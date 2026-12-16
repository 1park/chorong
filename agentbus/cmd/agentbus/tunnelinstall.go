package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/chorong-sh/chorong/agentbus/internal/config"
	"github.com/chorong-sh/chorong/agentbus/internal/hibernate"
	"github.com/chorong-sh/chorong/agentbus/internal/paths"
	"github.com/chorong-sh/chorong/pkg/hubcall"
	pkgservice "github.com/chorong-sh/chorong/pkg/service"
)

const (
	tunnelServiceName  = "agentbus-tunnel"
	tunnelLaunchdLabel = "com.agentbus.tunnel"
	tunnelUnitName     = "agentbus-tunnel.service"
	// tunnelLogName is the launchd tunnel job's stderr, in the state directory.
	tunnelLogName      = "tunnel.log"
	outboxServiceName  = "agentbus-outbox"
	outboxLaunchdLabel = "com.agentbus.outbox"
	outboxUnitName     = "agentbus-outbox.service"
	// outboxLogName is the launchd outbox job's stderr, in the state directory.
	outboxLogName = "outbox.log"
	// serviceLogMaxBytes rotates launchd stderr logs before a flapping job fills disk.
	serviceLogMaxBytes int64 = 1 << 20
)

// tunnelSpec is an ssh forward from this machine's tunnel socket to the
// hub daemon's hub socket.
type tunnelSpec struct {
	ssh    string
	target string
	local  string
	remote string
	// identityAgent is ssh -o IdentityAgent. Empty omits the option.
	identityAgent string
}

// sshArgs is the forward. StreamLocalBindUnlink replaces a stale local
// socket. ExitOnForwardFailure and ServerAliveInterval make a failed
// forward or a dead connection exit, so the supervisor restarts it.
// identityAgent, when set, is an expanded path.
func (s tunnelSpec) sshArgs() []string {
	args := []string{
		s.ssh, "-N",
		"-o", "BatchMode=yes",
		"-o", "ExitOnForwardFailure=yes",
		"-o", "StreamLocalBindUnlink=yes",
		"-o", "ServerAliveInterval=30",
	}
	if s.identityAgent != "" {
		args = append(args, "-o", "IdentityAgent="+s.identityAgent)
	}
	args = append(args, "-L", s.local+":"+s.remote, "--", s.target)
	return args
}

// cmdInstallTunnel writes and loads the supervised ssh forward that
// carries hub-mode commands to the hub daemon. The daemon itself runs
// on the hub.
func cmdInstallTunnel(ctx context.Context, cfg config.Config, args, env []string, stdout, stderr io.Writer) int {
	flags, code := parseInstallFlags("install", args, false, stderr)
	if code != 0 {
		return code
	}
	return installTunnelSpecs(ctx, "agentbus install", cfg, flags, env, stdout, stderr)
}

func installTunnelSpecs(ctx context.Context, prefix string, cfg config.Config, flags installFlags, env []string, stdout, stderr io.Writer) int {
	var err error
	if flags.dryRun {
		cfg, err = applyStableAgentMode(prefix, cfg, env, true, stderr)
	} else {
		cfg, err = applyStableAgentMode(prefix, cfg, env, false, stderr)
	}
	if err != nil {
		fmt.Fprintf(stderr, "%s: %s\n", prefix, err)
		return 1
	}
	if cfg.HubSocket == "" {
		var socket string
		if flags.dryRun {
			socket, err = queryHubSocket(ctx, cfg, env)
			if err != nil {
				err = hubSocketMissing(cfg, env)
			}
		} else {
			socket, err = discoverHubSocket(ctx, cfg, env, stdout)
		}
		if err != nil {
			fmt.Fprintf(stderr, "%s: %s\n", prefix, err)
			return 1
		}
		cfg.HubSocket = socket
	}
	noLoad := flags.noLoad || envFlag(env, "AGENTBUS_INSTALL_NO_LOAD")
	backend, err := resolveServiceBackend(ctx, runtime.GOOS, selectedBackend(flags.backend, cfg), noLoad || flags.dryRun, env)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %s\n", prefix, err)
		return 1
	}
	tSpec, err := buildTunnelSpec(ctx, backend.Name(), cfg, env, flags.dryRun)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %s\n", prefix, err)
		return 1
	}
	oSpec, err := buildOutboxSpec(ctx, backend.Name(), env, flags.dryRun)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %s\n", prefix, err)
		return 1
	}
	specs := []pkgservice.Spec{tSpec, oSpec}
	if cfg.Policy().Mode != hibernate.PolicyOff {
		pSpec, err := buildPolicySpec(ctx, backend.Name(), env, flags.dryRun)
		if err != nil {
			fmt.Fprintf(stderr, "%s: %s\n", prefix, err)
			return 1
		}
		specs = append(specs, pSpec)
	}
	if flags.dryRun {
		if err := renderAndPrintSpecs(backend, specs, stdout); err != nil {
			fmt.Fprintf(stderr, "%s: %s\n", prefix, err)
			return 1
		}
		return 0
	}
	var results []pkgservice.InstallResult
	for _, spec := range specs {
		res, wrotePath, err := installSpec(ctx, backend, spec, noLoad)
		if err != nil {
			if wrotePath != "" {
				fmt.Fprintf(stderr, "%s: wrote %s\n%s\n", prefix, wrotePath, err)
			} else {
				fmt.Fprintf(stderr, "%s: %s\n", prefix, err)
			}
			return 1
		}
		results = append(results, res)
	}
	for _, res := range results {
		printInstallOutcome(stdout, res)
	}
	return 0
}

const (
	policyServiceName  = "agentbus-hibernate-policy"
	policyLaunchdLabel = "com.agentbus.hibernate-policy"
	policyUnitName     = "agentbus-hibernate-policy.service"
	// policyLogName is the launchd job's stderr, in the state directory.
	policyLogName = "hibernate-policy.log"
)

func buildPolicySpec(ctx context.Context, backendName string, env []string, dryRun bool) (pkgservice.Spec, error) {
	if _, err := homeFrom(env); err != nil {
		return pkgservice.Spec{}, err
	}
	exe, err := serviceExecutableFn(ctx)()
	if err != nil {
		return pkgservice.Spec{}, fmt.Errorf("cannot find this executable: %w", err)
	}
	state, err := paths.StateDir(env)
	if err != nil {
		return pkgservice.Spec{}, fmt.Errorf("locate the policy log: %w", err)
	}
	if !dryRun {
		if err := os.MkdirAll(state, 0o700); err != nil {
			return pkgservice.Spec{}, fmt.Errorf("create the state dir: %w", err)
		}
	}
	vars := supervisorEnv(env)
	if p := envGet(env, "PATH"); p != "" {
		vars = pkgservice.WithPATH(vars, p)
	}
	return policyUnitSpec(backendName, exe, filepath.Join(state, policyLogName), vars), nil
}

func policyPath(goos, home string, env []string) (string, error) {
	return serviceUnitPath(goos, home, env, policyUnitSpec(pkgservice.BackendAuto, "/bin/agentbus", "", nil))
}

func policyUnitSpec(backendName, exe, logPath string, envVars [][2]string) pkgservice.Spec {
	var stderrPath string
	if backendName == pkgservice.BackendLaunchd {
		stderrPath = logPath
	}
	return pkgservice.Spec{
		Name:        policyServiceName,
		Label:       policyLaunchdLabel,
		Description: "agentbus hibernation policy for this hub-mode client",
		Mode:        pkgservice.ModeDaemon,
		Args:        []string{exe, "hibernate", "--policy"},
		Env:         envVars,
		StderrPath:  stderrPath,
		Restart:     pkgservice.RestartOnFailure,
		RestartSec:  30 * time.Second,
	}
}

// policyBody is the unit that runs `agentbus hibernate --policy` and
// restarts it when it fails. It exits 0 when hibernate_policy is off,
// and stays stopped then.
func policyBody(goos, exe, logPath string, envVars [][2]string) (string, error) {
	backendName := ""
	if goos == "darwin" {
		backendName = pkgservice.BackendLaunchd
	}
	return renderSpecBody(goos, nil, policyUnitSpec(backendName, exe, logPath, envVars))
}

// pathReport is the JSON of `agentbus paths --json`.
type pathReport struct {
	Socket       string `json:"socket"`
	HubSocket    string `json:"hub_socket"`    //nolint:tagliatelle // paths JSON shape
	TunnelSocket string `json:"tunnel_socket"` //nolint:tagliatelle // paths JSON shape
	StateDir     string `json:"state_dir"`     //nolint:tagliatelle // paths JSON shape
}

func cmdPaths(_ context.Context, args, env []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("paths", flag.ContinueOnError)
	fs.SetOutput(stderr)
	asJSON := fs.Bool("json", false, "print socket, hub_socket, tunnel_socket, and state_dir")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if !*asJSON || len(fs.Args()) != 0 {
		fmt.Fprintln(stderr, "usage: agentbus paths --json")
		return 2
	}
	dirs, err := paths.FromEnv(env)
	if err != nil {
		fmt.Fprintf(stderr, "agentbus paths: %s\n", err)
		return 1
	}
	body, err := json.Marshal(pathReport{
		Socket:       dirs.SocketPath,
		HubSocket:    dirs.HubSocketPath,
		TunnelSocket: dirs.TunnelSocketPath,
		StateDir:     dirs.StateDir,
	})
	if err != nil {
		fmt.Fprintf(stderr, "agentbus paths: %s\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "%s\n", body)
	return 0
}

// discoverHubSocket asks the hub for its hub.sock, writes that path into
// this machine's config, and prints the line it wrote.
func discoverHubSocket(ctx context.Context, cfg config.Config, env []string, stdout io.Writer) (string, error) {
	socket, err := queryHubSocket(ctx, cfg, env)
	if err != nil {
		return "", hubSocketMissing(cfg, env)
	}
	if err := rememberHubSocket(env, cfg.Hub, socket); err != nil {
		return "", err
	}
	fmt.Fprint(stdout, hubSocketLine(cfg.Hub, socket))
	return socket, nil
}

func hubSocketLine(hub, path string) string {
	return fmt.Sprintf("hub_socket = %q  # discovered from %s\n", path, hub)
}

// queryHubSocket runs `agentbus paths --json` on the hub and returns its
// hub_socket. The hub's value is an absolute path with no colon.
func queryHubSocket(ctx context.Context, cfg config.Config, env []string) (string, error) {
	var buf bytes.Buffer
	hub := agentHub(cfg, env)
	code, err := hub.Run(ctx, hubcall.Call{Args: []string{"paths", "--json"}, Stdout: &buf, Stderr: io.Discard})
	if err != nil {
		return "", fmt.Errorf("ask %s for hub_socket: %w", cfg.Hub, err)
	}
	if code != 0 {
		return "", fmt.Errorf("ask %s for hub_socket: agentbus paths --json exited %d", cfg.Hub, code)
	}
	var got pathReport
	if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
		return "", fmt.Errorf("ask %s for hub_socket: %w", cfg.Hub, err)
	}
	if !strings.HasPrefix(got.HubSocket, "/") || strings.Contains(got.HubSocket, ":") {
		return "", fmt.Errorf("ask %s for hub_socket: %q", cfg.Hub, got.HubSocket)
	}
	return got.HubSocket, nil
}

func rememberHubSocket(env []string, hub, path string) error {
	cfgPath, err := config.Path(env)
	if err != nil {
		return fmt.Errorf("locate config: %w", err)
	}
	f, err := os.OpenFile(cfgPath, os.O_RDWR|os.O_APPEND, 0o600) //nolint:gosec // the config path comes from XDG or HOME
	if err != nil {
		return fmt.Errorf("open config: %w", err)
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return fmt.Errorf("stat config: %w", err)
	}
	if info.Size() > 0 {
		if _, err := f.Seek(info.Size()-1, io.SeekStart); err != nil {
			return fmt.Errorf("read config: %w", err)
		}
		last := make([]byte, 1)
		if _, err := f.Read(last); err != nil {
			return fmt.Errorf("read config: %w", err)
		}
		if last[0] != '\n' {
			if _, err := f.Write([]byte("\n")); err != nil {
				return fmt.Errorf("write hub_socket: %w", err)
			}
		}
	}
	if _, err := f.Write([]byte(hubSocketLine(hub, path))); err != nil {
		return fmt.Errorf("write hub_socket: %w", err)
	}
	return nil
}

func hubSocketMissing(cfg config.Config, env []string) error {
	cfgPath, _ := config.Path(env)
	return fmt.Errorf("the daemon runs on the hub %s; to forward to it, set hub_socket = \"<path>\" in %s to the hub's $XDG_RUNTIME_DIR/agentbus/hub.sock\nOn the hub, run `agentbus paths --json`, or `echo $XDG_RUNTIME_DIR/agentbus/hub.sock`", cfg.Hub, cfgPath)
}

func buildTunnelSpec(ctx context.Context, backendName string, cfg config.Config, env []string, dryRun bool) (pkgservice.Spec, error) {
	if cfg.HubSocket == "" {
		return pkgservice.Spec{}, hubSocketMissing(cfg, env)
	}
	dirs, err := paths.FromEnv(env)
	if err != nil {
		return pkgservice.Spec{}, fmt.Errorf("locate the tunnel socket: %w", err)
	}
	if strings.Contains(dirs.TunnelSocketPath, ":") {
		return pkgservice.Spec{}, fmt.Errorf("tunnel socket %s must not contain : for ssh -L", dirs.TunnelSocketPath)
	}
	if _, err := homeFrom(env); err != nil {
		return pkgservice.Spec{}, err
	}
	var ssh string
	if fn := hooksFrom(ctx).serviceLookPath; fn != nil {
		ssh, err = fn(env, "ssh")
	} else {
		ssh, err = exec.LookPath("ssh")
	}
	if err != nil {
		return pkgservice.Spec{}, fmt.Errorf("find ssh: %w", err)
	}
	if ssh, err = filepath.Abs(ssh); err != nil {
		return pkgservice.Spec{}, fmt.Errorf("find ssh: %w", err)
	}
	spec := tunnelSpec{
		ssh: ssh, target: cfg.Hub, local: dirs.TunnelSocketPath, remote: cfg.HubSocket,
		identityAgent: cfg.SSHIdentityAgent,
	}
	vars := supervisorEnv(env)
	if spec.identityAgent != "" {
		vars = append(vars, [2]string{"SSH_AUTH_SOCK", spec.identityAgent})
	}
	// ssh -L does not create the socket's directory, and launchd does not
	// create the state directory for StandardErrorPath.
	if !dryRun {
		if err := os.MkdirAll(filepath.Dir(spec.local), 0o700); err != nil {
			return pkgservice.Spec{}, fmt.Errorf("create tunnel socket dir: %w", err)
		}
		if err := os.MkdirAll(dirs.StateDir, 0o700); err != nil {
			return pkgservice.Spec{}, fmt.Errorf("create the state dir: %w", err)
		}
	}
	return tunnelUnitSpec(backendName, spec, filepath.Join(dirs.StateDir, tunnelLogName), vars), nil
}

func tunnelPath(goos, home string, env []string) (string, error) {
	return serviceUnitPath(goos, home, env, tunnelUnitSpec(pkgservice.BackendAuto, tunnelSpec{
		ssh: "/usr/bin/ssh", target: "hub", local: "/tmp/tunnel.sock", remote: "/tmp/hub.sock",
	}, "", nil))
}

func outboxPath(goos, home string, env []string) (string, error) {
	return serviceUnitPath(goos, home, env, outboxUnitSpec(pkgservice.BackendAuto, "/bin/agentbus", "", nil))
}

// applyStableAgent points a hub client with no ssh_identity_agent at
// ~/.ssh/agent.sock when that path is a socket or a symlink. Otherwise
// it prints one hint and leaves the config alone.
func applyStableAgentMode(prefix string, cfg config.Config, env []string, dryRun bool, stderr io.Writer) (config.Config, error) {
	if cfg.Hub == "" || cfg.SSHIdentityAgent != "" {
		return cfg, nil
	}
	home, err := homeFrom(env)
	if err != nil {
		return cfg, err
	}
	sock := filepath.Join(home, ".ssh", "agent.sock")
	if !agentPathUsable(sock) {
		fmt.Fprintf(stderr, "%s: no ssh agent socket at %s; run setup-hub-client, or ln -sf \"$SSH_AUTH_SOCK\" ~/.ssh/agent.sock and set ssh_identity_agent = \"~/.ssh/agent.sock\"\n", prefix, sock)
		return cfg, nil
	}
	if !dryRun {
		if err := writeIdentityAgent(env); err != nil {
			return cfg, err
		}
	}
	cfg.SSHIdentityAgent = sock
	return cfg, nil
}

// agentPathUsable reports a socket or any symlink, including one whose
// target is not there yet.
func agentPathUsable(path string) bool {
	info, err := os.Lstat(path)
	if err != nil {
		return false
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return true
	}
	return info.Mode()&os.ModeSocket != 0
}

// writeIdentityAgent appends the stable-agent key when the config does
// not already name one. Load expands the tilde.
func writeIdentityAgent(env []string) error {
	path, err := config.Path(env)
	if err != nil {
		return fmt.Errorf("locate config: %w", err)
	}
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("read config: %w", err)
	}
	const line = "ssh_identity_agent = \"~/.ssh/agent.sock\"\n"
	if bytes.Contains(data, []byte("ssh_identity_agent")) {
		return nil
	}
	if len(data) > 0 && data[len(data)-1] != '\n' {
		data = append(data, '\n')
	}
	data = append(data, []byte(line)...)
	if err := writeAtomic(path, data, 0o600); err != nil {
		return fmt.Errorf("write ssh_identity_agent: %w", err)
	}
	return nil
}

func buildOutboxSpec(ctx context.Context, backendName string, env []string, dryRun bool) (pkgservice.Spec, error) {
	if _, err := homeFrom(env); err != nil {
		return pkgservice.Spec{}, err
	}
	exe, err := serviceExecutableFn(ctx)()
	if err != nil {
		return pkgservice.Spec{}, fmt.Errorf("cannot find this executable: %w", err)
	}
	state, err := paths.StateDir(env)
	if err != nil {
		return pkgservice.Spec{}, fmt.Errorf("locate the outbox log: %w", err)
	}
	if !dryRun {
		if err := os.MkdirAll(state, 0o700); err != nil {
			return pkgservice.Spec{}, fmt.Errorf("create the state dir: %w", err)
		}
	}
	return outboxUnitSpec(backendName, exe, filepath.Join(state, outboxLogName), supervisorEnv(env)), nil
}

func outboxUnitSpec(backendName, exe, logPath string, envVars [][2]string) pkgservice.Spec {
	var stderrPath string
	var maxLogBytes int64
	if backendName == pkgservice.BackendLaunchd {
		stderrPath = logPath
		maxLogBytes = serviceLogMaxBytes
	}
	return pkgservice.Spec{
		Name:        outboxServiceName,
		Label:       outboxLaunchdLabel,
		Description: "agentbus outbox flush for this hub-mode client",
		Mode:        pkgservice.ModeDaemon,
		Args:        []string{exe, "outbox", "flush", "--watch"},
		Env:         envVars,
		StderrPath:  stderrPath,
		MaxLogBytes: maxLogBytes,
		Restart:     pkgservice.RestartAlways,
		RestartSec:  5 * time.Second,
	}
}

func outboxBody(goos, exe, logPath string, envVars [][2]string) (string, error) {
	backendName := ""
	if goos == "darwin" {
		backendName = pkgservice.BackendLaunchd
	}
	return renderSpecBody(goos, nil, outboxUnitSpec(backendName, exe, logPath, envVars))
}

func tunnelUnitSpec(backendName string, spec tunnelSpec, logPath string, envVars [][2]string) pkgservice.Spec {
	var stderrPath string
	var maxLogBytes int64
	if backendName == pkgservice.BackendLaunchd {
		stderrPath = logPath
		maxLogBytes = serviceLogMaxBytes
	}
	return pkgservice.Spec{
		Name:        tunnelServiceName,
		Label:       tunnelLaunchdLabel,
		Description: "agentbus tunnel to the hub daemon",
		Mode:        pkgservice.ModeDaemon,
		PreStart:    []string{"/bin/mkdir", "-p", filepath.Dir(spec.local)},
		Args:        spec.sshArgs(),
		Env:         envVars,
		StderrPath:  stderrPath,
		MaxLogBytes: maxLogBytes,
		Restart:     pkgservice.RestartAlways,
		RestartSec:  5 * time.Second,
	}
}

// tunnelBody is the unit that runs the forward and restarts it when it
// exits. Each start first creates the socket's directory, which a
// reboot may clear.
func tunnelBody(goos string, spec tunnelSpec, logPath string, envVars [][2]string) (string, error) {
	backendName := ""
	if goos == "darwin" {
		backendName = pkgservice.BackendLaunchd
	}
	return renderSpecBody(goos, nil, tunnelUnitSpec(backendName, spec, logPath, envVars))
}
