package decide

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestHandoffChangesOwnerNotifyStoresManagerAndDelivers(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	led, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	led.SetClock(func() time.Time { return t0 })

	item, err := led.Create(&Item{
		Owner:      "ada",
		Kind:       KindRelay,
		Question:   "Deploy release v2?",
		NotifyPane: "agentbus:ada",
		Options: []Option{
			{Key: "yes", Label: "Ship it", Recommended: true},
			{Key: "no", Label: "Hold"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t1 := t0.Add(time.Minute)
	led.SetClock(func() time.Time { return t1 })
	if _, err := led.Compose(item.ID, "Please check canary metrics first.", ViaUI, ""); err != nil {
		t.Fatal(err)
	}

	t2 := t0.Add(2 * time.Minute)
	led.SetClock(func() time.Time { return t2 })
	res, err := led.Handoff(item.ID, Handoff{
		To:  "bea",
		By:  "ada",
		Via: ViaCLI,
	})
	if err != nil {
		t.Fatalf("Handoff: %v", err)
	}

	got := res.Item
	if got.Owner != "bea" {
		t.Errorf("Owner = %q, want bea", got.Owner)
	}
	if got.NotifyPane != "agentbus:bea" {
		t.Errorf("NotifyPane = %q, want agentbus:bea", got.NotifyPane)
	}
	if got.Manager != "ada" {
		t.Errorf("Manager = %q, want ada", got.Manager)
	}
	if !got.HandedOff() {
		t.Errorf("HandedOff() = false, want true")
	}
	if disp := got.OwnerDisplay(); disp != "with bea (manager ada)" {
		t.Errorf("OwnerDisplay() = %q, want %q", disp, "with bea (manager ada)")
	}

	// Deliver handoff: working agent receives the whole thread, manager gets a one-line note.
	type busCall struct {
		to   string
		note string
	}
	var calls []busCall
	fakeBus := func(_ context.Context, args []string) ([]byte, error) {
		if len(args) >= 3 && args[0] == "send" {
			calls = append(calls, busCall{to: args[1], note: args[2]})
		}
		return []byte("M-1 delivered\n"), nil
	}
	if _, err := DeliverHandoff(led, Config{}, res, fakeBus, nil); err != nil {
		t.Fatalf("DeliverHandoff: %v", err)
	}

	var workerNote, mgrNote string
	for _, c := range calls {
		switch c.to {
		case "bea":
			workerNote = c.note
		case "ada":
			mgrNote = c.note
		}
	}
	if workerNote == "" {
		t.Fatalf("working agent bea did not receive thread; calls = %+v", calls)
	}
	for _, want := range []string{item.ID, "Deploy release v2?", "Please check canary metrics first.", "decide return"} {
		if !strings.Contains(workerNote, want) {
			t.Errorf("worker handoff note missing %q:\n%s", want, workerNote)
		}
	}
	if mgrNote == "" {
		t.Fatalf("manager ada did not receive one-line note; calls = %+v", calls)
	}
	if strings.Contains(strings.TrimSpace(mgrNote), "\n") {
		t.Errorf("manager note should be one line, got:\n%s", mgrNote)
	}
	if !strings.Contains(mgrNote, item.ID) || !strings.Contains(mgrNote, "bea") {
		t.Errorf("manager note = %q, want item id and worker name", mgrNote)
	}

	// After hand-off, ReplyTargets routes human replies straight to the working agent.
	targets := ReplyTargets(&got, Config{}, "")
	if len(targets) != 1 || targets[0].Name != "bea" || targets[0].Pane != "agentbus:bea" {
		t.Fatalf("ReplyTargets after handoff = %+v, want [{Name:bea Pane:agentbus:bea}]", targets)
	}
	// And NotifyTarget routes answers straight to the working agent.
	pane, machine := NotifyTarget(&got, Config{})
	if pane != "agentbus:bea" || machine != "" {
		t.Fatalf("NotifyTarget after handoff = (%q, %q), want (agentbus:bea, \"\")", pane, machine)
	}

	// Event log records the handoff event.
	evs, err := led.QueryEvents(EventFilter{Kind: EventHandoff})
	if err != nil {
		t.Fatalf("QueryEvents(handoff): %v", err)
	}
	if len(evs) != 1 {
		t.Fatalf("handoff events = %d, want 1", len(evs))
	}
	ev := evs[0]
	if ev.ItemID != item.ID || ev.FromAgent != "ada" || ev.ToAgent != "bea" || ev.Manager != "ada" {
		t.Errorf("handoff event = %+v", ev)
	}
}

func TestHandoffDoneRefusedWithHintAndReturnRestoresManager(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	led, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	led.SetClock(func() time.Time { return t0 })

	item, err := led.Create(&Item{
		Owner:      "ada",
		Kind:       KindRelay,
		Question:   "Fix flaky test",
		NotifyPane: "agentbus:ada",
		FreeText:   true,
	})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := led.Handoff(item.ID, Handoff{To: "bea", By: "ada", Via: ViaCLI}); err != nil {
		t.Fatalf("Handoff: %v", err)
	}

	// Working agent cannot close a handed-off thread with Done or DoneQuiet.
	if _, err := led.Done(item.ID, "fixed it"); err == nil {
		t.Fatal("Done on handed-off thread succeeded, want refusal")
	} else if !strings.Contains(err.Error(), "decide return") {
		t.Errorf("Done error = %q, want hint mentioning decide return", err.Error())
	}
	if _, err := led.DoneQuiet(item.ID, "bea", "fixed it"); err == nil {
		t.Fatal("DoneQuiet on handed-off thread succeeded, want refusal")
	} else if !strings.Contains(err.Error(), "decide return") {
		t.Errorf("DoneQuiet error = %q, want hint mentioning decide return", err.Error())
	}

	// Return hands back to manager, posts summary in thread, and notifies manager.
	t1 := t0.Add(5 * time.Minute)
	led.SetClock(func() time.Time { return t1 })
	retRes, err := led.Return(item.ID, Return{
		Summary: "Stabilized watcher shutdown; 100/100 green.",
		By:      "bea",
		Via:     ViaCLI,
	})
	if err != nil {
		t.Fatalf("Return: %v", err)
	}
	got := retRes.Item
	if got.Owner != "ada" {
		t.Errorf("Owner after return = %q, want ada", got.Owner)
	}
	if got.NotifyPane != "agentbus:ada" {
		t.Errorf("NotifyPane after return = %q, want agentbus:ada", got.NotifyPane)
	}
	if got.Manager != "" || got.HandedOff() {
		t.Errorf("Manager after return = %q (HandedOff=%v), want empty/false", got.Manager, got.HandedOff())
	}
	if disp := got.OwnerDisplay(); disp != "ada" {
		t.Errorf("OwnerDisplay after return = %q, want ada", disp)
	}
	last := got.Messages[len(got.Messages)-1]
	if !strings.Contains(last.Text, "Stabilized watcher shutdown; 100/100 green.") {
		t.Errorf("last message = %q, want return summary", last.Text)
	}

	var mgrTo, mgrNote string
	fakeBus := func(_ context.Context, args []string) ([]byte, error) {
		if len(args) >= 3 && args[0] == "send" {
			mgrTo, mgrNote = args[1], args[2]
		}
		return []byte("M-2 delivered\n"), nil
	}
	if _, err := DeliverReturn(led, Config{}, retRes, fakeBus, nil); err != nil {
		t.Fatalf("DeliverReturn: %v", err)
	}
	if mgrTo != "ada" {
		t.Errorf("return notified %q, want ada", mgrTo)
	}
	if !strings.Contains(mgrNote, item.ID) || !strings.Contains(mgrNote, "Stabilized watcher shutdown; 100/100 green.") {
		t.Errorf("return manager note = %q, want id and summary", mgrNote)
	}

	// Event log has both handoff and return events.
	raw, err := led.ListRawEvents()
	if err != nil {
		t.Fatalf("ListRawEvents: %v", err)
	}
	if len(raw) != 2 || raw[0].Kind != EventHandoff || raw[1].Kind != EventReturn {
		t.Fatalf("raw events = %+v, want [handoff, return]", raw)
	}
	if raw[1].FromAgent != "bea" || raw[1].ToAgent != "ada" || raw[1].Note != "Stabilized watcher shutdown; 100/100 green." {
		t.Errorf("return event = %+v", raw[1])
	}

	// After hand-back, manager can close the thread with Done.
	if _, err := led.Done(item.ID, "reported to human and closed"); err != nil {
		t.Fatalf("Done after return failed: %v", err)
	}
}

func TestHandoffAndReturnValidationErrors(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	led, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	item, err := led.Create(&Item{Owner: "ada", Kind: KindRelay, Question: "Check?", FreeText: true})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := led.Handoff(item.ID, Handoff{To: "  "}); err == nil {
		t.Error("empty To succeeded")
	}
	if _, err := led.Handoff(item.ID, Handoff{To: "ada"}); err == nil {
		t.Error("handoff to current owner succeeded")
	}
	if _, err := led.Return(item.ID, Return{Summary: "done"}); err == nil {
		t.Error("return on non-handed-off item succeeded")
	}
	if _, err := led.Handoff(item.ID, Handoff{To: "bea"}); err != nil {
		t.Fatal(err)
	}
	if _, err := led.Return(item.ID, Return{Summary: "  "}); err == nil {
		t.Error("return with empty summary succeeded")
	}

	// UI DoneVia still closes a handed-off item when the human explicitly archives/closes it.
	if _, err := led.DoneVia(item.ID, "archived", ViaUI); err != nil {
		t.Fatalf("UI DoneVia on handed-off item failed: %v", err)
	}
	if _, err := led.Handoff(item.ID, Handoff{To: "cid"}); err == nil {
		t.Error("handoff on done item succeeded")
	}
	if _, err := led.Return(item.ID, Return{Summary: "late"}); err == nil {
		t.Error("return on done item succeeded")
	}
}
