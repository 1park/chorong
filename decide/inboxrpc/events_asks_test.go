package inboxrpc

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chorong-sh/chorong/decide"
)

func TestFlagReasonsAndAsksRoundTrip(t *testing.T) {
	cfgDir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", cfgDir)
	cfgPath := filepath.Join(cfgDir, "decide", "config.json")
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfgPath, []byte(`{"asks":{"enabled":true},"reasons":[{"id":"vague-pronoun","category":"main-text","label":"Vague pronoun"},{"id":"already-decided","category":"escalation","label":"should not have been asked: an earlier human decision covers it"},{"id":"other","category":"other","label":"Other"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}

	h := newHub(t)
	h.server.Display = func() (decide.DisplaySettings, error) {
		f, err := decide.LoadConfigFile()
		if err != nil {
			return decide.DisplaySettings{}, fmt.Errorf("load config: %w", err)
		}
		return f.Display(), nil
	}
	it := h.create(t, &decide.Item{
		Question: "Pick reviewer?",
		Owner:    "ada",
		Options: []decide.Option{
			{Key: "a", Label: "Ask Alice", Recommended: true, Ask: "Alice: review PR", AskLinks: []string{"PR-9"}},
			{Key: "b", Label: "Skip"},
		},
	})
	c := connect(t, h)

	reasons, err := c.Reasons()
	if err != nil {
		t.Fatalf("Reasons: %v", err)
	}
	if len(reasons) != 3 || reasons[0].ID != "vague-pronoun" {
		t.Fatalf("reasons = %+v", reasons)
	}

	msgIdx := 0
	ev, err := c.Flag(it.ID, &msgIdx, []string{"already-decided"}, "Unclear wording", "D-001")
	if err != nil {
		t.Fatalf("Flag: %v", err)
	}
	if ev.Kind != decide.EventFlag || ev.SendingAgent != "ada" || ev.EarlierItemID != it.ID {
		t.Fatalf("flag event = %+v", ev)
	}

	goodEv, err := c.Good(it.ID, &msgIdx, "Clear options")
	if err != nil {
		t.Fatalf("Good: %v", err)
	}
	if goodEv.Kind != decide.EventGood || goodEv.SendingAgent != "ada" || goodEv.Note != "Clear options" {
		t.Fatalf("good event = %+v", goodEv)
	}

	enabled, err := c.AsksEnabled()
	if err != nil || !enabled {
		t.Fatalf("AsksEnabled = %v, %v", enabled, err)
	}
	if _, err := c.Answer(it.ID, "a"); err != nil {
		t.Fatalf("Answer: %v", err)
	}
	eventually(t, func() bool {
		asks, lerr := c.ListAsks()
		return lerr == nil && len(asks) == 1 && asks[0].Person == "Alice"
	}, "ask did not replicate via watch")

	asks, err := c.ListAsks()
	if err != nil {
		t.Fatal(err)
	}
	closed, err := c.CloseAsk(asks[0].ID, decide.AskStatusDone, "Alice reviewed PR")
	if err != nil {
		t.Fatalf("CloseAsk: %v", err)
	}
	if closed.Status != decide.AskStatusDone || closed.CloseReason != "Alice reviewed PR" {
		t.Fatalf("closed ask = %+v", closed)
	}
	updatedItem, err := c.Get(it.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(updatedItem.Messages) == 0 || updatedItem.Messages[len(updatedItem.Messages)-1].Author != "system" {
		t.Fatalf("item thread did not get system note: %+v", updatedItem.Messages)
	}
	_ = time.Second
}

func TestHandoffAndReturnThroughHub(t *testing.T) {
	h := newHub(t)
	var busTargets []string
	h.server.Backend.BusRun = func(_ context.Context, args []string) ([]byte, error) {
		if len(args) >= 3 && args[0] == "send" {
			busTargets = append(busTargets, args[1])
		}
		return []byte("m-1 delivered\n"), nil
	}
	it := h.create(t, &decide.Item{
		Question:   "Hand off over hub?",
		Owner:      "ada",
		NotifyPane: "agentbus:ada",
		FreeText:   true,
	})
	c := connect(t, h)

	handed, err := c.Handoff(it.ID, "bea")
	if err != nil {
		t.Fatalf("Handoff: %v", err)
	}
	if handed.Owner != "bea" || handed.Manager != "ada" || handed.NotifyPane != "agentbus:bea" {
		t.Fatalf("handed = owner:%q manager:%q pane:%q", handed.Owner, handed.Manager, handed.NotifyPane)
	}
	if !strings.Contains(strings.Join(busTargets, ","), "bea") || !strings.Contains(strings.Join(busTargets, ","), "ada") {
		t.Fatalf("handoff busTargets = %v", busTargets)
	}

	busTargets = nil
	ret, err := c.Return(it.ID, "work complete")
	if err != nil {
		t.Fatalf("Return: %v", err)
	}
	if ret.Owner != "ada" || ret.Manager != "" || ret.NotifyPane != "agentbus:ada" {
		t.Fatalf("returned = owner:%q manager:%q pane:%q", ret.Owner, ret.Manager, ret.NotifyPane)
	}
	if len(busTargets) != 1 || busTargets[0] != "ada" {
		t.Fatalf("return busTargets = %v, want [ada]", busTargets)
	}
}

func TestWrongCallFlagAndDigestReplyThroughHub(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	h := newHub(t)
	led, err := decide.Open(h.dir)
	if err != nil {
		t.Fatal(err)
	}
	day1 := time.Date(2026, 11, 27, 10, 0, 0, 0, time.UTC)
	led.SetClock(func() time.Time { day1 = day1.Add(time.Minute); return day1 })
	base, err := led.Create(&decide.Item{
		Class:    decide.ClassDecision,
		Kind:     decide.KindRelay,
		Owner:    "ada",
		Question: "Use SQLite?",
		Options:  []decide.Option{{Key: "y", Label: "Yes", Recommended: true}, {Key: "n", Label: "No"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	ans, err := led.Answer(base.ID, "y", decide.ViaUI)
	if err != nil {
		t.Fatal(err)
	}
	cite := decide.FormatCite(ans.ID, ans.AnsweredAt)
	rec, err := led.CreateRecord(decide.RecordInput{
		Asker:    "w1",
		Manager:  "mgr-hub",
		Question: "Local cache DB?",
		Decision: "Use SQLite",
		Cites:    []string{cite},
	})
	if err != nil {
		t.Fatal(err)
	}
	digest, created, err := led.EnsureDailyDigest(time.Date(2026, 11, 28, 9, 0, 0, 0, time.UTC))
	if err != nil || !created {
		t.Fatalf("EnsureDailyDigest: created=%v err=%v", created, err)
	}

	var busTargets []string
	h.server.Backend.BusRun = func(_ context.Context, args []string) ([]byte, error) {
		if len(args) >= 2 && args[0] == "send" {
			busTargets = append(busTargets, args[1])
		}
		return []byte("m-1 delivered\n"), nil
	}
	c := connect(t, h)

	idx := 0
	ev, err := c.Flag(digest.ID, &idx, []string{decide.ReasonWrongCall}, "use Postgres instead", "")
	if err != nil {
		t.Fatalf("hub Flag wrong-call: %v", err)
	}
	if ev.ReopenedItemID != rec.ID {
		t.Fatalf("ev.ReopenedItemID = %q, want %q", ev.ReopenedItemID, rec.ID)
	}
	if len(busTargets) != 1 || busTargets[0] != "mgr-hub" {
		t.Fatalf("wrong-call busTargets = %v, want [mgr-hub]", busTargets)
	}

	busTargets = nil
	if _, err := c.Reply(digest.ID, "Overruling in digest thread", ""); err != nil {
		t.Fatalf("hub Reply digest: %v", err)
	}
	if len(busTargets) != 1 || busTargets[0] != "mgr-hub" {
		t.Fatalf("digest reply busTargets = %v, want [mgr-hub]", busTargets)
	}
}
