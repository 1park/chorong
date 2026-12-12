package hibernate

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/chorong-sh/chorong/agentbus/internal/adapter"
	"github.com/chorong-sh/chorong/agentbus/internal/adapter/herdr"
)

func TestResumeArgv(t *testing.T) {
	for _, tt := range []struct {
		name  string
		argv  []string
		model string
		want  []string
	}{
		{"adds resume, keeps flags", []string{"claude", "--model", "opus", "--dangerously-skip-permissions"}, "", []string{"claude", "--resume", "s1", "--model", "opus", "--dangerously-skip-permissions"}},
		{"replaces resume", []string{"claude", "--resume", "old", "--model", "opus"}, "", []string{"claude", "--resume", "s1", "--model", "opus"}},
		{"replaces resume=", []string{"claude", "--resume=old", "--model", "opus"}, "", []string{"claude", "--resume", "s1", "--model", "opus"}},
		{"replaces -r", []string{"/usr/local/bin/claude", "-r", "old"}, "", []string{"/usr/local/bin/claude", "--resume", "s1"}},
		{"replaces --continue", []string{"claude", "--continue", "--model", "opus"}, "", []string{"claude", "--resume", "s1", "--model", "opus"}},
		{"replaces -c", []string{"claude", "-c"}, "", []string{"claude", "--resume", "s1"}},
		{"bare resume before a flag", []string{"claude", "--resume", "--model", "opus"}, "", []string{"claude", "--resume", "s1", "--model", "opus"}},
		{"replaces --model X", []string{"claude", "--model", "opus", "--dangerously-skip-permissions"}, "sonnet", []string{"claude", "--resume", "s1", "--model", "sonnet", "--dangerously-skip-permissions"}},
		{"replaces --model=X", []string{"claude", "--model=opus", "--dangerously-skip-permissions"}, "sonnet", []string{"claude", "--resume", "s1", "--model", "sonnet", "--dangerously-skip-permissions"}},
		{"adds --model when absent", []string{"claude", "--dangerously-skip-permissions"}, "haiku", []string{"claude", "--resume", "s1", "--model", "haiku", "--dangerously-skip-permissions"}},
		{"keep leaves --model unchanged", []string{"claude", "--model", "opus", "--dangerously-skip-permissions"}, "keep", []string{"claude", "--resume", "s1", "--model", "opus", "--dangerously-skip-permissions"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ResumeArgv("claude", tt.argv, "s1", tt.model)
			if err != nil || !slices.Equal(got, tt.want) {
				t.Fatalf("ResumeArgv(%q, model=%q) = %q, %v; want %q", tt.argv, tt.model, got, err, tt.want)
			}
		})
	}
	for _, tt := range []struct {
		name  string
		argv  []string
		model string
		want  []string
	}{
		{"adds resume, keeps flags", []string{"agy", "--model", "gemini-3-pro", "--dangerously-skip-permissions"}, "", []string{"agy", "--resume", "s1", "--model", "gemini-3-pro", "--dangerously-skip-permissions"}},
		{"replaces resume", []string{"agy", "--resume", "old", "--model", "gemini-3-pro"}, "", []string{"agy", "--resume", "s1", "--model", "gemini-3-pro"}},
		{"replaces resume=", []string{"agy", "--resume=old", "--model", "gemini-3-pro"}, "", []string{"agy", "--resume", "s1", "--model", "gemini-3-pro"}},
		{"replaces -r", []string{"/usr/local/bin/agy", "-r", "old", "--sandbox"}, "", []string{"/usr/local/bin/agy", "--resume", "s1", "--sandbox"}},
		{"replaces -r=", []string{"agy", "-r=old", "--sandbox"}, "", []string{"agy", "--resume", "s1", "--sandbox"}},
		{"replaces --conversation", []string{"agy", "--conversation", "old", "--model", "gemini-3-pro"}, "", []string{"agy", "--resume", "s1", "--model", "gemini-3-pro"}},
		{"replaces --conversation=", []string{"agy", "--conversation=old", "--model", "gemini-3-pro"}, "", []string{"agy", "--resume", "s1", "--model", "gemini-3-pro"}},
		{"replaces --continue", []string{"agy", "--continue", "--model", "gemini-3-pro"}, "", []string{"agy", "--resume", "s1", "--model", "gemini-3-pro"}},
		{"replaces -c", []string{"agy", "-c"}, "", []string{"agy", "--resume", "s1"}},
		{"bare resume before a flag", []string{"agy", "--resume", "--model", "gemini-3-pro"}, "", []string{"agy", "--resume", "s1", "--model", "gemini-3-pro"}},
		{"replaces --model X", []string{"agy", "--model", "gemini-3-pro", "--dangerously-skip-permissions"}, "gemini-3-flash", []string{"agy", "--resume", "s1", "--model", "gemini-3-flash", "--dangerously-skip-permissions"}},
		{"replaces --model=X", []string{"agy", "--model=gemini-3-pro", "--dangerously-skip-permissions"}, "gemini-3-flash", []string{"agy", "--resume", "s1", "--model", "gemini-3-flash", "--dangerously-skip-permissions"}},
		{"adds --model when absent", []string{"agy", "--dangerously-skip-permissions"}, "gemini-3-flash", []string{"agy", "--resume", "s1", "--model", "gemini-3-flash", "--dangerously-skip-permissions"}},
		{"keep leaves --model unchanged", []string{"agy", "--model", "gemini-3-pro", "--dangerously-skip-permissions"}, "keep", []string{"agy", "--resume", "s1", "--model", "gemini-3-pro", "--dangerously-skip-permissions"}},
	} {
		t.Run("agy/"+tt.name, func(t *testing.T) {
			got, err := ResumeArgv("agy", tt.argv, "s1", tt.model)
			if err != nil || !slices.Equal(got, tt.want) {
				t.Fatalf("ResumeArgv(agy, %q, model=%q) = %q, %v; want %q", tt.argv, tt.model, got, err, tt.want)
			}
		})
	}
	for _, tt := range []struct {
		name, kind, session string
		argv                []string
	}{
		{"unknown kind", "codex", "s1", []string{"codex"}},
		{"no session", "claude", "", []string{"claude"}},
		{"no argv", "claude", "s1", nil},
		{"agy no session", "agy", "", []string{"agy"}},
		{"agy no argv", "agy", "s1", nil},
	} {
		if _, err := ResumeArgv(tt.kind, tt.argv, tt.session, ""); err == nil {
			t.Errorf("%s: ResumeArgv succeeded", tt.name)
		}
	}
}

func TestArgvModel(t *testing.T) {
	for _, tt := range []struct {
		name string
		kind string
		argv []string
		want string
	}{
		{"claude --model X", "claude", []string{"claude", "--model", "opus"}, "opus"},
		{"claude --model=X", "claude", []string{"claude", "--model=sonnet"}, "sonnet"},
		{"agy --model X", "agy", []string{"agy", "--model", "gemini-3-pro"}, "gemini-3-pro"},
		{"agy --model=X", "agy", []string{"agy", "--model=gemini-3-flash"}, "gemini-3-flash"},
		{"agy absent", "agy", []string{"agy", "--dangerously-skip-permissions"}, ""},
		{"unknown kind", "codex", []string{"codex", "--model", "o3"}, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := ArgvModel(tt.kind, tt.argv); got != tt.want {
				t.Fatalf("ArgvModel(%q, %q) = %q, want %q", tt.kind, tt.argv, got, tt.want)
			}
		})
	}
}

// wakePanes is a herdr whose pane runs a shell until a command is run
// in it. The agent then shows up readyAfter agent reads later.
type wakePanes struct {
	info       herdr.ProcessInfo
	agent      adapter.Agent
	listed     bool
	ran        []string
	readyAfter int
	reads      int
	// never keeps the agent from ever getting ready.
	never bool
}

func shellInfo() herdr.ProcessInfo {
	return herdr.ProcessInfo{ShellPID: 1, ForegroundProcessGroupID: 1, ForegroundProcesses: []herdr.ForegroundProcess{{PID: 1, Name: "zsh", Argv: []string{"-zsh"}}}}
}

func (p *wakePanes) PaneProcessInfo(context.Context, string) (herdr.ProcessInfo, error) {
	return p.info, nil
}

func (p *wakePanes) PaneRun(_ context.Context, handle, command string) error {
	p.ran = append(p.ran, handle+" "+command)
	p.info = info(500, "/src/repo", "claude")
	return nil
}

func (p *wakePanes) PaneAgent(context.Context, string) (adapter.Agent, bool, error) {
	if len(p.ran) == 0 {
		return adapter.Agent{}, false, nil
	}
	p.reads++
	if p.never || p.reads < p.readyAfter {
		return adapter.Agent{Kind: "claude", Status: "working", SessionID: "s1"}, true, nil
	}
	return p.agent, p.listed, nil
}

func sleepingRecord() Record {
	return Record{
		Handle: alice, Pane: "w1:p1", Kind: "claude", Session: "s1", Cwd: "/src/repo",
		Argv: []string{"claude", "--resume", "old", "--model", "opus"}, Names: []string{"ops/x"}, Status: StatusHibernated,
	}
}

func TestWakeRelaunchesInTheCwdAndWaitsUntilReady(t *testing.T) {
	panes := &wakePanes{info: shellInfo(), agent: adapter.Agent{Kind: "claude", Status: "idle", SessionID: "s1"}, listed: true, readyAfter: 3}
	clock := &fakeClock{now: t0()}
	w := &Waker{Panes: panes, Clock: clock, Timeout: time.Minute}
	if err := w.Wake(context.Background(), sleepingRecord()); err != nil {
		t.Fatal(err)
	}
	want := []string{alice + ` cd '/src/repo' && 'claude' '--resume' 's1' '--model' 'opus'`}
	if !slices.Equal(panes.ran, want) {
		t.Fatalf("ran %q, want %q", panes.ran, want)
	}
	if panes.reads != 3 {
		t.Fatalf("read the agent %d times, want 3", panes.reads)
	}
}

func TestWakeWithModelAgy(t *testing.T) {
	panes := &wakePanes{info: shellInfo(), agent: adapter.Agent{Kind: "agy", Status: "idle", SessionID: "s1"}, listed: true, readyAfter: 1}
	clock := &fakeClock{now: t0()}
	w := &Waker{Panes: panes, Clock: clock, Timeout: time.Minute}
	rec := Record{
		Handle: alice, Pane: "w1:p1", Kind: "agy", Session: "s1", Cwd: "/src/repo",
		Argv: []string{"agy", "--conversation", "old", "--model", "gemini-3-pro", "--dangerously-skip-permissions"}, Names: []string{"ops/x"}, Status: StatusHibernated,
	}
	if err := w.WakeWithModel(context.Background(), rec, "gemini-3-flash"); err != nil {
		t.Fatal(err)
	}
	want := []string{alice + ` cd '/src/repo' && 'agy' '--resume' 's1' '--model' 'gemini-3-flash' '--dangerously-skip-permissions'`}
	if !slices.Equal(panes.ran, want) {
		t.Fatalf("ran %q, want %q", panes.ran, want)
	}
}

func TestWakeTimesOut(t *testing.T) {
	panes := &wakePanes{info: shellInfo(), never: true}
	clock := &fakeClock{now: t0()}
	w := &Waker{Panes: panes, Clock: clock, Timeout: time.Minute}
	err := w.Wake(context.Background(), sleepingRecord())
	if err == nil || !strings.Contains(err.Error(), "not ready within 1m0s") {
		t.Fatalf("Wake() = %v", err)
	}
	if got := clock.now.Sub(t0()); got < time.Minute {
		t.Fatalf("waited %s, want the timeout", got)
	}
	if len(panes.ran) != 1 {
		t.Fatalf("ran %q, want one launch", panes.ran)
	}
}

func TestWakeWaitsForTheSameSession(t *testing.T) {
	panes := &wakePanes{info: shellInfo(), agent: adapter.Agent{Kind: "claude", Status: "idle", SessionID: "fresh"}, listed: true}
	w := &Waker{Panes: panes, Clock: &fakeClock{now: t0()}, Timeout: 10 * time.Second}
	err := w.Wake(context.Background(), sleepingRecord())
	if err == nil || !strings.Contains(err.Error(), `session "fresh", not "s1"`) {
		t.Fatalf("Wake() = %v", err)
	}
}

func TestWakeAcceptsAnUnreportedSession(t *testing.T) {
	panes := &wakePanes{info: shellInfo(), agent: adapter.Agent{Kind: "claude", Status: "done"}, listed: true}
	w := &Waker{Panes: panes, Clock: &fakeClock{now: t0()}, Timeout: 10 * time.Second}
	if err := w.Wake(context.Background(), sleepingRecord()); err != nil {
		t.Fatal(err)
	}
}

func TestWakeRefusesAReusedPane(t *testing.T) {
	panes := &wakePanes{info: herdr.ProcessInfo{ShellPID: 1, ForegroundProcessGroupID: 300, ForegroundProcesses: []herdr.ForegroundProcess{{PID: 300, Name: "vim", Argv: []string{"vim", "notes.md"}}}}}
	w := &Waker{Panes: panes, Clock: &fakeClock{now: t0()}}
	err := w.Wake(context.Background(), sleepingRecord())
	var reused *PaneReusedError
	if !errors.As(err, &reused) || !strings.Contains(err.Error(), "vim notes.md") {
		t.Fatalf("Wake() = %v, want a PaneReusedError naming vim", err)
	}
	if len(panes.ran) != 0 {
		t.Fatalf("launched into a reused pane: %q", panes.ran)
	}
}

type busyAgentPanes struct {
	wakePanes
	running adapter.Agent
}

func (p *busyAgentPanes) PaneAgent(context.Context, string) (adapter.Agent, bool, error) {
	return p.running, true, nil
}

func TestWakeRefusesPaneRunningAnotherSession(t *testing.T) {
	panes := &busyAgentPanes{
		wakePanes: wakePanes{info: shellInfo()},
		running:   adapter.Agent{Kind: "claude", Status: "idle", SessionID: "s2"},
	}
	w := &Waker{Panes: panes, Clock: &fakeClock{now: t0()}}
	err := w.Wake(context.Background(), sleepingRecord())
	var reused *PaneReusedError
	want := "pane runs another session; not waking " + alice
	if !errors.As(err, &reused) || err.Error() != want {
		t.Fatalf("Wake() = %v, want %q", err, want)
	}
	if len(panes.ran) != 0 {
		t.Fatalf("resume command sent into busy pane: %q", panes.ran)
	}
}

type gonePanes struct{ wakePanes }

func (gonePanes) PaneAgent(context.Context, string) (adapter.Agent, bool, error) {
	return adapter.Agent{}, false, errors.New(`herdr: {"error":{"code":"pane_not_found"}}`)
}

func TestWakeIntoAGonePaneIsAPaneGoneError(t *testing.T) {
	w := &Waker{Panes: &gonePanes{}, Clock: &fakeClock{now: t0()}, Timeout: time.Minute}
	err := w.Wake(context.Background(), sleepingRecord())
	var gone *PaneGoneError
	if !errors.As(err, &gone) || gone.Handle != alice {
		t.Fatalf("Wake() = %v, want a *PaneGoneError", err)
	}
}

func TestWakeTreatsAgentbusForegroundAsBusyNotReused(t *testing.T) {
	tests := []struct {
		name string
		info herdr.ProcessInfo
	}{
		{
			name: "agentbus wake command",
			info: herdr.ProcessInfo{
				ShellPID:                 1,
				ForegroundProcessGroupID: 400,
				ForegroundProcesses: []herdr.ForegroundProcess{
					{PID: 400, Name: "agentbus", Argv: []string{"agentbus", "wake", alice}},
				},
			},
		},
		{
			name: "agentbus by full path",
			info: herdr.ProcessInfo{
				ShellPID:                 1,
				ForegroundProcessGroupID: 401,
				ForegroundProcesses: []herdr.ForegroundProcess{
					{PID: 401, Name: "", Argv: []string{"/opt/homebrew/bin/agentbus", "wake", "ops/x"}},
				},
			},
		},
		{
			name: "agentbus with child ssh in foreground group",
			info: herdr.ProcessInfo{
				ShellPID:                 1,
				ForegroundProcessGroupID: 402,
				ForegroundProcesses: []herdr.ForegroundProcess{
					{PID: 402, Name: "agentbus", Argv: []string{"agentbus", "wake", "ops/x"}},
					{PID: 403, Name: "ssh", Argv: []string{"ssh", "me@hub", "agentbus", "wake", "ops/x"}},
				},
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			panes := &wakePanes{info: tc.info}
			w := &Waker{Panes: panes, Clock: &fakeClock{now: t0()}}
			err := w.Wake(context.Background(), sleepingRecord())
			var reused *PaneReusedError
			if errors.As(err, &reused) {
				t.Fatalf("Wake() returned PaneReusedError: %v", err)
			}
			var busy *PaneBusyError
			if !errors.As(err, &busy) || busy.Handle != alice || !strings.Contains(err.Error(), "pane busy") {
				t.Fatalf("Wake() = %v, want *PaneBusyError mentioning pane busy", err)
			}
			if len(panes.ran) != 0 {
				t.Fatalf("launched into a busy pane: %q", panes.ran)
			}
		})
	}
}

func TestWakeRefusesRealForeignForegroundIncludingAgentbusArg(t *testing.T) {
	tests := []struct {
		name string
		proc herdr.ForegroundProcess
		want string
	}{
		{
			name: "vim editing file named agentbus",
			proc: herdr.ForegroundProcess{PID: 300, Name: "vim", Argv: []string{"vim", "agentbus"}},
			want: "vim agentbus",
		},
		{
			name: "python script",
			proc: herdr.ForegroundProcess{PID: 301, Name: "python3", Argv: []string{"python3", "script.py"}},
			want: "python3 script.py",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			panes := &wakePanes{info: herdr.ProcessInfo{
				ShellPID:                 1,
				ForegroundProcessGroupID: tc.proc.PID,
				ForegroundProcesses:      []herdr.ForegroundProcess{tc.proc},
			}}
			w := &Waker{Panes: panes, Clock: &fakeClock{now: t0()}}
			err := w.Wake(context.Background(), sleepingRecord())
			var busy *PaneBusyError
			if errors.As(err, &busy) {
				t.Fatalf("Wake() returned PaneBusyError for foreign foreground: %v", err)
			}
			var reused *PaneReusedError
			if !errors.As(err, &reused) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Wake() = %v, want *PaneReusedError naming %q", err, tc.want)
			}
		})
	}
}

func TestRecordSamePane(t *testing.T) {
	localRec := sleepingRecord()
	remoteRec := Record{Handle: "herdr:mac/s1/w1:p1", Pane: "w1:p1"}
	tests := []struct {
		name    string
		rec     Record
		machine string
		pane    string
		want    bool
	}{
		{name: "same local pane", rec: localRec, machine: "local", pane: "w1:p1", want: true},
		{name: "empty machine defaults to local", rec: localRec, machine: "", pane: "w1:p1", want: true},
		{name: "different pane", rec: localRec, machine: "local", pane: "w1:p2", want: false},
		{name: "empty caller pane", rec: localRec, machine: "local", pane: "", want: false},
		{name: "same pane id different machine", rec: remoteRec, machine: "local", pane: "w1:p1", want: false},
		{name: "same remote machine and pane", rec: remoteRec, machine: "mac", pane: "w1:p1", want: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.rec.SamePane(tc.machine, tc.pane); got != tc.want {
				t.Errorf("Record.SamePane(%q, %q) = %v, want %v", tc.machine, tc.pane, got, tc.want)
			}
		})
	}
}

const codexSession = "01900000-1111-7aaa-8bbb-000000000001"

func TestCodexResumeKeepsSettingsAndDoesNotReplayPrompt(t *testing.T) {
	cfg := `model_reasoning_effort="high"`
	args := []string{
		"codex", "-c", cfg, "--profile=work", "--cd", "/work", "resume", codexSession,
		"--sandbox", "read-only", "--ask-for-approval=on-request", "old prompt",
	}
	got, err := ResumeArgv("codex", args, codexSession, "keep")
	want := []string{
		"codex", "resume", "-c", cfg, "--profile=work", "--cd", "/work",
		"--sandbox", "read-only", "--ask-for-approval=on-request", codexSession,
	}
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("resume = %q, %v; want %q", got, err, want)
	}
	orgctl := []string{"codex", "--no-daemon", "-c", cfg, "--sandbox", "read-only", "--", "Read role instructions, then register."}
	got, err = ResumeArgv("codex", orgctl, codexSession, "")
	want = []string{"codex", "resume", "--no-daemon", "-c", cfg, "--sandbox", "read-only", codexSession}
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("resume orgctl role = %q, %v; want %q", got, err, want)
	}
	for _, args := range [][]string{
		{"codex", "--no-daemon", "--", "one", "two"},
		{"codex", "--no-daemon", "one", "--", "two"},
		{"codex", "--remote", "unix:///tmp/managed.sock"},
		{"codex", "exec", "work independently"},
		{"codex", "--cloud"},
		{"wrapper", "--profile=work"},
		{"codex", "resume", "01900000-1111-7aaa-8bbb-000000000002"},
		{"codex", "--unrecognized", "value"},
	} {
		if _, err := ResumeArgv("codex", args, codexSession, ""); err == nil {
			t.Fatalf("accepted ambiguous launch: %v", args)
		}
	}
}

func TestCodexStandaloneRequiresActualNoDaemonFlag(t *testing.T) {
	for _, argv := range [][]string{
		{"codex", "--", "--no-daemon"},
		{"codex", "-c", `model="--no-daemon"`},
		{"codex", "--config=--no-daemon"},
	} {
		if _, err := standaloneCodexResume(argv, codexSession, ""); err == nil {
			t.Fatalf("recognized a standalone flag in data: %v", argv)
		}
	}
	if _, err := standaloneCodexResume([]string{"codex", "--no-daemon", "--", "role prompt"}, codexSession, ""); err != nil {
		t.Fatal(err)
	}
}
