package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/chorong-sh/chorong/agentbus/internal/client"
	"github.com/chorong-sh/chorong/agentbus/internal/config"
	"github.com/chorong-sh/chorong/agentbus/internal/paths"
	pkgservice "github.com/chorong-sh/chorong/pkg/service"
)

const (
	serviceName     = "agentbus"
	launchdLabel    = "com.agentbus.agentbusd"
	systemdUnitName = "agentbus.service"
	// herdrUnitName is the herdr server's systemd user unit. herdr does
	// not install one itself; when the user has, the daemon starts
	// after it.
	herdrUnitName  = "herdr.service"
	hookScriptName = "agentbus-sendmessage.sh"
	// promptHookScriptName is the UserPromptSubmit guard against a bus
	// message merged into a user draft.
	promptHookScriptName = "agentbus-userpromptsubmit.sh"
	// agySendHookScriptName is the Antigravity PreToolUse observer script.
	agySendHookScriptName = hookScriptName
	// agyPromptHookScriptName is the Antigravity PreInvocation guard script.
	agyPromptHookScriptName = "agentbus-preinvocation.sh"

	hookAgentClaude      = "claude"
	hookAgentAntigravity = "antigravity"
	hookAgentAll         = "all"
)

func hookWrapperScript(comment, cmd string) string {
	return "#!/bin/sh\n# " + comment + "\nset -eu\nif ! command -v agentbus >/dev/null 2>&1; then\n  exit 0\nfi\n" + cmd + " || exit 0\nexit 0\n"
}

// hookScript is the PreToolUse command. It stays a thin POSIX wrapper so a
// missing agentbus exits 0 before the tool call is affected. JSON stays in Go.
var hookScript = hookWrapperScript("Observe a SendMessage or send_message call. Fail open: never block the tool.", "agentbus hook")

// promptHookScript is the UserPromptSubmit command. Without agentbus the
// prompt goes through. agentbus prompt-hook prints the block decision.
var promptHookScript = hookWrapperScript("Block a Claude Code prompt where a bus message was pasted after a user draft.", "agentbus prompt-hook")

// agyPromptHookScript is the Antigravity PreInvocation command.
var agyPromptHookScript = hookWrapperScript("Block an Antigravity prompt where a bus message was pasted after a user draft.", "agentbus prompt-hook")

// executable is os.Executable. Tests point it at a directory they can write,
// since the test binary's own directory is read-only under Bazel.
var executable = os.Executable

type installFlags struct {
	backend    string
	dryRun     bool
	noLoad     bool
	jobsRunner bool
}

func cmdInstall(ctx context.Context, args, env []string, stdout, stderr io.Writer) int {
	flags, code := parseInstallFlags("install", args, false, stderr)
	if code != 0 {
		return code
	}
	cfg, err := hubSettings(env)
	if err != nil {
		fmt.Fprintf(stderr, "agentbus install: %s\n", err)
		return 1
	}
	if cfg.Hub != "" {
		fmt.Fprintf(stderr, "agentbus install: %s\n", config.RefuseHubDaemon(cfg.Hub))
		return 1
	}
	return installLocalDaemon(ctx, "agentbus install", cfg, flags, env, stdout, stderr)
}

func installLocalDaemon(ctx context.Context, prefix string, cfg config.Config, flags installFlags, env []string, stdout, stderr io.Writer) int {
	if _, err := paths.FromEnv(env); err != nil {
		fmt.Fprintf(stderr, "%s: %s\n", prefix, err)
		return 1
	}
	if _, err := homeFrom(env); err != nil {
		fmt.Fprintf(stderr, "%s: %s\n", prefix, err)
		return 1
	}
	exe, err := serviceExecutableFn(ctx)()
	if err != nil {
		fmt.Fprintf(stderr, "%s: cannot find this executable: %s\n", prefix, err)
		return 1
	}
	bin, err := client.DaemonBinBeside(exe)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %s\n", prefix, err)
		return 1
	}
	if _, err := serviceLookPathFn(ctx)(env, "herdr"); err != nil {
		fmt.Fprintf(stderr, "%s: herdr not found on PATH; not setting AGENTBUS_HERDR\n", prefix)
	}
	noLoad := flags.noLoad || envFlag(env, "AGENTBUS_INSTALL_NO_LOAD")
	backendName := selectedBackend(flags.backend, cfg)
	backend, err := resolveServiceBackend(ctx, runtime.GOOS, backendName, noLoad || flags.dryRun, env)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %s\n", prefix, err)
		return 1
	}
	after := ""
	if backend.Name() == pkgservice.BackendSystemd {
		after = herdrUnit("linux", "", env)
	}
	spec := daemonSpec(backend.Name(), bin, herdrSupervisorEnvCtx(ctx, env), after)
	if flags.dryRun {
		if err := renderAndPrintSpecs(backend, []pkgservice.Spec{spec}, stdout); err != nil {
			fmt.Fprintf(stderr, "%s: %s\n", prefix, err)
			return 1
		}
		return 0
	}
	res, wrotePath, err := installSpec(ctx, backend, spec, noLoad)
	if err != nil {
		if wrotePath != "" {
			fmt.Fprintf(stderr, "%s: wrote %s\n%s\n", prefix, wrotePath, err)
		} else {
			fmt.Fprintf(stderr, "%s: %s\n", prefix, err)
		}
		return 1
	}
	printInstallOutcome(stdout, res)
	return 0
}

func parseInstallFlags(cmdName string, args []string, allowJobsRunner bool, stderr io.Writer) (installFlags, int) {
	fs := flag.NewFlagSet(cmdName, flag.ContinueOnError)
	fs.SetOutput(stderr)
	backend := fs.String("backend", "", "service backend: auto, launchd, or systemd")
	mode := fs.String("mode", "", "execution mode: daemon")
	dryRun := fs.Bool("dry-run", false, "print rendered service artifacts without writing files or loading")
	noLoad := fs.Bool("no-load", false, "write service unit files without loading or starting")
	var jobsRunner *bool
	if allowJobsRunner {
		jobsRunner = fs.Bool("jobs-runner", false, "manage the agentbus jobs runner unit")
	}
	if err := fs.Parse(args); err != nil {
		return installFlags{}, 2
	}
	if len(fs.Args()) != 0 {
		fmt.Fprintf(stderr, "agentbus %s: unexpected arguments\n", cmdName)
		return installFlags{}, 2
	}
	set := false
	modeSet := false
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "backend":
			set = true
		case "mode":
			modeSet = true
		}
	})
	if modeSet {
		m := strings.ToLower(strings.TrimSpace(*mode))
		if m != string(pkgservice.ModeDaemon) {
			fmt.Fprintf(stderr, "agentbus %s: --mode %q is not supported by agentbus (supported: daemon)\n", cmdName, *mode)
			return installFlags{}, 2
		}
	}
	val := strings.ToLower(strings.TrimSpace(*backend))
	if set {
		if val == "" {
			fmt.Fprintf(stderr, "agentbus %s: --backend must not be empty (want auto, launchd, or systemd)\n", cmdName)
			return installFlags{}, 2
		}
		if err := config.ValidateServiceBackend(val); err != nil {
			fmt.Fprintf(stderr, "agentbus %s: %s\n", cmdName, err)
			return installFlags{}, 2
		}
	}
	out := installFlags{
		backend: val,
		dryRun:  *dryRun,
		noLoad:  *noLoad,
	}
	if jobsRunner != nil {
		out.jobsRunner = *jobsRunner
	}
	return out, 0
}

func selectedBackend(flagBackend string, cfg config.Config) string {
	if flagBackend != "" {
		return flagBackend
	}
	return cfg.Service.Backend
}

func printInstallOutcome(stdout io.Writer, res pkgservice.InstallResult) {
	verb := "installed"
	if !res.Loaded {
		verb = "wrote"
	}
	for _, art := range res.Artifacts {
		fmt.Fprintf(stdout, "%s %s\n", verb, art.Path)
	}
}

func cmdInstallHooks(_ context.Context, args, env []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("install-hooks", flag.ContinueOnError)
	fs.SetOutput(stderr)
	agent := fs.String("agent", hookAgentClaude, "target agent: claude, antigravity, or all")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintf(stderr, "agentbus install-hooks: unexpected arguments\n")
		return 2
	}
	claude, agy, err := parseHookAgent(*agent)
	if err != nil {
		fmt.Fprintf(stderr, "agentbus install-hooks: %s\n", err)
		return 2
	}
	home, err := homeFrom(env)
	if err != nil {
		fmt.Fprintf(stderr, "agentbus install-hooks: %s\n", err)
		return 1
	}
	if claude {
		scriptPath, err := writeHookScript(home, hookScriptName, hookScript)
		if err != nil {
			fmt.Fprintf(stderr, "agentbus install-hooks: %s\n", err)
			return 1
		}
		promptPath, err := writeHookScript(home, promptHookScriptName, promptHookScript)
		if err != nil {
			fmt.Fprintf(stderr, "agentbus install-hooks: %s\n", err)
			return 1
		}
		settingsPath := filepath.Join(home, ".claude", "settings.json")
		if err := mergeUserSettings(settingsPath, scriptPath, promptPath); err != nil {
			fmt.Fprintf(stderr, "agentbus install-hooks: %s\n", err)
			return 1
		}
		fmt.Fprintf(stdout, "installed hook %s\ninstalled hook %s\n", scriptPath, promptPath)
	}
	if agy {
		scriptPath, err := writeAgyHookScript(home, agySendHookScriptName, hookScript)
		if err != nil {
			fmt.Fprintf(stderr, "agentbus install-hooks: %s\n", err)
			return 1
		}
		promptPath, err := writeAgyHookScript(home, agyPromptHookScriptName, agyPromptHookScript)
		if err != nil {
			fmt.Fprintf(stderr, "agentbus install-hooks: %s\n", err)
			return 1
		}
		if err := mergeAgyAgentbusHooks(agyHooksPath(home), scriptPath, promptPath); err != nil {
			fmt.Fprintf(stderr, "agentbus install-hooks: %s\n", err)
			return 1
		}
		fmt.Fprintf(stdout, "installed hook %s\ninstalled hook %s\n", scriptPath, promptPath)
	}
	return 0
}

func parseHookAgent(raw string) (claude, antigravity bool, err error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case hookAgentClaude:
		return true, false, nil
	case hookAgentAntigravity, "agy":
		return false, true, nil
	case hookAgentAll:
		return true, true, nil
	default:
		return false, false, fmt.Errorf("--agent %q is not supported (want claude, antigravity, or all)", raw)
	}
}

func isAgyHookDoc(doc map[string]any) bool {
	if event, _ := doc["hookEventName"].(string); event != "" {
		return true
	}
	if _, ok := doc["toolCall"].(map[string]any); ok {
		return true
	}
	_, hasLastUserInput := doc["lastUserInput"].(string)
	_, hasPrompt := doc["prompt"].(string)
	return hasLastUserInput && !hasPrompt
}

func writeAgyEmpty(stdout io.Writer) {
	fmt.Fprintln(stdout, "{}")
}

type sliceServiceEnv struct {
	env  []string
	goos string
}

func (e sliceServiceEnv) Getenv(key string) string { return envGet(e.env, key) }
func (e sliceServiceEnv) Getuid() int              { return os.Getuid() }
func (e sliceServiceEnv) GOOS() string {
	if e.goos != "" {
		return e.goos
	}
	return runtime.GOOS
}

func envWithHome(home string, env []string) []string {
	if home == "" || envGet(env, "HOME") != "" {
		return env
	}
	out := make([]string, len(env)+1)
	copy(out, env)
	out[len(env)] = "HOME=" + home
	return out
}

func serviceSystem(goos string, env []string) *pkgservice.System {
	return &pkgservice.System{Env: sliceServiceEnv{env: env, goos: goos}}
}

func resolveServiceBackend(ctx context.Context, goos, backend string, noLoad bool, env []string) (pkgservice.Backend, error) {
	sys := hooksFrom(ctx).serviceSystem
	selected := strings.ToLower(strings.TrimSpace(backend))
	if sys == nil && (selected == "" || selected == pkgservice.BackendAuto) && noLoad {
		switch goos {
		case "darwin":
			selected = pkgservice.BackendLaunchd
		case "linux":
			selected = pkgservice.BackendSystemd
		}
	}
	if sys == nil {
		sys = serviceSystem(goos, env)
	}
	b, err := pkgservice.Resolve(ctx, pkgservice.ResolveOptions{
		Backend: selected,
		Mode:    pkgservice.ModeDaemon,
		System:  sys,
	})
	if err != nil {
		return nil, err //nolint:wrapcheck // pkg/service error already carries context
	}
	return b, nil
}

func installSpec(ctx context.Context, backend pkgservice.Backend, spec pkgservice.Spec, noLoad bool) (pkgservice.InstallResult, string, error) {
	artifacts, renderErr := backend.Render(spec)
	res, err := backend.Install(ctx, spec, pkgservice.InstallOptions{NoLoad: noLoad})
	if err != nil {
		if !noLoad && hooksFrom(ctx).serviceSystem == nil && renderErr == nil && len(artifacts) > 0 {
			if _, statErr := os.Stat(artifacts[0].Path); statErr == nil {
				return pkgservice.InstallResult{}, artifacts[0].Path, err //nolint:wrapcheck // pkg/service error already carries context
			}
		}
		return pkgservice.InstallResult{}, "", err //nolint:wrapcheck // pkg/service error already carries context
	}
	return res, "", nil
}

func renderSpecBody(goos string, env []string, spec pkgservice.Spec) (string, error) {
	backend, err := resolveServiceBackend(context.Background(), goos, "", true, envWithHome("/tmp", env))
	if err != nil {
		return "", err
	}
	artifacts, err := backend.Render(spec)
	if err != nil {
		return "", err //nolint:wrapcheck // pkg/service error already carries context
	}
	return artifacts[0].Content, nil
}

func serviceUnitPath(goos, home string, env []string, spec pkgservice.Spec) (string, error) {
	backend, err := resolveServiceBackend(context.Background(), goos, "", true, envWithHome(home, env))
	if err != nil {
		return "", err
	}
	artifacts, err := backend.Render(spec)
	if err != nil {
		return "", err //nolint:wrapcheck // pkg/service error already carries context
	}
	return artifacts[0].Path, nil
}

// herdrSupervisorEnv is the daemon environment, plus AGENTBUS_HERDR and
// a PATH that starts with herdr's directory when herdr is on PATH.
func herdrSupervisorEnv(env []string) [][2]string {
	return herdrSupervisorEnvCtx(context.Background(), env)
}

func herdrSupervisorEnvCtx(ctx context.Context, env []string) [][2]string {
	vars := supervisorEnv(env)
	bin, err := serviceLookPathFn(ctx)(env, "herdr")
	if err != nil {
		return vars
	}
	dir := filepath.Dir(bin)
	return pkgservice.WithPATH(
		append(vars, [2]string{"AGENTBUS_HERDR", bin}),
		dir+":/usr/bin:/bin:/usr/sbin:/sbin",
	)
}

// lookPathIn resolves name in the PATH of env. It does not use the
// process environment, so install and doctor see the caller's PATH.
func lookPathIn(env []string, name string) (string, error) {
	for _, dir := range filepath.SplitList(envGet(env, "PATH")) {
		if dir == "" {
			continue
		}
		candidate := filepath.Join(dir, name)
		info, err := os.Stat(candidate)
		if err != nil || !info.Mode().IsRegular() || info.Mode()&0o111 == 0 {
			continue
		}
		return candidate, nil
	}
	return "", exec.ErrNotFound
}

func supervisorPath(goos, home string, env []string) (string, error) {
	return serviceUnitPath(goos, home, env, daemonSpec(pkgservice.BackendAuto, "/bin/agentbusd", nil, ""))
}

// herdrUnit is herdrUnitName when it is installed beside the agentbus
// unit, and "" otherwise or on a system without systemd.
func herdrUnit(goos, home string, env []string) string {
	if goos != "linux" {
		return ""
	}
	path, err := serviceUnitPath(goos, home, env, daemonSpec(pkgservice.BackendSystemd, "/bin/agentbusd", nil, ""))
	if err != nil {
		return ""
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(path), herdrUnitName)); err != nil {
		return ""
	}
	return herdrUnitName
}

func daemonSpec(backendName, bin string, envVars [][2]string, after string) pkgservice.Spec {
	restart := pkgservice.RestartOnFailure
	if backendName == pkgservice.BackendLaunchd {
		restart = pkgservice.RestartAlways
	}
	var afterUnits []string
	if after != "" {
		afterUnits = []string{after}
	}
	return pkgservice.Spec{
		Name:        serviceName,
		Label:       launchdLabel,
		Description: "agentbus daemon",
		Mode:        pkgservice.ModeDaemon,
		Args:        []string{bin},
		Env:         envVars,
		Restart:     restart,
		After:       afterUnits,
	}
}

// supervisorBody is the daemon's launchd job or systemd unit. A
// non-empty after is a systemd unit the daemon starts after and wants.
// The daemon retries herdr either way; the ordering only spares the
// retries at boot.
func supervisorBody(goos, bin string, envVars [][2]string, after string) (string, error) {
	backendName := ""
	if goos == "darwin" {
		backendName = pkgservice.BackendLaunchd
	}
	return renderSpecBody(goos, nil, daemonSpec(backendName, bin, envVars, after))
}

func supervisorEnv(env []string) [][2]string {
	out := pkgservice.CaptureEnv(env, "HOME", "XDG_RUNTIME_DIR", "XDG_STATE_HOME", "XDG_CONFIG_HOME")
	// A darwin unit with no XDG_RUNTIME_DIR exports the same default the CLI uses.
	if envGet(env, "XDG_RUNTIME_DIR") == "" && runtime.GOOS == "darwin" {
		if dirs, err := paths.FromEnv(env); err == nil {
			out = append(out, [2]string{"XDG_RUNTIME_DIR", filepath.Dir(filepath.Dir(dirs.SocketPath))})
		}
	}
	return out
}

func writeHookScript(home, name, body string) (string, error) {
	return writeHookScriptTo(filepath.Join(home, ".claude", "hooks"), name, body)
}

func writeAgyHookScript(home, name, body string) (string, error) {
	return writeHookScriptTo(filepath.Join(home, ".gemini", "config", "hooks"), name, body)
}

func writeHookScriptTo(dir, name, body string) (string, error) {
	path := filepath.Join(dir, name)
	if err := writeAtomic(path, []byte(body), 0o755); err != nil {
		return "", err
	}
	return path, nil
}

func agyHooksPath(home string) string {
	return filepath.Join(home, ".gemini", "config", "hooks.json")
}

func mergeAgyAgentbusHooks(path, sendCommand, promptCommand string) error {
	doc, err := readSettings(path)
	if err != nil {
		return err
	}
	spec, err := ensureObject(doc, "agentbus")
	if err != nil {
		return err
	}
	if err := upsertPreToolUseHook(spec, "send_message", sendCommand, agySendHookScriptName); err != nil {
		return err
	}
	if err := upsertFlatHookHandler(spec, "PreInvocation", promptCommand, agyPromptHookScriptName); err != nil {
		return err
	}
	data, err := encodeSettings(doc)
	if err != nil {
		return err
	}
	return writeAtomic(path, data, 0o600)
}

func mergeUserSettings(path, sendCommand, promptCommand string) error {
	doc, err := readSettings(path)
	if err != nil {
		return err
	}
	if err := addSendMessageHook(doc, sendCommand); err != nil {
		return err
	}
	if err := addPromptHook(doc, promptCommand); err != nil {
		return err
	}
	data, err := encodeSettings(doc)
	if err != nil {
		return err
	}
	return writeAtomic(path, data, 0o600)
}

func encodeSettings(doc map[string]any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(doc); err != nil {
		return nil, fmt.Errorf("encode settings: %w", err)
	}
	return b.Bytes(), nil
}

func readSettings(path string) (map[string]any, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]any{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read settings: %w", err)
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return map[string]any{}, nil
	}
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("decode settings: %w", err)
	}
	if doc == nil {
		doc = map[string]any{}
	}
	return doc, nil
}

func addSendMessageHook(doc map[string]any, command string) error {
	hooks, err := ensureObject(doc, "hooks")
	if err != nil {
		return err
	}
	return upsertPreToolUseHook(hooks, "SendMessage", command, hookScriptName)
}

func upsertPreToolUseHook(container map[string]any, matcher, command, script string) error {
	pre, err := ensureList(container, "PreToolUse")
	if err != nil {
		return err
	}
	for i, item := range pre {
		entry, ok := item.(map[string]any)
		if !ok {
			continue
		}
		curMatcher, _ := entry["matcher"].(string)
		if updateCommand(entry, command, script) || curMatcher == matcher {
			upsertCommand(entry, command, script)
			entry["matcher"] = matcher
			pre[i] = entry
			container["PreToolUse"] = pre
			return nil
		}
	}
	container["PreToolUse"] = append(pre, map[string]any{
		"matcher": matcher,
		"hooks": []any{
			map[string]any{"type": "command", "command": command},
		},
	})
	return nil
}

// upsertFlatHookHandler adds or updates a command handler in a flat hook
// event array (such as Antigravity PreInvocation).
func upsertFlatHookHandler(container map[string]any, eventKey, command, script string) error {
	entries, err := ensureList(container, eventKey)
	if err != nil {
		return err
	}
	for _, item := range entries {
		handler, ok := item.(map[string]any)
		if !ok {
			continue
		}
		current, _ := handler["command"].(string)
		if current == command || strings.HasSuffix(current, "/"+script) {
			handler["type"] = "command"
			handler["command"] = command
			return nil
		}
	}
	container[eventKey] = append(entries, map[string]any{
		"type":    "command",
		"command": command,
	})
	return nil
}

// addPromptHook adds the UserPromptSubmit guard once. UserPromptSubmit
// has no matcher, so an entry that already runs the script is updated
// and other entries are left alone.
func addPromptHook(doc map[string]any, command string) error {
	hooks, err := ensureObject(doc, "hooks")
	if err != nil {
		return err
	}
	entries, err := ensureList(hooks, "UserPromptSubmit")
	if err != nil {
		return err
	}
	for _, item := range entries {
		entry, ok := item.(map[string]any)
		if ok && updateCommand(entry, command, promptHookScriptName) {
			return nil
		}
	}
	hooks["UserPromptSubmit"] = append(entries, map[string]any{
		"hooks": []any{
			map[string]any{"type": "command", "command": command},
		},
	})
	return nil
}

func upsertCommand(entry map[string]any, command, script string) {
	if updateCommand(entry, command, script) {
		return
	}
	hooks, _ := entry["hooks"].([]any)
	entry["hooks"] = append(hooks, map[string]any{
		"type":    "command",
		"command": command,
	})
}

// updateCommand points a hook that runs script at command.
func updateCommand(entry map[string]any, command, script string) bool {
	hooks, _ := entry["hooks"].([]any)
	for _, item := range hooks {
		hook, ok := item.(map[string]any)
		if !ok {
			continue
		}
		current, _ := hook["command"].(string)
		if current == command || strings.HasSuffix(current, "/"+script) {
			hook["type"] = "command"
			hook["command"] = command
			return true
		}
	}
	return false
}

func ensureObject(parent map[string]any, key string) (map[string]any, error) {
	raw, ok := parent[key]
	if !ok || raw == nil {
		child := map[string]any{}
		parent[key] = child
		return child, nil
	}
	child, ok := raw.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("settings %s is not an object", key)
	}
	return child, nil
}

func ensureList(parent map[string]any, key string) ([]any, error) {
	raw, ok := parent[key]
	if !ok || raw == nil {
		list := []any{}
		parent[key] = list
		return list, nil
	}
	list, ok := raw.([]any)
	if !ok {
		return nil, fmt.Errorf("settings %s is not a list", key)
	}
	return list, nil
}

func writeAtomic(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create %s: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, ".agentbus-tmp-*")
	if err != nil {
		return fmt.Errorf("create temp file: %w", err)
	}
	tmpName := tmp.Name()
	done := false
	defer func() {
		if !done {
			_ = tmp.Close()
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	if err := tmp.Chmod(mode); err != nil {
		return fmt.Errorf("chmod %s: %w", path, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close %s: %w", path, err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("replace %s: %w", path, err)
	}
	done = true
	return nil
}

func homeFrom(env []string) (string, error) {
	if home := envGet(env, "HOME"); home != "" {
		return home, nil
	}
	return "", errors.New("HOME is not set")
}

func envGet(env []string, key string) string {
	for _, entry := range env {
		k, val, ok := strings.Cut(entry, "=")
		if ok && k == key {
			return val
		}
	}
	return ""
}

func envFlag(env []string, key string) bool {
	return envGet(env, key) == "1"
}
