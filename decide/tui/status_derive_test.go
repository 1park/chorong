package tui

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/chorong-sh/chorong/decide"
)

func TestStatusBoardShowsDerivedAgentItemsAndBus(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	now := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)

	led := openLedger(t, dir)
	led.SetClock(func() time.Time { return now.Add(-2 * time.Hour) })
	mustCreate(t, led, &decide.Item{
		Owner: "alpha", Question: "Ship release?", Kind: decide.KindRelay, FreeText: true,
	})
	led.SetClock(func() time.Time { return now.Add(-20 * time.Minute) })
	mustCreate(t, led, &decide.Item{
		Owner: "alpha", Question: "Newer open?", Kind: decide.KindRelay, FreeText: true,
	})
	led.SetClock(func() time.Time { return now.Add(-50 * time.Minute) })
	ansItem := mustCreate(t, led, &decide.Item{
		Owner: "alpha", Question: "Deploy staging?", Kind: decide.KindRelay, FreeText: true,
	})
	led.SetClock(func() time.Time { return now.Add(-5 * time.Minute) })
	if _, err := led.Answer(ansItem.ID, "yes", decide.ViaUI); err != nil {
		t.Fatal(err)
	}

	m := New(dir)
	m.Now = func() time.Time { return now }
	m.busOn = true
	m.busRun = func(_ context.Context, args []string) ([]byte, error) {
		if strings.Join(args, " ") == "list --json" {
			return []byte(`[
				{"name":"alpha","when":"fixes inbox","liveness":"alive","liveness_age":15,"handle":"mac/w1:p1"},
				{"name":"beta","when":"idle docs","liveness":"hibernated","liveness_age":600,"handle":"mac/w1:p2"}
			]`), nil
		}
		return []byte("[]"), nil
	}
	if err := m.Reload(); err != nil {
		t.Fatal(err)
	}
	m.width, m.height = 160, 24
	press(t, m, "gs")
	view := m.View()

	header := visibleLine(lineContaining(view, "blocker"))
	if header == "" || !strings.Contains(header, "open") || !strings.Contains(header, "next") {
		t.Fatalf("status header missing derived columns:\n%s", view)
	}
	alphaLine := visibleLine(lineContaining(view, "alpha"))
	for _, want := range []string{"alpha", "alive", "3", "D-001 (2h) Ship release?", "D-003 Deploy staging?", "fixes inbox"} {
		if !strings.Contains(alphaLine, want) {
			t.Errorf("alpha row missing %q:\n%s", want, alphaLine)
		}
	}
	betaLine := visibleLine(lineContaining(view, "beta"))
	if !strings.Contains(betaLine, "beta") || !strings.Contains(betaLine, "hibernated") || !strings.Contains(betaLine, "0") || strings.Contains(betaLine, "D-") {
		t.Errorf("beta row unexpected:\n%s", betaLine)
	}
}

func TestStatusBoardWithoutBusDerivesFromStoredAndItems(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	now := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)

	led := openLedger(t, dir)
	led.SetClock(func() time.Time { return now.Add(-3 * time.Hour) })
	mustCreate(t, led, &decide.Item{
		Owner: "alpha", Question: "Approve deploy?", Kind: decide.KindRelay, FreeText: true,
	})
	board, err := decide.OpenStatus(dir)
	if err != nil {
		t.Fatal(err)
	}
	board.SetClock(func() time.Time { return now })
	if _, err := board.SetAgent("alpha", decide.StatusWorking, "local work"); err != nil {
		t.Fatal(err)
	}

	m := New(dir)
	m.Now = func() time.Time { return now }
	if err := m.Reload(); err != nil {
		t.Fatal(err)
	}
	m.width, m.height = 140, 24
	press(t, m, "gs")
	alphaLine := visibleLine(lineContaining(m.View(), "alpha"))
	for _, want := range []string{"alpha", "working", "1", "D-001 (3h) Approve deploy?", "local work"} {
		if !strings.Contains(alphaLine, want) {
			t.Errorf("alpha row missing %q:\n%s", want, alphaLine)
		}
	}
}
