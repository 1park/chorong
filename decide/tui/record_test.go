package tui

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/chorong-sh/chorong/decide"
)

func TestTUIDailyDigestPerLineGoodWrongCallReopenAndThreadReply(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	dir := t.TempDir()
	led := openLedger(t, dir)
	day1 := time.Date(2026, 11, 27, 10, 0, 0, 0, time.UTC)
	led.SetClock(func() time.Time { day1 = day1.Add(time.Minute); return day1 })

	base, err := led.Create(&decide.Item{
		Class:    decide.ClassDecision,
		Kind:     decide.KindRelay,
		Owner:    "worker-a",
		Question: "Deploy on Fridays?",
		Options: []decide.Option{
			{Key: "no", Label: "No Friday deploys", Recommended: true},
			{Key: "yes", Label: "Allow Friday deploys"},
		},
		FreeText: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	ans, err := led.Answer(base.ID, "no", decide.ViaUI)
	if err != nil {
		t.Fatal(err)
	}
	cite := decide.FormatCite(ans.ID, ans.AnsweredAt)

	rec1, err := led.CreateRecord(decide.RecordInput{
		Asker:    "w1",
		Manager:  "mgr-a",
		Question: "Ship API on Friday?",
		Decision: "Wait until Monday",
		Cites:    []string{cite},
	})
	if err != nil {
		t.Fatal(err)
	}
	rec2, err := led.CreateRecord(decide.RecordInput{
		Asker:    "w2",
		Manager:  "mgr-b",
		Question: "Ship docs on Friday?",
		Decision: "Hold docs until Monday",
		Cites:    []string{cite},
	})
	if err != nil {
		t.Fatal(err)
	}

	var sentBus [][]string
	day2Morning := time.Date(2026, 11, 28, 9, 15, 0, 0, time.UTC)
	backend := &LocalBackend{
		Dir: dir,
		Now: func() time.Time { return day2Morning },
		BusRun: func(_ context.Context, args []string) ([]byte, error) {
			sentBus = append(sentBus, append([]string(nil), args...))
			return []byte("bus-msg-1 delivered\n"), nil
		},
	}

	m := NewWithBackend(backend)
	m.Now = func() time.Time { return day2Morning }
	m.width = 120
	m.height = 40
	if err := m.Reload(); err != nil {
		t.Fatal(err)
	}

	// Records themselves must not appear in inbox; only the daily digest note appears.
	if len(m.entries) != 1 {
		t.Fatalf("inbox entries = %d (%+v), want 1 (the digest note)", len(m.entries), m.entries)
	}
	digest := m.entries[0].Item
	if digest.Question != "Decided for you yesterday: 2" {
		t.Fatalf("digest question = %q", digest.Question)
	}

	// Open the digest note.
	press(t, m, "o")
	if m.mode != modeDetail || m.detail == nil || m.detail.ID != digest.ID {
		t.Fatalf("expected detail view on digest, got mode=%v detail=%+v", m.mode, m.detail)
	}
	if m.message != 0 {
		t.Fatalf("initial message = %d, want 0", m.message)
	}

	// Thumbs-up line 0 (rec1) with '+'.
	press(t, m, "+")
	if !m.gooding || m.goodMsgIdx == nil || *m.goodMsgIdx != 0 {
		t.Fatalf("good modal on line 0: gooding=%v idx=%v", m.gooding, m.goodMsgIdx)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.gooding {
		t.Fatalf("good modal stayed open: err=%q", m.goodErr)
	}

	// Move to line 1 (rec2) with 'n' and flag with 'wrong-call'.
	press(t, m, "n")
	if m.message != 1 {
		t.Fatalf("after n: message = %d, want 1", m.message)
	}
	press(t, m, "!")
	if !m.flagging || m.flagMsgIdx == nil || *m.flagMsgIdx != 1 {
		t.Fatalf("flag modal on line 1: flagging=%v idx=%v", m.flagging, m.flagMsgIdx)
	}
	wrongIdx := -1
	for i, r := range m.flagReasons {
		if r.ID == decide.ReasonWrongCall {
			wrongIdx = i
			break
		}
	}
	if wrongIdx < 0 {
		t.Fatal("ReasonWrongCall missing from TUI flagReasons")
	}
	for range wrongIdx {
		m.Update(tea.KeyMsg{Type: tea.KeyDown})
	}
	m.Update(tea.KeyMsg{Type: tea.KeySpace})
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.flagging {
		t.Fatalf("flag modal stayed open: err=%q", m.flagErr)
	}

	// rec2 should now be reopened in the ledger and mgr-b should have been notified.
	gotRec2, err := led.Get(rec2.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gotRec2.State != decide.StateOpen || len(gotRec2.Options) == 0 || !gotRec2.Options[0].Recommended || gotRec2.Options[0].Label != "Hold docs until Monday" {
		t.Fatalf("reopened rec2 = %+v", gotRec2)
	}
	notifiedMgrB := false
	for _, args := range sentBus {
		if len(args) >= 3 && args[0] == "send" && args[1] == "mgr-b" && strings.Contains(args[2], rec2.ID) {
			notifiedMgrB = true
		}
	}
	if !notifiedMgrB {
		t.Fatalf("expected agentbus notification to mgr-b for reopened %s, got %+v", rec2.ID, sentBus)
	}

	// Reply in the digest thread via Backend.Reply -> must notify both mgr-a and mgr-b.
	sentBus = nil
	if _, err := backend.Reply(digest.ID, "Actually ship docs today, keep API on Monday.", ""); err != nil {
		t.Fatalf("digest Reply: %v", err)
	}
	var reached []string
	for _, args := range sentBus {
		if len(args) >= 2 && args[0] == "send" {
			reached = append(reached, args[1])
		}
	}
	if !slices.Contains(reached, "mgr-a") || !slices.Contains(reached, "mgr-b") {
		t.Fatalf("digest reply reached %v, want mgr-a and mgr-b", reached)
	}

	// Verify both events landed in the event log.
	events, err := led.ListRawEvents()
	if err != nil {
		t.Fatal(err)
	}
	var sawGood, sawFlag bool
	for _, ev := range events {
		if ev.Kind == decide.EventGood && ev.RecordID == rec1.ID {
			sawGood = true
		}
		if ev.Kind == decide.EventFlag && ev.RecordID == rec2.ID && ev.ReopenedItemID == rec2.ID {
			sawFlag = true
		}
	}
	if !sawGood || !sawFlag {
		t.Fatalf("events = %+v, want good(%s) and flag(%s)", events, rec1.ID, rec2.ID)
	}
}
