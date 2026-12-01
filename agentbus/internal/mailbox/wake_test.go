package mailbox

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chorong-sh/chorong/agentbus/internal/adapter"
	"github.com/chorong-sh/chorong/agentbus/internal/adapter/fake"
	"github.com/chorong-sh/chorong/agentbus/internal/config"
	"github.com/chorong-sh/chorong/agentbus/internal/eventlog"
	"github.com/chorong-sh/chorong/agentbus/internal/hibernate"
	"github.com/chorong-sh/chorong/agentbus/internal/registry"
)

const (
	sleeper = "herdr:local/s1/w1:p1"
	sender  = "herdr:local/s2/w1:p2"
)

// fakeWaker relaunches by marking the sleeper's pane idle again. With
// hold set it waits for release first. With err set it fails.
type fakeWaker struct {
	mu      sync.Mutex
	ad      *fake.Adapter
	recs    []hibernate.Record
	models  []string
	err     error
	hold    bool
	started chan struct{}
	release chan struct{}
}

func (w *fakeWaker) Wake(ctx context.Context, rec hibernate.Record) error {
	return w.WakeWithModel(ctx, rec, "")
}

func (w *fakeWaker) WakeWithModel(ctx context.Context, rec hibernate.Record, model string) error {
	w.mu.Lock()
	w.recs = append(w.recs, rec)
	w.models = append(w.models, model)
	hold, err := w.hold, w.err
	w.mu.Unlock()
	if hold {
		w.started <- struct{}{}
		select {
		case <-w.release:
		case <-ctx.Done():
			return context.Cause(ctx) //nolint:wrapcheck // the fake passes the cancellation through
		}
	}
	if err != nil {
		return err
	}
	w.ad.Reach[sleeper] = adapter.StateIdle
	return nil
}

func (w *fakeWaker) calls() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.recs)
}

// fakeNow is a clock tests move by hand.
type fakeNow struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeNow) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeNow) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

type wakeWorld struct {
	dir   string
	ad    *fake.Adapter
	reg   *registry.Registry
	box   *Mailbox
	waker *fakeWaker
	clock *fakeNow
}

// newWakeWorld has ops/x hibernated in w1:p1, whose pane runs a shell,
// and ops/y, an idle agent in w1:p2 that sends.
func newWakeWorld(t *testing.T) *wakeWorld {
	t.Helper()
	dir := t.TempDir()
	ad := &fake.Adapter{
		AdapterName: "herdr",
		Reach:       map[string]adapter.State{sleeper: adapter.StateNoAgent, sender: adapter.StateIdle},
		Result:      map[string]adapter.Result{sleeper: adapter.ResultAccepted, sender: adapter.ResultAccepted},
		PaneHandles: map[string]string{"p1": sleeper, "p2": sender},
	}
	ads := []adapter.Adapter{ad}
	lg := eventlog.Open(dir)
	reg, err := registry.Open(dir, ads, lg)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := reg.Register(ctx, []string{"HERDR_PANE_ID=p1"}, "ops/x", "reviews"); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Register(ctx, []string{"HERDR_PANE_ID=p2"}, "ops/y", "builds"); err != nil {
		t.Fatal(err)
	}
	rec := hibernate.Record{Handle: sleeper, Pane: "w1:p1", Kind: "claude", Session: "s1", Cwd: "/src", Argv: []string{"claude"}}
	if _, err := reg.BeginHibernation(rec); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.EndHibernation(sleeper, hibernate.StatusHibernated, ""); err != nil {
		t.Fatal(err)
	}
	box, err := Open(dir, reg, ads, lg, 0)
	if err != nil {
		t.Fatal(err)
	}
	clock := &fakeNow{t: time.Date(2026, 11, 11, 9, 0, 0, 0, time.UTC)}
	box.now = clock.now
	waker := &fakeWaker{ad: ad, started: make(chan struct{}, 1), release: make(chan struct{})}
	box.SetWaker(waker)
	return &wakeWorld{dir: dir, ad: ad, reg: reg, box: box, waker: waker, clock: clock}
}

func (w *wakeWorld) send(t *testing.T, body string) Result {
	t.Helper()
	res, err := w.box.Send(context.Background(), []string{"HERDR_PANE_ID=p2"}, 0, "ops/x", body, Options{})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func (w *wakeWorld) state(t *testing.T, id string) string {
	t.Helper()
	res, err := w.box.resultOf(id)
	if err != nil {
		t.Fatal(err)
	}
	return res.State
}

func (w *wakeWorld) events(t *testing.T, name string) []eventlog.Event {
	t.Helper()
	lines, err := eventlog.Open(w.dir).Read(eventlog.Filter{Event: name})
	if err != nil {
		t.Fatal(err)
	}
	var out []eventlog.Event
	for _, line := range lines {
		ev, err := eventlog.Parse(line)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, ev)
	}
	return out
}

func textsWith(texts []string, part string) int {
	n := 0
	for _, text := range texts {
		if strings.Contains(text, part) {
			n++
		}
	}
	return n
}

func TestSendToAHibernatedNameWakesItThenDelivers(t *testing.T) {
	w := newWakeWorld(t)
	res := w.send(t, "wake up")
	if res.State != "held: "+HoldWaking {
		t.Fatalf("state = %q, want held: %s", res.State, HoldWaking)
	}
	w.box.wakes.Wait()
	if got := w.state(t, res.ID); got != stateDelivered {
		t.Fatalf("state after the wake = %q", got)
	}
	if w.waker.calls() != 1 || w.waker.recs[0].Session != "s1" {
		t.Fatalf("wakes = %+v", w.waker.recs)
	}
	if textsWith(w.ad.Texts, "wake up") != 1 {
		t.Fatalf("pastes = %q", w.ad.Texts)
	}
	if _, ok := w.reg.Hibernation(sleeper); ok {
		t.Fatal("the record is still there after the wake")
	}
	rows, err := w.reg.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if row.Name == "ops/x" && row.Liveness != "alive" {
			t.Fatalf("ops/x liveness = %q, want alive", row.Liveness)
		}
	}
	if evs := w.events(t, eventlog.EventWake); len(evs) != 1 || evs[0].Name != "ops/x" {
		t.Fatalf("agent_wake events = %+v", evs)
	}
}

func TestMessagesSentDuringAWakeGoOutInOrderAfterOneRelaunch(t *testing.T) {
	w := newWakeWorld(t)
	w.waker.hold = true
	first := w.send(t, "first")
	<-w.waker.started
	second := w.send(t, "second")
	if got := w.state(t, second.ID); !strings.HasPrefix(got, "held:") {
		t.Fatalf("second state during the wake = %q", got)
	}
	close(w.waker.release)
	w.box.wakes.Wait()
	if w.waker.calls() != 1 {
		t.Fatalf("relaunched %d times, want once", w.waker.calls())
	}
	for _, id := range []string{first.ID, second.ID} {
		if got := w.state(t, id); got != stateDelivered {
			t.Fatalf("%s state = %q", id, got)
		}
	}
	if len(w.ad.Texts) != 2 || !strings.Contains(w.ad.Texts[0], "first") || !strings.Contains(w.ad.Texts[1], "second") {
		t.Fatalf("pastes = %q, want first then second", w.ad.Texts)
	}
}

func TestAFailedWakeKeepsTheMessageTellsTheSenderAndBacksOff(t *testing.T) {
	w := newWakeWorld(t)
	w.waker.err = errors.New("relaunched agent not ready within 1m0s: agent is working")
	res := w.send(t, "wake up")
	w.box.wakes.Wait()
	if got := w.state(t, res.ID); got != "held: "+HoldWakeFailed {
		t.Fatalf("state = %q, want held: %s", got, HoldWakeFailed)
	}
	rec, ok := w.reg.Hibernation(sleeper)
	if !ok || rec.Status != hibernate.StatusWakeFailed || rec.Failures != 1 || !strings.Contains(rec.Reason, "not ready") {
		t.Fatalf("record = %+v, %v", rec, ok)
	}
	want := "[agentbus] ops/x is hibernated and failed to wake: relaunched agent not ready within 1m0s: agent is working; your message is queued"
	if textsWith(w.ad.Texts, want) != 1 || textsWith(w.ad.Texts, "wake up") != 0 {
		t.Fatalf("pastes = %q, want only the notice to the sender", w.ad.Texts)
	}
	if evs := w.events(t, eventlog.EventWakeFailed); len(evs) != 1 || !strings.Contains(evs[0].Reason, "not ready") {
		t.Fatalf("agent_wake_failed events = %+v", evs)
	}
	status, err := w.box.Status(context.Background(), res.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(status, "waiting: wake failed") {
		t.Fatalf("status = %q, want waiting: wake failed", status)
	}

	// Before the backoff ends, deliveries do not relaunch.
	w.clock.add(30 * time.Second)
	if err := w.box.flushHandle(context.Background(), sleeper); err != nil {
		t.Fatal(err)
	}
	w.box.wakes.Wait()
	if w.waker.calls() != 1 {
		t.Fatalf("relaunched %d times inside the backoff", w.waker.calls())
	}
	// After it, the next delivery attempt tries again, and the next
	// backoff is longer.
	w.clock.add(31 * time.Second)
	if err := w.box.flushHandle(context.Background(), sleeper); err != nil {
		t.Fatal(err)
	}
	w.box.wakes.Wait()
	if w.waker.calls() != 2 {
		t.Fatalf("relaunched %d times after the backoff, want 2", w.waker.calls())
	}
	rec, _ = w.reg.Hibernation(sleeper)
	if rec.Failures != 2 || rec.RetryAt.Sub(w.clock.now()) != 2*time.Minute {
		t.Fatalf("record after the second failure = %+v", rec)
	}
}

func TestAReusedPaneIsNotRelaunched(t *testing.T) {
	w := newWakeWorld(t)
	w.waker.err = &hibernate.PaneReusedError{Handle: sleeper, Command: "vim notes.md"}
	res := w.send(t, "wake up")
	w.box.wakes.Wait()
	if _, ok := w.reg.Hibernation(sleeper); ok {
		t.Fatal("the record of a reused pane was kept")
	}
	evs := w.events(t, eventlog.EventWakeSkipped)
	if len(evs) != 1 || !strings.Contains(evs[0].Reason, "vim notes.md") {
		t.Fatalf("agent_wake_skipped events = %+v", evs)
	}
	if textsWith(w.ad.Texts, "wake up") != 0 {
		t.Fatalf("pasted into a reused pane: %q", w.ad.Texts)
	}
	if got := w.state(t, res.ID); !strings.HasPrefix(got, "held:") {
		t.Fatalf("state = %q, want held", got)
	}
	if err := w.box.flushHandle(context.Background(), sleeper); err != nil {
		t.Fatal(err)
	}
	w.box.wakes.Wait()
	if w.waker.calls() != 1 {
		t.Fatalf("relaunched %d times, want one try", w.waker.calls())
	}
}

func TestWakeIntoPaneRunningAnotherSessionRefusesLogsAndKeepsQueued(t *testing.T) {
	w := newWakeWorld(t)
	wantReason := "pane runs another session; not waking " + sleeper
	w.waker.err = &hibernate.PaneReusedError{Handle: sleeper, Reason: wantReason}
	res := w.send(t, "wake up")
	w.box.wakes.Wait()
	if _, ok := w.reg.Hibernation(sleeper); ok {
		t.Fatal("the record of a busy pane was kept")
	}
	evs := w.events(t, eventlog.EventWakeSkipped)
	if len(evs) != 1 || evs[0].Reason != wantReason {
		t.Fatalf("agent_wake_skipped events = %+v, want reason %q", evs, wantReason)
	}
	if textsWith(w.ad.Texts, "wake up") != 0 {
		t.Fatalf("pasted into a busy pane: %q", w.ad.Texts)
	}
	if got := w.state(t, res.ID); !strings.HasPrefix(got, "held:") {
		t.Fatalf("state = %q, want held", got)
	}
	if textsWith(w.ad.Texts, wantReason) != 1 {
		t.Fatalf("sender notice missing %q in %q", wantReason, w.ad.Texts)
	}
}

func TestWakeWithNoMessageRelaunchesAndClearsTheRecord(t *testing.T) {
	w := newWakeWorld(t)
	handle, err := w.box.Wake(context.Background(), "ops/x")
	if err != nil || handle != sleeper {
		t.Fatalf("Wake() = %q, %v", handle, err)
	}
	if w.waker.calls() != 1 {
		t.Fatalf("relaunched %d times", w.waker.calls())
	}
	if _, ok := w.reg.Hibernation(sleeper); ok {
		t.Fatal("the record is still there after the wake")
	}
	if _, err := w.box.Wake(context.Background(), "ops/x"); err == nil || !strings.Contains(err.Error(), "not hibernated") {
		t.Fatalf("waking an awake agent = %v", err)
	}
}

func TestWakeIgnoresTheBackoff(t *testing.T) {
	w := newWakeWorld(t)
	w.waker.err = errors.New("boom")
	if _, err := w.box.Wake(context.Background(), "ops/x"); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("Wake() = %v, want boom", err)
	}
	w.waker.mu.Lock()
	w.waker.err = nil
	w.waker.mu.Unlock()
	if _, err := w.box.Wake(context.Background(), "ops/x"); err != nil {
		t.Fatal(err)
	}
	if w.waker.calls() != 2 {
		t.Fatalf("relaunched %d times, want 2", w.waker.calls())
	}
}

func TestWakeModelPrecedenceAndLogging(t *testing.T) {
	w := newWakeWorld(t)
	// Update sleeper's record argv to have --model opus.
	if err := w.reg.ClearHibernation(sleeper); err != nil {
		t.Fatal(err)
	}
	origArgv := []string{"claude", "--model", "opus"}
	if _, err := w.reg.BeginHibernation(hibernate.Record{
		Handle: sleeper, Pane: "w1:p1", Kind: "claude", Session: "s1",
		Cwd: "/src", Argv: origArgv, Names: []string{"ops/x"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.reg.EndHibernation(sleeper, hibernate.StatusHibernated, ""); err != nil {
		t.Fatal(err)
	}

	// Per-name rule wins over wake_model; first match wins.
	w.box.SetWakeModel("haiku", []config.WakeModelRule{
		{Pattern: "ops/*", Model: "sonnet"},
		{Pattern: "ops/x", Model: "haiku"},
	})
	if _, err := w.box.Wake(context.Background(), "ops/x"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(w.waker.models, []string{"sonnet"}) {
		t.Fatalf("models = %q, want [sonnet]", w.waker.models)
	}
	evs := w.events(t, eventlog.EventWake)
	if len(evs) != 1 || !strings.Contains(evs[0].Detail, "model sonnet, was opus") {
		t.Fatalf("wake event = %+v", evs)
	}
}

func TestWakeModelKeepAndOverrideAndRecordPreserved(t *testing.T) {
	w := newWakeWorld(t)
	if err := w.reg.ClearHibernation(sleeper); err != nil {
		t.Fatal(err)
	}
	origArgv := []string{"claude", "--model", "opus"}
	if _, err := w.reg.BeginHibernation(hibernate.Record{
		Handle: sleeper, Pane: "w1:p1", Kind: "claude", Session: "s1",
		Cwd: "/src", Argv: origArgv, Names: []string{"ops/x"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.reg.EndHibernation(sleeper, hibernate.StatusHibernated, ""); err != nil {
		t.Fatal(err)
	}

	// Rule says keep; fail the first wake to verify record keeps original argv
	// and failed wake event names the model.
	w.box.SetWakeModel("haiku", []config.WakeModelRule{{Pattern: "ops/*", Model: "keep"}})
	w.waker.err = errors.New("timeout")
	if _, err := w.box.Wake(context.Background(), "ops/x"); err == nil {
		t.Fatal("expected wake failure")
	}
	if !slices.Equal(w.waker.models, []string{"keep"}) {
		t.Fatalf("models = %q, want [keep]", w.waker.models)
	}
	rec, ok := w.reg.Hibernation(sleeper)
	if !ok || !slices.Equal(rec.Argv, origArgv) {
		t.Fatalf("record argv after wake = %q, want %q", rec.Argv, origArgv)
	}
	failEvs := w.events(t, eventlog.EventWakeFailed)
	if len(failEvs) != 1 || !strings.Contains(failEvs[0].Detail, "model opus") {
		t.Fatalf("wake failed event = %+v", failEvs)
	}

	// Explicit WakeWithModel ("wake --model") wins over config.
	w.waker.err = nil
	if _, err := w.box.WakeWithModel(context.Background(), "ops/x", "sonnet"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(w.waker.models, []string{"keep", "sonnet"}) {
		t.Fatalf("models = %q, want [keep sonnet]", w.waker.models)
	}
}

func TestWakeModelNonClaudeKindIgnoredWithLogLine(t *testing.T) {
	w := newWakeWorld(t)
	if err := w.reg.ClearHibernation(sleeper); err != nil {
		t.Fatal(err)
	}
	if _, err := w.reg.BeginHibernation(hibernate.Record{
		Handle: sleeper, Pane: "w1:p1", Kind: "codex", Session: "s1",
		Cwd: "/src", Argv: []string{"codex"}, Names: []string{"ops/x"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.reg.EndHibernation(sleeper, hibernate.StatusHibernated, ""); err != nil {
		t.Fatal(err)
	}

	w.box.SetWakeModel("sonnet", nil)
	if _, err := w.box.Wake(context.Background(), "ops/x"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(w.waker.models, []string{""}) {
		t.Fatalf("models = %q, want [\"\"] for non-claude", w.waker.models)
	}
	ignored := w.events(t, eventlog.EventWakeModelIgnored)
	if len(ignored) != 1 || !strings.Contains(ignored[0].Detail, "codex") {
		t.Fatalf("ignored events = %+v", ignored)
	}
}

func TestAWakeIntoAGonePaneHoldsTheMessagesAndIsNotRetried(t *testing.T) {
	w := newWakeWorld(t)
	w.waker.err = &hibernate.PaneGoneError{Handle: sleeper, Err: errors.New("pane_not_found")}
	res := w.send(t, "wake up")
	w.box.wakes.Wait()
	if got := w.state(t, res.ID); got != "held: "+HoldPaneGone {
		t.Fatalf("state = %q, want held: %s", got, HoldPaneGone)
	}
	rec, ok := w.reg.Hibernation(sleeper)
	if !ok || rec.Status != hibernate.StatusPaneGone {
		t.Fatalf("record = %+v, %v; want it kept as pane-gone", rec, ok)
	}
	if textsWith(w.ad.Texts, "its pane is gone; message "+res.ID+" waits for a new holder") != 1 {
		t.Fatalf("pastes = %q, want one notice to the sender", w.ad.Texts)
	}
	if evs := w.events(t, eventlog.EventWakeHeld); len(evs) != 1 {
		t.Fatalf("agent_wake_held events = %+v", evs)
	}
	status, err := w.box.Status(context.Background(), res.ID)
	if err != nil || !strings.Contains(status, "waiting: pane gone") {
		t.Fatalf("status = %q, %v", status, err)
	}
	if got := w.box.Report(context.Background(), res.ID); got.State != "held" || got.HeldReason != HeldPaneGone {
		t.Fatalf("report = %+v", got)
	}

	held := len(w.events(t, eventlog.EventHeld))
	for range 3 {
		w.clock.add(2 * time.Hour)
		if err := w.box.flushHandle(context.Background(), sleeper); err != nil {
			t.Fatal(err)
		}
		w.box.wakes.Wait()
	}
	if w.waker.calls() != 1 {
		t.Fatalf("relaunched %d times, want once", w.waker.calls())
	}
	if got := len(w.events(t, eventlog.EventHeld)); got != held {
		t.Fatalf("held events grew from %d to %d", held, got)
	}
	if got := w.state(t, res.ID); got != "held: "+HoldPaneGone {
		t.Fatalf("state after the retries = %q", got)
	}
}

func TestReleasingAGoneHoldersNameLeavesItsHeldMessagesAlone(t *testing.T) {
	w := newWakeWorld(t)
	w.waker.err = &hibernate.PaneGoneError{Handle: sleeper, Err: errors.New("pane_not_found")}
	res := w.send(t, "wake up")
	w.box.wakes.Wait()
	before, err := w.box.Status(context.Background(), res.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.reg.Release(context.Background(), []string{"HERDR_PANE_ID=p2"}, "ops/x", ""); err != nil {
		t.Fatalf("release by another caller = %v", err)
	}
	if got := w.state(t, res.ID); got != "held: "+HoldPaneGone {
		t.Fatalf("state after the release = %q", got)
	}
	if after, err := w.box.Status(context.Background(), res.ID); err != nil || after != before {
		t.Fatalf("status after the release = %q, %v; want %q", after, err, before)
	}
}

// parkSleeper marks the sleeper's record held, as hibernate --hold does.
func (w *wakeWorld) parkSleeper(t *testing.T) {
	t.Helper()
	rec := hibernate.Record{Handle: sleeper, Pane: "w1:p1", Kind: "claude", Session: "s1", Cwd: "/src", Argv: []string{"claude"}, Hold: true}
	if _, err := w.reg.BeginHibernation(rec); err != nil {
		t.Fatal(err)
	}
	if _, err := w.reg.EndHibernation(sleeper, hibernate.StatusHibernated, ""); err != nil {
		t.Fatal(err)
	}
}

func TestAParkedAgentIsNeverWokenByMessages(t *testing.T) {
	w := newWakeWorld(t)
	w.parkSleeper(t)
	first := w.send(t, "one")
	if first.State != "held: "+HoldParked {
		t.Fatalf("state = %q, want held: %s", first.State, HoldParked)
	}
	for _, body := range []string{"two", "three"} {
		w.clock.add(time.Minute)
		w.send(t, body)
	}
	w.box.wakes.Wait()
	if w.waker.calls() != 0 {
		t.Fatalf("woke a parked agent %d times", w.waker.calls())
	}
	if got := w.state(t, first.ID); got != "held: "+HoldParked {
		t.Fatalf("state = %q, want held: %s", got, HoldParked)
	}
}

func TestWakingAParkedAgentByHandResumesItAndDeliversTheQueue(t *testing.T) {
	w := newWakeWorld(t)
	w.parkSleeper(t)
	res := w.send(t, "queued")
	if _, err := w.box.Wake(context.Background(), "ops/x"); err != nil {
		t.Fatal(err)
	}
	w.box.wakes.Wait()
	if got := w.state(t, res.ID); got != stateDelivered {
		t.Fatalf("state = %q, want delivered", got)
	}
	if _, ok := w.reg.Hibernation(sleeper); ok {
		t.Fatal("the hold outlived the wake")
	}
}

func TestANewSessionInTheParkedPaneGetsTheQueueInSendOrder(t *testing.T) {
	const fresh = "herdr:local/s9/w1:p1"
	w := newWakeWorld(t)
	w.parkSleeper(t)
	first := w.send(t, "one")
	w.clock.add(time.Minute)
	second := w.send(t, "two")
	w.ad.Reach[fresh] = adapter.StateIdle
	w.ad.Result[fresh] = adapter.ResultAccepted
	w.ad.PaneHandles["p1"] = fresh
	if _, err := w.reg.Register(context.Background(), []string{"HERDR_PANE_ID=p1"}, "ops/x", "restarted"); err != nil {
		t.Fatalf("claim by the new session = %v", err)
	}
	if _, ok := w.reg.Hibernation(sleeper); ok {
		t.Fatal("the hold outlived the takeover")
	}
	if err := w.box.flushHandle(context.Background(), fresh); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{first.ID, second.ID} {
		if got := w.state(t, id); got != stateDelivered {
			t.Fatalf("state of %s = %q, want delivered", id, got)
		}
	}
	if w.waker.calls() != 0 {
		t.Fatalf("woke the old session %d times", w.waker.calls())
	}
	var bodies []string
	for _, text := range w.ad.Texts {
		if strings.Contains(text, "one") || strings.Contains(text, "two") {
			bodies = append(bodies, text)
		}
	}
	if len(bodies) != 2 || !strings.Contains(bodies[0], "one") || !strings.Contains(bodies[1], "two") {
		t.Fatalf("pastes = %q, want one then two", w.ad.Texts)
	}
}

// inPlaceFakeWaker implements both Waker and InPlaceWaker for testing
// in-pane resume.
type inPlaceFakeWaker struct {
	fakeWaker
	checkErr    error
	waitErr     error
	waitHold    bool
	waitStarted chan struct{}
	waitRelease chan struct{}
	checkCalls  int
	waitCalls   int
}

func (w *inPlaceFakeWaker) CheckInPlace(_ context.Context, _ hibernate.Record) error {
	w.mu.Lock()
	w.checkCalls++
	err := w.checkErr
	w.mu.Unlock()
	return err
}

func (w *inPlaceFakeWaker) WaitReady(ctx context.Context, _ hibernate.Record) error {
	w.mu.Lock()
	w.waitCalls++
	hold, err := w.waitHold, w.waitErr
	w.mu.Unlock()
	if hold {
		w.waitStarted <- struct{}{}
		select {
		case <-w.waitRelease:
		case <-ctx.Done():
			return context.Cause(ctx) //nolint:wrapcheck // the fake passes cancellation through
		}
	}
	if err != nil {
		return err
	}
	w.ad.Reach[sleeper] = adapter.StateIdle
	return nil
}

func TestAPaneBusyWakeKeepsTheRecordForRetry(t *testing.T) {
	w := newWakeWorld(t)
	w.waker.err = &hibernate.PaneBusyError{Handle: sleeper, Command: "agentbus wake ops/x"}
	res := w.send(t, "wake up")
	w.box.wakes.Wait()

	rec, ok := w.reg.Hibernation(sleeper)
	if !ok || rec.Status != hibernate.StatusWakeFailed {
		t.Fatalf("record = %+v, %v; want record kept as wake-failed", rec, ok)
	}
	if evs := w.events(t, eventlog.EventWakeSkipped); len(evs) != 0 {
		t.Fatalf("agent_wake_skipped events = %+v, want none", evs)
	}
	if evs := w.events(t, eventlog.EventWakeFailed); len(evs) != 1 || !strings.Contains(evs[0].Reason, "pane busy") {
		t.Fatalf("agent_wake_failed events = %+v, want one naming pane busy", evs)
	}
	if got := w.state(t, res.ID); got != "held: "+HoldWakeFailed {
		t.Fatalf("state = %q, want held: %s", got, HoldWakeFailed)
	}

	// Once the busy foreground exits, a retry wakes and delivers.
	w.waker.mu.Lock()
	w.waker.err = nil
	w.waker.mu.Unlock()
	w.clock.add(2 * time.Minute)
	if err := w.box.flushHandle(context.Background(), sleeper); err != nil {
		t.Fatal(err)
	}
	w.box.wakes.Wait()
	if got := w.state(t, res.ID); got != stateDelivered {
		t.Fatalf("state after retry = %q, want delivered", got)
	}
	if _, ok := w.reg.Hibernation(sleeper); ok {
		t.Fatal("record still present after retry wake succeeded")
	}
}

func TestWakeInPlaceMarksInProgressKeepsRecordUntilReadyAndDelivers(t *testing.T) {
	w := newWakeWorld(t)
	ipw := &inPlaceFakeWaker{
		fakeWaker:   fakeWaker{ad: w.ad, started: make(chan struct{}, 1), release: make(chan struct{})},
		waitHold:    true,
		waitStarted: make(chan struct{}, 1),
		waitRelease: make(chan struct{}),
	}
	w.box.SetWaker(ipw)

	got, err := w.box.WakeForCaller(context.Background(), "ops/x", "sonnet", "local", "w1:p1")
	if err != nil {
		t.Fatalf("WakeForCaller() = %v", err)
	}
	if got.Handle != sleeper || got.InPlace == nil {
		t.Fatalf("WakeForCaller() = %+v, want InPlace spec for %s", got, sleeper)
	}
	wantArgv := []string{"claude", "--resume", "s1", "--model", "sonnet"}
	if got.InPlace.Cwd != "/src" || !slices.Equal(got.InPlace.Argv, wantArgv) {
		t.Fatalf("InPlace = %+v, want cwd=/src argv=%q", got.InPlace, wantArgv)
	}
	if ipw.calls() != 0 {
		t.Fatalf("normal Wake called %d times, want 0", ipw.calls())
	}

	<-ipw.waitStarted
	// Record stays until the in-place agent is up.
	if _, ok := w.reg.Hibernation(sleeper); !ok {
		t.Fatal("hibernation record was dropped before in-place agent came up")
	}
	// Messages sent while in-place wake is in progress queue as waking
	// and do not launch a second wake.
	msg := w.send(t, "hello after resume")
	if msg.State != "held: "+HoldWaking {
		t.Fatalf("send during in-place wake = %q, want held: %s", msg.State, HoldWaking)
	}
	if ipw.calls() != 0 {
		t.Fatalf("send started a second wake (%d calls)", ipw.calls())
	}

	// Once the agent is up, the record clears and queued messages deliver.
	close(ipw.waitRelease)
	w.box.wakes.Wait()
	if _, ok := w.reg.Hibernation(sleeper); ok {
		t.Fatal("hibernation record still present after agent became ready")
	}
	if state := w.state(t, msg.ID); state != stateDelivered {
		t.Fatalf("queued message state = %q, want delivered", state)
	}
	if evs := w.events(t, eventlog.EventWake); len(evs) != 1 || evs[0].Name != "ops/x" {
		t.Fatalf("agent_wake events = %+v", evs)
	}
}

func TestWakeInPlaceWaitFailureKeepsRecord(t *testing.T) {
	w := newWakeWorld(t)
	ipw := &inPlaceFakeWaker{
		fakeWaker: fakeWaker{ad: w.ad},
		waitErr:   errors.New("relaunched agent not ready within 60s: no agent in the pane"),
	}
	w.box.SetWaker(ipw)

	got, err := w.box.WakeForCaller(context.Background(), "ops/x", "", "local", "w1:p1")
	if err != nil || got.InPlace == nil {
		t.Fatalf("WakeForCaller() = %+v, %v", got, err)
	}
	w.box.wakes.Wait()
	rec, ok := w.reg.Hibernation(sleeper)
	if !ok || rec.Status != hibernate.StatusWakeFailed {
		t.Fatalf("record = %+v, %v; want record kept as wake-failed", rec, ok)
	}
}

func TestWakeInPlaceRefusesWhenAnotherAgentOccupiesPane(t *testing.T) {
	w := newWakeWorld(t)
	ipw := &inPlaceFakeWaker{
		fakeWaker: fakeWaker{ad: w.ad},
		checkErr:  &hibernate.PaneReusedError{Handle: sleeper, Reason: "pane runs another session; not waking " + sleeper},
	}
	w.box.SetWaker(ipw)

	got, err := w.box.WakeForCaller(context.Background(), "ops/x", "", "local", "w1:p1")
	if err == nil || got.InPlace != nil {
		t.Fatalf("WakeForCaller() = %+v, %v; want refusal", got, err)
	}
	if _, ok := w.reg.Hibernation(sleeper); ok {
		t.Fatal("stale record kept even though another agent occupies the pane")
	}
}

func TestWakeInPlaceNonInPlaceWakerRefusesAndKeepsRecord(t *testing.T) {
	w := newWakeWorld(t)
	got, err := w.box.WakeForCaller(context.Background(), "ops/x", "", "local", "w1:p1")
	if err == nil || got.InPlace != nil || !strings.Contains(err.Error(), "run from another pane, or run:") {
		t.Fatalf("WakeForCaller() = %+v, %v; want refusal with resume command", got, err)
	}
	if _, ok := w.reg.Hibernation(sleeper); !ok {
		t.Fatal("hibernation record was dropped")
	}
	if w.waker.calls() != 0 {
		t.Fatalf("waker called %d times, want 0", w.waker.calls())
	}
}
