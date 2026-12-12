package herdr

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/chorong-sh/chorong/agentbus/internal/adapter"
)

const agentList = `{
  "result": {
    "agents": [
      {
        "pane_id": "w2:p3",
        "tab_id": "w2:t1",
        "agent": "claude",
        "agent_status": "idle",
        "terminal_title": "shell",
        "agent_session": {"value": "default"}
      }
    ]
  }
}`

const tabList = `{
  "result": {
    "tabs": [
      {"tab_id": "w2:t1", "label": "work"}
    ]
  }
}`

func TestHerdrMapsRecordedCommands(t *testing.T) {
	var prompts [][]string
	ad := &Adapter{Run: func(_ context.Context, args []string) (string, string, int, error) {
		switch args[0] + " " + args[1] {
		case "agent list":
			return agentList, "", 0, nil
		case "tab list":
			return tabList, "", 0, nil
		case "agent prompt":
			prompts = append(prompts, append([]string(nil), args...))
			if strings.Contains(args[3], "blocked") {
				return "", "agent_blocked", 1, nil
			}
			return `{"result":{}}`, "", 0, nil
		default:
			t.Fatalf("unexpected command %q", args)
			return "", "", 1, nil
		}
	}}
	if err := ad.SelfTest(context.Background()); err != nil {
		t.Fatal(err)
	}
	handle, err := ad.Identify(context.Background(), []string{"HERDR_PANE_ID=w2:p3"})
	if err != nil {
		t.Fatal(err)
	}
	if handle != "herdr:local/default/w2:p3" {
		t.Fatalf("handle = %q", handle)
	}
	got, err := ad.Inventory(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].TabLabel != "work" || got[0].Title != "shell" || got[0].Kind != "claude" {
		t.Fatalf("inventory = %+v", got)
	}
	state, err := ad.State(context.Background(), handle)
	if err != nil {
		t.Fatal(err)
	}
	if state != adapter.StateIdle {
		t.Fatalf("state = %q", state)
	}
	result, err := ad.Deliver(context.Background(), handle, "hello")
	if err != nil {
		t.Fatal(err)
	}
	if result != adapter.ResultAccepted {
		t.Fatalf("deliver = %q", result)
	}
	if len(prompts) != 1 || strings.Join(prompts[0], " ") != "agent prompt w2:p3 hello" {
		t.Fatalf("prompt args = %q", prompts)
	}
	refused, err := ad.Deliver(context.Background(), handle, "blocked please")
	if err != nil {
		t.Fatal(err)
	}
	if refused != adapter.ResultRefusedRetryable {
		t.Fatalf("blocked deliver = %q", refused)
	}
	gone, err := ad.State(context.Background(), "herdr:local/default/missing")
	if err != nil {
		t.Fatal(err)
	}
	if gone != adapter.StateGone {
		t.Fatalf("missing pane = %q", gone)
	}
}

const rule = "──────────────────────────────────────────"

// questionPrompt is a Claude Code question menu. It draws no rule.
const questionPrompt = "☐ Scope\n\nWhich packages?\n\n❯ 1. Only agentbus\n  2. Everything\n\nEnter to select · ↑/↓ to navigate · Esc to cancel\n"

// claudeScreen is a Claude Code screen as `herdr agent read --source
// visible` prints it: history, the input box between two rules, and the
// status lines below it. Claude Code pads the marker with a no-break space.
func claudeScreen(box ...string) string {
	lines := []string{"⏺ Done. The tests pass.", "", rule}
	lines = append(lines, box...)
	lines = append(lines, rule, "  [Opus 5.5] 14% | repo", "  ⏵⏵ auto mode on (shift+tab to cycle)")
	return strings.Join(lines, "\n") + "\n"
}

func agyScreen(box ...string) string {
	lines := []string{"● Done. The tests pass.", "", rule}
	lines = append(lines, box...)
	lines = append(lines, rule,
		"🤖 Gemini 4 Hydrogen (High) | 💾 89.1K/1.0M (8.5%) | 🌿 (main)",
		"⏳ 84.4% rem | 🔄 Reset: 15m | 📅 96.0% rem | 🔄 Reset: 6d 19h",
	)
	return strings.Join(lines, "\n") + "\n"
}

func TestClaudeComposerFixtures(t *testing.T) {
	tests := []struct {
		name   string
		screen string
		empty  bool
		ok     bool
	}{
		{"empty box", claudeScreen("❯ "), true, true},
		{"empty box with cursor", claudeScreen("❯  "), true, true},
		{"one line", claudeScreen("❯ please hold on"), false, true},
		{"multi line", claudeScreen("❯ first line", "  second line"), false, true},
		{"two collapsed pasted blocks", claudeScreen("❯ [Pasted text #1 +3 lines]", "  [Pasted text #2 +5 lines]"), false, true},
		{"two dim collapsed pasted blocks", claudeScreen("❯ \x1b[2m[Pasted text #1 +3 lines]\x1b[0m", "  \x1b[2m[Pasted text #2 +5 lines]\x1b[0m"), false, true},
		{"multi line blank first", claudeScreen("❯ ", "  second line"), false, true},
		{"shell mode draft", claudeScreen("! git pull --ff-only"), false, true},
		{"shell mode empty", claudeScreen("! "), false, true},
		{"previous prompt above an empty box", "❯ earlier prompt\n" + claudeScreen("❯ "), true, true},
		{"unknown layout", "Do you want to proceed?\n❯ 1. Yes\n  2. No\n", false, false},
		{"no marker in box", claudeScreen("  some menu"), false, false},
		{"empty screen", "", false, false},
		{"plain space empty", claudeScreen("❯ "), true, true},
		{"plain space draft", claudeScreen("❯ hi"), false, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			empty, ok := claudeComposerEmpty(tt.screen)
			if empty != tt.empty || ok != tt.ok {
				t.Fatalf("claudeComposerEmpty = %v, %v; want %v, %v", empty, ok, tt.empty, tt.ok)
			}
		})
	}
}

// paneGet is `herdr pane get` for pane w2:p3. noScroll is a pane with no
// scroll info (scroll: null).
func paneGet(offset int, noScroll, fail bool) (string, string, int, error) {
	if fail {
		return "", `{"error":{"code":"pane_not_found"}}`, 1, nil
	}
	scroll := fmt.Sprintf(`{"offset_from_bottom":%d,"max_offset_from_bottom":40,"viewport_rows":30}`, offset)
	if noScroll {
		scroll = "null"
	}
	return `{"result":{"type":"pane_info","pane":{"pane_id":"w2:p3","focused":false,"scroll":` + scroll + `}}}`, "", 0, nil
}

func TestComposerInfoReadsTheScrolledBox(t *testing.T) {
	const handle = "herdr:local/default/w2:p3"
	tests := []struct {
		name     string
		screen   string
		offset   int
		recent   string
		wantText string
		wantOK   bool
	}{
		{"box on screen", claudeScreen("❯ typed here"), 0, "", "typed here", true},
		{"scrolled up, draft at the bottom", "garbage\n", 3, claudeScreen("❯ typed below"), "typed below", true},
		{"scrolled up, empty box at the bottom", "garbage\n", 3, claudeScreen("❯ "), "", true},
		{"viewport at bottom, old box in scrollback", "garbage\n", 0, claudeScreen("❯ old draft"), "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ad := &Adapter{Run: func(_ context.Context, args []string) (string, string, int, error) {
				switch strings.Join(args, " ") {
				case "agent list":
					return `{"result":{"agents":[{"pane_id":"w2:p3","tab_id":"w2:t1","agent":"claude","agent_status":"idle","focused":false,"agent_session":{"value":"default"}}]}}`, "", 0, nil
				case "tab list":
					return `{"result":{"tabs":[{"tab_id":"w2:t1","label":"build"}]}}`, "", 0, nil
				case "agent read w2:p3 --source visible --format ansi":
					return tt.screen, "", 0, nil
				case "pane get w2:p3":
					return paneGet(tt.offset, false, false)
				case "agent read w2:p3 --source recent":
					return tt.recent, "", 0, nil
				default:
					t.Fatalf("unexpected command %q", args)
					return "", "", 1, nil
				}
			}}
			text, label, ok, err := ad.ComposerInfo(context.Background(), handle)
			if err != nil || ok != tt.wantOK || text != tt.wantText || label != "build" {
				t.Fatalf("ComposerInfo = %q, %q, %v, %v; want %q, build, %v", text, label, ok, err, tt.wantText, tt.wantOK)
			}
		})
	}
}

// Codex 0.177.1 as read by Herdr, with long right padding shortened.
const codexEmptyScreen = "\u001b[0m\u001b[48;2;59;64;76m     \u001b[0m\n" +
	"\u001b[0m\u001b[1m\u001b[48;2;59;64;76m›\u001b[0m\u001b[48;2;59;64;76m \u001b[0m\u001b[2m\u001b[48;2;59;64;76mAsk Codex to do anything\u001b[0m\u001b[48;2;59;64;76m     \u001b[0m\n" +
	"\u001b[0m\u001b[48;2;59;64;76m     \u001b[0m\n" +
	"  \u001b[0m\u001b[38;2;246;226;183mGPT-6-Luna high\u001b[0m\u001b[38;2;151;153;158m · \u001b[0m\u001b[38;2;171;223;167m~/projects/chorong-wt-8\u001b[0m\n" +
	"  \u001b[0m\u001b[1m\u001b[38;2;230;230;230m←\u001b[0m\u001b[38;2;151;153;158m for agents · \u001b[0m\u001b[1m\u001b[38;2;230;230;230m?\u001b[0m\u001b[38;2;151;153;158m for shortcuts\u001b[0m\n"
const codexMultilineScreen = "\u001b[0m\u001b[48;2;59;64;76m     \u001b[0m\n" +
	"\u001b[0m\u001b[1m\u001b[48;2;59;64;76m›\u001b[0m\u001b[48;2;59;64;76m R012 draft first line     \u001b[0m\n" +
	"\u001b[0m\u001b[48;2;59;64;76m  second line of the same draft     \u001b[0m\n" +
	"\u001b[0m\u001b[48;2;59;64;76m     \u001b[0m\n" +
	"  \u001b[0m\u001b[38;2;246;226;183mGPT-6-Luna high\u001b[0m\u001b[38;2;151;153;158m · \u001b[0m\u001b[38;2;171;223;167m~/projects/chorong-wt-8\u001b[0m\n" +
	" \n"
const codexFoldedScreen = "\u001b[0m\u001b[48;2;59;64;76m     \u001b[0m\n" +
	"\u001b[0m\u001b[1m\u001b[48;2;59;64;76m›\u001b[0m\u001b[48;2;59;64;76m \u001b[0m\u001b[38;5;6m\u001b[48;2;59;64;76m[Pasted Content 3900 chars]\u001b[0m\u001b[48;2;59;64;76m     \u001b[0m\n" +
	"\u001b[0m\u001b[48;2;59;64;76m     \u001b[0m\n" +
	"  \u001b[0m\u001b[38;2;246;226;183mGPT-6-Luna high\u001b[0m\u001b[38;2;151;153;158m · \u001b[0m\u001b[38;2;171;223;167m~/projects/chorong-wt-8\u001b[0m\n" +
	" \n"
const codexFormScreen = "\u001b[0m\u001b[48;2;59;64;76m     \u001b[0m\n" +
	"\u001b[0m\u001b[1m\u001b[38;2;0;0;46m\u001b[48;2;99;168;248m› [x] Use theme colors      \u001b[0m\u001b[38;2;0;0;46m\u001b[48;2;99;168;248mApply colors from the active /theme\u001b[0m\u001b[1m\u001b[38;2;0;0;46m\u001b[48;2;99;168;248m     \u001b[0m\n" +
	"\u001b[0m\u001b[2m\u001b[48;2;59;64;76m  ───────────────────────\u001b[0m\u001b[48;2;59;64;76m     \u001b[0m\n" +
	"\u001b[0m\u001b[48;2;59;64;76m  [x] model-with-reasoning  \u001b[0m\u001b[2m\u001b[48;2;59;64;76mCurrent model name with reasoning level\u001b[0m\u001b[48;2;59;64;76m     \u001b[0m\n" +
	"\u001b[0m\u001b[48;2;59;64;76m  [x] current-dir     \u001b[0m\u001b[2m\u001b[48;2;59;64;76mCurrent working directory\u001b[0m\u001b[48;2;59;64;76m     \u001b[0m\n" +
	"\u001b[0m\u001b[48;2;59;64;76m  [x] thread-name     \u001b[0m\u001b[2m\u001b[48;2;59;64;76mCurrent thread name (omitted when unnamed)\u001b[0m\u001b[48;2;59;64;76m     \u001b[0m\n" +
	"\u001b[0m\u001b[48;2;59;64;76m  [ ] model     \u001b[0m\u001b[2m\u001b[48;2;59;64;76mCurrent model name\u001b[0m\u001b[48;2;59;64;76m     \u001b[0m\n" +
	"\u001b[0m\u001b[48;2;59;64;76m  [ ] reasoning     \u001b[0m\u001b[2m\u001b[48;2;59;64;76mCurrent reasoning level\u001b[0m\u001b[48;2;59;64;76m     \u001b[0m\n" +
	"\u001b[0m\u001b[48;2;59;64;76m  [ ] project-name     \u001b[0m\u001b[2m\u001b[48;2;59;64;76mProject name (omitted when unavailable)\u001b[0m\u001b[48;2;59;64;76m     \u001b[0m\n" +
	"\u001b[0m\u001b[38;2;111;175;248m\u001b[48;2;59;64;76m↓\u001b[0m\u001b[48;2;59;64;76m     \u001b[0m\n" +
	"  \u001b[0m\u001b[38;2;246;226;183mGPT-6-Luna high\u001b[0m\u001b[38;2;151;153;158m · \u001b[0m\u001b[38;2;171;223;167m~/projects/chorong-wt-8\u001b[0m\u001b[38;2;151;153;158m · \u001b[0m\u001b[38;2;245;194;231mthread name\u001b[0m\n" +
	"  \u001b[0m\u001b[1m\u001b[38;2;230;230;230mspace\u001b[0m\u001b[2m toggle · \u001b[0m\u001b[1m\u001b[38;2;230;230;230m←/→\u001b[0m\u001b[2m reorder · \u001b[0m\u001b[1m\u001b[38;2;230;230;230menter\u001b[0m\u001b[2m save · \u001b[0m\u001b[1m\u001b[38;2;230;230;230mesc\u001b[0m\u001b[2m cancel     \u001b[0m\n"

func TestComposerEmpty(t *testing.T) {
	const handle = "herdr:local/default/w2:p3"
	tests := []struct {
		name       string
		kind       string
		focused    string
		hold       bool
		screen     string
		recent     string
		offset     int  // scroll.offset_from_bottom that `pane get` reports
		noScroll   bool // `pane get` has scroll: null
		getErr     bool
		readErr    bool
		recentErr  bool
		wantRecent int
		empty      bool
		reason     string
		wantErr    bool
	}{
		{name: "claude empty and focused", kind: "claude", focused: "true", screen: claudeScreen("❯ "), empty: true},
		{name: "claude draft", kind: "claude", focused: "false", screen: claudeScreen("❯ ! git pull"), reason: adapter.HoldDraft},
		{name: "claude two collapsed pasted blocks", kind: "claude", focused: "false", screen: claudeScreen("❯ [Pasted text #1 +3 lines]", "  [Pasted text #2 +5 lines]"), reason: adapter.HoldDraft},
		{name: "claude two dim collapsed pasted blocks", kind: "claude", focused: "false", screen: claudeScreen("❯ \x1b[2m[Pasted text #1 +3 lines]\x1b[0m", "  \x1b[2m[Pasted text #2 +5 lines]\x1b[0m"), reason: adapter.HoldDraft},
		{name: "claude unparseable", kind: "claude", focused: "false", screen: "garbage\n", offset: 3, wantRecent: 1, reason: adapter.HoldDraftUnknown},
		{name: "claude scrolled empty box unfocused", kind: "claude", focused: "false", screen: "garbage\n", offset: 3, recent: claudeScreen("❯ "), wantRecent: 1, empty: true},
		{name: "claude scrolled draft box unfocused", kind: "claude", focused: "false", screen: "garbage\n", offset: 3, recent: claudeScreen("❯ please hold"), wantRecent: 1, reason: adapter.HoldDraft},
		{name: "claude scrolled placeholder box unfocused", kind: "claude", focused: "false", screen: "garbage\n", offset: 3, recent: claudeScreen("❯ Once fixed, resend your message"), wantRecent: 1, empty: true},
		{name: "claude scrolled empty box focused", kind: "claude", focused: "true", screen: "garbage\n", offset: 3, recent: claudeScreen("❯ "), wantRecent: 1, reason: adapter.HoldScrolled},
		{name: "claude scrolled draft box focused", kind: "claude", focused: "true", screen: "garbage\n", offset: 3, recent: claudeScreen("❯ please hold"), wantRecent: 1, reason: adapter.HoldScrolled},
		{name: "claude scrolled empty box unfocused, scrolled_pane hold", kind: "claude", focused: "false", hold: true, screen: "garbage\n", offset: 3, recent: claudeScreen("❯ "), wantRecent: 1, reason: adapter.HoldScrolled},
		{name: "claude scrolled draft box unfocused, scrolled_pane hold", kind: "claude", focused: "false", hold: true, screen: "garbage\n", offset: 3, recent: claudeScreen("❯ please hold"), wantRecent: 1, reason: adapter.HoldScrolled},
		{name: "claude no box at all unfocused, scrolled_pane hold", kind: "claude", focused: "false", hold: true, screen: "garbage\n", offset: 3, wantRecent: 1, reason: adapter.HoldDraftUnknown},
		{name: "claude recent read fails", kind: "claude", focused: "false", screen: "garbage\n", offset: 3, recentErr: true, wantRecent: 1, reason: adapter.HoldDraftUnknown},
		// The viewport is scrolled up, but the bottom of the buffer is a
		// question prompt under an old empty box: not the current UI.
		{name: "claude old box above a prompt at the bottom, scrolled", kind: "claude", focused: "false", screen: "garbage\n", offset: 3, recent: claudeScreen("❯ ") + questionPrompt, wantRecent: 1, reason: adapter.HoldDraftUnknown},
		// The viewport is at the bottom and shows no box, so a box in
		// recent is an old one from the scrollback, not the current UI.
		{name: "claude old box in scrollback, viewport at bottom", kind: "claude", focused: "false", screen: "garbage\n", recent: claudeScreen("❯ "), reason: adapter.HoldDraftUnknown},
		{name: "claude old box in scrollback, viewport at bottom, focused", kind: "claude", focused: "true", screen: "garbage\n", recent: claudeScreen("❯ "), reason: adapter.HoldDraftUnknown},
		{name: "claude old box in scrollback, viewport at bottom, scrolled_pane hold", kind: "claude", focused: "false", hold: true, screen: "garbage\n", recent: claudeScreen("❯ "), reason: adapter.HoldDraftUnknown},
		{name: "claude box in recent, pane get has no scroll", kind: "claude", focused: "false", screen: "garbage\n", noScroll: true, recent: claudeScreen("❯ "), reason: adapter.HoldDraftUnknown},
		{name: "claude box in recent, pane get fails", kind: "claude", focused: "false", screen: "garbage\n", getErr: true, recent: claudeScreen("❯ "), reason: adapter.HoldDraftUnknown},
		{name: "claude read fails", kind: "claude", focused: "false", readErr: true, reason: adapter.HoldDraftUnknown, wantErr: true},
		{name: "unknown kind focused", kind: "other", focused: "true", reason: adapter.HoldFocused},
		{name: "unknown kind unfocused", kind: "other", focused: "false", empty: true},
		{name: "codex empty unfocused", kind: "codex", focused: "false", screen: codexEmptyScreen, empty: true},
		{name: "codex empty with native warning", kind: "codex", focused: "false", screen: strings.Replace(codexEmptyScreen, " for shortcuts", " for shortcuts\x1b[0m             ⚠ 1 warning · f2 to view", 1), empty: true},
		{name: "codex empty with plural warnings", kind: "codex", focused: "false", screen: strings.Replace(codexEmptyScreen, " for shortcuts", " for shortcuts\x1b[0m             ⚠ 12 warnings · f2 to view", 1), empty: true},
		{name: "codex warning count must be positive", kind: "codex", focused: "false", screen: strings.Replace(codexEmptyScreen, " for shortcuts", " for shortcuts\x1b[0m             ⚠ 0 warnings · f2 to view", 1), reason: adapter.HoldDraftUnknown},
		{name: "codex warning grammar must match count", kind: "codex", focused: "false", screen: strings.Replace(codexEmptyScreen, " for shortcuts", " for shortcuts\x1b[0m             ⚠ 1 warnings · f2 to view", 1), reason: adapter.HoldDraftUnknown},
		{name: "codex draft with native warning", kind: "codex", focused: "false", screen: strings.Replace(strings.ReplaceAll(codexEmptyScreen, "\x1b[2m", ""), " for shortcuts", " for shortcuts\x1b[0m             ⚠ 1 warning · f2 to view", 1), reason: adapter.HoldDraft},
		{name: "codex unknown shortcuts suffix", kind: "codex", focused: "false", screen: strings.Replace(codexEmptyScreen, " for shortcuts", " for shortcuts\x1b[0m             press enter to approve", 1), reason: adapter.HoldDraftUnknown},
		{name: "codex empty focused", kind: "codex", focused: "true", screen: codexEmptyScreen, reason: adapter.HoldFocused},
		{name: "codex multiline draft unfocused", kind: "codex", focused: "false", screen: codexMultilineScreen, reason: adapter.HoldDraft},
		{name: "codex folded draft unfocused", kind: "codex", focused: "false", screen: codexFoldedScreen, reason: adapter.HoldDraft},
		{name: "codex form unfocused", kind: "codex", focused: "false", screen: codexFormScreen, reason: adapter.HoldDraftUnknown},
		{name: "codex empty only in scrolled viewport", kind: "codex", focused: "false", screen: codexEmptyScreen, offset: 2, reason: adapter.HoldScrolled},
		{name: "codex missing scroll metadata", kind: "codex", focused: "false", screen: codexEmptyScreen, noScroll: true, reason: adapter.HoldDraftUnknown},
		{name: "codex unstyled empty", kind: "codex", focused: "false", screen: stripANSI(codexEmptyScreen), reason: adapter.HoldDraftUnknown},
		{name: "codex typed prompt placeholder", kind: "codex", focused: "false", screen: strings.ReplaceAll(codexEmptyScreen, "\x1b[2m", ""), reason: adapter.HoldDraft},
		{name: "dim placeholder on empty input", kind: "claude", focused: "false", screen: claudeScreen("❯ \x1b[2mOnce fixed, resend your message\x1b[0m"), empty: true},
		{name: "known placeholder without style info", kind: "claude", focused: "false", screen: claudeScreen("❯ Once fixed, resend your message"), empty: true},
		{name: "dim post-error resend placeholder", kind: "claude", focused: "false", screen: claudeScreen("❯ \x1b[2mResend your message to try again\x1b[0m"), empty: true},
		{name: "post-error resend placeholder without style info", kind: "claude", focused: "false", screen: claudeScreen("❯ Resend your message to try again"), empty: true},
		{name: "dim post-error resend placeholder with trailing period", kind: "claude", focused: "false", screen: claudeScreen("❯ \x1b[2mResend your message to try again.\x1b[0m"), empty: true},
		{name: "claude scrolled post-error resend placeholder unfocused", kind: "claude", focused: "false", screen: "garbage\n", offset: 3, recent: claudeScreen("❯ Resend your message to try again"), wantRecent: 1, empty: true},
		{name: "placeholder plus typed text", kind: "claude", focused: "false", screen: claudeScreen("❯ Once fixed, resend your message extra"), reason: adapter.HoldDraft},
		{name: "dim placeholder plus normal typed text", kind: "claude", focused: "false", screen: claudeScreen("❯ \x1b[2mOnce fixed, resend your message\x1b[0mhello"), reason: adapter.HoldDraft},
		{name: "normal typed text", kind: "claude", focused: "false", screen: claudeScreen("❯ \x1b[0mhello"), reason: adapter.HoldDraft},
		{name: "agy empty and focused", kind: "agy", focused: "true", screen: agyScreen("\x1b[0m\x1b[38;5;12m>\x1b[0m"), empty: true},
		{name: "agy draft", kind: "agy", focused: "false", screen: agyScreen("\x1b[0m\x1b[38;5;12m> \x1b[0mplease hold on"), reason: adapter.HoldDraft},
		{name: "agy multiline draft", kind: "agy", focused: "false", screen: agyScreen("> first line", "  second line"), reason: adapter.HoldDraft},
		{name: "agy shell mode draft", kind: "agy", focused: "false", screen: agyScreen("!git status"), reason: adapter.HoldDraft},
		{name: "agy scrolled empty box unfocused", kind: "agy", focused: "false", screen: "garbage\n", offset: 3, recent: agyScreen(">"), wantRecent: 1, empty: true},
		{name: "agy scrolled draft box unfocused", kind: "agy", focused: "false", screen: "garbage\n", offset: 3, recent: agyScreen("> please hold"), wantRecent: 1, reason: adapter.HoldDraft},
		{name: "agy scrolled empty box focused", kind: "agy", focused: "true", screen: "garbage\n", offset: 3, recent: agyScreen(">"), wantRecent: 1, reason: adapter.HoldScrolled},
		{name: "agy scrolled placeholder box unfocused", kind: "agy", focused: "false", screen: "garbage\n", offset: 3, recent: agyScreen("> Once fixed, resend your message"), wantRecent: 1, empty: true},
		{name: "agy old box in scrollback, viewport at bottom", kind: "agy", focused: "false", screen: "garbage\n", recent: agyScreen(">"), reason: adapter.HoldDraftUnknown},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			list := `{"result":{"agents":[{"pane_id":"w2:p3","agent":"` + tt.kind +
				`","agent_status":"idle","focused":` + tt.focused + `,"agent_session":{"value":"default"}}]}}`
			recentReads := 0
			ad := &Adapter{HoldScrolledPanes: tt.hold, Run: func(_ context.Context, args []string) (string, string, int, error) {
				switch strings.Join(args, " ") {
				case "agent list":
					return list, "", 0, nil
				case "agent read w2:p3 --source visible --format ansi":
					if tt.readErr {
						return "", "boom", 1, nil
					}
					return tt.screen, "", 0, nil
				case "pane get w2:p3":
					return paneGet(tt.offset, tt.noScroll, tt.getErr)
				case "agent read w2:p3 --source recent":
					recentReads++
					if tt.recentErr {
						return "", "boom", 1, nil
					}
					if tt.recent == "" {
						return "garbage\n", "", 0, nil
					}
					return tt.recent, "", 0, nil
				default:
					t.Fatalf("unexpected command %q", args)
					return "", "", 1, nil
				}
			}}
			empty, reason, err := ad.ComposerEmpty(context.Background(), handle)
			if empty != tt.empty || reason != tt.reason || (err != nil) != tt.wantErr {
				t.Fatalf("ComposerEmpty = %v, %q, %v; want %v, %q, err %v", empty, reason, err, tt.empty, tt.reason, tt.wantErr)
			}
			if recentReads != tt.wantRecent {
				t.Fatalf("recent reads = %d, want %d", recentReads, tt.wantRecent)
			}
		})
	}
}

func TestComposerEmptyExtraPlaceholdersExtendDefaults(t *testing.T) {
	const handle = "herdr:local/default/w2:p3"
	tests := []struct {
		name   string
		screen string
		empty  bool
		reason string
	}{
		{name: "configured extra placeholder", screen: claudeScreen("❯ \x1b[2mTry sending again later\x1b[0m"), empty: true},
		{name: "built-in once fixed still works", screen: claudeScreen("❯ \x1b[2mOnce fixed, resend your message\x1b[0m"), empty: true},
		{name: "built-in resend to try again still works", screen: claudeScreen("❯ \x1b[2mResend your message to try again\x1b[0m"), empty: true},
		{name: "real draft still held", screen: claudeScreen("❯ draft text"), reason: adapter.HoldDraft},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ad := &Adapter{
				Placeholders: []string{"Try sending again later"},
				Run: func(_ context.Context, args []string) (string, string, int, error) {
					switch strings.Join(args, " ") {
					case "agent list":
						return agentList, "", 0, nil
					case "agent read w2:p3 --source visible --format ansi":
						return tt.screen, "", 0, nil
					default:
						t.Fatalf("unexpected command %q", args)
						return "", "", 1, nil
					}
				},
			}
			empty, reason, err := ad.ComposerEmpty(context.Background(), handle)
			if err != nil || empty != tt.empty || reason != tt.reason {
				t.Fatalf("ComposerEmpty = %v, %q, %v; want %v, %q, nil", empty, reason, err, tt.empty, tt.reason)
			}
		})
	}
}

func TestPostErrorResend(t *testing.T) {
	const handle = "herdr:local/default/w2:p3"
	tests := []struct {
		name   string
		kind   string
		screen string
		offset int
		recent string
		want   bool
	}{
		{name: "dim resend placeholder", kind: "claude", screen: claudeScreen("❯ \x1b[2mResend your message to try again\x1b[0m"), want: true},
		{name: "dim resend placeholder with trailing period", kind: "claude", screen: claudeScreen("❯ \x1b[2mResend your message to try again.\x1b[0m"), want: true},
		{name: "plain resend placeholder", kind: "claude", screen: claudeScreen("❯ Resend your message to try again"), want: true},
		{name: "scrolled resend placeholder", kind: "claude", screen: "garbage\n", offset: 3, recent: claudeScreen("❯ Resend your message to try again"), want: true},
		{name: "once fixed placeholder is false", kind: "claude", screen: claudeScreen("❯ \x1b[2mOnce fixed, resend your message\x1b[0m"), want: false},
		{name: "empty box is false", kind: "claude", screen: claudeScreen("❯ "), want: false},
		{name: "real draft is false", kind: "claude", screen: claudeScreen("❯ typing"), want: false},
		{name: "dim collapsed paste is false", kind: "claude", screen: claudeScreen("❯ \x1b[2m[Pasted text #1 +3 lines]\x1b[0m"), want: false},
		{name: "non-claude kind is false", kind: "codex", screen: claudeScreen("❯ Resend your message to try again"), want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			list := `{"result":{"agents":[{"pane_id":"w2:p3","agent":"` + tt.kind +
				`","agent_status":"idle","focused":false,"agent_session":{"value":"default"}}]}}`
			ad := &Adapter{Run: func(_ context.Context, args []string) (string, string, int, error) {
				switch strings.Join(args, " ") {
				case "agent list":
					return list, "", 0, nil
				case "agent read w2:p3 --source visible --format ansi":
					return tt.screen, "", 0, nil
				case "pane get w2:p3":
					return paneGet(tt.offset, false, false)
				case "agent read w2:p3 --source recent":
					return tt.recent, "", 0, nil
				default:
					t.Fatalf("unexpected command %q", args)
					return "", "", 1, nil
				}
			}}
			got, err := ad.PostErrorResend(context.Background(), handle)
			if err != nil || got != tt.want {
				t.Fatalf("PostErrorResend = %v, %v; want %v, nil", got, err, tt.want)
			}
		})
	}
}

func TestProbeTreatsPostErrorPlaceholderAsEmpty(t *testing.T) {
	const handle = "herdr:local/default/w2:p3"
	ad := &Adapter{Run: func(_ context.Context, args []string) (string, string, int, error) {
		switch strings.Join(args, " ") {
		case "agent list":
			return agentList, "", 0, nil
		case "agent read w2:p3 --source recent":
			return "earlier output\n", "", 0, nil
		case "agent read w2:p3 --source visible":
			return claudeScreen("❯ Resend your message to try again"), "", 0, nil
		default:
			t.Fatalf("unexpected command %q", args)
			return "", "", 1, nil
		}
	}}
	_, composer, unreadable, err := ad.Probe(context.Background(), handle, "[agentbus m-1")
	if err != nil || unreadable || composer != "" {
		t.Fatalf("Probe = composer %q, unreadable %v, err %v; want empty composer", composer, unreadable, err)
	}
}

func TestProbeReadsRecentAndVisibleAndSubmitPressesEnter(t *testing.T) {
	const handle = "herdr:local/default/w2:p3"
	recent := "[agentbus m-1 from ops/inbox → eng/reviewer · 09:00]\nhello\n"
	visible := claudeScreen("❯ [agentbus m-1 from ops/inbox → eng/reviewer]")
	var cmds []string
	ad := &Adapter{Run: func(_ context.Context, args []string) (string, string, int, error) {
		cmd := strings.Join(args, " ")
		cmds = append(cmds, cmd)
		switch cmd {
		case "agent list":
			return agentList, "", 0, nil
		case "agent read w2:p3 --source recent":
			return recent, "", 0, nil
		case "agent read w2:p3 --source visible":
			return visible, "", 0, nil
		case "pane send-keys w2:p3 enter":
			return "", "", 0, nil
		default:
			t.Fatalf("unexpected command %q", args)
			return "", "", 1, nil
		}
	}}
	gotRecent, gotComposer, unreadable, err := ad.Probe(context.Background(), handle, "[agentbus m-1")
	if err != nil || unreadable || gotRecent != recent || !strings.Contains(gotComposer, "[agentbus m-1 from") {
		t.Fatalf("Probe = %q, %q, unreadable %v, err %v", gotRecent, gotComposer, unreadable, err)
	}
	if err := ad.Submit(context.Background(), handle); err != nil {
		t.Fatal(err)
	}
	if cmds[len(cmds)-1] != "pane send-keys w2:p3 enter" {
		t.Fatalf("commands = %q", cmds)
	}
}

func TestProbeIsUnreadableWhenTheScreenCannotBeRead(t *testing.T) {
	const handle = "herdr:local/default/w2:p3"
	ad := &Adapter{Run: func(_ context.Context, args []string) (string, string, int, error) {
		if strings.Join(args, " ") == "agent list" {
			return agentList, "", 0, nil
		}
		return "", "no access", 1, nil
	}}
	recent, composer, unreadable, err := ad.Probe(context.Background(), handle, "[agentbus m-1")
	if err != nil || !unreadable || recent != "" || composer != "" {
		t.Fatalf("Probe = %q, %q, unreadable %v, err %v", recent, composer, unreadable, err)
	}
}

func TestProbeKeepsRecentWhenTheComposerDoesNotParse(t *testing.T) {
	const handle = "herdr:local/default/w2:p3"
	recent := "[agentbus m-1 from ops/inbox → eng/reviewer · 09:00]\nhello\n"
	ad := &Adapter{Run: func(_ context.Context, args []string) (string, string, int, error) {
		switch strings.Join(args, " ") {
		case "agent list":
			return agentList, "", 0, nil
		case "agent read w2:p3 --source recent":
			return recent, "", 0, nil
		case "agent read w2:p3 --source visible":
			return "garbage\n", "", 0, nil
		case "pane get w2:p3":
			return paneGet(0, false, false)
		default:
			t.Fatalf("unexpected command %q", args)
			return "", "", 1, nil
		}
	}}
	gotRecent, composer, unreadable, err := ad.Probe(context.Background(), handle, "[agentbus m-1")
	if err != nil || !unreadable || gotRecent != recent || composer != "" {
		t.Fatalf("Probe = %q, %q, unreadable %v, err %v", gotRecent, composer, unreadable, err)
	}
}

// A failed paste into a scrolled pane may have left the composer empty. The
// composer is below the viewport, so it is read from the bottom of the
// buffer, or the message would stay ambiguous-unverified on every pass.
func TestProbeReadsTheComposerOfAScrolledPane(t *testing.T) {
	const handle = "herdr:local/default/w2:p3"
	tests := []struct {
		name       string
		offset     int
		recent     string
		wantText   string
		unreadable bool
	}{
		{"scrolled up, empty box at the bottom", 3, claudeScreen("❯ "), "", false},
		{"scrolled up, draft at the bottom", 3, claudeScreen("❯ typed below"), "typed below", false},
		{"viewport at bottom, old box in scrollback", 0, claudeScreen("❯ "), "", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ad := &Adapter{Run: func(_ context.Context, args []string) (string, string, int, error) {
				switch strings.Join(args, " ") {
				case "agent list":
					return agentList, "", 0, nil
				case "agent read w2:p3 --source recent":
					return tt.recent, "", 0, nil
				case "agent read w2:p3 --source visible":
					return "garbage\n", "", 0, nil
				case "pane get w2:p3":
					return paneGet(tt.offset, false, false)
				default:
					t.Fatalf("unexpected command %q", args)
					return "", "", 1, nil
				}
			}}
			recent, composer, unreadable, err := ad.Probe(context.Background(), handle, "[agentbus m-1")
			if err != nil || unreadable != tt.unreadable || recent != tt.recent || strings.TrimSpace(composer) != tt.wantText {
				t.Fatalf("Probe = %q, %q, unreadable %v, err %v; want composer %q, unreadable %v", recent, composer, unreadable, err, tt.wantText, tt.unreadable)
			}
		})
	}
}

func TestSelfTestFailureIsTheCommandError(t *testing.T) {
	ad := &Adapter{Run: func(context.Context, []string) (string, string, int, error) {
		return "", "not running", 1, nil
	}}
	err := ad.SelfTest(context.Background())
	if err == nil || !strings.Contains(err.Error(), "not running") {
		t.Fatalf("self-test error = %v", err)
	}
}

// paneProcessInfoJSON is the shape `herdr pane process-info` prints.
const paneProcessInfoJSON = `{"id":"cli:pane:process_info","result":{"process_info":{
  "foreground_process_group_id":94342,
  "foreground_processes":[
    {"argv":["caffeinate","-i"],"argv0":"caffeinate","cmdline":"caffeinate -i","cwd":"/src/repo","name":"caffeinate","pid":30296},
    {"argv":["/usr/local/bin/claude"],"argv0":"claude","cmdline":"/usr/local/bin/claude","cwd":"/src/repo","name":"2.1.319","pid":94342}
  ],
  "pane_id":"w2:pC","shell_pid":61296},"type":"pane_process_info"}}`

func TestProcessInfo(t *testing.T) {
	var calls [][]string
	ad := &Adapter{Run: func(_ context.Context, args []string) (string, string, int, error) {
		calls = append(calls, args)
		switch args[len(args)-1] {
		case "w9:p9":
			return "", `{"error":{"code":"pane_not_found"}}`, 1, nil
		case "w9:pE":
			return `{"result":{}}`, "", 0, nil
		}
		return paneProcessInfoJSON, "", 0, nil
	}}
	got, err := ad.ProcessInfo(context.Background(), "w2:pC")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(calls[0], " ") != "pane process-info --pane w2:pC" {
		t.Fatalf("ran %q", calls[0])
	}
	if got.ShellPID != 61296 || got.ForegroundProcessGroupID != 94342 || len(got.ForegroundProcesses) != 2 {
		t.Fatalf("ProcessInfo() = %+v", got)
	}
	if p := got.ForegroundProcesses[1]; p.PID != 94342 || p.Name != "2.1.319" || p.Cwd != "/src/repo" || len(p.Argv) != 1 {
		t.Fatalf("foreground process = %+v", p)
	}
	if pids := got.ForegroundPIDs(); len(pids) != 2 || pids[0] != 30296 || pids[1] != 94342 {
		t.Fatalf("ForegroundPIDs() = %v", pids)
	}
	if _, err := ad.ProcessInfo(context.Background(), "w9:p9"); err == nil || !strings.Contains(err.Error(), "pane_not_found") {
		t.Fatalf("ProcessInfo(missing pane) error = %v", err)
	}
	if _, err := ad.ProcessInfo(context.Background(), "w9:pE"); err == nil {
		t.Fatal("ProcessInfo(no process_info) = nil error")
	}
}

func TestAgyComposerInfoAndProbe(t *testing.T) {
	const handle = "herdr:local/default/w2:p3"
	const agyAgentList = `{"result":{"agents":[{"pane_id":"w2:p3","tab_id":"w2:t1","agent":"agy","agent_status":"idle","focused":false,"agent_session":{"value":"default"}}]}}`

	t.Run("ComposerInfo visible and scrolled", func(t *testing.T) {
		for _, tt := range []struct {
			name     string
			screen   string
			offset   int
			recent   string
			wantText string
			wantOK   bool
		}{
			{"box on screen", agyScreen("\x1b[0m\x1b[38;5;12m> \x1b[0mtyped here"), 0, "", "typed here", true},
			{"scrolled up, draft at bottom", "garbage\n", 3, agyScreen("> typed below"), "typed below", true},
			{"dim extra placeholder treated as empty", agyScreen("\x1b[0m\x1b[38;5;12m> \x1b[0m\x1b[2mType a message...\x1b[0m"), 0, "", "", true},
		} {
			t.Run(tt.name, func(t *testing.T) {
				ad := &Adapter{
					Placeholders: []string{"Type a message..."},
					Run: func(_ context.Context, args []string) (string, string, int, error) {
						switch strings.Join(args, " ") {
						case "agent list":
							return agyAgentList, "", 0, nil
						case "tab list":
							return `{"result":{"tabs":[{"tab_id":"w2:t1","label":"build"}]}}`, "", 0, nil
						case "agent read w2:p3 --source visible --format ansi":
							return tt.screen, "", 0, nil
						case "pane get w2:p3":
							return paneGet(tt.offset, false, false)
						case "agent read w2:p3 --source recent":
							return tt.recent, "", 0, nil
						default:
							t.Fatalf("unexpected command %q", args)
							return "", "", 1, nil
						}
					},
				}
				text, label, ok, err := ad.ComposerInfo(context.Background(), handle)
				if err != nil || ok != tt.wantOK || text != tt.wantText || label != "build" {
					t.Fatalf("ComposerInfo = %q, %q, %v, %v; want %q, build, %v", text, label, ok, err, tt.wantText, tt.wantOK)
				}
			})
		}
	})

	t.Run("Probe visible and scrolled", func(t *testing.T) {
		recent := "[agentbus m-1 from ops/inbox → eng/reviewer · 09:00]\n"
		for _, tt := range []struct {
			name       string
			visible    string
			offset     int
			scrolled   string
			wantText   string
			unreadable bool
		}{
			{"draft on screen", agyScreen("> [agentbus m-1 from ops/inbox → eng/reviewer]"), 0, "", "[agentbus m-1 from ops/inbox → eng/reviewer]", false},
			{"placeholder treated as empty", agyScreen("> Type a message..."), 0, "", "", false},
			{"scrolled empty box at bottom", "garbage\n", 3, agyScreen(">"), "", false},
		} {
			t.Run(tt.name, func(t *testing.T) {
				ad := &Adapter{
					Placeholders: []string{"Type a message..."},
					Run: func(_ context.Context, args []string) (string, string, int, error) {
						switch strings.Join(args, " ") {
						case "agent list":
							return agyAgentList, "", 0, nil
						case "agent read w2:p3 --source recent":
							if tt.scrolled != "" {
								return tt.scrolled, "", 0, nil
							}
							return recent, "", 0, nil
						case "agent read w2:p3 --source visible":
							return tt.visible, "", 0, nil
						case "pane get w2:p3":
							return paneGet(tt.offset, false, false)
						default:
							t.Fatalf("unexpected command %q", args)
							return "", "", 1, nil
						}
					},
				}
				_, composer, unreadable, err := ad.Probe(context.Background(), handle, "[agentbus m-1")
				if err != nil || unreadable != tt.unreadable || strings.TrimSpace(composer) != tt.wantText {
					t.Fatalf("Probe = composer %q, unreadable %v, err %v; want %q, unreadable %v", composer, unreadable, err, tt.wantText, tt.unreadable)
				}
			})
		}
	})
}

func TestCodexComposerObservationAndAmbiguousPaste(t *testing.T) {
	const handle = "herdr:local/default/w2:p3"
	const header = "[agentbus m-1 from fixture]"
	for _, tc := range []struct {
		name, screen, recent, draft string
		offset                      int
		unreadable                  bool
	}{
		{name: "multiline draft", screen: codexMultilineScreen, draft: "R012 draft first line\nsecond line of the same draft", unreadable: true},
		{name: "folded draft", screen: codexFoldedScreen, draft: "[Pasted Content 3900 chars]", unreadable: true},
		{name: "form hides composer", screen: codexFormScreen, unreadable: true},
		{name: "scrolled empty", screen: codexEmptyScreen, offset: 1, unreadable: true},
		{name: "submitted envelope and empty composer", screen: codexEmptyScreen, recent: header + "\n"},
		{name: "envelope mixed with draft", screen: strings.Replace(codexMultilineScreen, "R012 draft first line", header, 1), draft: header + "\nsecond line of the same draft", unreadable: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ad := &Adapter{Run: func(_ context.Context, args []string) (string, string, int, error) {
				switch strings.Join(args, " ") {
				case "agent list":
					return `{"result":{"agents":[{"pane_id":"w2:p3","agent":"codex","tab_id":"w2:t1","agent_status":"idle","focused":false}]}}`, "", 0, nil
				case "tab list":
					return `{"result":{"tabs":[{"tab_id":"w2:t1","label":"fixture"}]}}`, "", 0, nil
				case "pane get w2:p3":
					return paneGet(tc.offset, false, false)
				case "agent read w2:p3 --source visible --format ansi":
					return tc.screen, "", 0, nil
				case "agent read w2:p3 --source recent":
					return tc.recent, "", 0, nil
				default:
					t.Fatalf("unexpected command %q", args)
					return "", "", 1, nil
				}
			}}
			text, _, _, err := ad.ComposerInfo(t.Context(), handle)
			if text != tc.draft || err != nil {
				t.Fatalf("ComposerInfo = %q, %v; want %q", text, err, tc.draft)
			}
			recent, composer, unreadable, err := ad.Probe(t.Context(), handle, header)
			if err != nil || unreadable != tc.unreadable || composer != "" || recent != tc.recent {
				t.Fatalf("Probe = %q, %q, %v, %v", recent, composer, unreadable, err)
			}
		})
	}
}

func TestCodexProbeDiscardsScrollbackWhenComposerChanges(t *testing.T) {
	const header = "[agentbus m-1 from fixture]"
	ad := &Adapter{Run: func(_ context.Context, args []string) (string, string, int, error) {
		switch strings.Join(args, " ") {
		case "agent list":
			return `{"result":{"agents":[{"pane_id":"w2:p3","agent":"codex"}]}}`, "", 0, nil
		case "pane get w2:p3":
			return paneGet(0, false, false)
		default:
			t.Fatalf("unexpected command %q", args)
			return "", "", 1, nil
		}
	}}
	run := ad.Run
	recentRead := false
	ad.Run = func(ctx context.Context, args []string) (string, string, int, error) {
		switch strings.Join(args, " ") {
		case "agent read w2:p3 --source visible --format ansi":
			if recentRead {
				return strings.Replace(codexMultilineScreen, "R012 draft first line", header, 1), "", 0, nil
			}
			return codexEmptyScreen, "", 0, nil
		case "agent read w2:p3 --source recent":
			recentRead = true
			return header, "", 0, nil
		default:
			return run(ctx, args)
		}
	}
	recent, composer, unreadable, err := ad.Probe(t.Context(), "herdr:local/default/w2:p3", header)
	if !recentRead || recent != "" || composer != "" || !unreadable || err != nil {
		t.Fatalf("Probe = %q, %q, %v, %v; recent read %v", recent, composer, unreadable, err, recentRead)
	}
}
