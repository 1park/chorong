package mailbox

import (
	"context"
	"testing"
	"time"

	"github.com/chorong-sh/chorong/agentbus/internal/adapter"
	"github.com/chorong-sh/chorong/agentbus/internal/adapter/fake"
	"github.com/chorong-sh/chorong/agentbus/internal/lastturn"
)

func TestPostHandoffAcceptsReplyWithoutCallerPane(t *testing.T) {
	const target = "herdr:local/s1/w1:p1"
	ad := &fake.Adapter{
		AdapterName: "herdr",
		Reach:       map[string]adapter.State{target: adapter.StateIdle},
		Result:      map[string]adapter.Result{target: adapter.ResultAccepted},
		PaneHandles: map[string]string{"p1": target},
	}
	box, _ := openAmbiguous(t, ad)
	ctx := context.Background()
	if _, err := box.reg.Register(ctx, []string{"HERDR_PANE_ID=p1"}, "ops/x", "working"); err != nil {
		t.Fatal(err)
	}
	res, err := box.PostHandoff(ctx, "agentbus restart", "ops/x", "write your handoff note, then reply done")
	if err != nil {
		t.Fatal(err)
	}
	if res.State != stateDelivered {
		t.Fatalf("handoff state = %q, want delivered", res.State)
	}
	rep, err := box.Reply(ctx, []string{"HERDR_PANE_ID=p1"}, 0, res.ID, "done", Options{})
	if err != nil {
		t.Fatalf("Reply to handoff failed: %v", err)
	}
	if rep.State != stateDelivered {
		t.Fatalf("reply state = %q, want delivered", rep.State)
	}
	answers, err := box.Replies(res.ID)
	if err != nil || len(answers) != 1 || !answers[0].Addressed || answers[0].Text != "done" {
		t.Fatalf("Replies = %+v, %v", answers, err)
	}
}

func TestUnreadAfterHandoffChecksTranscriptTurns(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	delivered := []DeliveredMessage{
		{ID: "m-read", From: "sender-a", DeliveredAt: t0.Add(time.Second), State: stateDelivered},
		{ID: "m-unread-no-assistant", From: "sender-b", DeliveredAt: t0.Add(2 * time.Second), State: stateDelivered},
		{ID: "m-unread-missing", From: "sender-c", DeliveredAt: t0.Add(3 * time.Second), State: stateDelivered},
	}
	turns := []lastturn.Turn{
		{Role: "user", Text: "[agentbus m-read from sender-a]\nhello"},
		{Role: "assistant", Text: "acknowledged"},
		{Role: "user", Text: "[agentbus m-unread-no-assistant from sender-b]\nlast minute note"},
	}
	got := UnreadAfterHandoff(delivered, turns, true, t0.Add(5*time.Second))
	if len(got) != 2 || got[0].ID != "m-unread-no-assistant" || got[1].ID != "m-unread-missing" {
		t.Fatalf("UnreadAfterHandoff = %+v", got)
	}
}

func TestResendToHolderMarksResendOfAndDelivers(t *testing.T) {
	const (
		oldHandle = "herdr:local/s1/w1:p1"
		newHandle = "herdr:local/s2/w1:p1"
		sender    = "herdr:local/s9/w1:p9"
	)
	ad := &fake.Adapter{
		AdapterName: "herdr",
		Reach: map[string]adapter.State{
			oldHandle: adapter.StateIdle,
			newHandle: adapter.StateIdle,
			sender:    adapter.StateIdle,
		},
		Result: map[string]adapter.Result{
			oldHandle: adapter.ResultAccepted,
			newHandle: adapter.ResultAccepted,
			sender:    adapter.ResultAccepted,
		},
		PaneHandles: map[string]string{"p1": oldHandle, "p9": sender},
	}
	box, _ := openAmbiguous(t, ad)
	ctx := context.Background()
	if _, err := box.reg.Register(ctx, []string{"HERDR_PANE_ID=p1"}, "ops/x", "old"); err != nil {
		t.Fatal(err)
	}
	if _, err := box.reg.Register(ctx, []string{"HERDR_PANE_ID=p9"}, "ops/sender", "sends"); err != nil {
		t.Fatal(err)
	}
	orig, err := box.Send(ctx, []string{"HERDR_PANE_ID=p9"}, 0, "ops/x", "don't forget this", Options{})
	if err != nil {
		t.Fatal(err)
	}
	resent, err := box.ResendToHolder(ctx, orig.ID, "ops/x", newHandle)
	if err != nil {
		t.Fatal(err)
	}
	if resent.OriginalID != orig.ID || resent.From != "ops/sender" || resent.State != stateDelivered {
		t.Fatalf("resent = %+v", resent)
	}
	msg, err := box.get(resent.ID)
	if err != nil {
		t.Fatal(err)
	}
	if msg.ResendOf != orig.ID || msg.Handle != newHandle || msg.Body != "don't forget this" {
		t.Fatalf("stored resent msg = %+v", msg)
	}
}

func TestCodexHandoffDoesNotConsumeAnotherTurnsReply(t *testing.T) {
	d := DeliveredMessage{ID: "m-stage-4"}
	turns := []lastturn.Turn{
		{Role: "user", Text: "[agentbus m-stage-4 from tester]\nwork", TurnID: "t1"},
		{Role: "terminal", TurnID: "t1"},
		{Role: "user", Text: "unrelated", TurnID: "t2"},
		{Role: "assistant", Text: "second answer", TurnID: "t2"},
	}
	if i := lastUserTurnWithID(turns, d.ID); i != 0 {
		t.Fatalf("message index = %d", i)
	}
	if _, _, ok := firstAssistantAfter(turns, 0); ok {
		t.Fatal("the failed turn acquired the next turn's answer")
	}
	if got := UnreadAfterHandoff([]DeliveredMessage{d}, turns, true, time.Time{}); len(got) != 1 {
		t.Fatalf("handoff discarded an unanswered Codex message: %v", got)
	}
	if _, _, ok := firstAssistantAfter(turns, 2); !ok {
		t.Fatal("second turn's matching reply was lost")
	}
	legacy := []lastturn.Turn{{Role: "user"}, {Role: "user"}, {Role: "assistant"}}
	if _, _, ok := firstAssistantAfter(legacy, 0); !ok {
		t.Fatal("legacy transcripts without turn IDs must keep existing behavior")
	}
}
