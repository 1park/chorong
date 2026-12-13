package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/chorong-sh/chorong/agentbus/internal/daemon"
	"github.com/chorong-sh/chorong/agentbus/internal/eventlog"
	"github.com/chorong-sh/chorong/agentbus/internal/paths"
	"golang.org/x/sys/unix"
)

func TestMain(m *testing.M) {
	if os.Getenv("AGENTBUS_TEST_HOOK") == "1" {
		os.Exit(runProcess())
	}
	if os.Getenv("AGENTBUS_TEST_LOCK") == "1" {
		os.Exit(holdDaemonLockForTest())
	}
	// Isolate HOME and XDG dirs so no CLI test can accidentally touch the
	// developer's live agentbusd socket, config, or LaunchAgent/systemd units.
	// Child test helpers (AGENTBUS_TEST_SERVICE_CHILD=1) receive their parent
	// test's isolated env and must keep it intact.
	var root string
	if os.Getenv("AGENTBUS_TEST_SERVICE_CHILD") != "1" {
		var err error
		root, err = os.MkdirTemp("", "ab-test-")
		if err != nil {
			fmt.Fprintf(os.Stderr, "agentbus test root: %v\n", err)
			os.Exit(1)
		}
		for _, kv := range [][2]string{
			{"HOME", filepath.Join(root, "home")},
			{"XDG_CONFIG_HOME", filepath.Join(root, "cfg")},
			{"XDG_STATE_HOME", filepath.Join(root, "state")},
			{"XDG_RUNTIME_DIR", filepath.Join(root, "run")},
		} {
			if err := os.MkdirAll(kv[1], 0o700); err != nil {
				fmt.Fprintf(os.Stderr, "mkdir %s: %v\n", kv[0], err)
				os.Exit(1)
			}
			if err := os.Setenv(kv[0], kv[1]); err != nil {
				fmt.Fprintf(os.Stderr, "setenv %s: %v\n", kv[0], err)
				os.Exit(1)
			}
		}
	}
	code := m.Run()
	if leaseTmpl.dir != "" {
		_ = os.RemoveAll(leaseTmpl.dir)
	}
	if root != "" {
		_ = os.RemoveAll(root)
	}
	os.Exit(code)
}

func holdDaemonLockForTest() int {
	f, err := os.OpenFile(os.Getenv("AGENTBUS_TEST_LOCK_PATH"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if err := unix.Flock(int(f.Fd()), unix.LOCK_EX); err != nil { //nolint:gosec // G115: a file descriptor fits in int
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if _, err := f.WriteString(strconv.Itoa(os.Getpid()) + "\n"); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	fmt.Println("locked")
	_ = os.Stdout.Sync()
	for {
		time.Sleep(time.Hour)
	}
}

func TestInstallHooksLeavesProjectSettings(t *testing.T) {
	home := t.TempDir()
	project := t.TempDir()
	projSettings := []byte("{\"theme\":\"project\"}\n")
	localSettings := []byte("{\"local\":true}\n")
	writeFile(t, filepath.Join(project, ".claude", "settings.json"), projSettings)
	writeFile(t, filepath.Join(project, ".claude", "settings.local.json"), localSettings)
	writeFile(t, filepath.Join(home, ".claude", "settings.json"), []byte(`{
  "theme": "dim",
  "hooks": {
    "PreToolUse": [
      {
        "matcher": "Bash",
        "hooks": [{"type": "command", "command": "/tmp/other"}]
      }
    ],
    "UserPromptSubmit": [
      {
        "hooks": [{"type": "command", "command": "/tmp/user-prompt"}]
      }
    ]
  }
}
`))
	t.Chdir(project)

	env := []string{"HOME=" + home}
	code, stdout, stderr := runCmd([]string{"install-hooks"}, env)
	if code != 0 {
		t.Fatalf("install-hooks = %d\nstdout %s\nstderr %s", code, stdout, stderr)
	}
	script := filepath.Join(home, ".claude", "hooks", hookScriptName)
	if !strings.Contains(stdout, "installed hook "+script) {
		t.Fatalf("stdout = %q", stdout)
	}
	assertMode(t, script, 0o755)
	scriptBody, err := os.ReadFile(script)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(scriptBody), "command -v agentbus") || !strings.HasPrefix(string(scriptBody), "#!/bin/sh\n") {
		t.Fatalf("script = %q", scriptBody)
	}

	code, stdout, stderr = runCmd([]string{"install-hooks"}, env)
	if code != 0 {
		t.Fatalf("second install-hooks = %d\nstdout %s\nstderr %s", code, stdout, stderr)
	}
	assertBytes(t, filepath.Join(project, ".claude", "settings.json"), projSettings)
	assertBytes(t, filepath.Join(project, ".claude", "settings.local.json"), localSettings)
	if _, err := os.Stat(filepath.Join(home, ".claude", "settings.local.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("user settings.local.json err = %v", err)
	}
	doc := readJSON(t, filepath.Join(home, ".claude", "settings.json"))
	if doc["theme"] != "dim" {
		t.Fatalf("theme = %#v", doc["theme"])
	}
	if sendMessageCommands(t, doc) != 1 || !hasBashHook(t, doc) {
		t.Fatalf("settings = %#v", doc)
	}
	promptScript := filepath.Join(home, ".claude", "hooks", promptHookScriptName)
	assertMode(t, promptScript, 0o755)
	if got := promptCommands(t, doc); !reflect.DeepEqual(got, []string{"/tmp/user-prompt", promptScript}) {
		t.Fatalf("UserPromptSubmit commands = %q", got)
	}
}

func TestInstallHooksAntigravityAndAll(t *testing.T) {
	home := t.TempDir()
	project := t.TempDir()
	projHooks := []byte("{\"project\":true}\n")
	writeFile(t, filepath.Join(project, ".agents", "hooks.json"), projHooks)
	hooksPath := filepath.Join(home, ".gemini", "config", "hooks.json")
	writeFile(t, hooksPath, []byte(`{
  "lint-checker": {
    "PostToolUse": [{"matcher": "run_command", "hooks": [{"type": "command", "command": "/tmp/lint.sh"}]}]
  },
  "agentbus-lease": {
    "PreToolUse": [{"matcher": "write_file", "hooks": [{"type": "command", "command": "/tmp/lease.sh"}]}]
  }
}
`))
	t.Chdir(project)
	env := []string{"HOME=" + home}

	for range 2 {
		code, stdout, stderr := runCmd([]string{"install-hooks", "--agent", "antigravity"}, env)
		if code != 0 {
			t.Fatalf("install-hooks --agent antigravity = %d\nstdout %s\nstderr %s", code, stdout, stderr)
		}
		agySend := filepath.Join(home, ".gemini", "config", "hooks", agySendHookScriptName)
		agyPrompt := filepath.Join(home, ".gemini", "config", "hooks", agyPromptHookScriptName)
		if !strings.Contains(stdout, "installed hook "+agySend) || !strings.Contains(stdout, "installed hook "+agyPrompt) {
			t.Fatalf("stdout = %q", stdout)
		}
	}

	assertBytes(t, filepath.Join(project, ".agents", "hooks.json"), projHooks)
	if _, err := os.Stat(filepath.Join(home, ".claude", "settings.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("claude settings unexpectedly created: %v", err)
	}

	agySend := filepath.Join(home, ".gemini", "config", "hooks", agySendHookScriptName)
	agyPrompt := filepath.Join(home, ".gemini", "config", "hooks", agyPromptHookScriptName)
	assertMode(t, agySend, 0o755)
	assertMode(t, agyPrompt, 0o755)

	doc := readJSON(t, hooksPath)
	if _, ok := doc["lint-checker"]; !ok {
		t.Fatalf("lint-checker clobbered: %#v", doc)
	}
	if _, ok := doc["agentbus-lease"]; !ok {
		t.Fatalf("agentbus-lease clobbered: %#v", doc)
	}
	ab, _ := doc["agentbus"].(map[string]any)
	preTool, _ := ab["PreToolUse"].([]any)
	if len(preTool) != 1 {
		t.Fatalf("agentbus PreToolUse = %#v", preTool)
	}
	entry, _ := preTool[0].(map[string]any)
	if entry["matcher"] != "send_message" {
		t.Fatalf("matcher = %#v", entry["matcher"])
	}
	preInv, _ := ab["PreInvocation"].([]any)
	if len(preInv) != 1 {
		t.Fatalf("agentbus PreInvocation = %#v", preInv)
	}
	handler, _ := preInv[0].(map[string]any)
	if handler["command"] != agyPrompt || handler["type"] != "command" {
		t.Fatalf("PreInvocation handler = %#v", handler)
	}

	// --agent all installs Claude hooks alongside Antigravity hooks.
	code, _, stderr := runCmd([]string{"install-hooks", "--agent", "all"}, env)
	if code != 0 {
		t.Fatalf("install-hooks --agent all = %d, stderr %s", code, stderr)
	}
	claudeDoc := readJSON(t, filepath.Join(home, ".claude", "settings.json"))
	if sendMessageCommands(t, claudeDoc) != 1 || len(promptCommands(t, claudeDoc)) != 1 {
		t.Fatalf("claude settings = %#v", claudeDoc)
	}

	for _, bad := range []string{"bogus", ""} {
		if code, _, _ := runCmd([]string{"install-hooks", "--agent", bad}, env); code != 2 {
			t.Errorf("--agent %q exited %d, want 2", bad, code)
		}
	}
}

func TestHookLogsBypassAndExitsZero(t *testing.T) {
	dirs, env := hookEnv(t)
	project := t.TempDir()
	projSettings := []byte("{\"keep\":true}\n")
	localSettings := []byte("{\"local\":true}\n")
	writeFile(t, filepath.Join(project, ".claude", "settings.json"), projSettings)
	writeFile(t, filepath.Join(project, ".claude", "settings.local.json"), localSettings)
	t.Chdir(project)
	code, stdout, stderr := runCmd([]string{"install-hooks"}, env)
	if code != 0 {
		t.Fatalf("install-hooks = %d\nstdout %s\nstderr %s", code, stdout, stderr)
	}
	script := filepath.Join(homeOf(t, env), ".claude", "hooks", hookScriptName)

	stop := startDaemon(t, dirs, daemon.Config{PollInterval: time.Hour})
	defer stop()

	wrapper := t.TempDir()
	writeAgentbusWrapper(t, wrapper)
	childEnv := commandEnv(env, wrapper)
	shortIn := `{"session_id":"sess-1","tool_name":"SendMessage","tool_input":{"to":"ops/inbox","message":"hello from claude"}}`
	code, stdout, stderr = runScript(t, script, shortIn, childEnv)
	if code != 0 || stdout != "" {
		t.Fatalf("hook = %d\nstdout %q\nstderr %q", code, stdout, stderr)
	}

	longBody := strings.Repeat("y", 250) + "TAIL"
	longIn := `{"session_id":"sess-2","tool_input":{"recipient":"eng/reviewer","content":"` + longBody + `"}}`
	code, stdout, stderr = runScript(t, script, longIn, childEnv)
	if code != 0 || stdout != "" {
		t.Fatalf("long hook = %d\nstdout %q\nstderr %q", code, stdout, stderr)
	}

	events := bypassEvents(t, dirs.StateDir)
	if len(events) != 2 {
		t.Fatalf("bypass events = %#v", events)
	}
	assertBypass(t, events[0], "sess-1", "ops/inbox", "hello from claude")
	detail, _ := events[1]["detail"].(string)
	if events[1]["actor"] != "sess-2" || events[1]["name"] != "eng/reviewer" {
		t.Fatalf("long event = %#v", events[1])
	}
	if !strings.HasPrefix(detail, strings.Repeat("y", 200)) || !strings.HasSuffix(detail, "…") || strings.Contains(detail, "TAIL") {
		t.Fatalf("preview = %q", detail)
	}

	code, stdout, stderr = runScript(t, script, shortIn, commandEnv(env, t.TempDir()))
	if code != 0 || stdout != "" {
		t.Fatalf("missing agentbus = %d\nstdout %q\nstderr %q", code, stdout, stderr)
	}
	if got := bypassEvents(t, dirs.StateDir); len(got) != 2 {
		t.Fatalf("bypass events after missing agentbus = %d", len(got))
	}
	assertBytes(t, filepath.Join(project, ".claude", "settings.json"), projSettings)
	assertBytes(t, filepath.Join(project, ".claude", "settings.local.json"), localSettings)
}

func TestHookExitsZeroWhenBusIsDown(t *testing.T) {
	_, env := hookEnv(t)
	code, _, stderr := runCmd([]string{"install-hooks"}, env)
	if code != 0 {
		t.Fatalf("install-hooks = %d, stderr %s", code, stderr)
	}
	script := filepath.Join(homeOf(t, env), ".claude", "hooks", hookScriptName)
	wrapper := t.TempDir()
	writeAgentbusWrapper(t, wrapper)
	stdin := `{"session_id":"sess-down","tool_input":{"to":"ops/inbox","message":"pending"}}`
	code, stdout, stderr := runScript(t, script, stdin, commandEnv(env, wrapper))
	if code != 0 || stdout != "" {
		t.Fatalf("hook = %d\nstdout %q\nstderr %q", code, stdout, stderr)
	}
}

func TestInstallWritesSupervisorWithoutLoading(t *testing.T) {
	stubDaemon(t)
	home := t.TempDir()
	env := []string{
		"HOME=" + home,
		"XDG_RUNTIME_DIR=" + shortRuntime(t),
		"AGENTBUS_INSTALL_NO_LOAD=1",
	}
	code, stdout, stderr := runCmd([]string{"install"}, env)
	if code != 0 {
		t.Fatalf("install = %d\nstdout %s\nstderr %s", code, stdout, stderr)
	}
	path := installedPath(home)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	exe, err := executable()
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(filepath.Dir(exe), "agentbusd")
	if !strings.Contains(string(data), bin) && !strings.Contains(string(data), "agentbusd") {
		t.Fatalf("unit = %s", data)
	}
	if !strings.Contains(stdout, "wrote "+path) {
		t.Fatalf("stdout = %q", stdout)
	}
	if runtime.GOOS == "darwin" {
		if !strings.Contains(string(data), "<string>"+launchdLabel+"</string>") || !strings.Contains(string(data), "<key>KeepAlive</key>") {
			t.Fatalf("plist = %s", data)
		}
	}
	if runtime.GOOS == "linux" && !strings.Contains(string(data), "WantedBy=default.target") {
		t.Fatalf("unit = %s", data)
	}
}

func TestInstallPinsHerdrAndLeavesAnUnchangedUnit(t *testing.T) {
	stubDaemon(t)
	home := t.TempDir()
	// install writes the cleaned directory; TMPDIR may contain "//".
	binDir := filepath.Clean(t.TempDir())
	herdr := filepath.Join(binDir, "herdr")
	if err := os.WriteFile(herdr, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil { //nolint:gosec // G306: the fake herdr has to be executable
		t.Fatal(err)
	}
	env := []string{
		"HOME=" + home,
		"XDG_RUNTIME_DIR=" + shortRuntime(t),
		"AGENTBUS_INSTALL_NO_LOAD=1",
		"PATH=" + binDir,
	}
	code, _, stderr := runCmd([]string{"install"}, env)
	if code != 0 {
		t.Fatalf("install = %d, stderr %q", code, stderr)
	}
	if strings.Contains(stderr, "herdr not found") {
		t.Fatalf("stderr = %q", stderr)
	}
	data, err := os.ReadFile(installedPath(home))
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	for _, want := range []string{herdr, binDir + ":/usr/bin:/bin:/usr/sbin:/sbin"} {
		if !strings.Contains(text, want) {
			t.Fatalf("unit missing %s\n%s", want, text)
		}
	}
	past := time.Now().Add(-time.Hour)
	if err := os.Chtimes(installedPath(home), past, past); err != nil {
		t.Fatal(err)
	}
	if code, _, stderr = runCmd([]string{"install"}, env); code != 0 {
		t.Fatalf("reinstall = %d, stderr %q", code, stderr)
	}
	info, err := os.Stat(installedPath(home))
	if err != nil {
		t.Fatal(err)
	}
	if !info.ModTime().Equal(past) {
		t.Fatalf("unchanged install rewrote the unit at %s", info.ModTime())
	}

	moved := t.TempDir()
	next := filepath.Join(moved, "herdr")
	if err := os.WriteFile(next, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil { //nolint:gosec // G306: the fake herdr has to be executable
		t.Fatal(err)
	}
	env[len(env)-1] = "PATH=" + moved
	if code, _, stderr = runCmd([]string{"install"}, env); code != 0 {
		t.Fatalf("moved install = %d, stderr %q", code, stderr)
	}
	data, err = os.ReadFile(installedPath(home))
	if err != nil {
		t.Fatal(err)
	}
	text = string(data)
	if !strings.Contains(text, next) || strings.Contains(text, herdr) {
		t.Fatalf("unit did not follow herdr\n%s", text)
	}
}

func TestInstallWarnsWhenHerdrIsMissing(t *testing.T) {
	stubDaemon(t)
	home := t.TempDir()
	env := []string{
		"HOME=" + home,
		"XDG_RUNTIME_DIR=" + shortRuntime(t),
		"AGENTBUS_INSTALL_NO_LOAD=1",
		"PATH=" + t.TempDir(),
	}
	code, _, stderr := runCmd([]string{"install"}, env)
	if code != 0 || !strings.Contains(stderr, "herdr not found on PATH") {
		t.Fatalf("install = %d, stderr %q", code, stderr)
	}
	data, err := os.ReadFile(installedPath(home))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "AGENTBUS_HERDR") {
		t.Fatalf("unit pinned a missing herdr\n%s", data)
	}
}

func TestInstallFailsWithoutRuntimeDir(t *testing.T) {
	if runtime.GOOS == "darwin" {
		testDarwinInstallAgreesOnSocket(t)
		return
	}
	home := t.TempDir()
	code, _, stderr := runCmd([]string{"install"}, []string{"HOME=" + home, "AGENTBUS_INSTALL_NO_LOAD=1"})
	if code == 0 || !strings.Contains(stderr, "XDG_RUNTIME_DIR") {
		t.Fatalf("install = %d, stderr %q", code, stderr)
	}
	if _, err := os.Stat(installedPath(home)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unit err = %v", err)
	}
}

func testDarwinInstallAgreesOnSocket(t *testing.T) {
	t.Helper()
	stubDaemon(t)
	home := shortRuntime(t)
	env := []string{"HOME=" + home, "AGENTBUS_INSTALL_NO_LOAD=1"}
	code, stdout, stderr := runCmd([]string{"install"}, env)
	if code != 0 {
		t.Fatalf("install = %d\nstdout %s\nstderr %s", code, stdout, stderr)
	}
	dirs, err := paths.FromEnv(env)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(installedPath(home))
	if err != nil {
		t.Fatal(err)
	}
	runtimeDir := filepath.Dir(filepath.Dir(dirs.SocketPath))
	wantSock := filepath.Join(home, "Library", "Caches", "agentbus", "run", "agentbus", "daemon.sock")
	if dirs.SocketPath != wantSock {
		t.Fatalf("CLI socket = %s, want %s", dirs.SocketPath, wantSock)
	}
	if !strings.Contains(string(data), runtimeDir) {
		t.Fatalf("plist missing %s\n%s", runtimeDir, data)
	}
	unitDirs, err := paths.FromEnv(append(append([]string{}, env...), "XDG_RUNTIME_DIR="+runtimeDir))
	if err != nil {
		t.Fatal(err)
	}
	if unitDirs.SocketPath != dirs.SocketPath {
		t.Fatalf("unit socket %s, CLI %s", unitDirs.SocketPath, dirs.SocketPath)
	}
}

func TestSupervisorTexts(t *testing.T) {
	vars := [][2]string{{"HOME", "/Users/me"}, {"XDG_RUNTIME_DIR", "/tmp/ab"}}
	plist, err := supervisorBody("darwin", "/bin/agentbusd", vars, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"<string>" + launchdLabel + "</string>",
		"<string>/bin/agentbusd</string>",
		"<key>RunAtLoad</key>",
		"<key>KeepAlive</key>",
		"<string>/tmp/ab</string>",
		"<true/>",
	} {
		if !strings.Contains(plist, want) {
			t.Fatalf("plist missing %s\n%s", want, plist)
		}
	}
	escaped, err := supervisorBody("darwin", "/bin/agentbusd&", nil, "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(escaped, "/bin/agentbusd&amp;") {
		t.Fatalf("escaped plist = %s", escaped)
	}

	unit, err := supervisorBody("linux", "/bin/agentbusd", vars, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"Description=agentbus daemon\n",
		"ExecStart=/bin/agentbusd\n",
		"Restart=on-failure\n",
		"Environment=HOME=/Users/me\n",
		"Environment=XDG_RUNTIME_DIR=/tmp/ab\n",
		"WantedBy=default.target\n",
	} {
		if !strings.Contains(unit, want) {
			t.Fatalf("unit missing %s\n%s", want, unit)
		}
	}
	quoted, err := supervisorBody("linux", "/opt/a&b/agentbusd", nil, "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(quoted, `ExecStart="/opt/a&b/agentbusd"`) {
		t.Fatalf("quoted unit = %s", quoted)
	}
	path, err := supervisorPath("linux", "/home/me", []string{"XDG_CONFIG_HOME=/cfg"})
	if err != nil {
		t.Fatal(err)
	}
	if path != filepath.Join("/cfg", "systemd", "user", systemdUnitName) {
		t.Fatalf("systemd path = %s", path)
	}
	if strings.Contains(unit, "After=") || strings.Contains(unit, "Wants=") {
		t.Fatalf("unit orders after an unknown herdr unit:\n%s", unit)
	}
	_, err = supervisorBody("plan9", "/bin/agentbusd", nil, "")
	if err == nil {
		t.Fatal("plan9 supervisor body succeeded")
	}
}

func TestSupervisorOrdersAfterAKnownHerdrUnit(t *testing.T) {
	cfg := t.TempDir()
	env := []string{"XDG_CONFIG_HOME=" + cfg}
	if got := herdrUnit("linux", "/home/me", env); got != "" {
		t.Fatalf("herdr unit with none installed = %q", got)
	}
	dir := filepath.Join(cfg, "systemd", "user")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, herdrUnitName), []byte("[Service]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := herdrUnit("linux", "/home/me", env); got != herdrUnitName {
		t.Fatalf("herdr unit = %q", got)
	}
	if got := herdrUnit("darwin", "/home/me", env); got != "" {
		t.Fatalf("darwin herdr unit = %q", got)
	}
	unit, err := supervisorBody("linux", "/bin/agentbusd", nil, herdrUnitName)
	if err != nil {
		t.Fatal(err)
	}
	want := "[Unit]\nDescription=agentbus daemon\nAfter=" + herdrUnitName + "\nWants=" + herdrUnitName + "\n\n[Service]\n"
	if !strings.HasPrefix(unit, want) {
		t.Fatalf("unit = %s, want prefix %s", unit, want)
	}
}

func TestInstallBackendFlagAndConfigOverride(t *testing.T) {
	stubDaemon(t)
	home := t.TempDir()
	xdgCfg := t.TempDir()
	env := []string{
		"HOME=" + home,
		"XDG_CONFIG_HOME=" + xdgCfg,
		"XDG_RUNTIME_DIR=" + shortRuntime(t),
		"AGENTBUS_INSTALL_NO_LOAD=1",
	}

	// Config override selects systemd even on darwin.
	cfgDir := filepath.Join(xdgCfg, "agentbus")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "config.toml"), []byte("service_backend = \"systemd\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, stdout, stderr := runCmd([]string{"install"}, env)
	if code != 0 {
		t.Fatalf("install (config systemd) = %d\nstdout %s\nstderr %s", code, stdout, stderr)
	}
	systemdPath := filepath.Join(xdgCfg, "systemd", "user", systemdUnitName)
	if !strings.Contains(stdout, "wrote "+systemdPath) {
		t.Fatalf("stdout = %q, want systemd path %s", stdout, systemdPath)
	}
	unit, err := os.ReadFile(systemdPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(unit), "Restart=on-failure") || !strings.Contains(string(unit), "WantedBy=default.target") {
		t.Fatalf("systemd unit = %s", unit)
	}

	// --backend flag overrides config to launchd even on linux.
	code, stdout, stderr = runCmd([]string{"install", "--backend", "launchd"}, env)
	if code != 0 {
		t.Fatalf("install (--backend launchd) = %d\nstdout %s\nstderr %s", code, stdout, stderr)
	}
	launchdPath := filepath.Join(home, "Library", "LaunchAgents", launchdLabel+".plist")
	if !strings.Contains(stdout, "wrote "+launchdPath) {
		t.Fatalf("stdout = %q, want launchd path %s", stdout, launchdPath)
	}
	plist, err := os.ReadFile(launchdPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(plist), "<string>"+launchdLabel+"</string>") {
		t.Fatalf("plist = %s", plist)
	}

	// Invalid --backend exits 2.
	for _, bad := range [][]string{
		{"install", "--backend", "cron"},
		{"install", "--backend", ""},
		{"install", "--backend", "bogus"},
		{"install", "extra"},
	} {
		if code, _, _ := runCmd(bad, env); code != 2 {
			t.Errorf("runCmd(%v) = %d, want 2", bad, code)
		}
	}
}

func hookEnv(t *testing.T) (paths.Dirs, []string) {
	t.Helper()
	home := t.TempDir()
	env := []string{
		"HOME=" + home,
		"XDG_RUNTIME_DIR=" + shortRuntime(t),
		"XDG_STATE_HOME=" + t.TempDir(),
	}
	dirs, err := paths.FromEnv(env)
	if err != nil {
		t.Fatal(err)
	}
	return dirs, env
}

func homeOf(t *testing.T, env []string) string {
	t.Helper()
	home := envGet(env, "HOME")
	if home == "" {
		t.Fatal("HOME is empty")
	}
	return home
}

func writeAgentbusWrapper(t *testing.T, dir string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	body := "#!/bin/sh\nexport AGENTBUS_TEST_HOOK=1\nexec " + shellQuote(exe) + " \"$@\"\n"
	writeFile(t, filepath.Join(dir, "agentbus"), []byte(body))
	if err := os.Chmod(filepath.Join(dir, "agentbus"), 0o755); err != nil {
		t.Fatal(err)
	}
}

func commandEnv(base []string, path string) []string {
	out := make([]string, 0, len(base)+1)
	for _, entry := range base {
		key, _, ok := strings.Cut(entry, "=")
		if ok && key == "PATH" {
			continue
		}
		out = append(out, entry)
	}
	return append(out, "PATH="+path)
}

func runScript(t *testing.T, script, stdin string, env []string) (int, string, string) {
	t.Helper()
	cmd := exec.Command(script)
	cmd.Env = env
	cmd.Stdin = strings.NewReader(stdin)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err == nil {
		return 0, stdout.String(), stderr.String()
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode(), stdout.String(), stderr.String()
	}
	t.Fatal(err)
	return 1, stdout.String(), stderr.String()
}

func bypassEvents(t *testing.T, dir string) []map[string]any {
	t.Helper()
	lines, err := eventlog.Open(dir).Read(eventlog.Filter{Event: eventlog.EventBypass})
	if err != nil {
		t.Fatal(err)
	}
	out := make([]map[string]any, 0, len(lines))
	for _, line := range lines {
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("decode %s: %v", line, err)
		}
		out = append(out, rec)
	}
	return out
}

func assertBypass(t *testing.T, rec map[string]any, actor, name, detail string) {
	t.Helper()
	if rec["event"] != eventlog.EventBypass || rec["actor"] != actor || rec["name"] != name || rec["detail"] != detail {
		t.Fatalf("bypass = %#v", rec)
	}
	ts, _ := rec["ts"].(string)
	if _, err := time.Parse(time.RFC3339Nano, ts); err != nil {
		t.Fatalf("ts %q: %v", ts, err)
	}
}

func sendMessageCommands(t *testing.T, doc map[string]any) int {
	t.Helper()
	return countMatchers(t, doc, "SendMessage")
}

func hasBashHook(t *testing.T, doc map[string]any) bool {
	t.Helper()
	return countMatchers(t, doc, "Bash") == 1
}

func countMatchers(t *testing.T, doc map[string]any, matcher string) int {
	t.Helper()
	hooks, _ := doc["hooks"].(map[string]any)
	pre, _ := hooks["PreToolUse"].([]any)
	n := 0
	for _, item := range pre {
		entry, _ := item.(map[string]any)
		if entry["matcher"] == matcher {
			n++
		}
	}
	return n
}

func promptCommands(t *testing.T, doc map[string]any) []string {
	t.Helper()
	hooks, _ := doc["hooks"].(map[string]any)
	entries, _ := hooks["UserPromptSubmit"].([]any)
	var out []string
	for _, item := range entries {
		entry, _ := item.(map[string]any)
		list, _ := entry["hooks"].([]any)
		for _, raw := range list {
			hook, _ := raw.(map[string]any)
			command, _ := hook["command"].(string)
			out = append(out, command)
		}
	}
	return out
}

func installedPath(home string) string {
	if runtime.GOOS == "linux" {
		return filepath.Join(home, ".config", "systemd", "user", systemdUnitName)
	}
	return filepath.Join(home, "Library", "LaunchAgents", launchdLabel+".plist")
}

// stubDaemon makes install see a fake agentbusd beside a fake agentbus in
// a temp dir, not beside the test binary, whose directory is read-only
// under Bazel.
func stubDaemon(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "agentbusd"), []byte("#!/bin/sh\nexit 0\n"))
	orig := executable
	executable = func() (string, error) { return filepath.Join(dir, "agentbus"), nil }
	t.Cleanup(func() { executable = orig })
}

func writeFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func assertBytes(t *testing.T, path string, want []byte) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("%s = %q, want %q", path, got, want)
	}
}

func assertMode(t *testing.T, path string, mode os.FileMode) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != mode {
		t.Fatalf("%s mode = %o, want %o", path, info.Mode().Perm(), mode)
	}
}

func readJSON(t *testing.T, path string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	return doc
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
