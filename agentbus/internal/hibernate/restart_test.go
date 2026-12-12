package hibernate

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/chorong-sh/chorong/agentbus/internal/adapter"
	"github.com/chorong-sh/chorong/agentbus/internal/adapter/herdr"
	"github.com/chorong-sh/chorong/agentbus/internal/config"
)

func TestResolveLaunchFlagsExactAndPrefix(t *testing.T) {
	rules := []config.RestartLaunchRule{
		{Pattern: "team-a/*", Flags: []string{"--settings", "~/.config/agents/team-a.json"}},
		{Pattern: "team-a/special", Flags: []string{"--settings", "~/.config/agents/special.json"}},
		{Pattern: "x/y", Flags: []string{"--permission-mode", "plan"}},
	}

	gotPrefix := ResolveLaunchFlags(rules, "team-a/worker", "herdr:local/s1/w1:p1")
	wantPrefix := []string{"--settings", "~/.config/agents/team-a.json"}
	if !slices.Equal(gotPrefix, wantPrefix) {
		t.Fatalf("prefix flags = %q, want %q", gotPrefix, wantPrefix)
	}

	// Exact rule wins over an earlier wildcard rule.
	gotExact := ResolveLaunchFlags(rules, "team-a/special")
	wantExact := []string{"--settings", "~/.config/agents/special.json"}
	if !slices.Equal(gotExact, wantExact) {
		t.Fatalf("exact flags = %q, want %q", gotExact, wantExact)
	}

	gotXY := ResolveLaunchFlags(rules, "x/y")
	wantXY := []string{"--permission-mode", "plan"}
	if !slices.Equal(gotXY, wantXY) {
		t.Fatalf("x/y flags = %q, want %q", gotXY, wantXY)
	}

	if gotNone := ResolveLaunchFlags(rules, "other/bot"); len(gotNone) != 0 {
		t.Fatalf("unmatched flags = %q, want empty", gotNone)
	}
}

func TestResolveFreshModelPrecedence(t *testing.T) {
	rec := Record{Kind: "claude", Argv: []string{"claude", "--model", "opus"}}
	rules := []config.WakeModelRule{
		{Pattern: "team-a/*", Model: "sonnet"},
		{Pattern: "ops/*", Model: WakeModelKeep},
	}

	if got := ResolveFreshModel("haiku", rules, rec, "team-a/bot"); got != "haiku" {
		t.Fatalf("override = %q, want haiku", got)
	}
	if got := ResolveFreshModel(WakeModelKeep, rules, rec, "team-a/bot"); got != "opus" {
		t.Fatalf("override keep = %q, want opus", got)
	}
	if got := ResolveFreshModel("", rules, rec, "team-a/bot"); got != "sonnet" {
		t.Fatalf("by_name = %q, want sonnet", got)
	}
	if got := ResolveFreshModel("", rules, rec, "ops/bot"); got != "opus" {
		t.Fatalf("by_name keep = %q, want opus", got)
	}
	if got := ResolveFreshModel("", rules, rec, "other/bot"); got != "opus" {
		t.Fatalf("record fallback = %q, want opus", got)
	}
}

func TestFreshCommandAndArgv(t *testing.T) {
	rec := Record{
		Kind: "claude",
		Cwd:  "/src/repo",
		Argv: []string{"claude", "--resume", "s1", "--settings", "/old.json", "--dangerously-skip-permissions", "--model", "opus", "old prompt"},
	}
	flags := []string{"--settings", "~/.config/agents/team-a.json"}
	prompt := FormatRestartPrompt("", "team-a/bot")
	if prompt != "read your brief and handoff note, then agentbus register team-a/bot" {
		t.Fatalf("prompt = %q", prompt)
	}
	argv, err := FreshArgv(rec.Kind, rec.Argv, flags, "sonnet", prompt)
	if err != nil {
		t.Fatal(err)
	}
	wantArgv := []string{
		"claude",
		"--dangerously-skip-permissions",
		"--settings", "~/.config/agents/team-a.json",
		"--model", "sonnet",
		"read your brief and handoff note, then agentbus register team-a/bot",
	}
	if !slices.Equal(argv, wantArgv) {
		t.Fatalf("argv = %q, want %q", argv, wantArgv)
	}

	cmd, err := FreshCommand(rec, flags, "sonnet", prompt)
	if err != nil {
		t.Fatal(err)
	}
	for _, sub := range []string{
		"cd '/src/repo' && ",
		"'claude'",
		"'--dangerously-skip-permissions'",
		"'--settings' ~/.config/agents/team-a.json",
		"'--model' 'sonnet'",
		"'read your brief and handoff note, then agentbus register team-a/bot'",
	} {
		if !strings.Contains(cmd, sub) {
			t.Errorf("FreshCommand = %q, missing %q", cmd, sub)
		}
	}
}

func TestFreshCommandAndArgvAgy(t *testing.T) {
	rec := Record{
		Kind: "agy",
		Cwd:  "/src/repo",
		Argv: []string{
			"agy",
			"--resume", "s1",
			"-r", "s0",
			"--conversation=s2",
			"--continue",
			"-c",
			"--model", "gemini-3-pro",
			"--prompt-interactive", "old prompt",
			"-i", "older prompt",
			"--prompt-interactive=eq-prompt",
			"-i=short-eq-prompt",
			"--print",
			"-p",
			"--prompt",
			"--settings", "/old.json",
			"--dangerously-skip-permissions",
			"--new-project",
			"--remote-agent",
			"--remote-control",
			"--sandbox",
			"--disable-slash-commands",
			"--effort", "high",
			"bare positional",
		},
	}
	flags := []string{"--settings", "~/.config/agents/team-a.json"}
	prompt := FormatRestartPrompt("", "team-a/bot")
	argv, err := FreshArgv(rec.Kind, rec.Argv, flags, "gemini-3-flash", prompt)
	if err != nil {
		t.Fatal(err)
	}
	wantArgv := []string{
		"agy",
		"--dangerously-skip-permissions",
		"--new-project",
		"--remote-agent",
		"--remote-control",
		"--sandbox",
		"--disable-slash-commands",
		"--effort", "high",
		"--settings", "~/.config/agents/team-a.json",
		"--model", "gemini-3-flash",
		"--prompt-interactive", "read your brief and handoff note, then agentbus register team-a/bot",
	}
	if !slices.Equal(argv, wantArgv) {
		t.Fatalf("argv = %q, want %q", argv, wantArgv)
	}

	// Also test with empty prompt (no --prompt-interactive flag added) and --model keep.
	noPromptArgv, err := FreshArgv("agy", []string{"agy", "--sandbox", "--model=gemini-3-pro"}, nil, WakeModelKeep, "")
	if err != nil {
		t.Fatal(err)
	}
	wantNoPrompt := []string{"agy", "--sandbox"}
	if !slices.Equal(noPromptArgv, wantNoPrompt) {
		t.Fatalf("no-prompt argv = %q, want %q", noPromptArgv, wantNoPrompt)
	}

	cmd, err := FreshCommand(rec, flags, "gemini-3-flash", prompt)
	if err != nil {
		t.Fatal(err)
	}
	for _, sub := range []string{
		"cd '/src/repo' && ",
		"'agy'",
		"'--dangerously-skip-permissions'",
		"'--effort' 'high'",
		"'--settings' ~/.config/agents/team-a.json",
		"'--model' 'gemini-3-flash'",
		"'--prompt-interactive' 'read your brief and handoff note, then agentbus register team-a/bot'",
	} {
		if !strings.Contains(cmd, sub) {
			t.Errorf("FreshCommand = %q, missing %q", cmd, sub)
		}
	}
}

func TestResolveFreshModelPrecedenceAgy(t *testing.T) {
	rec := Record{Kind: "agy", Argv: []string{"agy", "--model", "gemini-3-pro"}}
	rules := []config.WakeModelRule{
		{Pattern: "team-a/*", Model: "gemini-3-flash"},
		{Pattern: "ops/*", Model: WakeModelKeep},
	}
	if got := ResolveFreshModel("", rules, rec, "team-a/bot"); got != "gemini-3-flash" {
		t.Fatalf("by_name = %q, want gemini-3-flash", got)
	}
	if got := ResolveFreshModel("", rules, rec, "ops/bot"); got != "gemini-3-pro" {
		t.Fatalf("by_name keep = %q, want gemini-3-pro", got)
	}
}

const emptyCodexTUI = "\x1b[48;5;24m    \x1b[0m\n" +
	"\x1b[48;5;24m› \x1b[2mAsk Codex to do anything\x1b[0m\n" +
	"\x1b[48;5;24m    \x1b[0m\n? for shortcuts"

type codexLifecyclePanes struct {
	agent               adapter.Agent
	info                herdr.ProcessInfo
	screen              string
	ran, pressed, typed []string
	resumeInfo          herdr.ProcessInfo
}

func (p *codexLifecyclePanes) PaneAgent(context.Context, string) (adapter.Agent, bool, error) {
	return p.agent, !p.info.AtShell(), nil
}

func (p *codexLifecyclePanes) PaneProcessInfo(context.Context, string) (herdr.ProcessInfo, error) {
	return p.info, nil
}

func (p *codexLifecyclePanes) ReadScreen(context.Context, string) (string, error) {
	return p.screen, nil
}

func (p *codexLifecyclePanes) ReadLiveScreen(ctx context.Context, handle string) (string, error) {
	return p.ReadScreen(ctx, handle)
}

func (p *codexLifecyclePanes) ComposerEmpty(context.Context, string) (bool, string, error) {
	return true, "", nil
}

func (p *codexLifecyclePanes) PaneSendText(_ context.Context, _, text string) error {
	p.typed = append(p.typed, text)
	return nil
}

func (p *codexLifecyclePanes) PaneSendKeys(_ context.Context, _ string, keys ...string) error {
	p.pressed = append(p.pressed, keys...)
	p.info = shellInfo()
	return nil
}

func (p *codexLifecyclePanes) PaneRun(_ context.Context, _ string, command string) error {
	p.ran = append(p.ran, command)
	p.info = p.resumeInfo
	return nil
}

func setupCodexLifecycle(t *testing.T) (*codexLifecyclePanes, herdr.ForegroundProcess, func(string, bool)) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	dir := filepath.Join(home, "sessions", "2026", "12", "12")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "rollout-fixture-"+codexSession+".jsonl")
	proc := herdr.ForegroundProcess{
		PID: 100, Name: "codex", Cwd: "/repo",
		Argv: []string{"codex", "--no-daemon", "-c", `model_reasoning_effort="low"`, "--sandbox=read-only", "--", "original prompt"},
	}
	write := func(turn string, completed bool) {
		t.Helper()
		data := fmt.Sprintf(`{"type":"session_meta","payload":{"id":%q,"source":"cli","cwd":%q}}
{"type":"event_msg","payload":{"type":"task_started","turn_id":%q}}
`, codexSession, proc.Cwd, turn)
		if completed {
			data += fmt.Sprintf(`{"type":"event_msg","payload":{"type":"task_complete","turn_id":%q}}
`, turn)
		}
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("t1", true)
	p := &codexLifecyclePanes{
		agent:  adapter.Agent{Handle: "herdr:local/" + codexSession + "/w1:p1", Kind: "codex", SessionID: codexSession, Status: "idle", StateSeq: 10},
		info:   herdr.ProcessInfo{ShellPID: 1, ForegroundProcessGroupID: 100, ForegroundProcesses: []herdr.ForegroundProcess{proc}},
		screen: emptyCodexTUI,
	}
	return p, proc, write
}

func TestCodexStopFenceRejectsChangesAndNeverTypesText(t *testing.T) {
	for _, change := range []string{"none", "user draft", "pending approval", "new turn", "completed different turn", "changed sequence", "changed process"} {
		t.Run(change, func(t *testing.T) {
			p, proc, write := setupCodexLifecycle(t)
			f, err := codexStopFence(t.Context(), p, p.agent, proc, nil)
			if err != nil {
				t.Fatal(err)
			}
			switch change {
			case "user draft":
				p.screen = strings.ReplaceAll(p.screen, "Ask Codex to do anything", "user is typing")
			case "pending approval":
				p.screen = "\x1b[1mWould you like to run the following command?\x1b[0m\n" +
					"\x1b[1;7m› 1. Yes, proceed\x1b[0m\n  2. No\nPress enter to confirm or esc to cancel"
			case "new turn":
				write("t2", false)
			case "completed different turn":
				write("t2", true)
			case "changed sequence":
				p.agent.StateSeq++
			case "changed process":
				p.info.ForegroundProcesses[0].PID++
			}
			err = StopPane(t.Context(), p, &fakeClock{now: t0()}, p.agent.Handle, "codex", proc.PID, time.Second, &f)
			if change == "none" {
				if err != nil || !slices.Equal(p.pressed, []string{"ctrl+d"}) || len(p.typed) != 0 {
					t.Fatalf("safe stop = %v, pressed %v, typed %v", err, p.pressed, p.typed)
				}
			} else if err == nil || len(p.pressed) != 0 || len(p.typed) != 0 {
				t.Fatalf("ambiguous stop = %v, pressed %v, typed %v", err, p.pressed, p.typed)
			}
		})
	}
}

func TestCodexWakeRequiresExactSessionCwdAndSettings(t *testing.T) {
	for _, change := range []string{"none", "missing session", "wrong session", "wrong cwd", "wrong flags", "different turn", "changed settings", "startup modal", "already running"} {
		t.Run(change, func(t *testing.T) {
			p, proc, write := setupCodexLifecycle(t)
			resumed, err := ResumeArgv("codex", proc.Argv, codexSession, "")
			if err != nil {
				t.Fatal(err)
			}
			fence, err := codexStopFence(t.Context(), p, p.agent, proc, nil)
			if err != nil {
				t.Fatal(err)
			}
			rec := Record{
				Handle: p.agent.Handle, Kind: "codex", Session: codexSession, Cwd: proc.Cwd,
				Argv: proc.Argv, CodexTurn: fence.Turn, CodexSettings: fence.Settings,
			}
			proc.PID = 101
			proc.Argv = resumed
			p.info = shellInfo()
			switch change {
			case "missing session":
				p.agent.SessionID = ""
			case "wrong session":
				p.agent.SessionID = "01900000-1111-7aaa-8bbb-000000000002"
			case "wrong cwd":
				proc.Cwd = "/other"
			case "wrong flags":
				proc.Argv[5] = "--sandbox=workspace-write"
			case "startup modal":
				p.screen = "Update available\n› 1. Update now\n  2. Skip\nenter continue · esc skip"
			case "different turn":
				write("t2", true)
			case "changed settings":
				if err := os.WriteFile(filepath.Join(os.Getenv("CODEX_HOME"), "config.toml"), []byte("sandbox_mode = 'workspace-write'"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			p.resumeInfo = herdr.ProcessInfo{ShellPID: 1, ForegroundProcessGroupID: 101, ForegroundProcesses: []herdr.ForegroundProcess{proc}}
			if change == "already running" {
				p.info = p.resumeInfo
			}
			w := &Waker{Panes: p, Clock: &fakeClock{now: t0()}, Timeout: time.Second}
			err = w.Wake(t.Context(), rec)
			if change == "none" {
				if err != nil || len(p.ran) != 1 || strings.Contains(p.ran[0], "original prompt") {
					t.Fatalf("wake = %v, ran %v", err, p.ran)
				}
			} else if err == nil {
				t.Fatalf("ambiguous wake reported success: %v", p.ran)
			}
			if (change == "already running" || change == "different turn" || change == "changed settings") && len(p.ran) != 0 {
				t.Fatalf("unconfirmed wake should not relaunch: %v", p.ran)
			}
		})
	}
}
