package mailbox

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/chorong-sh/chorong/agentbus/internal/adapter"
	"github.com/chorong-sh/chorong/agentbus/internal/adapter/fake"
	"github.com/chorong-sh/chorong/agentbus/internal/eventlog"
	"github.com/chorong-sh/chorong/agentbus/internal/registry"
)

func openServiceBox(t *testing.T) (*Mailbox, *fake.Adapter, *eventlog.Log) {
	t.Helper()
	dir := t.TempDir()
	recipient := "herdr:local/default/w1:p1"
	ad := &fake.Adapter{
		AdapterName: "herdr",
		Reach:       map[string]adapter.State{recipient: adapter.StateIdle},
		PaneHandles: map[string]string{"p1": recipient},
	}
	lg := eventlog.Open(dir)
	reg, err := registry.Open(dir, []adapter.Adapter{ad}, lg)
	if err != nil {
		t.Fatal(err)
	}
	reg.SetServices([]registry.Service{
		{Name: "ops/bot", Units: []string{"bot.service", "bot-aux.service"}, When: "runs scheduled tasks"},
	}, "local", func(_ context.Context, _ string) string { return "alive" })
	if _, err := reg.Register(context.Background(), []string{"HERDR_PANE_ID=p1"}, "ops/inbox", "handles inbox"); err != nil {
		t.Fatal(err)
	}
	box, err := Open(dir, reg, []adapter.Adapter{ad}, lg, 0)
	if err != nil {
		t.Fatal(err)
	}
	box.SetServiceResolver(func(_ context.Context, p Peer) (ServiceIdentity, bool) {
		if !p.HasUID || p.UID != 1000 {
			return ServiceIdentity{}, false
		}
		if p.PID == 4242 {
			return ServiceIdentity{Name: "ops/bot", Handle: "service:local/bot.service"}, true
		}
		if p.PID == 4243 {
			return ServiceIdentity{Name: "ops/bot", Handle: "service:local/bot-aux.service"}, true
		}
		return ServiceIdentity{}, false
	})
	return box, ad, lg
}

func TestMailboxServiceCallerStampsNameAndEventActor(t *testing.T) {
	box, _, lg := openServiceBox(t)

	ctx := WithPeer(context.Background(), Peer{PID: 4242, UID: 1000, HasUID: true})
	res, err := box.Send(ctx, nil, 4242, "ops/inbox", "nightly sync done", Options{})
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	msg, err := box.get(res.ID)
	if err != nil {
		t.Fatal(err)
	}
	if msg.From != "ops/bot" {
		t.Errorf("From = %q, want ops/bot", msg.From)
	}
	if len(msg.FromNames) != 1 || msg.FromNames[0] != "ops/bot" {
		t.Errorf("FromNames = %#v, want [ops/bot]", msg.FromNames)
	}
	if msg.SenderHandle != "service:local/bot.service" {
		t.Errorf("SenderHandle = %q, want service:local/bot.service", msg.SenderHandle)
	}
	if msg.Replyable {
		t.Error("Replyable = true, want false for send-only service")
	}

	lines, err := lg.Read(eventlog.Filter{Event: eventlog.EventSend, MsgID: res.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(lines) != 1 {
		t.Fatalf("send log lines = %q", lines)
	}
	var ev eventlog.Event
	if err := json.Unmarshal([]byte(lines[0]), &ev); err != nil {
		t.Fatal(err)
	}
	if ev.Actor != "ops/bot" {
		t.Errorf("event actor = %q, want ops/bot", ev.Actor)
	}

	// Non-matching peer falls back to anon.
	anonCtx := WithPeer(context.Background(), Peer{PID: 9999, UID: 1000, HasUID: true})
	anonRes, err := box.Send(anonCtx, nil, 9999, "ops/inbox", "from shell", Options{})
	if err != nil {
		t.Fatalf("anon Send: %v", err)
	}
	anonMsg, err := box.get(anonRes.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(anonMsg.From, "anon:") {
		t.Errorf("non-matching From = %q, want anon:*", anonMsg.From)
	}

	// Multiplexer pane NEVER matches a service, even if peer PID would match.
	paneRes, err := box.Send(ctx, []string{"HERDR_PANE_ID=p1"}, 4242, "ops/inbox", "from pane", Options{})
	if err != nil {
		t.Fatalf("pane Send: %v", err)
	}
	paneMsg, err := box.get(paneRes.ID)
	if err != nil {
		t.Fatal(err)
	}
	if paneMsg.From != "ops/inbox" || !strings.HasPrefix(paneMsg.SenderHandle, "herdr:") {
		t.Errorf("pane From=%q SenderHandle=%q, want pane identity", paneMsg.From, paneMsg.SenderHandle)
	}

	// Even an unrecognized pane (HERDR_PANE_ID set) must fall back to anon, never service.
	unknownPaneRes, err := box.Send(ctx, []string{"HERDR_PANE_ID=w9:p9"}, 4242, "ops/inbox", "from unknown pane", Options{})
	if err != nil {
		t.Fatalf("unknown pane Send: %v", err)
	}
	unknownPaneMsg, err := box.get(unknownPaneRes.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(unknownPaneMsg.From, "anon:") {
		t.Errorf("unknown pane From = %q, want anon:* (never service)", unknownPaneMsg.From)
	}

	// ResolveService matches the same peer and refuses multiplexer/forwarded callers.
	svc, ok := box.ResolveService(ctx, nil, 4242)
	if !ok || svc.Name != "ops/bot" || svc.Handle != "service:local/bot.service" {
		t.Fatalf("ResolveService(4242) = (%+v, %v)", svc, ok)
	}
	if _, ok := box.ResolveService(ctx, []string{"HERDR_PANE_ID=p1"}, 4242); ok {
		t.Fatal("ResolveService matched despite HERDR_PANE_ID")
	}
	if _, ok := box.ResolveService(adapter.WithForwardedCaller(ctx, "herdr:remote/default/w1:p1"), nil, 4242); ok {
		t.Fatal("ResolveService matched despite forwarded caller")
	}
}

func TestMailboxSendReplyAndWakeToServiceRefused(t *testing.T) {
	box, _, _ := openServiceBox(t)

	// Send addressed to service name fails with ErrSendOnlyService.
	_, err := box.Send(context.Background(), []string{"HERDR_PANE_ID=p1"}, 0, "ops/bot", "hi", Options{})
	if !errors.Is(err, ErrSendOnlyService) || err.Error() != "ops/bot is a send-only service" {
		t.Fatalf("Send(ops/bot) err = %v, want ops/bot is a send-only service", err)
	}

	// Send addressed to service handle fails the same way.
	_, err = box.Send(context.Background(), []string{"HERDR_PANE_ID=p1"}, 0, "service:local/bot.service", "hi", Options{})
	if !errors.Is(err, ErrSendOnlyService) || err.Error() != "ops/bot is a send-only service" {
		t.Fatalf("Send(service handle) err = %v, want ops/bot is a send-only service", err)
	}

	// Wake addressed to service name fails the same way.
	_, err = box.Wake(context.Background(), "ops/bot")
	if !errors.Is(err, ErrSendOnlyService) || err.Error() != "ops/bot is a send-only service" {
		t.Fatalf("Wake(ops/bot) err = %v, want ops/bot is a send-only service", err)
	}

	// Reply addressed directly to service name fails the same way.
	_, err = box.Reply(context.Background(), []string{"HERDR_PANE_ID=p1"}, 0, "ops/bot", "hi", Options{})
	if !errors.Is(err, ErrSendOnlyService) || err.Error() != "ops/bot is a send-only service" {
		t.Fatalf("Reply(ops/bot) err = %v, want ops/bot is a send-only service", err)
	}

	// Reply to a service's message fails the same way.
	svcCtx := WithPeer(context.Background(), Peer{PID: 4242, UID: 1000, HasUID: true})
	sent, err := box.Send(svcCtx, nil, 4242, "ops/inbox", "alert", Options{})
	if err != nil {
		t.Fatal(err)
	}
	_, err = box.Reply(context.Background(), []string{"HERDR_PANE_ID=p1"}, 0, sent.ID, "ack", Options{})
	if !errors.Is(err, ErrSendOnlyService) || err.Error() != "ops/bot is a send-only service" {
		t.Fatalf("Reply(service msg) err = %v, want ops/bot is a send-only service", err)
	}

	// replyTarget directly reports send-only service too.
	orig, err := box.get(sent.ID)
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = box.replyTarget(context.Background(), orig)
	if !errors.Is(err, ErrSendOnlyService) || err.Error() != "ops/bot is a send-only service" {
		t.Fatalf("replyTarget(service msg) err = %v, want ops/bot is a send-only service", err)
	}
}
