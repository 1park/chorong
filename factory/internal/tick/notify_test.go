package tick

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/chorong-sh/chorong/factory/internal/gh"
	"github.com/chorong-sh/chorong/factory/internal/herdr"
	"github.com/chorong-sh/chorong/factory/internal/source"
	"github.com/chorong-sh/chorong/factory/internal/store"
	"github.com/chorong-sh/chorong/pkg/notify"
)

type recordingNotifier struct {
	mu     sync.Mutex
	events []notify.Event
	err    error
}

func (r *recordingNotifier) Notify(_ context.Context, ev notify.Event) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, ev)
	return r.err
}

func (r *recordingNotifier) Events() []notify.Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]notify.Event(nil), r.events...)
}

func (r *recordingNotifier) Reset() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = nil
}

func TestTickEmitsStartedAndSettledEvents(t *testing.T) {
	rec := &recordingNotifier{}
	env := newTickEnv(t, []source.Item{readyItem("PRJ-1", "Ship feature")}, true, false)
	env.eng.Notifier = rec

	if err := env.eng.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	events := rec.Events()
	if len(events) != 1 {
		t.Fatalf("events = %+v, want 1", events)
	}
	ev := events[0]
	if ev.Source != "factory" || ev.Kind != "started" || ev.Severity != notify.SeverityInfo || ev.Subject != "PRJ-1" {
		t.Fatalf("started event = %+v", ev)
	}

	// Simulate merged PR on next tick and verify settled event.
	rec.Reset()
	env.pulls.merged = []gh.PR{{
		Repo:      "acme/widgets",
		Number:    1,
		URL:       "https://github.com/acme/widgets/pull/1",
		Title:     "[PRJ-1] Ship feature",
		CreatedAt: env.now,
		Merged:    true,
		MergedAt:  env.now.Add(time.Minute),
	}}
	env.herd.tabs = []herdr.Tab{{
		ID: "w1:t1", WorkspaceID: "w1", Label: "PRJ-1",
		AgentStatus: herdr.AgentStatusDone, PaneCount: 1,
	}}
	if err := env.eng.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	events = rec.Events()
	if len(events) != 1 {
		t.Fatalf("settle events = %+v, want 1", events)
	}
	if events[0].Kind != "settled" || events[0].Severity != notify.SeverityInfo || events[0].Subject != "PRJ-1" {
		t.Fatalf("settled event = %+v", events[0])
	}
}

func TestTickDryRunDoesNotEmitStarted(t *testing.T) {
	rec := &recordingNotifier{}
	env := newTickEnv(t, []source.Item{readyItem("PRJ-1", "Ship feature")}, false, false)
	env.eng.Notifier = rec

	if err := env.eng.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if events := rec.Events(); len(events) != 0 {
		t.Fatalf("dry-run events = %+v, want none", events)
	}
}

func TestTickEmitsErrorEvents(t *testing.T) {
	t.Run("sync error", func(t *testing.T) {
		rec := &recordingNotifier{}
		env := newTickEnv(t, nil, true, false)
		env.eng.Notifier = rec
		env.src.syncErr = errors.New("jira 503")
		if err := env.eng.Tick(context.Background()); err == nil {
			t.Fatal("expected sync error")
		}
		events := rec.Events()
		if len(events) != 1 || events[0].Kind != "error" || events[0].Severity != notify.SeverityError {
			t.Fatalf("events = %+v, want 1 error", events)
		}
	})

	t.Run("settle error", func(t *testing.T) {
		rec := &recordingNotifier{}
		env := newTickEnv(t, nil, true, false)
		env.eng.Notifier = rec
		env.pulls.mergedErr = errors.New("gh unavailable")
		if err := env.eng.Tick(context.Background()); err == nil {
			t.Fatal("expected settle error")
		}
		events := rec.Events()
		if len(events) != 1 || events[0].Kind != "error" || events[0].Severity != notify.SeverityError {
			t.Fatalf("events = %+v, want 1 error", events)
		}
	})

	t.Run("start error", func(t *testing.T) {
		rec := &recordingNotifier{}
		env := newTickEnv(t, []source.Item{readyItem("PRJ-1", "Ship")}, true, false)
		env.eng.Notifier = rec
		env.src.getErr = errors.New("permission denied")
		if err := env.eng.Tick(context.Background()); err == nil {
			t.Fatal("expected start error")
		}
		events := rec.Events()
		if len(events) != 1 || events[0].Kind != "error" || events[0].Subject != "PRJ-1" {
			t.Fatalf("events = %+v, want 1 error for PRJ-1", events)
		}
	})
}

func TestTickStuckClaimDeduplicationAndReset(t *testing.T) {
	rec := &recordingNotifier{}
	env := newTickEnv(t, []source.Item{readyItem("PRJ-1", "In progress")}, true, false)
	env.eng.Now = func() time.Time { return env.now }
	env.eng.Notifier = rec
	if err := env.st.UpsertItems(context.Background(), "jira:acme", []source.Item{
		{Source: "jira:acme", ID: "PRJ-1", Title: "In progress", Type: "Task", State: "In Progress", Updated: env.now},
	}); err != nil {
		t.Fatal(err)
	}
	if err := env.st.InsertClaim(context.Background(), store.Claim{
		Source: "jira:acme", ID: "PRJ-1", ClaimedAt: env.now.Add(-5 * time.Minute),
		UpdatedAt: env.now.Add(-5 * time.Minute), Machine: "test-host",
		TabID: "w1:t1", WorkspaceID: "w1", State: store.Started,
	}); err != nil {
		t.Fatal(err)
	}

	// Tab is idle without an open PR -> emits stuck once.
	env.herd.tabs = []herdr.Tab{{
		ID: "w1:t1", WorkspaceID: "w1", Label: "PRJ-1",
		AgentStatus: herdr.AgentStatusIdle, PaneCount: 1,
	}}
	if err := env.eng.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	events := rec.Events()
	if len(events) != 1 || events[0].Kind != "stuck" || events[0].Severity != notify.SeverityWarn || events[0].Subject != "PRJ-1" {
		t.Fatalf("tick1 events = %+v, want 1 stuck for PRJ-1", events)
	}

	// Still idle on tick 2 -> deduplicated (no spam).
	rec.Reset()
	env.now = env.now.Add(10 * time.Minute)
	if err := env.eng.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if events := rec.Events(); len(events) != 0 {
		t.Fatalf("tick2 events = %+v, want deduplicated 0", events)
	}

	// Tab becomes working -> clears episode.
	env.herd.tabs[0].AgentStatus = herdr.AgentStatusWorking
	env.now = env.now.Add(10 * time.Minute)
	if err := env.eng.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if events := rec.Events(); len(events) != 0 {
		t.Fatalf("tick3 working events = %+v, want 0", events)
	}

	// Tab disappears completely without landing -> re-alerts as fresh episode.
	env.herd.tabs = nil
	env.now = env.now.Add(10 * time.Minute)
	if err := env.eng.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	events = rec.Events()
	if len(events) != 1 || events[0].Kind != "stuck" || events[0].Subject != "PRJ-1" {
		t.Fatalf("tick4 events = %+v, want fresh stuck alert", events)
	}
}

func TestTickStuckBlockedCheckoutThresholdCooldownAndReset(t *testing.T) {
	rec := &recordingNotifier{}
	env := newTickEnv(t, []source.Item{readyItem("PRJ-1", "Ready")}, true, false)
	env.eng.Now = func() time.Time { return env.now }
	env.eng.Notifier = rec
	env.eng.Config.Defaults.StuckAfter = 20 * time.Minute
	env.eng.Config.Defaults.NotifyCooldown = 30 * time.Minute
	dirty := " M broken.go\n"
	env.eng.Git = func(context.Context, string) (string, error) {
		return dirty, nil
	}

	// t=0: blocked, under 20m -> no stuck yet.
	if err := env.eng.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if events := rec.Events(); len(events) != 0 {
		t.Fatalf("t=0 events = %+v, want 0", events)
	}

	// t=10m: still under 20m -> no stuck yet.
	env.now = env.now.Add(10 * time.Minute)
	if err := env.eng.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if events := rec.Events(); len(events) != 0 {
		t.Fatalf("t=10m events = %+v, want 0", events)
	}

	// t=20m: crosses StuckAfter -> stuck emitted once.
	env.now = env.now.Add(10 * time.Minute)
	if err := env.eng.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	events := rec.Events()
	if len(events) != 1 || events[0].Kind != "stuck" || events[0].Severity != notify.SeverityWarn {
		t.Fatalf("t=20m events = %+v, want 1 stuck", events)
	}

	// t=30m: inside 30m cooldown -> deduplicated.
	rec.Reset()
	env.now = env.now.Add(10 * time.Minute)
	if err := env.eng.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if events := rec.Events(); len(events) != 0 {
		t.Fatalf("t=30m events = %+v, want 0", events)
	}

	// t=50m: cooldown (30m since t=20m) elapsed -> re-notifies.
	env.now = env.now.Add(20 * time.Minute)
	if err := env.eng.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if events := rec.Events(); len(events) != 1 || events[0].Kind != "stuck" {
		t.Fatalf("t=50m events = %+v, want 1 stuck after cooldown", events)
	}

	// Working agent present while dirty -> NOT checkout-stuck (episode clears).
	rec.Reset()
	env.herd.tabs = []herdr.Tab{{
		ID: "w1:t9", WorkspaceID: "w1", Label: "worker",
		AgentStatus: herdr.AgentStatusWorking, PaneCount: 1,
	}}
	env.herd.panes = []herdr.Pane{{
		ID: "w1:p9", TabID: "w1:t9", WorkspaceID: "w1",
		AgentStatus: herdr.AgentStatusWorking, Cwd: env.eng.Config.Sources[0].Cwd,
	}}
	env.now = env.now.Add(10 * time.Minute)
	if err := env.eng.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	eps, err := env.st.NotifyEpisodes(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(eps) != 0 {
		t.Fatalf("episodes after working agent appeared = %+v, want empty", eps)
	}
}

func TestTickNotificationFailureIsNonFatal(t *testing.T) {
	rec := &recordingNotifier{err: errors.New("agentbus unreachable")}
	env := newTickEnv(t, []source.Item{readyItem("PRJ-1", "Ship feature")}, true, false)
	env.eng.Notifier = rec

	if err := env.eng.Tick(context.Background()); err != nil {
		t.Fatalf("Tick failed on notify error: %v", err)
	}
	if got := env.src.claimIDs(); len(got) != 1 || got[0] != "PRJ-1" {
		t.Fatalf("claims = %v, want [PRJ-1]", got)
	}
	if events := rec.Events(); len(events) != 1 || events[0].Kind != "started" {
		t.Fatalf("events = %+v, want 1 started attempt", events)
	}
}
