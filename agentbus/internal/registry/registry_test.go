package registry

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/chorong-sh/chorong/agentbus/internal/adapter"
	"github.com/chorong-sh/chorong/agentbus/internal/adapter/fake"
	"github.com/chorong-sh/chorong/agentbus/internal/eventlog"
)

func TestLivenessClaimRules(t *testing.T) {
	holder := "herdr:local/default/w1:p1"
	other := "herdr:local/default/w1:p2"
	tests := []struct {
		name    string
		state   adapter.State
		wantErr bool
	}{
		{name: "idle", state: adapter.StateIdle, wantErr: true},
		{name: "working", state: adapter.StateWorking, wantErr: true},
		{name: "blocked", state: adapter.StateBlocked, wantErr: true},
		{name: "done", state: adapter.StateDone, wantErr: true},
		{name: "unknown", state: adapter.StateUnknown, wantErr: true},
		{name: "gone", state: adapter.StateGone},
		{name: "no agent", state: adapter.StateNoAgent},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ad := &fake.Adapter{
				AdapterName: "herdr",
				Reach: map[string]adapter.State{
					holder: tc.state,
					other:  adapter.StateIdle,
				},
				PaneHandles: map[string]string{"p1": holder, "p2": other},
			}
			reg := openReg(t, ad)
			if _, err := reg.Register(context.Background(), envPane("p1"), "ops/inbox", "reviews"); err != nil {
				t.Fatal(err)
			}
			_, err := reg.Register(context.Background(), envPane("p2"), "ops/inbox", "steal")
			if tc.wantErr {
				if err == nil {
					t.Fatal("claim succeeded")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			_, got, err := reg.WhoAmI(context.Background(), envPane("p2"))
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != 1 || got[0].Name != "ops/inbox" {
				t.Fatalf("whoami = %+v", got)
			}
		})
	}
}

func TestSessionReplacementLetsTheNewSessionClaim(t *testing.T) {
	oldHandle := "herdr:local/old/p9"
	newHandle := "herdr:local/new/p9"
	ad := &fake.Adapter{
		AdapterName: "herdr",
		Reach:       map[string]adapter.State{oldHandle: adapter.StateIdle, newHandle: adapter.StateIdle},
		PaneHandles: map[string]string{"old": oldHandle, "new": newHandle},
		InventoryAgents: []adapter.Agent{{
			Handle: oldHandle, PaneID: "p9", SessionID: "old", Status: "idle",
		}},
	}
	reg := openReg(t, ad)
	if _, err := reg.Register(context.Background(), envPane("old"), "ops/inbox", "reviews"); err != nil {
		t.Fatal(err)
	}
	// herdr State matches the pane and ignores the session, so the old handle
	// still looks idle. Inventory shows a different session on that pane.
	ad.Reach[oldHandle] = adapter.StateIdle
	ad.InventoryAgents = []adapter.Agent{{
		Handle: newHandle, PaneID: "p9", SessionID: "new", Status: "idle",
	}}
	if _, err := reg.Register(context.Background(), envPane("new"), "ops/inbox", "again"); err != nil {
		t.Fatal(err)
	}
	_, got, err := reg.WhoAmI(context.Background(), envPane("new"))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Handle != newHandle {
		t.Fatalf("whoami = %+v", got)
	}
}

func TestHandoffLeavesNoGapForAThirdAgent(t *testing.T) {
	holder := "herdr:local/default/w1:p1"
	claimer := "herdr:local/default/w1:p2"
	third := "herdr:local/default/w1:p3"
	ad := &fake.Adapter{
		AdapterName: "herdr",
		Reach: map[string]adapter.State{
			holder:  adapter.StateIdle,
			claimer: adapter.StateIdle,
			third:   adapter.StateIdle,
		},
		PaneHandles: map[string]string{"p1": holder, "p2": claimer, "p3": third},
	}
	reg := openReg(t, ad)
	ctx := context.Background()
	if _, err := reg.Register(ctx, envPane("p1"), "ops/inbox", "reviews"); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Add(2)
	var releaseErr error
	thirdWon := false
	var mu sync.Mutex
	go func() {
		defer wg.Done()
		_, releaseErr = reg.Release(ctx, envPane("p1"), "ops/inbox", claimer)
	}()
	go func() {
		defer wg.Done()
		_, err := reg.Register(ctx, envPane("p3"), "ops/inbox", "steal")
		if err == nil {
			mu.Lock()
			thirdWon = true
			mu.Unlock()
		}
	}()
	wg.Wait()
	if releaseErr != nil {
		t.Fatal(releaseErr)
	}
	if thirdWon {
		t.Fatal("third agent took the name")
	}
	_, got, err := reg.WhoAmI(ctx, envPane("p2"))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Handle != claimer {
		t.Fatalf("whoami = %+v", got)
	}
}

func TestHumanAndNonHerdrCannotRegister(t *testing.T) {
	holder := "herdr:local/default/w1:p1"
	anon := "anon:host-1"
	ad := &fake.Adapter{
		AdapterName: "herdr",
		Reach:       map[string]adapter.State{holder: adapter.StateIdle, anon: adapter.StateIdle},
		PaneHandles: map[string]string{"p1": holder, "anon": anon},
	}
	reg := openReg(t, ad)
	if _, err := reg.Register(context.Background(), envPane("p1"), "human/ops", "x"); err == nil || !strings.Contains(err.Error(), "human:* is reserved") {
		t.Fatalf("human name err = %v", err)
	}
	if _, err := reg.Register(context.Background(), envPane("anon"), "ops/inbox", "x"); err == nil || !strings.Contains(err.Error(), "outside herdr") {
		t.Fatalf("anon err = %v", err)
	}
	if _, err := reg.Register(context.Background(), nil, "ops/inbox", "x"); err == nil || !strings.Contains(err.Error(), "cannot register") {
		t.Fatalf("missing env err = %v", err)
	}
}

func openReg(t *testing.T, ad *fake.Adapter) *Registry {
	t.Helper()
	reg, err := Open(t.TempDir(), []adapter.Adapter{ad}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return reg
}

func envPane(pane string) []string {
	return []string{"HERDR_PANE_ID=" + pane}
}

func TestLookupNamesTheBusNameForAKnownTarget(t *testing.T) {
	holder := "herdr:local/default/w1:p1"
	other := "herdr:local/default/w1:p2"
	ad := &fake.Adapter{
		AdapterName: "herdr",
		Reach:       map[string]adapter.State{holder: adapter.StateIdle, other: adapter.StateIdle},
		PaneHandles: map[string]string{"p1": holder, "p2": other},
	}
	reg := openReg(t, ad)
	for _, name := range []string{"coord/primary", "coord/backup"} {
		if _, err := reg.Register(context.Background(), envPane("p1"), name, "x"); err != nil {
			t.Fatal(err)
		}
	}
	cases := map[string]string{
		"coord/primary": "coord/primary",
		holder:          "coord/backup",
		"w1:p1":         "coord/backup",
		other:           "",
		"w1:p2":         "",
		"researcher":    "",
		"":              "",
	}
	for target, want := range cases {
		if got := reg.Lookup(target); got != want {
			t.Errorf("Lookup(%q) = %q, want %q", target, got, want)
		}
	}
}

func TestLookupSkipsAPaneHeldInTwoSessions(t *testing.T) {
	first := "herdr:local/a/w1:p1"
	second := "herdr:local/b/w1:p1"
	ad := &fake.Adapter{
		AdapterName: "herdr",
		Reach:       map[string]adapter.State{first: adapter.StateIdle, second: adapter.StateIdle},
		PaneHandles: map[string]string{"one": first, "two": second},
	}
	reg := openReg(t, ad)
	if _, err := reg.Register(context.Background(), envPane("one"), "ops/a", "x"); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Register(context.Background(), envPane("two"), "ops/b", "x"); err != nil {
		t.Fatal(err)
	}
	if got := reg.Lookup("w1:p1"); got != "" {
		t.Fatalf("ambiguous pane = %q", got)
	}
	if got := reg.Lookup(second); got != "ops/b" {
		t.Fatalf("handle = %q", got)
	}
}

func TestSessionReplacedComparesTheMachine(t *testing.T) {
	// Pane ids repeat across machines: a local w1:p1 in another session
	// does not replace m2's w1:p1.
	local := adapter.Agent{Handle: "herdr:local/other/w1:p1", PaneID: "w1:p1", SessionID: "other"}
	if sessionReplaced("herdr:m2/default/w1:p1", []adapter.Agent{local}) {
		t.Fatal("a local pane replaced a remote session")
	}
	if !sessionReplaced("herdr:local/default/w1:p1", []adapter.Agent{local}) {
		t.Fatal("a new local session did not replace the old one")
	}
}

func TestAnyCallerReleasesANameWhoseHolderIsGone(t *testing.T) {
	holder := "herdr:local/default/w1:p1"
	other := "herdr:local/default/w1:p2"
	dir := t.TempDir()
	ad := &fake.Adapter{
		AdapterName: "herdr",
		Reach:       map[string]adapter.State{holder: adapter.StateIdle, other: adapter.StateIdle},
		PaneHandles: map[string]string{"p1": holder, "p2": other},
	}
	lg := eventlog.Open(dir)
	reg, err := Open(dir, []adapter.Adapter{ad}, lg)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := reg.Register(ctx, envPane("p1"), "ops/inbox", "reviews"); err != nil {
		t.Fatal(err)
	}
	for _, state := range []adapter.State{adapter.StateIdle, adapter.StateUnknown} {
		ad.Reach[holder] = state
		if _, err := reg.Release(ctx, envPane("p2"), "ops/inbox", ""); err == nil || !strings.Contains(err.Error(), "only the holder") {
			t.Fatalf("release with holder %v = %v, want refusal", state, err)
		}
		if !reg.HasName("ops/inbox") {
			t.Fatalf("name dropped while holder %v", state)
		}
	}
	ad.Reach[holder] = adapter.StateGone
	if _, err := reg.Release(ctx, envPane("p2"), "ops/inbox", ""); err != nil {
		t.Fatalf("release of gone holder's name = %v", err)
	}
	if reg.HasName("ops/inbox") {
		t.Fatal("name still registered")
	}
	lines, err := lg.Read(eventlog.Filter{Event: eventlog.EventRelease})
	if err != nil || len(lines) != 1 {
		t.Fatalf("release events = %v, %v", lines, err)
	}
	ev, err := eventlog.Parse(lines[0])
	if err != nil {
		t.Fatal(err)
	}
	if ev.Actor != other || ev.Name != "ops/inbox" || !strings.Contains(ev.Detail, holder) {
		t.Fatalf("event = %+v, want actor %s and detail naming %s", ev, other, holder)
	}
}

func TestSessionReplacedIgnoresTwoPartAndOtherSchemeHandles(t *testing.T) {
	agents := []adapter.Agent{
		{Handle: "herdr:local/other/w1:p1", PaneID: "w1:p1", SessionID: "other"},
		{Handle: "paseo:local/ag-2", PaneID: "ag-2", SessionID: "s2"},
		{Handle: "", PaneID: "ag-1", SessionID: "s2"},
	}
	if sessionReplaced("paseo:local/ag-1", agents) {
		t.Fatal("2-part handle matched sessionReplaced")
	}
	if sessionReplaced("paseo:local/s1/ag-1", agents) {
		t.Fatal("non-herdr 3-part handle matched agent with empty handle or different scheme")
	}
	if sessionReplaced("herdr:local/default/w1:p1", []adapter.Agent{{Handle: "paseo:local/other/w1:p1", PaneID: "w1:p1", SessionID: "other"}}) {
		t.Fatal("paseo agent replaced herdr handle")
	}
}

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
			return "", errTest("unknown id " + v)
		}
	}
	return "", errTest("missing " + s.envKey)
}

func (s *strictSchemeAdapter) State(ctx context.Context, handle string) (adapter.State, error) {
	scheme, ok := adapter.Scheme(handle)
	if !ok || scheme != s.AdapterName {
		return adapter.StateUnknown, errTest("handle " + handle + " is not a " + s.AdapterName + " handle")
	}
	return s.Adapter.State(ctx, handle)
}

type errTest string

func (e errTest) Error() string { return string(e) }

func TestMultiSchemeRegisterListAndLiveness(t *testing.T) {
	herdrHandle := "herdr:local/default/w1:p1"
	paseoHandle1 := "paseo:local/ag-1"
	paseoHandle2 := "paseo:local/ag-2"

	herdrAd := &strictSchemeAdapter{
		Adapter: &fake.Adapter{
			AdapterName: "herdr",
			Reach:       map[string]adapter.State{herdrHandle: adapter.StateIdle},
			PaneHandles: map[string]string{"p1": herdrHandle},
			InventoryAgents: []adapter.Agent{
				{Handle: herdrHandle, PaneID: "p1", SessionID: "default", Status: "idle"},
			},
		},
		envKey: "HERDR_PANE_ID",
	}
	paseoAd := &strictSchemeAdapter{
		Adapter: &fake.Adapter{
			AdapterName: "paseo",
			Reach:       map[string]adapter.State{paseoHandle1: adapter.StateIdle, paseoHandle2: adapter.StateIdle},
			PaneHandles: map[string]string{"ag-1": paseoHandle1, "ag-2": paseoHandle2},
			InventoryAgents: []adapter.Agent{
				{Handle: paseoHandle1, Status: "idle", Title: "Paseo One"},
				{Handle: paseoHandle2, Status: "idle", Title: "Paseo Two"},
			},
		},
		envKey: "PASEO_AGENT_ID",
	}

	reg, err := Open(t.TempDir(), []adapter.Adapter{herdrAd, paseoAd}, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	if _, err := reg.Register(ctx, []string{"HERDR_PANE_ID=p1"}, "ops/herdr", "herdr agent"); err != nil {
		t.Fatalf("register herdr: %v", err)
	}
	if _, err := reg.Register(ctx, []string{"PASEO_AGENT_ID=ag-1"}, "ops/paseo", "paseo agent"); err != nil {
		t.Fatalf("register paseo: %v", err)
	}

	// Unknown caller across multiple adapters reports a clear error.
	if _, err := reg.Register(ctx, nil, "ops/nobody", "nope"); err == nil || !strings.Contains(err.Error(), "cannot register") {
		t.Fatalf("unknown caller err = %v", err)
	}

	// List shows both transports as alive.
	rows, err := reg.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]Row{}
	for _, row := range rows {
		byName[row.Name] = row
	}
	if byName["ops/herdr"].Liveness != "alive" || byName["ops/herdr"].Transport != "herdr" {
		t.Fatalf("herdr row = %+v", byName["ops/herdr"])
	}
	if byName["ops/paseo"].Liveness != "alive" || byName["ops/paseo"].Transport != "paseo" {
		t.Fatalf("paseo row = %+v", byName["ops/paseo"])
	}

	// Unreachable paseo handle cannot be stolen and lists as unreachable.
	paseoAd.StateErr = map[string]error{paseoHandle1: errTest("paseo rpc timeout")}
	if _, err := reg.Register(ctx, []string{"PASEO_AGENT_ID=ag-2"}, "ops/paseo", "steal"); err == nil {
		t.Fatal("claim succeeded while holder was unreachable")
	}
	rows, err = reg.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if rows[1].Name != "ops/paseo" || rows[1].Liveness != "unreachable" {
		t.Fatalf("unreachable list row = %+v", rows[1])
	}

	// Gone paseo handle is unaffected by herdr returning an error for paseo: handles.
	paseoAd.StateErr = nil
	delete(paseoAd.Reach, paseoHandle1)
	paseoAd.InventoryAgents = []adapter.Agent{{Handle: paseoHandle2, Status: "idle", Title: "Paseo Two"}}
	rows, err = reg.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if rows[1].Name != "ops/paseo" || rows[1].Liveness != "gone" || rows[1].Transport != "paseo" {
		t.Fatalf("gone list row = %+v", rows[1])
	}

	// New paseo holder can claim the gone name.
	if _, err := reg.Register(ctx, []string{"PASEO_AGENT_ID=ag-2"}, "ops/paseo", "takeover"); err != nil {
		t.Fatalf("takeover gone paseo name: %v", err)
	}
	_, bindings, err := reg.WhoAmI(ctx, []string{"PASEO_AGENT_ID=ag-2"})
	if err != nil || len(bindings) != 1 || bindings[0].Handle != paseoHandle2 {
		t.Fatalf("whoami ag-2 = %+v, %v", bindings, err)
	}

	// Any caller can release a gone paseo holder's name.
	delete(paseoAd.Reach, paseoHandle2)
	if _, err := reg.Release(ctx, []string{"HERDR_PANE_ID=p1"}, "ops/paseo", ""); err != nil {
		t.Fatalf("release gone paseo holder: %v", err)
	}
}
