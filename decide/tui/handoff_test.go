package tui

import (
	"context"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/chorong-sh/chorong/decide"
)

func TestTUIHandoffAndReturnFromInbox(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	led := openLedger(t, dir)
	t0 := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	led.SetClock(func() time.Time { return t0 })
	item := mustCreate(t, led, &decide.Item{
		Owner:      "ada",
		Kind:       decide.KindRelay,
		Question:   "Migrate table users?",
		NotifyPane: "agentbus:ada",
		Options: []decide.Option{
			{Key: "yes", Label: "Yes", Recommended: true},
			{Key: "no", Label: "No"},
		},
	})

	type busCall struct {
		to   string
		note string
	}
	var calls []busCall
	fakeBus := func(_ context.Context, args []string) ([]byte, error) {
		if len(args) > 0 && args[0] == "list" {
			return []byte(`[{"name":"ada","liveness":"live"},{"name":"bea","liveness":"live","when":"backend worker"},{"name":"cid","liveness":"dead"}]`), nil
		}
		if len(args) >= 3 && args[0] == "send" {
			calls = append(calls, busCall{to: args[1], note: args[2]})
		}
		return []byte("m-1 delivered\n"), nil
	}

	b := &LocalBackend{
		Dir:    dir,
		Now:    func() time.Time { return t0.Add(time.Minute) },
		BusRun: fakeBus,
	}
	m := NewWithBackend(b)
	m.width, m.height = 120, 30
	m.busOn = true
	m.busRun = fakeBus
	m.busKnown = true
	m.busNames = []Target{
		{Name: "ada", Bus: true},
		{Name: "bea", Bus: true, When: "backend worker"},
		{Name: "cid", Bus: true, Dead: true},
	}
	if err := m.Reload(); err != nil {
		t.Fatal(err)
	}

	// Press 'H' before handoff: refused, does not open return overlay.
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'H'}})
	if m.returning {
		t.Fatal("H opened return overlay on non-handed-off item")
	}

	// Press 'h' in list view to hand off.
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'h'}})
	if !m.handoffPick {
		t.Fatalf("h did not open handoff picker; status=%q", m.status)
	}
	view := visibleLine(m.View())
	if !strings.Contains(view, "bea") || strings.Contains(view, "  ada") {
		t.Fatalf("handoff picker should list bea and omit current owner ada:\n%s", view)
	}

	// Select first candidate (bea) with Enter.
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.handoffPick {
		t.Fatalf("handoff picker stayed open; err=%q status=%q", m.handoffErr, m.status)
	}

	got, err := led.Get(item.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Owner != "bea" || got.NotifyPane != "agentbus:bea" || got.Manager != "ada" {
		t.Fatalf("after TUI handoff: owner=%q pane=%q manager=%q", got.Owner, got.NotifyPane, got.Manager)
	}

	// List and detail views show "with bea (manager ada)".
	listView := visibleLine(m.View())
	if !strings.Contains(listView, "with bea (manager ada)") {
		t.Fatalf("list view missing 'with bea (manager ada)':\n%s", listView)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.mode != modeDetail {
		t.Fatalf("mode = %d, want modeDetail", m.mode)
	}
	detailView := visibleLine(m.View())
	if !strings.Contains(detailView, "with bea (manager ada)") {
		t.Fatalf("detail view missing 'with bea (manager ada)':\n%s", detailView)
	}

	// Verify both working agent and manager were notified.
	var sawBea, sawAda bool
	for _, c := range calls {
		if c.to == "bea" && strings.Contains(c.note, "Migrate table users?") {
			sawBea = true
		}
		if c.to == "ada" && !strings.Contains(strings.TrimSpace(c.note), "\n") {
			sawAda = true
		}
	}
	if !sawBea || !sawAda {
		t.Fatalf("handoff deliveries: sawBea=%v sawAda=%v calls=%+v", sawBea, sawAda, calls)
	}

	// Press 'H' in detail view to hand back to manager.
	calls = nil
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'H'}})
	if !m.returning {
		t.Fatalf("H did not open return overlay; status=%q", m.status)
	}
	for _, r := range "migration done" {
		m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.returning {
		t.Fatalf("return overlay stayed open; err=%q status=%q", m.returnErr, m.status)
	}

	got, err = led.Get(item.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Owner != "ada" || got.NotifyPane != "agentbus:ada" || got.Manager != "" {
		t.Fatalf("after TUI return: owner=%q pane=%q manager=%q", got.Owner, got.NotifyPane, got.Manager)
	}
	if len(calls) != 1 || calls[0].to != "ada" || !strings.Contains(calls[0].note, "migration done") {
		t.Fatalf("return calls = %+v, want notification to ada with summary", calls)
	}

	// Event log has both handoff and return.
	raw, err := led.ListRawEvents()
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) != 2 || raw[0].Kind != decide.EventHandoff || raw[1].Kind != decide.EventReturn {
		t.Fatalf("events = %+v", raw)
	}
}
