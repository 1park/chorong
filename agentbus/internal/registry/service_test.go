package registry

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/chorong-sh/chorong/agentbus/internal/adapter"
	"github.com/chorong-sh/chorong/agentbus/internal/adapter/fake"
)

func TestRegistryServiceResolveAndClaimRefusal(t *testing.T) {
	holder := "herdr:local/default/w1:p1"
	ad := &fake.Adapter{
		AdapterName: "herdr",
		Reach:       map[string]adapter.State{holder: adapter.StateIdle},
		PaneHandles: map[string]string{"p1": holder},
	}
	reg, err := Open(t.TempDir(), []adapter.Adapter{ad}, nil)
	if err != nil {
		t.Fatal(err)
	}
	reg.SetServices([]Service{
		{Name: "ops/bot", Units: []string{"bot.service", "bot-worker.service"}, When: "runs scheduled tasks"},
	}, "local", func(_ context.Context, _ string) string { return "alive" })

	if name, handle, ok := reg.ServiceForUnit("bot.service"); !ok || name != "ops/bot" || handle != "service:local/bot.service" {
		t.Fatalf("ServiceForUnit(bot.service) = (%q, %q, %v)", name, handle, ok)
	}
	if name, handle, ok := reg.ServiceForUnit("bot-worker.service"); !ok || name != "ops/bot" || handle != "service:local/bot-worker.service" {
		t.Fatalf("ServiceForUnit(bot-worker.service) = (%q, %q, %v)", name, handle, ok)
	}
	if _, _, ok := reg.ServiceForUnit("other.service"); ok {
		t.Fatal("ServiceForUnit(other.service) unexpectedly matched")
	}
	if got := reg.ServiceWhen("ops/bot"); got != "runs scheduled tasks" {
		t.Fatalf("ServiceWhen(ops/bot) = %q, want %q", got, "runs scheduled tasks")
	}
	if got := reg.ServiceWhen("ops/missing"); got != "" {
		t.Fatalf("ServiceWhen(ops/missing) = %q, want empty", got)
	}

	// Resolve returns ErrSendOnlyService with the exact message for name and handle.
	for _, target := range []string{"ops/bot", "service:local/bot.service", "service:local/bot-worker.service"} {
		_, err := reg.Resolve(target)
		if !errors.Is(err, ErrSendOnlyService) {
			t.Fatalf("Resolve(%q) err = %v, want ErrSendOnlyService", target, err)
		}
		if err.Error() != "ops/bot is a send-only service" {
			t.Fatalf("Resolve(%q) = %q, want %q", target, err.Error(), "ops/bot is a send-only service")
		}
	}

	// A pane cannot register or release a configured service name.
	ctx := context.Background()
	if _, err := reg.Register(ctx, []string{"HERDR_PANE_ID=p1"}, "ops/bot", "impersonate"); err == nil {
		t.Fatal("Register(ops/bot) succeeded, want refusal")
	}
	if _, err := reg.Release(ctx, []string{"HERDR_PANE_ID=p1"}, "ops/bot", ""); err == nil {
		t.Fatal("Release(ops/bot) succeeded, want refusal")
	}
	if _, err := reg.Register(ctx, []string{"HERDR_PANE_ID=p1"}, "ops/real", "real work"); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Release(ctx, []string{"HERDR_PANE_ID=p1"}, "ops/real", "ops/bot"); !errors.Is(err, ErrSendOnlyService) {
		t.Fatalf("Release(--to ops/bot) err = %v, want ErrSendOnlyService", err)
	}
}

func TestRegistryListIncludesServicesAndSearchExcludesThem(t *testing.T) {
	holder := "herdr:local/default/w1:p1"
	ad := &fake.Adapter{
		AdapterName: "herdr",
		Reach:       map[string]adapter.State{holder: adapter.StateIdle},
		PaneHandles: map[string]string{"p1": holder},
		InventoryAgents: []adapter.Agent{{
			Handle: holder, PaneID: "p1", SessionID: "default", Status: "idle",
		}},
	}
	reg, err := Open(t.TempDir(), []adapter.Adapter{ad}, nil)
	if err != nil {
		t.Fatal(err)
	}
	unitState := map[string]string{
		"a.service":   "gone",
		"b.service":   "alive",
		"off.service": "gone",
	}
	reg.SetServices([]Service{
		{Name: "ops/multi", Units: []string{"a.service", "b.service"}, When: "multi unit service"},
		{Name: "ops/off", Units: []string{"off.service"}, When: "stopped service"},
	}, "local", func(_ context.Context, unit string) string {
		if s, ok := unitState[unit]; ok {
			return s
		}
		return "unreachable"
	})
	ctx := context.Background()
	if _, err := reg.Register(ctx, []string{"HERDR_PANE_ID=p1"}, "ops/agent", "pane work"); err != nil {
		t.Fatal(err)
	}

	rows, err := reg.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 3 {
		t.Fatalf("List() len = %d, want 3: %+v", len(rows), rows)
	}
	// Sorted by Name: ops/agent, ops/multi, ops/off.
	if rows[0].Name != "ops/agent" || rows[0].Transport != "herdr" || rows[0].Liveness != "alive" {
		t.Errorf("rows[0] = %+v", rows[0])
	}
	if rows[1].Name != "ops/multi" || rows[1].When != "multi unit service" || rows[1].Transport != "service" || rows[1].Liveness != "alive" || rows[1].Handle != "service:local/a.service" {
		t.Errorf("rows[1] = %+v", rows[1])
	}
	if rows[2].Name != "ops/off" || rows[2].When != "stopped service" || rows[2].Transport != "service" || rows[2].Liveness != "gone" || rows[2].Handle != "service:local/off.service" {
		t.Errorf("rows[2] = %+v", rows[2])
	}

	// ListCached returns the cached service liveness.
	cached := reg.ListCached(ctx)
	if len(cached) != 3 || cached[1].Liveness != "alive" || cached[2].Liveness != "gone" {
		t.Fatalf("ListCached() = %+v", cached)
	}

	// Search does not include service callers.
	found, err := reg.Search(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range found {
		if r.Transport == "service" || strings.HasPrefix(r.Handle, "service:") {
			t.Fatalf("Search() unexpectedly returned service row: %+v", r)
		}
	}
}
