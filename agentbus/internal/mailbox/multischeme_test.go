package mailbox

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/chorong-sh/chorong/agentbus/internal/adapter"
	"github.com/chorong-sh/chorong/agentbus/internal/adapter/fake"
	"github.com/chorong-sh/chorong/agentbus/internal/eventlog"
	"github.com/chorong-sh/chorong/agentbus/internal/registry"
)

type strictSchemeAdapter struct {
	*fake.Adapter
	envKey string
}

func (s *strictSchemeAdapter) Identify(_ context.Context, env []string) (string, error) {
	for _, entry := range env {
		if k, v, ok := strings.Cut(entry, "="); ok && k == s.envKey && v != "" {
			if h, exists := s.PaneHandles[v]; exists {
				return h, nil
			}
			return "", errors.New("unknown id " + v)
		}
	}
	return "", errors.New("missing " + s.envKey)
}

func (s *strictSchemeAdapter) State(ctx context.Context, handle string) (adapter.State, error) {
	scheme, ok := adapter.Scheme(handle)
	if !ok || scheme != s.AdapterName {
		return adapter.StateUnknown, errors.New("handle " + handle + " is not a " + s.AdapterName + " handle")
	}
	return s.Adapter.State(ctx, handle)
}

func multiSchemeWorld(t *testing.T) (*Mailbox, *registry.Registry, *strictSchemeAdapter, *strictSchemeAdapter, *fakeNow) {
	t.Helper()
	dir := t.TempDir()
	const (
		herdrHandle = "herdr:local/s1/w1:p1"
		paseoHandle = "paseo:local/ag-1"
	)
	herdrAd := &strictSchemeAdapter{
		Adapter: &fake.Adapter{
			AdapterName: "herdr",
			Reach:       map[string]adapter.State{herdrHandle: adapter.StateIdle},
			Result:      map[string]adapter.Result{herdrHandle: adapter.ResultAccepted},
			PaneHandles: map[string]string{"p1": herdrHandle},
		},
		envKey: "HERDR_PANE_ID",
	}
	paseoAd := &strictSchemeAdapter{
		Adapter: &fake.Adapter{
			AdapterName: "paseo",
			Reach:       map[string]adapter.State{paseoHandle: adapter.StateIdle},
			Result:      map[string]adapter.Result{paseoHandle: adapter.ResultAccepted},
			PaneHandles: map[string]string{"ag-1": paseoHandle},
		},
		envKey: "PASEO_AGENT_ID",
	}
	ads := []adapter.Adapter{herdrAd, paseoAd}
	lg := eventlog.Open(dir)
	reg, err := registry.Open(dir, ads, lg)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := reg.Register(ctx, []string{"HERDR_PANE_ID=p1"}, "ops/herdr", "herdr worker"); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Register(ctx, []string{"PASEO_AGENT_ID=ag-1"}, "ops/paseo", "paseo worker"); err != nil {
		t.Fatal(err)
	}
	box, err := Open(dir, reg, ads, lg, 0)
	if err != nil {
		t.Fatal(err)
	}
	clock := &fakeNow{t: time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)}
	box.now = clock.now
	return box, reg, herdrAd, paseoAd, clock
}

func TestCrossSchemeSendAndReply(t *testing.T) {
	box, _, herdrAd, paseoAd, _ := multiSchemeWorld(t)
	ctx := context.Background()

	// herdr -> paseo
	r1, err := box.Send(ctx, []string{"HERDR_PANE_ID=p1"}, 0, "ops/paseo", "hello paseo", Options{})
	if err != nil {
		t.Fatalf("herdr->paseo Send: %v", err)
	}
	if r1.State != stateDelivered || paseoAd.Calls != 1 || herdrAd.Calls != 0 {
		t.Fatalf("herdr->paseo = %+v (paseo=%d, herdr=%d)", r1, paseoAd.Calls, herdrAd.Calls)
	}
	m1, err := box.get(r1.ID)
	if err != nil {
		t.Fatal(err)
	}
	if m1.From != "ops/herdr" || m1.SenderHandle != "herdr:local/s1/w1:p1" || !m1.Replyable {
		t.Fatalf("m1 = %+v", m1)
	}

	// paseo -> herdr via Reply
	r2, err := box.Reply(ctx, []string{"PASEO_AGENT_ID=ag-1"}, 0, r1.ID, "reply from paseo", Options{})
	if err != nil {
		t.Fatalf("paseo->herdr Reply: %v", err)
	}
	if r2.State != stateDelivered || herdrAd.Calls != 1 {
		t.Fatalf("paseo->herdr Reply = %+v (herdr=%d)", r2, herdrAd.Calls)
	}
	m2, err := box.get(r2.ID)
	if err != nil {
		t.Fatal(err)
	}
	if m2.From != "ops/paseo" || m2.SenderHandle != "paseo:local/ag-1" || !m2.Replyable {
		t.Fatalf("m2 = %+v", m2)
	}

	// paseo -> herdr via Send, then herdr -> paseo via Reply
	r3, err := box.Send(ctx, []string{"PASEO_AGENT_ID=ag-1"}, 0, "ops/herdr", "hello herdr", Options{})
	if err != nil {
		t.Fatalf("paseo->herdr Send: %v", err)
	}
	if r3.State != stateDelivered || herdrAd.Calls != 2 {
		t.Fatalf("paseo->herdr Send = %+v (herdr=%d)", r3, herdrAd.Calls)
	}
	r4, err := box.Reply(ctx, []string{"HERDR_PANE_ID=p1"}, 0, r3.ID, "reply from herdr", Options{})
	if err != nil {
		t.Fatalf("herdr->paseo Reply: %v", err)
	}
	if r4.State != stateDelivered || paseoAd.Calls != 2 {
		t.Fatalf("herdr->paseo Reply = %+v (paseo=%d)", r4, paseoAd.Calls)
	}
}

func TestSecondSchemeGoneAndUnreachableUnaffectedByHerdr(t *testing.T) {
	box, _, _, paseoAd, clock := multiSchemeWorld(t)
	ctx := context.Background()

	// Gone raw handle on paseo holds as gone and expires as gone even though herdr errors on paseo: handles.
	const deadPaseo = "paseo:local/ag-dead"
	res, err := box.Send(ctx, []string{"HERDR_PANE_ID=p1"}, 0, deadPaseo, "anyone there?", Options{})
	if err != nil {
		t.Fatal(err)
	}
	if res.State != "held: gone" {
		t.Fatalf("initial state = %q, want held: gone", res.State)
	}
	clock.add(defaultGoneAfter)
	if err := box.flushHandle(ctx, deadPaseo); err != nil {
		t.Fatal(err)
	}
	msg, err := box.get(res.ID)
	if err != nil {
		t.Fatal(err)
	}
	if msg.State != stateExpired || msg.ExpireReason != ExpireGone {
		t.Fatalf("state = %q reason = %q, want expired/gone", msg.State, msg.ExpireReason)
	}

	// Unreachable paseo adapter holds as unreachable rather than gone.
	const unreachPaseo = "paseo:local/ag-unreach"
	paseoAd.StateErr = map[string]error{unreachPaseo: errors.New("paseo connection refused")}
	res2, err := box.Send(ctx, []string{"HERDR_PANE_ID=p1"}, 0, unreachPaseo, "ping", Options{})
	if err != nil {
		t.Fatal(err)
	}
	if res2.State != "held: unreachable" {
		t.Fatalf("unreachable state = %q, want held: unreachable", res2.State)
	}
	if err := box.flushHandle(ctx, unreachPaseo); err != nil {
		t.Fatal(err)
	}
	msg2, err := box.get(res2.ID)
	if err != nil {
		t.Fatal(err)
	}
	if msg2.State != "held: unreachable" {
		t.Fatalf("state after flush = %q, want held: unreachable", msg2.State)
	}

	// If paseo fails self-test while herdr is healthy, paseo: messages hold as unreachable rather than gone.
	dir2 := t.TempDir()
	herdrHealthy := &strictSchemeAdapter{
		Adapter: &fake.Adapter{
			AdapterName: "herdr",
			Reach:       map[string]adapter.State{"herdr:local/s1/w1:p1": adapter.StateIdle},
			PaneHandles: map[string]string{"p1": "herdr:local/s1/w1:p1"},
		},
		envKey: "HERDR_PANE_ID",
	}
	paseoDown := &strictSchemeAdapter{
		Adapter: &fake.Adapter{
			AdapterName: "paseo",
			SelfTestErr: errors.New("paseo daemon down"),
		},
		envKey: "PASEO_AGENT_ID",
	}
	ads2 := []adapter.Adapter{herdrHealthy, paseoDown}
	reg2, err := registry.Open(dir2, ads2, nil)
	if err != nil {
		t.Fatal(err)
	}
	box2, err := Open(dir2, reg2, ads2, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	zero := time.Duration(0)
	box2.SetGoneAfter(&zero)
	res3, err := box2.Send(ctx, []string{"HERDR_PANE_ID=p1"}, 0, "paseo:local/ag-down", "ping", Options{})
	if err != nil {
		t.Fatal(err)
	}
	if res3.State != "held: unreachable" {
		t.Fatalf("broken paseo state = %q, want held: unreachable", res3.State)
	}
}

func TestAnonReplayPreservedWithMultiScheme(t *testing.T) {
	box, _, herdrAd, _, _ := multiSchemeWorld(t)
	herdrAd.PaneHandles["anon"] = "anon:host-99"
	res, err := box.Send(context.Background(), []string{"HERDR_PANE_ID=anon"}, 0, "ops/paseo", "replayed anon", Options{})
	if err != nil {
		t.Fatal(err)
	}
	msg, err := box.get(res.ID)
	if err != nil {
		t.Fatal(err)
	}
	if msg.From != "anon:host-99" || msg.SenderHandle != "anon:host-99" || msg.Replyable {
		t.Fatalf("anon replay msg = %+v, want anon:host-99 non-replyable", msg)
	}
}

func TestByMachineGroupsSchemesIndependently(t *testing.T) {
	handles := []string{
		"herdr:local/s1/w1:p1",
		"paseo:local/ag-1",
		"herdr:local/s1/w1:p2",
		"paseo:local/ag-2",
		"paseo:m2/ag-3",
	}
	groups := byMachine(handles)
	if len(groups) != 3 {
		t.Fatalf("groups = %#v, want 3 groups", groups)
	}
	if !slices.Equal(groups["herdr:local"], []string{"herdr:local/s1/w1:p1", "herdr:local/s1/w1:p2"}) {
		t.Fatalf("herdr:local = %q", groups["herdr:local"])
	}
	if !slices.Equal(groups["paseo:local"], []string{"paseo:local/ag-1", "paseo:local/ag-2"}) {
		t.Fatalf("paseo:local = %q", groups["paseo:local"])
	}
	if !slices.Equal(groups["paseo:m2"], []string{"paseo:m2/ag-3"}) {
		t.Fatalf("paseo:m2 = %q", groups["paseo:m2"])
	}
}
