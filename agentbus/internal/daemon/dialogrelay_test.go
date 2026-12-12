package daemon

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chorong-sh/chorong/agentbus/internal/adapter"
	"github.com/chorong-sh/chorong/agentbus/internal/adapter/fake"
	"github.com/chorong-sh/chorong/agentbus/internal/adapter/herdr"
	"github.com/chorong-sh/chorong/agentbus/internal/dialogrelay"
	"github.com/chorong-sh/chorong/decide"
)

const relayPermission = "⏺ Bash(rm -rf build)\n──────────────────────────\n Bash command\n\n   rm -rf build\n\n Do you want to proceed?\n ❯ 1. Yes\n   2. No\n\n Esc to cancel · Tab to amend\n"

// relayDecide is a decide inbox with one item.
type relayDecide struct {
	mu      sync.Mutex
	asked   []dialogrelay.Ask
	item    decide.Item
	replies []string
	done    []string
}

func (d *relayDecide) Ask(_ context.Context, a dialogrelay.Ask) (string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.asked = append(d.asked, a)
	d.item = decide.Item{ID: "X-1", State: decide.StateOpen}
	return "X-1", nil
}

func (d *relayDecide) Show(context.Context, string) (decide.Item, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.item, nil
}

func (d *relayDecide) Reply(_ context.Context, _, text string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.replies = append(d.replies, text)
	return nil
}

func (d *relayDecide) Done(_ context.Context, _, outcome string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.done = append(d.done, outcome)
	return nil
}

func (d *relayDecide) Filed(context.Context) ([]dialogrelay.Filed, error) { return nil, nil }

func (d *relayDecide) answer(key string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.item.State = decide.StateAnswered
	d.item.Answer = &decide.Answer{Key: key, Value: key, AnsweredBy: decide.Human, Via: decide.ViaUI}
}

func (d *relayDecide) askedCount() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.asked)
}

func (d *relayDecide) count(list *[]string) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(*list)
}

const relayHandle = "herdr:local/s1/w1:p1"

// relayRun is a daemon whose dialog relay runs when the test says so.
type relayRun struct {
	t     *testing.T
	ticks chan time.Time
	mu    sync.Mutex
	now   time.Time
}

// startRelay serves a daemon over ad with a relay that waits a minute. The
// relay reads the panes once for each tick.
func startRelay(t *testing.T, ad *fake.Adapter, d *relayDecide) (*relayRun, func()) {
	t.Helper()
	r := &relayRun{t: t, ticks: make(chan time.Time), now: time.Date(2026, 12, 7, 14, 0, 0, 0, time.UTC)}
	stop := startWith(t, jobsDirs(t), Config{
		Adapters: []adapter.Adapter{ad},
		Now: func() time.Time {
			r.mu.Lock()
			defer r.mu.Unlock()
			return r.now
		},
		DialogRelay:      d,
		DialogRelayAfter: time.Minute,
		DialogRelayTicks: r.ticks,
	})
	return r, stop
}

func (r *relayRun) tick() {
	r.t.Helper()
	select {
	case r.ticks <- time.Now():
	case <-time.After(2 * time.Second):
		r.t.Fatal("no relay is reading ticks")
	}
}

// ticks runs the relay n times and waits for the last run to finish: the
// relay takes the next tick only after it is done with the one before.
func (r *relayRun) tickN(n int) {
	r.t.Helper()
	for range n + 1 {
		r.tick()
	}
}

func (r *relayRun) advance(d time.Duration) {
	r.mu.Lock()
	r.now = r.now.Add(d)
	r.mu.Unlock()
}

func TestDialogRelayFilesAndTypesThroughTheDaemonsPanes(t *testing.T) {
	ad := &fake.Adapter{
		AdapterName:     "herdr",
		InventoryAgents: []adapter.Agent{{Handle: relayHandle, PaneID: "w1:p1", Kind: "claude", Status: "blocked"}},
		PaneScreens:     map[string]string{relayHandle: relayPermission},
	}
	d := &relayDecide{}
	r, stop := startRelay(t, ad, d)
	defer stop()

	r.tickN(1)
	if n := d.askedCount(); n != 0 {
		t.Fatalf("filed %d items the moment the dialog was seen", n)
	}
	r.advance(time.Minute)
	r.tick()
	waitFor(t, func() bool { return d.askedCount() == 1 })
	d.mu.Lock()
	a := d.asked[0]
	d.mu.Unlock()
	if a.Handle != relayHandle || len(a.Options) != 3 {
		t.Fatalf("Ask = %+v, want the pane, its two choices and esc", a)
	}

	d.answer("1")
	r.tick()
	waitFor(t, func() bool { return len(ad.KeysPressed()) == 1 })
	if got := ad.KeysPressed(); !slices.Equal(got, []string{relayHandle + ":1"}) {
		t.Fatalf("keys pressed = %q, want the answer typed into the pane", got)
	}
	waitFor(t, func() bool { return d.count(&d.done) == 1 })
}

func TestDialogRelayKeepsItsItemWhileTheInventoryIsPartial(t *testing.T) {
	agents := []adapter.Agent{{Handle: relayHandle, PaneID: "w1:p1", Kind: "claude", Status: "blocked"}}
	var mu sync.Mutex
	inventory := func() ([]adapter.Agent, error) { return agents, nil }
	ad := &fake.Adapter{
		AdapterName: "herdr",
		InventoryFunc: func() ([]adapter.Agent, error) {
			mu.Lock()
			defer mu.Unlock()
			return inventory()
		},
		PaneScreens: map[string]string{relayHandle: relayPermission},
	}
	setInventory := func(f func() ([]adapter.Agent, error)) {
		mu.Lock()
		inventory = f
		mu.Unlock()
	}
	d := &relayDecide{}
	r, stop := startRelay(t, ad, d)
	defer stop()

	r.tickN(1)
	r.advance(time.Minute)
	r.tick()
	waitFor(t, func() bool { return d.askedCount() == 1 })

	// A machine does not answer: the pane is missing from the list, which
	// does not mean it is gone, however many times it happens.
	setInventory(func() ([]adapter.Agent, error) {
		return nil, &adapter.InventoryWarning{Lines: []string{"machine m2 unreachable: host unreachable"}}
	})
	r.tickN(4)
	if n := d.count(&d.done); n != 0 {
		t.Fatalf("closed the item %d times while a machine did not answer", n)
	}

	// The inventory is whole again and the pane is not in it: it is gone.
	setInventory(func() ([]adapter.Agent, error) { return []adapter.Agent{}, nil })
	r.tickN(2)
	waitFor(t, func() bool { return d.count(&d.done) == 1 })
}

type liveRelayFixture struct {
	*relayPanes
}

func (p liveRelayFixture) List(context.Context) ([]dialogrelay.Pane, bool, error) {
	return []dialogrelay.Pane{{Handle: relayHandle, Kind: "codex"}}, false, nil
}

func TestCodexRelayReadsOnlyStyledLiveViewport(t *testing.T) {
	const styled = "\x1b[1m  Would you like to run the following command?\x1b[0m\n\n  $ printf fixture\n\n" +
		"\x1b[48;5;24m› 1. Yes, proceed (y)\x1b[0m\n  2. No (esc)\n\n  Press enter to confirm or esc to cancel"
	const plain = "  Would you like to run the following command?\n\n  $ printf fixture\n\n" +
		"› 1. Yes, proceed (y)\n  2. No (esc)\n\n  Press enter to confirm or esc to cancel"
	for _, tc := range []struct {
		name, screen string
		offsets      []int
		want         int
	}{
		{"styled live prompt", styled, []int{0, 0}, 1},
		{"styled scrollback", styled, []int{3}, 0},
		{"scroll during read", styled, []int{0, 3}, 0},
		{"plain prompt imitation", plain, []int{0, 0}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reads := 0
			ad := &herdr.Adapter{Run: func(_ context.Context, args []string) (string, string, int, error) {
				switch strings.Join(args, " ") {
				case "pane get w1:p1":
					offset := tc.offsets[reads%len(tc.offsets)]
					reads++
					return fmt.Sprintf(`{"result":{"pane":{"scroll":{"offset_from_bottom":%d}}}}`, offset), "", 0, nil
				case "agent read w1:p1 --source visible --format ansi":
					return tc.screen, "", 0, nil
				default:
					t.Fatalf("unexpected Herdr call %q", args)
					return "", "", 1, nil
				}
			}}
			panes := liveRelayFixture{&relayPanes{s: &server{}, targets: map[string]dialogTarget{
				relayHandle: {ad: ad, sr: ad, ag: adapter.Agent{Kind: "codex"}},
			}}}
			now := time.Unix(1, 0)
			d := &relayDecide{}
			r := &dialogrelay.Router{Panes: panes, Decider: d, After: time.Second, Now: func() time.Time { return now }}
			if err := r.Tick(t.Context()); err != nil {
				t.Fatal(err)
			}
			now = now.Add(time.Second)
			if err := r.Tick(t.Context()); err != nil {
				t.Fatal(err)
			}
			if got := d.askedCount(); got != tc.want {
				t.Fatalf("filed %d notices, want %d", got, tc.want)
			}
		})
	}
}
