package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/chorong-sh/chorong/agentbus/internal/daemon"
	"github.com/chorong-sh/chorong/agentbus/internal/paths"
)

func daemonCmdEnv(t *testing.T) ([]string, paths.Dirs) {
	t.Helper()
	runtimeDir := shortRuntime(t)
	stateHome := t.TempDir()
	cfgHome := t.TempDir()
	home := t.TempDir()
	env := []string{
		"HOME=" + home,
		"XDG_RUNTIME_DIR=" + runtimeDir,
		"XDG_STATE_HOME=" + stateHome,
		"XDG_CONFIG_HOME=" + cfgHome,
	}
	dirs, err := paths.FromEnv(env)
	if err != nil {
		t.Fatal(err)
	}
	return env, dirs
}

func TestDaemonExitsCleanlyWhenAlreadyRunning(t *testing.T) {
	t.Parallel()
	env, dirs := daemonCmdEnv(t)
	stop := startDaemon(t, dirs, daemon.Config{PollInterval: time.Hour})
	defer stop()

	for _, argv := range [][]string{{"daemon"}, {"daemon", "run"}} {
		var stdout, stderr bytes.Buffer
		code := run(context.Background(), argv, env, strings.NewReader(""), &stdout, &stderr)
		if code != 0 || !strings.Contains(stderr.String(), "already running") {
			t.Fatalf("%v: code=%d stdout=%q stderr=%q", argv, code, stdout.String(), stderr.String())
		}
	}
}

func TestDaemonFailsLoudlyOnStaleLockHolder(t *testing.T) {
	t.Parallel()
	env, dirs := daemonCmdEnv(t)
	if err := os.MkdirAll(dirs.StateDir, 0o755); err != nil {
		t.Fatal(err)
	}
	lockPath := filepath.Join(dirs.StateDir, "daemon.lock")
	childPID, stopChild := holdTestDaemonLock(t, lockPath)
	defer stopChild()

	for _, argv := range [][]string{{"daemon"}, {"daemon", "run"}} {
		var stdout, stderr bytes.Buffer
		code := run(context.Background(), argv, env, strings.NewReader(""), &stdout, &stderr)
		if code != 1 || !strings.Contains(stderr.String(), "daemon.lock") || !strings.Contains(stderr.String(), strconv.Itoa(childPID)) {
			t.Fatalf("%v: code=%d stdout=%q stderr=%q (want lock error with pid %d)", argv, code, stdout.String(), stderr.String(), childPID)
		}
	}

	// daemon status reports lock_held=true, running=false, and the holder PID.
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{"daemon", "status", "--json"}, env, strings.NewReader(""), &stdout, &stderr)
	if code != 0 || stderr.Len() != 0 {
		t.Fatalf("daemon status --json: code=%d stderr=%q", code, stderr.String())
	}
	var st daemonStatusReport
	if err := json.Unmarshal(stdout.Bytes(), &st); err != nil {
		t.Fatalf("decode status: %v (%q)", err, stdout.String())
	}
	if st.Running || !st.LockHeld || st.PID != childPID || !strings.Contains(st.Detail, "daemon.lock") {
		t.Fatalf("status = %+v, want running=false lock_held=true pid=%d", st, childPID)
	}
}

func TestDaemonRefusesInHubMode(t *testing.T) {
	t.Parallel()
	cfgHome := t.TempDir()
	if err := os.MkdirAll(filepath.Join(cfgHome, "agentbus"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgHome, "agentbus", "config.toml"), []byte("hub = \"me@hub\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	stateHome := t.TempDir()
	env := []string{
		"HOME=" + t.TempDir(),
		"XDG_RUNTIME_DIR=" + shortRuntime(t),
		"XDG_STATE_HOME=" + stateHome,
		"XDG_CONFIG_HOME=" + cfgHome,
	}

	for _, argv := range [][]string{{"daemon"}, {"daemon", "run"}, {"daemon", "stop"}} {
		var stdout, stderr bytes.Buffer
		code := run(context.Background(), argv, env, strings.NewReader(""), &stdout, &stderr)
		if code != 1 || !strings.Contains(stderr.String(), "hub mode: not starting a local agentbusd; the hub is me@hub") {
			t.Fatalf("%v: code=%d stdout=%q stderr=%q", argv, code, stdout.String(), stderr.String())
		}
	}
	if entries, _ := os.ReadDir(stateHome); len(entries) != 0 {
		t.Fatalf("hub mode created local state: %v", entries)
	}
}

func TestDaemonRunInProcessAndStatus(t *testing.T) {
	t.Parallel()
	env, dirs := daemonCmdEnv(t)

	// Initially stopped.
	code, stdout, stderr := runCmd([]string{"daemon", "status"}, env)
	if code != 0 || stderr != "" || !strings.Contains(stdout, "running: false") {
		t.Fatalf("initial status: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}

	// Start daemon in-process via `agentbus daemon`.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan int, 1)
	var runOut, runErr syncBuffer
	go func() {
		done <- run(ctx, []string{"daemon"}, env, strings.NewReader(""), &runOut, &runErr)
	}()

	deadline := time.Now().Add(3 * time.Second)
	for {
		st, err := daemon.CheckInstance(dirs)
		if err == nil && st.Running {
			break
		}
		if time.Now().After(deadline) {
			cancel()
			t.Fatalf("daemon did not become ready (stderr=%q)", runErr.String())
		}
		time.Sleep(10 * time.Millisecond)
	}

	// Status reports running=true, lock_held=true, pid=self.
	code, stdout, stderr = runCmd([]string{"daemon", "status", "--json"}, env)
	if code != 0 || stderr != "" {
		t.Fatalf("running status: code=%d stderr=%q", code, stderr)
	}
	var st daemonStatusReport
	if err := json.Unmarshal([]byte(stdout), &st); err != nil {
		t.Fatalf("decode status: %v (%q)", err, stdout)
	}
	if !st.Running || !st.LockHeld || st.PID != os.Getpid() || st.Socket != dirs.SocketPath || st.StateDir != dirs.StateDir {
		t.Fatalf("status = %+v", st)
	}

	// Cancel stops cleanly with exit 0.
	cancel()
	select {
	case code = <-done:
		if code != 0 {
			t.Fatalf("daemon exited %d, stderr=%q", code, runErr.String())
		}
	case <-time.After(3 * time.Second):
		t.Fatal("agentbus daemon did not stop on context cancel")
	}
}

func TestDaemonStopStopsDetachedChild(t *testing.T) {
	t.Parallel()
	env, dirs := daemonCmdEnv(t)

	// Stopped when nothing is running.
	code, stdout, stderr := runCmd([]string{"daemon", "stop"}, env)
	if code != 0 || stderr != "" || !strings.Contains(stdout, "not running") {
		t.Fatalf("stop when idle: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}

	// Spawn a separate process running `agentbus daemon`.
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, "daemon") //nolint:gosec // G204: fixed test binary, no shell
	cmd.Env = append(slicesClone(env), "AGENTBUS_TEST_HOOK=1")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		_ = cmd.Wait()
	})

	deadline := time.Now().Add(3 * time.Second)
	for {
		st, err := daemon.CheckInstance(dirs)
		if err == nil && st.Running {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("child daemon did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}

	code, stdout, stderr = runCmd([]string{"daemon", "stop"}, env)
	if code != 0 || stderr != "" || !strings.Contains(stdout, "stopped agentbusd") || !strings.Contains(stdout, strconv.Itoa(cmd.Process.Pid)) {
		t.Fatalf("daemon stop: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
}

func TestDaemonBadUsageExitsTwo(t *testing.T) {
	t.Parallel()
	env, _ := daemonCmdEnv(t)
	for _, argv := range [][]string{
		{"daemon", "bogus"},
		{"daemon", "run", "extra"},
		{"daemon", "status", "extra"},
		{"daemon", "stop", "extra"},
		{"daemon", "--unknown-flag"},
	} {
		code, _, _ := runCmd(argv, env)
		if code != 2 {
			t.Errorf("%v: code=%d, want 2", argv, code)
		}
	}
}

// holdTestDaemonLock runs a child process that holds flock on path until
// the returned cleanup runs. Reuses install_test.go's TestMain hook via
// AGENTBUS_TEST_LOCK=1.
func holdTestDaemonLock(t *testing.T, path string) (int, func()) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, "-test.run=^$") //nolint:gosec // G204: fixed test binary, no shell
	cmd.Env = append(os.Environ(), "AGENTBUS_TEST_LOCK=1", "AGENTBUS_TEST_LOCK_PATH="+path)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 16)
	if _, err := out.Read(buf); err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		t.Fatal(err)
	}
	return cmd.Process.Pid, func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}
}

func slicesClone(s []string) []string {
	out := make([]string, len(s))
	copy(out, s)
	return out
}
