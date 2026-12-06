package hibernate

import (
	"slices"
	"strings"
	"testing"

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
