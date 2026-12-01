package store_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/chorong-sh/chorong/factory/internal/store"
)

func TestReconcileNotifyEpisodesDeduplicationResetAndCooldown(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "factory.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if cerr := st.Close(); cerr != nil {
			t.Fatal(cerr)
		}
	}()

	t0 := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	prefixes := []string{"stuck:claim:github:a:*", "stuck:checkout:/repo"}

	// First tick: immediate claim stuck alerts once; checkout stuck with 30m threshold waits.
	active := []store.NotifyEpisodeInput{
		{Key: "stuck:claim:github:a:1", Kind: "stuck", After: 0, Detail: "tab missing"},
		{Key: "stuck:checkout:/repo", Kind: "stuck", After: 30 * time.Minute, Detail: "dirty tree"},
	}
	got, err := st.ReconcileNotifyEpisodes(ctx, active, prefixes, t0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Key != "stuck:claim:github:a:1" {
		t.Fatalf("t0 notify = %+v, want only claim", got)
	}

	// +15m: claim already notified (no spam), checkout still under 30m.
	got, err = st.ReconcileNotifyEpisodes(ctx, active, prefixes, t0.Add(15*time.Minute), 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("t0+15m notify = %+v, want none", got)
	}

	// +30m: checkout crosses 30m threshold and notifies once.
	got, err = st.ReconcileNotifyEpisodes(ctx, active, prefixes, t0.Add(30*time.Minute), 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Key != "stuck:checkout:/repo" || got[0].SeenCount != 3 {
		t.Fatalf("t0+30m notify = %+v, want checkout with SeenCount=3", got)
	}

	// +45m with cooldown=0: neither re-notifies.
	got, err = st.ReconcileNotifyEpisodes(ctx, active, prefixes, t0.Add(45*time.Minute), 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("t0+45m notify = %+v, want none", got)
	}

	// +60m with cooldown=30m: checkout notified at +30m (elapsed 30m -> re-notifies); claim notified at t0 (elapsed 60m -> re-notifies).
	got, err = st.ReconcileNotifyEpisodes(ctx, active, prefixes, t0.Add(60*time.Minute), 30*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("t0+60m notify = %+v, want 2", got)
	}

	// Unrelated source episode is preserved when reconciling only github:a.
	other := []store.NotifyEpisodeInput{
		{Key: "stuck:claim:github:b:9", Kind: "stuck", After: 0, Detail: "tab idle"},
	}
	if _, err := st.ReconcileNotifyEpisodes(ctx, other, []string{"stuck:claim:github:b:*"}, t0.Add(65*time.Minute), 0); err != nil {
		t.Fatal(err)
	}

	// Clear github:a and /repo episodes.
	got, err = st.ReconcileNotifyEpisodes(ctx, nil, prefixes, t0.Add(70*time.Minute), 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("clear notify = %+v, want none", got)
	}
	eps, err := st.NotifyEpisodes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(eps) != 1 || eps[0].Key != "stuck:claim:github:b:9" {
		t.Fatalf("remaining episodes = %+v, want only github:b:9", eps)
	}

	// Re-appearing claim triggers a fresh notification.
	got, err = st.ReconcileNotifyEpisodes(ctx, active[:1], prefixes, t0.Add(75*time.Minute), 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Key != "stuck:claim:github:a:1" || got[0].SeenCount != 1 {
		t.Fatalf("reappear notify = %+v, want SeenCount=1", got)
	}
}
