package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chorong-sh/chorong/agentbus/internal/adapter"
	"github.com/chorong-sh/chorong/agentbus/internal/adapter/herdr"
	"github.com/chorong-sh/chorong/agentbus/internal/config"
	"github.com/chorong-sh/chorong/agentbus/internal/daemon"
	"github.com/chorong-sh/chorong/agentbus/internal/hibernate"
	"github.com/chorong-sh/chorong/agentbus/internal/lastturn"
	"github.com/chorong-sh/chorong/agentbus/internal/paths"
	"github.com/chorong-sh/chorong/pkg/herdrtest"
	"github.com/chorong-sh/chorong/pkg/procinfo"
)

// fakeRestartAdapter implements adapter.Adapter and hibernate.RestartPanes
// in memory for deterministic restart CLI tests.
type fakeRestartAdapter struct {
	mu          sync.Mutex
	agents      map[string]adapter.Agent
	paneHandles map[string]string
	screens     map[string]string
	procs       map[string]herdr.ProcessInfo
	deliveries  []string
	sentText    []string
	sentKeys    []string
	ran         []string
	onDeliver   func(handle, text string)
	onSendKeys  func(handle string, keys []string)
	onPaneRun   func(handle, cmd string) error
}

func (f *fakeRestartAdapter) Name() string { return "herdr" }

func (f *fakeRestartAdapter) Inventory(context.Context) ([]adapter.Agent, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]adapter.Agent, 0, len(f.agents))
	for _, a := range f.agents {
		out = append(out, a)
	}
	return out, nil
}

func (f *fakeRestartAdapter) Identify(_ context.Context, env []string) (string, error) {
	pane := envGet(env, "HERDR_PANE_ID")
	f.mu.Lock()
	defer f.mu.Unlock()
	if h, ok := f.paneHandles[pane]; ok {
		return h, nil
	}
	return "", fmt.Errorf("unknown pane %q", pane)
}

func (f *fakeRestartAdapter) State(_ context.Context, handle string) (adapter.State, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	ag, ok := f.agents[handle]
	if !ok {
		return adapter.StateGone, nil
	}
	return adapter.State(ag.Status), nil
}

func (f *fakeRestartAdapter) ComposerEmpty(context.Context, string) (bool, string, error) {
	return true, "", nil
}

func (f *fakeRestartAdapter) Deliver(_ context.Context, handle, text string) (adapter.Result, error) {
	f.mu.Lock()
	f.deliveries = append(f.deliveries, handle+": "+text)
	cb := f.onDeliver
	f.mu.Unlock()
	if cb != nil {
		cb(handle, text)
	}
	return adapter.ResultAccepted, nil
}

func (f *fakeRestartAdapter) SelfTest(context.Context) error { return nil }

func (f *fakeRestartAdapter) PaneAgent(_ context.Context, handle string) (adapter.Agent, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	pane := paneOfHandle(handle)
	for _, a := range f.agents {
		if a.PaneID == pane && handleMachineOf(a.Handle) == handleMachineOf(handle) {
			return a, true, nil
		}
	}
	return adapter.Agent{}, false, nil
}

func (f *fakeRestartAdapter) PaneProcessInfo(_ context.Context, handle string) (herdr.ProcessInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if info, ok := f.procs[paneOfHandle(handle)]; ok {
		return info, nil
	}
	return herdr.ProcessInfo{}, errors.New("pane_not_found")
}

func (f *fakeRestartAdapter) ReadScreen(_ context.Context, handle string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if s, ok := f.screens[paneOfHandle(handle)]; ok {
		return s, nil
	}
	return "", errors.New("screen not found")
}

func (f *fakeRestartAdapter) ReadLiveScreen(ctx context.Context, handle string) (string, error) {
	return f.ReadScreen(ctx, handle)
}

func (f *fakeRestartAdapter) PaneSendText(_ context.Context, handle, text string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sentText = append(f.sentText, handle+" "+text)
	return nil
}

func (f *fakeRestartAdapter) PaneSendKeys(_ context.Context, handle string, keys ...string) error {
	f.mu.Lock()
	f.sentKeys = append(f.sentKeys, handle+" "+strings.Join(keys, " "))
	cb := f.onSendKeys
	f.mu.Unlock()
	if cb != nil {
		cb(handle, keys)
	}
	return nil
}

func (f *fakeRestartAdapter) PaneRun(_ context.Context, handle, command string) error {
	f.mu.Lock()
	f.ran = append(f.ran, handle+" "+command)
	cb := f.onPaneRun
	f.mu.Unlock()
	if cb != nil {
		return cb(handle, command)
	}
	return nil
}

func paneOfHandle(h string) string {
	_, rest, _ := strings.Cut(h, ":")
	parts := strings.SplitN(rest, "/", 3)
	if len(parts) == 3 {
		return parts[2]
	}
	return h
}

func handleMachineOf(h string) string {
	_, rest, _ := strings.Cut(h, ":")
	m, _, _ := strings.Cut(rest, "/")
	return m
}

func emptyClaudeScreen() string {
	return "⏺ Done.\n" + hibRule + "\n❯ \n" + hibRule + "\n  [Opus] repo\n"
}

func emptyAgyScreen() string {
	return "● Done.\n" + hibRule + "\n> \n" + hibRule + "\n🤖 Gemini 4 Hydrogen (High)\n"
}

func newRestartEnv(t *testing.T, ad *fakeRestartAdapter, extra daemon.Config) ([]string, paths.Dirs) {
	t.Helper()
	env := []string{
		"XDG_RUNTIME_DIR=" + shortRuntime(t),
		"XDG_STATE_HOME=" + t.TempDir(),
		"HOME=" + t.TempDir(),
	}
	dirs, err := paths.FromEnv(env)
	if err != nil {
		t.Fatal(err)
	}
	cfg := extra
	cfg.Adapters = []adapter.Adapter{ad}
	if cfg.PollInterval == 0 {
		cfg.PollInterval = time.Hour
	}
	if cfg.RestartProcs == nil {
		cfg.RestartProcs = func(context.Context) ([]procinfo.Process, error) {
			return []procinfo.Process{
				p(1, 0, 3*mib, 5*time.Hour, "-zsh"),
				p(100, 1, 200*mib, 2*time.Hour, "claude"),
			}, nil
		}
	}
	if cfg.RestartCwd == nil {
		cfg.RestartCwd = func(context.Context, int) (string, error) { return "/elsewhere", nil }
	}
	stop := startDaemon(t, dirs, cfg)
	t.Cleanup(stop)
	return env, dirs
}

func TestRestartDryRunPrintsResolvedLaunchCommandWithPrefixFlags(t *testing.T) {
	t.Parallel()
	const bot = "herdr:local/s1/w1:p1"
	ad := &fakeRestartAdapter{
		agents: map[string]adapter.Agent{
			bot: {Handle: bot, PaneID: "w1:p1", Kind: "claude", Status: "idle", SessionID: "s1"},
		},
		paneHandles: map[string]string{"w1:p1": bot},
		screens:     map[string]string{"w1:p1": emptyClaudeScreen()},
		procs: map[string]herdr.ProcessInfo{
			"w1:p1": {
				ShellPID:                 1,
				ForegroundProcessGroupID: 100,
				ForegroundProcesses: []herdr.ForegroundProcess{
					{PID: 100, Name: "claude", Argv: []string{"claude", "--resume", "s1", "--model", "opus"}, Cwd: "/src/repo"},
				},
			},
		},
	}
	env, _ := newRestartEnv(t, ad, daemon.Config{
		Waker:           &hibernate.Waker{Panes: ad, Clock: hibernate.RealClock{}},
		WakeModelByName: []config.WakeModelRule{{Pattern: "team-a/*", Model: "sonnet"}},
		RestartLaunch: []config.RestartLaunchRule{
			{Pattern: "team-a/*", Flags: []string{"--settings", "~/.config/agents/team-a.json"}},
		},
	})
	mustCmd(t, []string{"register", "team-a/bot", "--when", "working"}, append(append([]string{}, env...), "HERDR_PANE_ID=w1:p1"))

	out, stderr := mustCmd(t, []string{"restart", "team-a/bot", "--fresh", "--dry-run"}, env)
	if stderr != "" {
		t.Fatalf("dry-run stderr = %q", stderr)
	}
	for _, want := range []string{
		"launch: cd '/src/repo' && ",
		"'--settings' ~/.config/agents/team-a.json",
		"'--model' 'sonnet'",
		"'read your brief and handoff note, then agentbus register team-a/bot'",
		"dry-run: would restart team-a/bot (" + bot + ")",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("dry-run stdout missing %q:\n%s", want, out)
		}
	}
	if len(ad.deliveries) != 0 || len(ad.sentText) != 0 || len(ad.sentKeys) != 0 || len(ad.ran) != 0 {
		t.Fatalf("dry-run mutated pane: deliveries=%q sentText=%q sentKeys=%q ran=%q", ad.deliveries, ad.sentText, ad.sentKeys, ad.ran)
	}
	listed, _ := mustCmd(t, []string{"list"}, env)
	if strings.Contains(listed, "parked") || strings.Contains(listed, "hibernated") {
		t.Fatalf("dry-run parked agent: %s", listed)
	}
}

func TestRestartDryRunAgy(t *testing.T) {
	t.Parallel()
	const bot = "herdr:local/s1/w1:p1"
	ad := &fakeRestartAdapter{
		agents: map[string]adapter.Agent{
			bot: {Handle: bot, PaneID: "w1:p1", Kind: "agy", Status: "idle", SessionID: "s1"},
		},
		paneHandles: map[string]string{"w1:p1": bot},
		screens:     map[string]string{"w1:p1": emptyAgyScreen()},
		procs: map[string]herdr.ProcessInfo{
			"w1:p1": {
				ShellPID:                 1,
				ForegroundProcessGroupID: 100,
				ForegroundProcesses: []herdr.ForegroundProcess{
					{PID: 100, Name: "agy", Argv: []string{"agy", "--resume", "s1", "--model", "gemini-3-pro", "--sandbox"}, Cwd: "/src/repo"},
				},
			},
		},
	}
	env, _ := newRestartEnv(t, ad, daemon.Config{
		Waker:           &hibernate.Waker{Panes: ad, Clock: hibernate.RealClock{}},
		WakeModelByName: []config.WakeModelRule{{Pattern: "team-a/*", Model: "gemini-3-flash"}},
		RestartLaunch: []config.RestartLaunchRule{
			{Pattern: "team-a/*", Flags: []string{"--settings", "~/.config/agents/team-a.json"}},
		},
	})
	mustCmd(t, []string{"register", "team-a/bot", "--when", "working"}, append(append([]string{}, env...), "HERDR_PANE_ID=w1:p1"))

	out, stderr := mustCmd(t, []string{"restart", "team-a/bot", "--fresh", "--dry-run"}, env)
	if stderr != "" {
		t.Fatalf("dry-run stderr = %q", stderr)
	}
	for _, want := range []string{
		"launch: cd '/src/repo' && ",
		"'agy'",
		"'--sandbox'",
		"'--settings' ~/.config/agents/team-a.json",
		"'--model' 'gemini-3-flash'",
		"'--prompt-interactive' 'read your brief and handoff note, then agentbus register team-a/bot'",
		"dry-run: would restart team-a/bot (" + bot + ")",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("dry-run stdout missing %q:\n%s", want, out)
		}
	}

	outResume, stderrResume := mustCmd(t, []string{"restart", "team-a/bot", "--resume", "--dry-run"}, env)
	if stderrResume != "" {
		t.Fatalf("resume dry-run stderr = %q", stderrResume)
	}
	if !strings.Contains(outResume, "launch: cd '/src/repo' && 'agy' '--resume' 's1' '--model' 'gemini-3-flash' '--sandbox'") {
		t.Errorf("resume dry-run stdout = %q", outResume)
	}
}

func TestRestartFailedParkCheckStopsBeforeAnyChange(t *testing.T) {
	t.Parallel()
	const bot = "herdr:local/s1/w1:p1"
	ad := &fakeRestartAdapter{
		agents: map[string]adapter.Agent{
			bot: {Handle: bot, PaneID: "w1:p1", Kind: "claude", Status: "idle", SessionID: "s1"},
		},
		paneHandles: map[string]string{"w1:p1": bot},
		screens:     map[string]string{"w1:p1": "⏺ Done.\n" + hibRule + "\n❯ unsent draft\n" + hibRule + "\n"},
		procs: map[string]herdr.ProcessInfo{
			"w1:p1": {
				ShellPID:                 1,
				ForegroundProcessGroupID: 100,
				ForegroundProcesses: []herdr.ForegroundProcess{
					{PID: 100, Name: "claude", Argv: []string{"claude"}, Cwd: "/src/repo"},
				},
			},
		},
	}
	env, _ := newRestartEnv(t, ad, daemon.Config{
		Waker: &hibernate.Waker{Panes: ad, Clock: hibernate.RealClock{}},
	})
	mustCmd(t, []string{"register", "ops/x", "--when", "working"}, append(append([]string{}, env...), "HERDR_PANE_ID=w1:p1"))

	code, _, stderr := runCmd([]string{"restart", "ops/x", "--no-handoff"}, env)
	if code != 1 {
		t.Fatalf("code = %d, want 1; stderr = %q", code, stderr)
	}
	if !strings.Contains(stderr, "unsent text in the composer") {
		t.Fatalf("stderr = %q, want failed check named", stderr)
	}
	if len(ad.sentText) != 0 || len(ad.sentKeys) != 0 || len(ad.ran) != 0 {
		t.Fatalf("failed park check mutated pane: sentText=%q sentKeys=%q ran=%q", ad.sentText, ad.sentKeys, ad.ran)
	}
	listed, _ := mustCmd(t, []string{"list"}, env)
	if strings.Contains(listed, "parked") || strings.Contains(listed, "hibernated") {
		t.Fatalf("failed park check parked agent: %s", listed)
	}
}

func TestRestartFreshHandoffResendsUnreadAndDeliversParkedMessages(t *testing.T) {
	t.Parallel()
	const (
		oldBot  = "herdr:local/s1/w1:p1"
		newBot  = "herdr:local/s2/w1:p1"
		senderA = "herdr:local/s9/w1:p2"
		senderB = "herdr:local/s9/w1:p3"
		senderC = "herdr:local/s9/w1:p4"
	)

	var (
		mu       sync.Mutex
		env      []string
		readID   string
		unreadID string
		parkedID string
		turns    []lastturn.Turn
	)

	ad := &fakeRestartAdapter{
		agents: map[string]adapter.Agent{
			oldBot:  {Handle: oldBot, PaneID: "w1:p1", Kind: "claude", Status: "idle", SessionID: "s1"},
			senderA: {Handle: senderA, PaneID: "w1:p2", Kind: "claude", Status: "idle", SessionID: "s9"},
			senderB: {Handle: senderB, PaneID: "w1:p3", Kind: "claude", Status: "idle", SessionID: "s9"},
			senderC: {Handle: senderC, PaneID: "w1:p4", Kind: "claude", Status: "idle", SessionID: "s9"},
		},
		paneHandles: map[string]string{
			"w1:p1": oldBot,
			"w1:p2": senderA,
			"w1:p3": senderB,
			"w1:p4": senderC,
		},
		screens: map[string]string{"w1:p1": emptyClaudeScreen()},
		procs: map[string]herdr.ProcessInfo{
			"w1:p1": {
				ShellPID:                 1,
				ForegroundProcessGroupID: 100,
				ForegroundProcesses: []herdr.ForegroundProcess{
					{PID: 100, Name: "claude", Argv: []string{"claude", "--model", "opus"}, Cwd: "/src/repo"},
				},
			},
		},
	}

	ad.onDeliver = func(handle, text string) {
		if handle != oldBot || !strings.Contains(text, hibernate.DefaultHandoffRequest) {
			return
		}
		// Extract handoff message id from "[agentbus m-xxxx from ..."
		_, after, ok := strings.Cut(text, "[agentbus ")
		if !ok {
			return
		}
		handoffID, _, _ := strings.Cut(after, " ")
		go func() {
			mu.Lock()
			base := append([]string(nil), env...)
			mu.Unlock()
			// Two messages arrive after the handoff request:
			// 1. senderA's message gets an assistant turn in the old session.
			// 2. senderB's message has NO assistant turn in the old session.
			idRead, _ := sendID(t, append(append([]string{}, base...), "HERDR_PANE_ID=w1:p2"), "team-a/bot", "read before stop")
			idUnread, _ := sendID(t, append(append([]string{}, base...), "HERDR_PANE_ID=w1:p3"), "team-a/bot", "unread just before stop")
			mu.Lock()
			readID = idRead
			unreadID = idUnread
			turns = []lastturn.Turn{
				{Role: "user", Text: "[agentbus " + idRead + " from sender/a]\nread before stop"},
				{Role: "assistant", Text: "got it"},
				{Role: "user", Text: "[agentbus " + idUnread + " from sender/b]\nunread just before stop"},
			}
			mu.Unlock()
			// Reply "done" to the handoff request.
			mustCmd(t, []string{"reply", handoffID, "done"}, append(append([]string{}, base...), "HERDR_PANE_ID=w1:p1"))
		}()
	}

	ad.onSendKeys = func(handle string, _ []string) {
		if handle != oldBot {
			return
		}
		// Agent exits to shell.
		ad.mu.Lock()
		delete(ad.agents, oldBot)
		ad.procs["w1:p1"] = herdr.ProcessInfo{
			ShellPID:                 1,
			ForegroundProcessGroupID: 1,
			ForegroundProcesses:      []herdr.ForegroundProcess{{PID: 1, Name: "zsh", Argv: []string{"-zsh"}, Cwd: "/src/repo"}},
		}
		ad.mu.Unlock()
	}

	ad.onPaneRun = func(handle, command string) error {
		if handle != oldBot {
			return nil
		}
		if strings.HasPrefix(command, "printf ") {
			// While parked, senderC sends a message that should queue as parked.
			mu.Lock()
			base := append([]string(nil), env...)
			mu.Unlock()
			id, state := sendID(t, append(append([]string{}, base...), "HERDR_PANE_ID=w1:p4"), "team-a/bot", "arrived while parked")
			if state != "held: parked" {
				t.Errorf("parked message state = %q, want held: parked", state)
			}
			mu.Lock()
			parkedID = id
			mu.Unlock()
			return nil
		}
		// Fresh launch command: start new session s2 and register team-a/bot.
		go func() {
			ad.mu.Lock()
			ad.agents[newBot] = adapter.Agent{Handle: newBot, PaneID: "w1:p1", Kind: "claude", Status: "idle", SessionID: "s2"}
			ad.paneHandles["w1:p1"] = newBot
			ad.mu.Unlock()
			mu.Lock()
			base := append([]string(nil), env...)
			mu.Unlock()
			mustCmd(t, []string{"register", "team-a/bot", "--when", "fresh session"}, append(append([]string{}, base...), "HERDR_PANE_ID=w1:p1"))
		}()
		return nil
	}

	env, _ = newRestartEnv(t, ad, daemon.Config{
		Waker: &hibernate.Waker{Panes: ad, Clock: hibernate.RealClock{}},
		RestartLaunch: []config.RestartLaunchRule{
			{Pattern: "team-a/*", Flags: []string{"--settings", "~/.config/agents/team-a.json"}},
		},
		Transcript: func(ag adapter.Agent) ([]lastturn.Turn, bool) {
			if ag.SessionID != "s1" {
				return nil, false
			}
			mu.Lock()
			defer mu.Unlock()
			return append([]lastturn.Turn(nil), turns...), true
		},
	})

	mustCmd(t, []string{"register", "team-a/bot", "--when", "old session"}, append(append([]string{}, env...), "HERDR_PANE_ID=w1:p1"))
	mustCmd(t, []string{"register", "sender/a", "--when", "a"}, append(append([]string{}, env...), "HERDR_PANE_ID=w1:p2"))
	mustCmd(t, []string{"register", "sender/b", "--when", "b"}, append(append([]string{}, env...), "HERDR_PANE_ID=w1:p3"))
	mustCmd(t, []string{"register", "sender/c", "--when", "c"}, append(append([]string{}, env...), "HERDR_PANE_ID=w1:p4"))

	out, stderr := mustCmd(t, []string{"restart", "team-a/bot", "--fresh", "--handoff-timeout", "10s"}, env)
	if stderr != "" {
		t.Fatalf("stderr = %q", stderr)
	}

	mu.Lock()
	gotRead, gotUnread, gotParked := readID, unreadID, parkedID
	mu.Unlock()

	for _, want := range []string{
		"launch: cd '/src/repo' && ",
		"'--settings' ~/.config/agents/team-a.json",
		"restarted team-a/bot: " + oldBot + " -> " + newBot,
		"delivered to new holder:\n  " + gotParked + "  from sender/c",
		"resent:\n  " + gotUnread + " -> ",
		"from sender/b (delivered)",
		"still held:\n  (none)",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("stdout missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, gotRead) {
		t.Errorf("already-read message %s should not be resent:\n%s", gotRead, out)
	}

	// Verify the resent message was actually delivered to newBot with resend_of.
	ad.mu.Lock()
	deliveries := append([]string(nil), ad.deliveries...)
	ad.mu.Unlock()
	foundResent := false
	for _, d := range deliveries {
		if strings.HasPrefix(d, newBot+": ") && strings.Contains(d, "resend of "+gotUnread) && strings.Contains(d, "unread just before stop") {
			foundResent = true
		}
	}
	if !foundResent {
		t.Fatalf("resent message not delivered to %s; deliveries = %q", newBot, deliveries)
	}
}

func TestRestartFailureAfterParkingLeavesAgentParkedAndPrintsNextCommand(t *testing.T) {
	t.Parallel()
	t.Run("resume", func(t *testing.T) {
		t.Parallel()
		const bot = "herdr:local/s1/w1:p1"
		ad := &fakeRestartAdapter{
			agents:      map[string]adapter.Agent{bot: {Handle: bot, PaneID: "w1:p1", Kind: "claude", Status: "idle", SessionID: "s1"}},
			paneHandles: map[string]string{"w1:p1": bot},
			screens:     map[string]string{"w1:p1": emptyClaudeScreen()},
			procs: map[string]herdr.ProcessInfo{
				"w1:p1": {
					ShellPID:                 1,
					ForegroundProcessGroupID: 100,
					ForegroundProcesses:      []herdr.ForegroundProcess{{PID: 100, Name: "claude", Argv: []string{"claude"}, Cwd: "/src"}},
				},
			},
		}
		ad.onSendKeys = func(string, []string) {
			ad.mu.Lock()
			delete(ad.agents, bot)
			ad.procs["w1:p1"] = herdr.ProcessInfo{
				ShellPID:                 1,
				ForegroundProcessGroupID: 1,
				ForegroundProcesses:      []herdr.ForegroundProcess{{PID: 1, Name: "zsh", Argv: []string{"-zsh"}, Cwd: "/src"}},
			}
			ad.mu.Unlock()
		}
		waker := &cmdWaker{err: errors.New("pane run failed")}
		env, _ := newRestartEnv(t, ad, daemon.Config{Waker: waker})
		mustCmd(t, []string{"register", "ops/x", "--when", "working"}, append(append([]string{}, env...), "HERDR_PANE_ID=w1:p1"))

		code, stdout, stderr := runCmd([]string{"restart", "ops/x", "--no-handoff"}, env)
		if code != 1 {
			t.Fatalf("code = %d, want 1; stdout=%q stderr=%q", code, stdout, stderr)
		}
		if !strings.Contains(stdout, "launch: cd '/src' && 'claude' '--resume' 's1'") {
			t.Errorf("stdout = %q, want launch command", stdout)
		}
		if !strings.Contains(stderr, "ops/x stays parked; next: agentbus wake ops/x") {
			t.Errorf("stderr = %q, want next command", stderr)
		}
		listed, _ := mustCmd(t, []string{"list"}, env)
		if !strings.Contains(listed, "parked") {
			t.Fatalf("agent should stay parked, list = %q", listed)
		}
	})

	t.Run("fresh", func(t *testing.T) {
		t.Parallel()
		const bot = "herdr:local/s1/w1:p1"
		ad := &fakeRestartAdapter{
			agents:      map[string]adapter.Agent{bot: {Handle: bot, PaneID: "w1:p1", Kind: "claude", Status: "idle", SessionID: "s1"}},
			paneHandles: map[string]string{"w1:p1": bot},
			screens:     map[string]string{"w1:p1": emptyClaudeScreen()},
			procs: map[string]herdr.ProcessInfo{
				"w1:p1": {
					ShellPID:                 1,
					ForegroundProcessGroupID: 100,
					ForegroundProcesses:      []herdr.ForegroundProcess{{PID: 100, Name: "claude", Argv: []string{"claude"}, Cwd: "/src"}},
				},
			},
		}
		ad.onSendKeys = func(string, []string) {
			ad.mu.Lock()
			delete(ad.agents, bot)
			ad.procs["w1:p1"] = herdr.ProcessInfo{
				ShellPID:                 1,
				ForegroundProcessGroupID: 1,
				ForegroundProcesses:      []herdr.ForegroundProcess{{PID: 1, Name: "zsh", Argv: []string{"-zsh"}, Cwd: "/src"}},
			}
			ad.mu.Unlock()
		}
		ad.onPaneRun = func(_ string, cmd string) error {
			if strings.HasPrefix(cmd, "printf ") {
				return nil
			}
			return errors.New("herdr pane run exploded")
		}
		env, _ := newRestartEnv(t, ad, daemon.Config{Waker: &cmdWaker{}})
		mustCmd(t, []string{"register", "ops/x", "--when", "working"}, append(append([]string{}, env...), "HERDR_PANE_ID=w1:p1"))

		code, stdout, stderr := runCmd([]string{"restart", "ops/x", "--fresh", "--no-handoff"}, env)
		if code != 1 {
			t.Fatalf("code = %d, want 1; stdout=%q stderr=%q", code, stdout, stderr)
		}
		if !strings.Contains(stdout, "launch: cd '/src' && 'claude'") {
			t.Errorf("stdout = %q, want launch command", stdout)
		}
		if !strings.Contains(stderr, "ops/x stays parked; next: cd '/src' && 'claude'") {
			t.Errorf("stderr = %q, want fresh launch command as next command", stderr)
		}
		listed, _ := mustCmd(t, []string{"list"}, env)
		if !strings.Contains(listed, "parked") {
			t.Fatalf("agent should stay parked, list = %q", listed)
		}
	})
}

func TestRestartRemoteHandleUsesRemotePath(t *testing.T) {
	t.Parallel()
	base := []string{
		"XDG_RUNTIME_DIR=" + shortRuntime(t),
		"XDG_STATE_HOME=" + t.TempDir(),
		"HOME=" + t.TempDir(),
	}
	fakeHerdr := herdrtest.InstallInEnv(t, &base)
	fakeHerdr.Write("local.agents", `{"result":{"agents":[]}}`)
	fakeHerdr.Write("m2.agents", `{"result":{"agents":[{"pane_id":"w2:p3","tab_id":"w2:t1","agent":"claude","agent_status":"idle","terminal_title":"remote","focused":false,"agent_session":{"value":"s1"}}]}}`)
	fakeHerdr.Write("m2.screen", emptyClaudeScreen())
	fakeHerdr.Write("m2.process-info.w2:p3", `{"result":{"process_info":{"shell_pid":1,"foreground_process_group_id":100,"foreground_processes":[{"pid":100,"name":"claude","argv":["claude","--model","opus"],"cwd":"/remote/repo"}]}}}`)
	fakeHerdr.Write("m2.after-keys.w2:p3", processInfoJSON("w2:p3", 1))

	dirs, err := paths.FromEnv(base)
	if err != nil {
		t.Fatal(err)
	}
	ad := &herdr.Adapter{
		Machines:     []string{"m2"},
		Timeout:      5 * time.Second,
		Env:          base,
		AgentSockets: func(context.Context) []string { return nil },
	}
	waker := &cmdWaker{}
	stop := startDaemon(t, dirs, daemon.Config{
		Adapters:     []adapter.Adapter{ad},
		PollInterval: time.Hour,
		Waker:        waker,
	})
	t.Cleanup(stop)

	const remoteHandle = "herdr:m2/s1/w2:p3"
	out, stderr := mustCmd(t, []string{"restart", remoteHandle, "--no-handoff"}, base)
	if stderr != "" {
		t.Fatalf("remote restart stderr = %q", stderr)
	}
	if !strings.Contains(out, "launch: cd '/remote/repo' && 'claude' '--resume' 's1' '--model' 'opus'") {
		t.Errorf("stdout = %q", out)
	}
	if !strings.Contains(out, "restarted "+remoteHandle+": "+remoteHandle+" -> "+remoteHandle) {
		t.Errorf("stdout = %q", out)
	}
	argv := fakeHerdr.Argv()
	for _, want := range []string{
		"--machine m2 agent list",
		"--machine m2 pane process-info --pane w2:p3",
		"--machine m2 agent read w2:p3 --source visible",
		"--machine m2 pane send-text w2:p3 /exit",
		"--machine m2 pane send-keys w2:p3 enter",
		"--machine m2 pane run w2:p3 printf",
	} {
		if !textsContain(argv, want) {
			t.Errorf("remote herdr calls missing %q; got:\n%s", want, strings.Join(argv, "\n"))
		}
	}
	if waker.count() != 1 || waker.recs[0].Handle != remoteHandle {
		t.Fatalf("waker recs = %+v, want 1 wake for %s", waker.recs, remoteHandle)
	}

	// Unreachable remote machine fails BEFORE parking and names the step.
	fakeHerdr.Write("m2.down", "")
	code, _, stderr := runCmd([]string{"restart", "w2:p3", "--machine", "m2", "--no-handoff"}, base)
	if code != 1 || !strings.Contains(stderr, "park:") {
		t.Fatalf("unreachable remote = %d %q, want exit 1 naming step before parking", code, stderr)
	}
}

func TestRestartRunsOnHubInHubMode(t *testing.T) {
	t.Parallel()
	if !tunnelCommands["restart"] || localCommands["restart"] {
		t.Fatal("restart must go to the hub's daemon in hub mode")
	}
}

func TestRestartUsage(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{
		{"restart"},
		{"restart", "a", "b"},
		{"restart", "ops/x", "--fresh", "--resume"},
		{"restart", "ops/x", "--handoff-timeout", "0s"},
		{"restart", "ops/x", "--model", "-bad"},
		{"restart", "--bogus"},
	} {
		if code, _, stderr := runCmd(args, nil); code != 2 || !strings.Contains(stderr, "usage: agentbus restart") {
			t.Errorf("%q = %d %q, want 2 with usage", args, code, stderr)
		}
	}
}

func TestRestartNoResendOnlyListsUnreadMessages(t *testing.T) {
	t.Parallel()
	const (
		oldBot  = "herdr:local/s1/w1:p1"
		newBot  = "herdr:local/s2/w1:p1"
		senderA = "herdr:local/s9/w1:p2"
	)
	var (
		mu       sync.Mutex
		env      []string
		unreadID string
	)
	ad := &fakeRestartAdapter{
		agents: map[string]adapter.Agent{
			oldBot:  {Handle: oldBot, PaneID: "w1:p1", Kind: "claude", Status: "idle", SessionID: "s1"},
			senderA: {Handle: senderA, PaneID: "w1:p2", Kind: "claude", Status: "idle", SessionID: "s9"},
		},
		paneHandles: map[string]string{"w1:p1": oldBot, "w1:p2": senderA},
		screens:     map[string]string{"w1:p1": emptyClaudeScreen()},
		procs: map[string]herdr.ProcessInfo{
			"w1:p1": {
				ShellPID:                 1,
				ForegroundProcessGroupID: 100,
				ForegroundProcesses:      []herdr.ForegroundProcess{{PID: 100, Name: "claude", Argv: []string{"claude"}, Cwd: "/src"}},
			},
		},
	}
	ad.onDeliver = func(handle, text string) {
		if handle != oldBot || !strings.Contains(text, hibernate.DefaultHandoffRequest) {
			return
		}
		_, after, ok := strings.Cut(text, "[agentbus ")
		if !ok {
			return
		}
		handoffID, _, _ := strings.Cut(after, " ")
		go func() {
			mu.Lock()
			base := append([]string(nil), env...)
			mu.Unlock()
			idUnread, _ := sendID(t, append(append([]string{}, base...), "HERDR_PANE_ID=w1:p2"), "ops/x", "missed")
			mu.Lock()
			unreadID = idUnread
			mu.Unlock()
			mustCmd(t, []string{"reply", handoffID, "done"}, append(append([]string{}, base...), "HERDR_PANE_ID=w1:p1"))
		}()
	}
	ad.onSendKeys = func(string, []string) {
		ad.mu.Lock()
		delete(ad.agents, oldBot)
		ad.procs["w1:p1"] = herdr.ProcessInfo{
			ShellPID:                 1,
			ForegroundProcessGroupID: 1,
			ForegroundProcesses:      []herdr.ForegroundProcess{{PID: 1, Name: "zsh", Argv: []string{"-zsh"}, Cwd: "/src"}},
		}
		ad.mu.Unlock()
	}
	ad.onPaneRun = func(_ string, cmd string) error {
		if strings.HasPrefix(cmd, "printf ") {
			return nil
		}
		go func() {
			ad.mu.Lock()
			ad.agents[newBot] = adapter.Agent{Handle: newBot, PaneID: "w1:p1", Kind: "claude", Status: "idle", SessionID: "s2"}
			ad.paneHandles["w1:p1"] = newBot
			ad.mu.Unlock()
			mu.Lock()
			base := append([]string(nil), env...)
			mu.Unlock()
			mustCmd(t, []string{"register", "ops/x", "--when", "fresh"}, append(append([]string{}, base...), "HERDR_PANE_ID=w1:p1"))
		}()
		return nil
	}
	env, _ = newRestartEnv(t, ad, daemon.Config{
		Waker: &hibernate.Waker{Panes: ad, Clock: hibernate.RealClock{}},
		Transcript: func(ag adapter.Agent) ([]lastturn.Turn, bool) {
			if ag.SessionID == "s1" {
				return []lastturn.Turn{}, true
			}
			return nil, false
		},
	})
	mustCmd(t, []string{"register", "ops/x", "--when", "old"}, append(append([]string{}, env...), "HERDR_PANE_ID=w1:p1"))
	mustCmd(t, []string{"register", "sender/a", "--when", "a"}, append(append([]string{}, env...), "HERDR_PANE_ID=w1:p2"))

	out, stderr := mustCmd(t, []string{"restart", "ops/x", "--fresh", "--no-resend", "--handoff-timeout", "10s"}, env)
	if stderr != "" {
		t.Fatalf("stderr = %q", stderr)
	}
	mu.Lock()
	gotUnread := unreadID
	mu.Unlock()
	wantLine := "resent:\n  " + gotUnread + "  from sender/a (not resent)"
	if !strings.Contains(out, wantLine) {
		t.Fatalf("stdout missing %q:\n%s", wantLine, out)
	}
	ad.mu.Lock()
	deliveries := append([]string(nil), ad.deliveries...)
	ad.mu.Unlock()
	for _, d := range deliveries {
		if strings.HasPrefix(d, newBot+": ") && strings.Contains(d, "missed") {
			t.Fatalf("--no-resend still delivered resent message: %q", d)
		}
	}
}

func TestRestartRefusesOwnPaneBeforeParking(t *testing.T) {
	t.Parallel()
	const bot = "herdr:local/s1/w1:p1"
	ad := &fakeRestartAdapter{
		agents:      map[string]adapter.Agent{bot: {Handle: bot, PaneID: "w1:p1", Kind: "claude", Status: "idle", SessionID: "s1"}},
		paneHandles: map[string]string{"w1:p1": bot},
		screens:     map[string]string{"w1:p1": emptyClaudeScreen()},
		procs: map[string]herdr.ProcessInfo{
			"w1:p1": {
				ShellPID:                 1,
				ForegroundProcessGroupID: 100,
				ForegroundProcesses:      []herdr.ForegroundProcess{{PID: 100, Name: "claude", Argv: []string{"claude"}, Cwd: "/src"}},
			},
		},
	}
	env, _ := newRestartEnv(t, ad, daemon.Config{Waker: &cmdWaker{}})
	inPaneEnv := append(append([]string{}, env...), "HERDR_PANE_ID=w1:p1")
	mustCmd(t, []string{"register", "ops/x", "--when", "working"}, inPaneEnv)

	code, _, stderr := runCmd([]string{"restart", "ops/x", "--no-handoff"}, inPaneEnv)
	if code != 1 || !strings.Contains(stderr, "from its own pane") {
		t.Fatalf("self-restart = %d %q", code, stderr)
	}
	if len(ad.sentText) != 0 || len(ad.sentKeys) != 0 {
		t.Fatalf("self-restart mutated pane")
	}
}

func TestRestartRemoteMachineFlagWithPaneID(t *testing.T) {
	t.Parallel()
	base := []string{
		"XDG_RUNTIME_DIR=" + shortRuntime(t),
		"XDG_STATE_HOME=" + t.TempDir(),
		"HOME=" + t.TempDir(),
	}
	fakeHerdr := herdrtest.InstallInEnv(t, &base)
	fakeHerdr.Write("local.agents", `{"result":{"agents":[]}}`)
	fakeHerdr.Write("m2.agents", `{"result":{"agents":[{"pane_id":"w2:p3","tab_id":"w2:t1","agent":"claude","agent_status":"idle","terminal_title":"remote","focused":false,"agent_session":{"value":"s1"}}]}}`)
	fakeHerdr.Write("m2.screen", emptyClaudeScreen())
	fakeHerdr.Write("m2.process-info.w2:p3", `{"result":{"process_info":{"shell_pid":1,"foreground_process_group_id":100,"foreground_processes":[{"pid":100,"name":"claude","argv":["claude"],"cwd":"/remote/repo"}]}}}`)
	fakeHerdr.Write("m2.after-keys.w2:p3", processInfoJSON("w2:p3", 1))

	dirs, err := paths.FromEnv(base)
	if err != nil {
		t.Fatal(err)
	}
	ad := &herdr.Adapter{
		Machines:     []string{"m2"},
		Timeout:      5 * time.Second,
		Env:          base,
		AgentSockets: func(context.Context) []string { return nil },
	}
	waker := &cmdWaker{}
	stop := startDaemon(t, dirs, daemon.Config{
		Adapters:     []adapter.Adapter{ad},
		PollInterval: time.Hour,
		Waker:        waker,
	})
	t.Cleanup(stop)

	out, stderr := mustCmd(t, []string{"restart", "w2:p3", "--machine", "m2", "--model", "haiku", "--no-handoff"}, base)
	if stderr != "" {
		t.Fatalf("stderr = %q", stderr)
	}
	if !strings.Contains(out, "launch: cd '/remote/repo' && 'claude' '--resume' 's1' '--model' 'haiku'") {
		t.Fatalf("stdout = %q", out)
	}
	if waker.count() != 1 || waker.models[0] != "haiku" {
		t.Fatalf("waker models = %q", waker.models)
	}
}

func TestRestartCodexPreservesSessionWithNoHandoffOrReplay(t *testing.T) {
	const session = "01900000-1111-7aaa-8bbb-000000000001"
	const pane = "w1:p1"
	const handle = "herdr:local/" + session + "/" + pane
	const screen = "\x1b[48;5;24m    \x1b[0m\n" +
		"\x1b[48;5;24m› \x1b[2mAsk Codex to do anything\x1b[0m\n" +
		"\x1b[48;5;24m    \x1b[0m\n? for shortcuts"
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	cwd := t.TempDir()
	dir := filepath.Join(home, "sessions", "2026", "12", "12")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	data := fmt.Sprintf(`{"type":"session_meta","payload":{"id":%q,"source":"cli","cwd":%q}}
{"type":"event_msg","payload":{"type":"task_started","turn_id":"t1"}}
{"type":"event_msg","payload":{"type":"task_complete","turn_id":"t1"}}
`, session, cwd)
	if err := os.WriteFile(filepath.Join(dir, "rollout-fixture-"+session+".jsonl"), []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	agent := adapter.Agent{Handle: handle, PaneID: pane, Kind: "codex", Status: "idle", SessionID: session, StateSeq: 11}
	proc := herdr.ForegroundProcess{PID: 100, Name: "codex", Cwd: cwd, Argv: []string{
		"codex", "--no-daemon", "-c", `model_reasoning_effort="low"`, "--sandbox=read-only", "--", "do not replay",
	}}
	original := herdr.ProcessInfo{ShellPID: 1, ForegroundProcessGroupID: 100, ForegroundProcesses: []herdr.ForegroundProcess{proc}}
	ad := &fakeRestartAdapter{
		agents: map[string]adapter.Agent{handle: agent}, paneHandles: map[string]string{pane: handle},
		screens: map[string]string{pane: screen}, procs: map[string]herdr.ProcessInfo{pane: original},
	}
	ad.onSendKeys = func(_ string, _ []string) {
		ad.mu.Lock()
		defer ad.mu.Unlock()
		delete(ad.agents, handle)
		ad.procs[pane] = herdr.ProcessInfo{ShellPID: 1, ForegroundProcessGroupID: 1}
	}
	ad.onPaneRun = func(_ string, cmd string) error {
		if !strings.Contains(cmd, "'resume'") {
			return nil
		}
		args, err := hibernate.ResumeArgv("codex", proc.Argv, session, "keep")
		if err != nil {
			return err
		}
		ad.mu.Lock()
		defer ad.mu.Unlock()
		ad.agents[handle] = agent
		ad.procs[pane] = herdr.ProcessInfo{
			ShellPID: 1, ForegroundProcessGroupID: 101,
			ForegroundProcesses: []herdr.ForegroundProcess{{PID: 101, Name: "codex", Cwd: cwd, Argv: args}},
		}
		return nil
	}
	env, _ := newRestartEnv(t, ad, daemon.Config{Waker: &hibernate.Waker{Panes: ad, Clock: hibernate.RealClock{}, Timeout: time.Second}})
	mustCmd(t, []string{"register", "codex-fixture", "--when", "stage 4"}, append(append([]string{}, env...), "HERDR_PANE_ID="+pane))
	out, stderr := mustCmd(t, []string{"restart", "codex-fixture", "--no-handoff", "--no-resend"}, env)
	ad.mu.Lock()
	defer ad.mu.Unlock()
	if stderr != "" || !strings.Contains(out, "'"+session+"'") || strings.Contains(out, "do not replay") {
		t.Fatalf("restart stdout = %s stderr = %s", out, stderr)
	}
	if !slices.Equal(ad.sentKeys, []string{handle + " ctrl+d"}) || len(ad.sentText) != 0 || len(ad.deliveries) != 0 {
		t.Fatalf("restart keys=%v text=%v deliveries=%v", ad.sentKeys, ad.sentText, ad.deliveries)
	}
}
