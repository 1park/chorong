package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chorong-sh/chorong/agentbus/internal/adapter"
	"github.com/chorong-sh/chorong/agentbus/internal/adapter/fake"
	"github.com/chorong-sh/chorong/agentbus/internal/client"
	"github.com/chorong-sh/chorong/agentbus/internal/daemon"
	"github.com/chorong-sh/chorong/agentbus/internal/hibernate"
	"github.com/chorong-sh/chorong/agentbus/internal/paths"
)

// cmdWaker counts the wakes the daemon asks for and fails them with err.
type cmdWaker struct {
	mu     sync.Mutex
	recs   []hibernate.Record
	models []string
	err    error
}

func (w *cmdWaker) Wake(ctx context.Context, rec hibernate.Record) error {
	return w.WakeWithModel(ctx, rec, "")
}

func (w *cmdWaker) WakeWithModel(_ context.Context, rec hibernate.Record, model string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.recs = append(w.recs, rec)
	w.models = append(w.models, model)
	return w.err
}

func (w *cmdWaker) fail(err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.err = err
}

func (w *cmdWaker) count() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.recs)
}

// startWakeBus runs a daemon with ops/x hibernated in w1:p1.
func startWakeBus(t *testing.T) ([]string, *cmdWaker) {
	t.Helper()
	base := []string{
		"XDG_RUNTIME_DIR=" + shortRuntime(t),
		"XDG_STATE_HOME=" + t.TempDir(),
		"HOME=" + t.TempDir(),
	}
	dirs, err := paths.FromEnv(base)
	if err != nil {
		t.Fatal(err)
	}
	const alice = "herdr:local/s1/w1:p1"
	ad := &fake.Adapter{
		AdapterName: "herdr",
		Reach:       map[string]adapter.State{alice: adapter.StateIdle},
		Result:      map[string]adapter.Result{alice: adapter.ResultAccepted},
		PaneHandles: map[string]string{"p1": alice},
	}
	waker := &cmdWaker{}
	stop := startDaemon(t, dirs, daemon.Config{Adapters: []adapter.Adapter{ad}, PollInterval: time.Hour, Waker: waker})
	t.Cleanup(stop)
	mustCmd(t, []string{"register", "ops/x", "--when", "reviews"}, append(append([]string{}, base...), "HERDR_PANE_ID=p1"))
	ctx := context.Background()
	rec := &hibernate.Record{Handle: alice, Pane: "w1:p1", Kind: "claude", Session: "s1", Cwd: "/src", Argv: []string{"claude"}}
	for _, req := range []daemon.Request{
		{Op: "hibernate-begin", Hibernate: &hibernate.Args{Record: rec}},
		{Op: "hibernate-end", Hibernate: &hibernate.Args{Handle: alice, Status: hibernate.StatusHibernated}},
	} {
		if resp, err := client.Call(ctx, dirs.SocketPath, req); err != nil || !resp.OK {
			t.Fatalf("%s = %+v, %v", req.Op, resp, err)
		}
	}
	return base, waker
}

func TestWakeCommandRelaunchesWithNoMessage(t *testing.T) {
	t.Parallel()
	env, waker := startWakeBus(t)
	out, _ := mustCmd(t, []string{"wake", "ops/x"}, env)
	if strings.TrimSpace(out) != "woke ops/x (herdr:local/s1/w1:p1)" {
		t.Fatalf("wake = %q", out)
	}
	if waker.count() != 1 {
		t.Fatalf("relaunched %d times", waker.count())
	}
	listed, _ := mustCmd(t, []string{"list"}, env)
	if strings.Contains(listed, "hibernated") {
		t.Fatalf("list after the wake = %q", listed)
	}
	code, _, stderr := runCmd([]string{"wake", "ops/x"}, env)
	if code != 1 || !strings.Contains(stderr, "not hibernated") {
		t.Fatalf("second wake = %d %q", code, stderr)
	}
}

func TestWakeIfHibernatedOnAnAwakeTargetIsQuiet(t *testing.T) {
	t.Parallel()
	env, waker := startWakeBus(t)
	mustCmd(t, []string{"wake", "ops/x"}, env)
	for _, args := range [][]string{
		{"wake", "--if-hibernated", "ops/x"},
		{"wake", "--if-hibernated", "--wait", "herdr:local/s1/w1:p1"},
		// A pane agentbus never saw is not hibernated either.
		{"wake", "--if-hibernated", "herdr:local/s9/w9:p9"},
		{"wake", "--if-hibernated", "--machine", "local", "w9:p9"},
	} {
		code, stdout, stderr := runCmd(args, env)
		if code != 0 || stdout != "" || stderr != "" {
			t.Errorf("%q = %d %q %q, want 0 and no output", args, code, stdout, stderr)
		}
	}
	if waker.count() != 1 {
		t.Fatalf("relaunched %d times, want only the first wake", waker.count())
	}
}

func TestWakeIfHibernatedRelaunchesAHibernatedTarget(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{
		{"wake", "--if-hibernated", "--wait", "ops/x"},
		{"wake", "--if-hibernated", "herdr:local/s1/w1:p1"},
		{"wake", "--if-hibernated", "--machine", "local", "w1:p1"},
	} {
		env, waker := startWakeBus(t)
		code, stdout, stderr := runCmd(args, env)
		if code != 0 || !strings.Contains(stdout, "woke") {
			t.Errorf("%q = %d %q %q", args, code, stdout, stderr)
		}
		if waker.count() != 1 {
			t.Errorf("%q relaunched %d times", args, waker.count())
		}
	}
}

func TestWakeTimeoutExitsOne(t *testing.T) {
	t.Parallel()
	env, waker := startWakeBus(t)
	waker.fail(errors.New("relaunched agent not ready within 60s: agent is working"))
	code, stdout, stderr := runCmd([]string{"wake", "--if-hibernated", "ops/x"}, env)
	if code != 1 || stdout != "" || !strings.Contains(stderr, "not ready within") {
		t.Fatalf("wake = %d %q %q, want 1 naming the timeout", code, stdout, stderr)
	}
}

func TestWakeUnknownNameExitsTwo(t *testing.T) {
	t.Parallel()
	env, _ := startWakeBus(t)
	for _, args := range [][]string{{"wake", "ops/nobody"}, {"wake", "--if-hibernated", "ops/nobody"}} {
		code, _, stderr := runCmd(args, env)
		if code != 2 || !strings.Contains(stderr, "not registered") {
			t.Errorf("%q = %d %q, want 2", args, code, stderr)
		}
	}
}

func TestWakeCommandUsage(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{{"wake"}, {"wake", "a", "b"}, {"wake", "--now"}} {
		if code, _, stderr := runCmd(args, nil); code != 2 || !strings.Contains(stderr, "usage: agentbus wake [--if-hibernated]") {
			t.Errorf("%q = %d %q", args, code, stderr)
		}
	}
}

func TestSendToAHibernatedNameSaysItIsWaking(t *testing.T) {
	t.Parallel()
	env, waker := startWakeBus(t)
	out, stderr := mustCmd(t, []string{"send", "ops/x", "hello"}, env)
	if !strings.Contains(out, "held: waking") || !strings.Contains(stderr, "waking it") {
		t.Fatalf("send = %q / %q", out, stderr)
	}
	id, _, _ := strings.Cut(strings.TrimSpace(out), " ")
	deadline := time.Now().Add(5 * time.Second)
	for {
		status, _ := mustCmd(t, []string{"status", id}, env)
		if strings.Contains(status, "state: delivered") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("status = %q, want delivered after the wake", status)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if waker.count() != 1 {
		t.Fatalf("relaunched %d times", waker.count())
	}
}

func TestWakeRunsOnTheHub(t *testing.T) {
	t.Parallel()
	if !tunnelCommands["wake"] || localCommands["wake"] {
		t.Fatal("wake must go to the hub's daemon in hub mode")
	}
}

func TestWakeCommandModelFlagOverridesDaemonConfig(t *testing.T) {
	t.Parallel()
	env, waker := startWakeBus(t)
	mustCmd(t, []string{"wake", "ops/x", "--model", "haiku"}, env)
	waker.mu.Lock()
	got := append([]string(nil), waker.models...)
	waker.mu.Unlock()
	if len(got) != 1 || got[0] != "haiku" {
		t.Fatalf("models = %q, want [haiku]", got)
	}
}

// inPlaceCmdWaker implements InPlaceWaker so CLI tests can verify that
// an in-pane wake does not call PaneRun, keeps the record until the
// resumed agent is up, and clears it once ready.
type inPlaceCmdWaker struct {
	cmdWaker
	waitStarted chan struct{}
	waitRelease chan struct{}
}

func (w *inPlaceCmdWaker) CheckInPlace(context.Context, hibernate.Record) error { return nil }

func (w *inPlaceCmdWaker) WaitReady(ctx context.Context, _ hibernate.Record) error {
	w.waitStarted <- struct{}{}
	select {
	case <-w.waitRelease:
		return nil
	case <-ctx.Done():
		return ctx.Err() //nolint:wrapcheck // test helper
	}
}

func startInPlaceWakeBus(t *testing.T) ([]string, *inPlaceCmdWaker) {
	t.Helper()
	base := []string{
		"XDG_RUNTIME_DIR=" + shortRuntime(t),
		"XDG_STATE_HOME=" + t.TempDir(),
		"HOME=" + t.TempDir(),
	}
	dirs, err := paths.FromEnv(base)
	if err != nil {
		t.Fatal(err)
	}
	const alice = "herdr:local/s1/w1:p1"
	ad := &fake.Adapter{
		AdapterName: "herdr",
		Reach:       map[string]adapter.State{alice: adapter.StateIdle},
		Result:      map[string]adapter.Result{alice: adapter.ResultAccepted},
		PaneHandles: map[string]string{"p1": alice},
	}
	waker := &inPlaceCmdWaker{
		waitStarted: make(chan struct{}, 1),
		waitRelease: make(chan struct{}),
	}
	stop := startDaemon(t, dirs, daemon.Config{Adapters: []adapter.Adapter{ad}, PollInterval: time.Hour, Waker: waker})
	t.Cleanup(stop)
	mustCmd(t, []string{"register", "ops/x", "--when", "reviews"}, append(append([]string{}, base...), "HERDR_PANE_ID=p1"))
	ctx := context.Background()
	rec := &hibernate.Record{Handle: alice, Pane: "w1:p1", Kind: "claude", Session: "s1", Cwd: "/src", Argv: []string{"claude"}}
	for _, req := range []daemon.Request{
		{Op: "hibernate-begin", Hibernate: &hibernate.Args{Record: rec}},
		{Op: "hibernate-end", Hibernate: &hibernate.Args{Handle: alice, Status: hibernate.StatusHibernated}},
	} {
		if resp, err := client.Call(ctx, dirs.SocketPath, req); err != nil || !resp.OK {
			t.Fatalf("%s = %+v, %v", req.Op, resp, err)
		}
	}
	return base, waker
}

func TestWakeInOwnPaneResumesInPlaceAndKeepsRecordUntilReady(t *testing.T) {
	t.Parallel()
	env, waker := startInPlaceWakeBus(t)
	inPaneEnv := append(append([]string{}, env...), "HERDR_PANE_ID=w1:p1")

	var gotCwd string
	var gotArgv []string
	ctx := withCmdHooks(context.Background(), cmdHooks{
		wakeExec: func(cwd string, argv, _ []string) error {
			gotCwd = cwd
			gotArgv = append([]string(nil), argv...)
			return nil
		},
	})

	var stdout, stderr bytes.Buffer
	code := run(ctx, []string{"wake", "ops/x", "--model", "haiku"}, inPaneEnv, strings.NewReader(""), &stdout, &stderr)
	if code != 0 || stderr.Len() != 0 {
		t.Fatalf("wake in own pane = %d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
	wantArgv := []string{"claude", "--resume", "s1", "--model", "haiku"}
	if gotCwd != "/src" || !slices.Equal(gotArgv, wantArgv) {
		t.Fatalf("exec = cwd:%q argv:%q, want /src %q", gotCwd, gotArgv, wantArgv)
	}
	if waker.count() != 0 {
		t.Fatalf("daemon waker ran %d times, want 0", waker.count())
	}

	<-waker.waitStarted
	// Record is still present while the in-place agent starts up.
	listed, _ := mustCmd(t, []string{"list"}, env)
	if !strings.Contains(listed, "hibernated") {
		t.Fatalf("list while starting = %q, want hibernated record kept", listed)
	}

	// Once the agent is up, the daemon clears the record.
	close(waker.waitRelease)
	deadline := time.Now().Add(2 * time.Second)
	for {
		listed, _ = mustCmd(t, []string{"list"}, env)
		if !strings.Contains(listed, "hibernated") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("list after agent came up = %q, want record cleared", listed)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestWakeInOwnPaneExecFailureKeepsRecord(t *testing.T) {
	t.Parallel()
	env, waker := startInPlaceWakeBus(t)
	inPaneEnv := append(append([]string{}, env...), "HERDR_PANE_ID=w1:p1")
	ctx := withCmdHooks(context.Background(), cmdHooks{
		wakeExec: func(string, []string, []string) error {
			return errors.New("find claude: not found")
		},
	})

	var stdout, stderr bytes.Buffer
	code := run(ctx, []string{"wake", "ops/x"}, inPaneEnv, strings.NewReader(""), &stdout, &stderr)
	if code != 1 || !strings.Contains(stderr.String(), "find claude: not found") {
		t.Fatalf("wake exec failure = %d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
	<-waker.waitStarted
	listed, _ := mustCmd(t, []string{"list"}, env)
	if !strings.Contains(listed, "hibernated") {
		t.Fatalf("list after exec failure = %q, want hibernated record kept", listed)
	}
}

func TestWakeInDifferentPaneUsesDaemonWaker(t *testing.T) {
	t.Parallel()
	env, waker := startInPlaceWakeBus(t)
	otherPaneEnv := append(append([]string{}, env...), "HERDR_PANE_ID=w1:p2")
	execCalled := false
	ctx := withCmdHooks(context.Background(), cmdHooks{
		wakeExec: func(string, []string, []string) error {
			execCalled = true
			return nil
		},
	})

	var stdout, stderr bytes.Buffer
	code := run(ctx, []string{"wake", "ops/x"}, otherPaneEnv, strings.NewReader(""), &stdout, &stderr)
	if code != 0 || !strings.Contains(stdout.String(), "woke ops/x") {
		t.Fatalf("wake from other pane = %d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
	if execCalled {
		t.Fatal("wakeExec called when waking a different pane")
	}
	if waker.count() != 1 {
		t.Fatalf("daemon waker ran %d times, want 1", waker.count())
	}
}

func TestWakeLookPathEnvAndSetEnv(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	bin := filepath.Join(dir, "fake-claude")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	nonExec := filepath.Join(dir, "plain")
	if err := os.WriteFile(nonExec, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	env := []string{"PATH=" + dir, "PWD=/old"}

	got, err := lookPathEnv("fake-claude", env)
	if err != nil || got != bin {
		t.Fatalf("lookPathEnv(fake-claude) = %q, %v; want %q", got, err, bin)
	}
	if _, err := lookPathEnv("plain", env); err == nil {
		t.Fatal("lookPathEnv(plain) succeeded for non-executable file")
	}
	if got, err := lookPathEnv(bin, nil); err != nil || got != bin {
		t.Fatalf("lookPathEnv(abs) = %q, %v; want %q", got, err, bin)
	}
	if _, err := lookPathEnv(dir, nil); err == nil {
		t.Fatal("lookPathEnv(dir) succeeded for directory")
	}

	updated := setEnv(env, "PWD", "/src")
	if envGet(updated, "PWD") != "/src" || envGet(updated, "PATH") != dir {
		t.Fatalf("setEnv(replace) = %q", updated)
	}
	appended := setEnv([]string{"PATH=" + dir}, "PWD", "/src")
	if envGet(appended, "PWD") != "/src" {
		t.Fatalf("setEnv(append) = %q", appended)
	}
}
