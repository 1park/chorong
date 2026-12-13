package adapter_test

import (
	"context"
	"strings"
	"testing"

	"github.com/chorong-sh/chorong/agentbus/internal/adapter"
	"github.com/chorong-sh/chorong/agentbus/internal/adapter/fake"
	"github.com/chorong-sh/chorong/agentbus/internal/eventlog"
)

func TestBrokenSelfTestHoldsAndLogs(t *testing.T) {
	dir := t.TempDir()
	log := eventlog.Open(dir)
	broken := &fake.Adapter{
		AdapterName: "herdr",
		SelfTestErr: errString("herdr agent list failed"),
		Reach:       map[string]adapter.State{"herdr:local/default/w2:p3": adapter.StateIdle},
		Result:      map[string]adapter.Result{"herdr:local/default/w2:p3": adapter.ResultAccepted},
	}
	set := &adapter.Set{Adapters: []adapter.Adapter{broken}, Log: log}
	got, err := set.Deliver(context.Background(), "herdr:local/default/w2:p3", "hello")
	if err != nil {
		t.Fatal(err)
	}
	if got != adapter.ResultHeld {
		t.Fatalf("result = %q, want held", got)
	}
	if broken.Calls != 0 {
		t.Fatalf("broken adapter was called %d times", broken.Calls)
	}
	lines, err := log.Read(eventlog.Filter{Event: eventlog.EventAdapterError})
	if err != nil {
		t.Fatal(err)
	}
	if len(lines) != 1 || !strings.Contains(lines[0], "herdr agent list failed") {
		t.Fatalf("adapter_error lines = %v", lines)
	}
	held, err := log.Read(eventlog.Filter{Event: eventlog.EventHeld})
	if err != nil {
		t.Fatal(err)
	}
	if len(held) != 1 || !strings.Contains(held[0], `"target_state":"held"`) {
		t.Fatalf("held lines = %v", held)
	}
}

func TestDeliveryFallsBackToTheNextAdapter(t *testing.T) {
	broken := &fake.Adapter{AdapterName: "broken", SelfTestErr: errString("down")}
	next := &fake.Adapter{
		AdapterName: "herdr",
		Reach:       map[string]adapter.State{"herdr:local/default/w2:p3": adapter.StateIdle},
		Result:      map[string]adapter.Result{"herdr:local/default/w2:p3": adapter.ResultAccepted},
	}
	log := eventlog.Open(t.TempDir())
	set := &adapter.Set{Adapters: []adapter.Adapter{broken, next}, Log: log}
	got, err := set.Deliver(context.Background(), "herdr:local/default/w2:p3", "hello")
	if err != nil {
		t.Fatal(err)
	}
	if got != adapter.ResultAccepted {
		t.Fatalf("result = %q, want accepted", got)
	}
	if next.Calls != 1 || next.LastText != "hello" {
		t.Fatalf("fallback calls = %d text %q", next.Calls, next.LastText)
	}
	lines, err := log.Read(eventlog.Filter{Event: eventlog.EventHeld})
	if err != nil {
		t.Fatal(err)
	}
	if len(lines) != 0 {
		t.Fatalf("held lines = %v", lines)
	}
}

func TestSchemeAndForHandle(t *testing.T) {
	for _, tc := range []struct {
		handle     string
		wantScheme string
		wantOK     bool
	}{
		{"herdr:local/s/p1", "herdr", true},
		{"paseo:local/ag-1", "paseo", true},
		{"herdr:", "", false},
		{":local/ag-1", "", false},
		{"no-colon", "", false},
		{"", "", false},
	} {
		got, ok := adapter.Scheme(tc.handle)
		if got != tc.wantScheme || ok != tc.wantOK {
			t.Errorf("Scheme(%q) = (%q, %v), want (%q, %v)", tc.handle, got, ok, tc.wantScheme, tc.wantOK)
		}
	}

	herdrAd := &fake.Adapter{AdapterName: "herdr"}
	paseoAd := &fake.Adapter{AdapterName: "paseo"}
	ads := []adapter.Adapter{herdrAd, paseoAd}

	if got, ok := adapter.ForHandle(ads, "paseo:local/ag-1"); !ok || got != paseoAd {
		t.Fatalf("ForHandle(paseo) = (%v, %v), want paseoAd", got, ok)
	}
	if got, ok := adapter.ForHandle(ads, "herdr:local/s/p1"); !ok || got != herdrAd {
		t.Fatalf("ForHandle(herdr) = (%v, %v), want herdrAd", got, ok)
	}
	if got, ok := adapter.ForHandle(ads, "unknown:local/x"); ok || got != nil {
		t.Fatalf("ForHandle(unknown) = (%v, %v), want (nil, false)", got, ok)
	}
	if got, ok := adapter.ForHandle(ads, "bad"); ok || got != nil {
		t.Fatalf("ForHandle(bad) = (%v, %v), want (nil, false)", got, ok)
	}
}

func TestSetDeliverRoutesByHandleScheme(t *testing.T) {
	herdrAd := &fake.Adapter{
		AdapterName: "herdr",
		StateErr:    map[string]error{"paseo:local/ag-1": errString("not a herdr handle")},
		Reach:       map[string]adapter.State{"herdr:local/default/w1:p1": adapter.StateIdle},
		Result:      map[string]adapter.Result{"herdr:local/default/w1:p1": adapter.ResultAccepted},
	}
	paseoAd := &fake.Adapter{
		AdapterName: "paseo",
		Reach:       map[string]adapter.State{"paseo:local/ag-1": adapter.StateIdle},
		Result:      map[string]adapter.Result{"paseo:local/ag-1": adapter.ResultAccepted},
	}
	set := &adapter.Set{Adapters: []adapter.Adapter{herdrAd, paseoAd}, Log: eventlog.Open(t.TempDir())}
	got, err := set.Deliver(context.Background(), "paseo:local/ag-1", "hi paseo")
	if err != nil {
		t.Fatal(err)
	}
	if got != adapter.ResultAccepted {
		t.Fatalf("result = %q, want accepted", got)
	}
	if paseoAd.Calls != 1 || paseoAd.LastText != "hi paseo" || herdrAd.Calls != 0 {
		t.Fatalf("paseo calls=%d text=%q, herdr calls=%d", paseoAd.Calls, paseoAd.LastText, herdrAd.Calls)
	}

	// If the owning adapter fails self-test, delivery is held rather than falling back to another scheme's adapter.
	brokenPaseo := &fake.Adapter{
		AdapterName: "paseo",
		SelfTestErr: errString("paseo down"),
	}
	herdrFallback := &fake.Adapter{
		AdapterName: "herdr",
		Reach:       map[string]adapter.State{"paseo:local/ag-1": adapter.StateIdle},
		Result:      map[string]adapter.Result{"paseo:local/ag-1": adapter.ResultAccepted},
	}
	set2 := &adapter.Set{Adapters: []adapter.Adapter{brokenPaseo, herdrFallback}, Log: eventlog.Open(t.TempDir())}
	got, err = set2.Deliver(context.Background(), "paseo:local/ag-1", "hi")
	if err != nil {
		t.Fatal(err)
	}
	if got != adapter.ResultHeld || herdrFallback.Calls != 0 {
		t.Fatalf("broken paseo result=%q, herdr calls=%d; want held and 0", got, herdrFallback.Calls)
	}
}

type errString string

func (e errString) Error() string { return string(e) }
