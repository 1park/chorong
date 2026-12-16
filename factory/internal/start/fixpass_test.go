package start

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/chorong-sh/chorong/factory/internal/gate"
	"github.com/chorong-sh/chorong/factory/internal/gh"
	"github.com/chorong-sh/chorong/factory/internal/herdr"
	"github.com/chorong-sh/chorong/factory/internal/source"
	"github.com/chorong-sh/chorong/factory/internal/store"
)

func TestFixPassActiveClaimReusesRowAndPreservesPRs(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	origAt := fixedNow.Add(-2 * time.Hour)
	pr := store.ClaimPR{Repo: "acme/widgets", Number: 7, URL: "https://github.com/acme/widgets/pull/7", Title: "fix [PRJ-123]", Head: "prj-123"}
	if err := h.st.InsertClaim(context.Background(), store.Claim{
		Source:    "jira:acme",
		ID:        "PRJ-123",
		ClaimedAt: origAt,
		Machine:   "laptop",
		State:     store.HandedOff,
		UpdatedAt: origAt,
		PRs:       []store.ClaimPR{pr},
	}); err != nil {
		t.Fatal(err)
	}
	it := h.snap.Items["PRJ-123"]
	it.State = "In Progress"
	it.Assignee = "ada"
	h.snap.Items["PRJ-123"] = it
	h.src.inner.Items["PRJ-123"] = it
	h.snap.Claims = map[string]store.ClaimState{"PRJ-123": store.HandedOff}
	h.snap.OpenPRs = []gh.PR{{
		Repo: "acme/widgets", Number: 7, URL: pr.URL, Title: pr.Title, Head: pr.Head,
	}}

	fixGate := gate.Result{
		OK:          true,
		InFlight:    5,
		Claims:      5,
		MaxInFlight: 5,
		Notes:       []string{"skipped max_in_flight check (--fix-pass): in flight: 5 (claims 5, PRs 1, overlap 1) of max 5"},
	}
	if err := h.start(h.snap, fixGate, Options{Apply: true, FixPass: true}); err != nil {
		t.Fatalf("Start(--fix-pass) error = %v", err)
	}
	if !strings.Contains(h.out.String(), "skipped max_in_flight check (--fix-pass)") {
		t.Fatalf("stdout missing skipped max_in_flight note:\n%s", h.out.String())
	}
	claims, err := h.st.Claims(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(claims) != 1 {
		t.Fatalf("claims count = %d, want 1 reused claim: %+v", len(claims), claims)
	}
	got := claims[0]
	if got.ClaimedAt != origAt || got.State != store.Started || got.TabID != "w1:t1" || got.WorkspaceID != "w1" {
		t.Fatalf("reused claim = %+v", got)
	}
	if len(got.PRs) != 1 || got.PRs[0].URL != pr.URL {
		t.Fatalf("reused claim lost PRs: %+v", got.PRs)
	}
}

func TestFixPassOpenPRWithoutLocalClaimStarts(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.snap.OpenPRs = []gh.PR{{
		Repo: "acme/widgets", Number: 8, URL: "https://github.com/acme/widgets/pull/8",
		Title: "fix [PRJ-123]", Head: "prj-123",
	}}
	if err := h.start(h.snap, okGate, Options{Apply: true, FixPass: true}); err != nil {
		t.Fatalf("Start(--fix-pass) with open PR error = %v", err)
	}
	if !strings.Contains(h.out.String(), "skipped max_in_flight check (--fix-pass)") {
		t.Fatalf("stdout missing skipped max_in_flight note:\n%s", h.out.String())
	}
	got, ok, err := h.st.ActiveClaim(context.Background(), "jira:acme", "PRJ-123")
	if err != nil || !ok || got.State != store.Started {
		t.Fatalf("active claim = (%+v, %t, %v)", got, ok, err)
	}
}

func TestFixPassRefusesNewItemWithoutClaimOrPR(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	err := h.start(h.snap, okGate, Options{Apply: true, FixPass: true})
	var oe *OutcomeError
	if !errors.As(err, &oe) || oe.ExitStatus() != ExitRefused {
		t.Fatalf("err = %v, want ExitRefused", err)
	}
	if !strings.Contains(err.Error(), "--fix-pass requires an active claim or an open pull request") {
		t.Fatalf("err = %q", err)
	}
	assertNoClaim(t, h.st, "jira:acme", "PRJ-123")
}

func TestFixPassEnforcesLiveTabAndOwnership(t *testing.T) {
	t.Parallel()

	t.Run("live tab refuses", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.snap.OpenPRs = []gh.PR{{
			Repo: "acme/widgets", Number: 8, URL: "https://github.com/acme/widgets/pull/8",
			Title: "fix [PRJ-123]", Head: "prj-123",
		}}
		h.herdr.tabs = []herdr.Tab{{ID: "w1:t1", WorkspaceID: "w1", Label: "PRJ-123", AgentStatus: herdr.AgentStatusIdle, PaneCount: 1}}
		err := h.start(h.snap, okGate, Options{Apply: true, FixPass: true})
		var oe *OutcomeError
		if !errors.As(err, &oe) || oe.ExitStatus() != ExitRefused || !strings.Contains(err.Error(), `tab "PRJ-123" already exists`) {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("foreign assignee refuses unless force-taking-ownership", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		it := h.snap.Items["PRJ-123"]
		it.Assignee = "bob"
		h.snap.Items["PRJ-123"] = it
		h.src.inner.Items["PRJ-123"] = it
		h.snap.OpenPRs = []gh.PR{{
			Repo: "acme/widgets", Number: 8, URL: "https://github.com/acme/widgets/pull/8",
			Title: "fix [PRJ-123]", Head: "prj-123",
		}}
		err := h.start(h.snap, okGate, Options{Apply: true, FixPass: true})
		var oe *OutcomeError
		if !errors.As(err, &oe) || oe.ExitStatus() != ExitRefused || !strings.Contains(err.Error(), "bob") {
			t.Fatalf("err = %v", err)
		}
		if err := h.start(h.snap, okGate, Options{Apply: true, FixPass: true, ForceTakeOwnership: true}); err != nil {
			t.Fatalf("with ForceTakeOwnership: %v", err)
		}
	})
}

func TestFixPassAbandonPreservesHandedOffClaim(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	origAt := fixedNow.Add(-2 * time.Hour)
	if err := h.st.InsertClaim(context.Background(), store.Claim{
		Source:    "jira:acme",
		ID:        "PRJ-123",
		ClaimedAt: origAt,
		Machine:   "laptop",
		State:     store.HandedOff,
		UpdatedAt: origAt,
	}); err != nil {
		t.Fatal(err)
	}
	it := h.snap.Items["PRJ-123"]
	it.State = "In Progress"
	it.Assignee = "ada"
	h.snap.Items["PRJ-123"] = it
	h.src.inner.Items["PRJ-123"] = it
	h.snap.Claims = map[string]store.ClaimState{"PRJ-123": store.HandedOff}
	h.herdr.startErr = errors.New("agent down")

	err := h.start(h.snap, okGate, Options{Apply: true, FixPass: true})
	var oe *OutcomeError
	if !errors.As(err, &oe) || oe.ExitStatus() != ExitClaimKept {
		t.Fatalf("err = %v, want ExitClaimKept", err)
	}
	assertNoRelease(t, h.src)
	got, ok, aerr := h.st.ActiveClaim(context.Background(), "jira:acme", "PRJ-123")
	if aerr != nil || !ok || got.State != store.HandedOff {
		t.Fatalf("claim after abandon = (%+v, %t, %v), want active handed_off preserved", got, ok, aerr)
	}
}

func TestFixPassSkipsOpenChildrenForActiveClaim(t *testing.T) {
	t.Parallel()

	for _, state := range []store.ClaimState{store.Claimed, store.Started, store.HandedOff} {
		t.Run(string(state), func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			origAt := fixedNow.Add(-2 * time.Hour)
			if err := h.st.InsertClaim(context.Background(), store.Claim{
				Source:    "jira:acme",
				ID:        "PRJ-123",
				ClaimedAt: origAt,
				Machine:   "laptop",
				State:     state,
				UpdatedAt: origAt,
			}); err != nil {
				t.Fatal(err)
			}
			it := h.snap.Items["PRJ-123"]
			it.State = "In Progress"
			it.Assignee = "ada"
			h.snap.Items["PRJ-123"] = it
			h.src.inner.Items["PRJ-123"] = it
			h.snap.Items["PRJ-124"] = source.Item{ID: "PRJ-124", Parent: "PRJ-123", Done: false}
			h.snap.Claims = map[string]store.ClaimState{"PRJ-123": state}

			if err := h.start(h.snap, okGate, Options{Apply: true, FixPass: true}); err != nil {
				t.Fatalf("Start(--fix-pass) with active %s claim and open child error = %v", state, err)
			}
			if !strings.Contains(h.out.String(), "skipped children check (--fix-pass): has open child PRJ-124") {
				t.Fatalf("stdout missing skipped children note:\n%s", h.out.String())
			}
		})
	}
}

func TestFixPassSkipsOpenChildrenForOpenPRWithoutClaim(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.snap.Items["PRJ-124"] = source.Item{ID: "PRJ-124", Parent: "PRJ-123", Done: false}
	h.snap.OpenPRs = []gh.PR{{
		Repo: "acme/widgets", Number: 8, URL: "https://github.com/acme/widgets/pull/8",
		Title: "fix [PRJ-123]", Head: "prj-123",
	}}

	if err := h.start(h.snap, okGate, Options{Apply: true, FixPass: true}); err != nil {
		t.Fatalf("Start(--fix-pass) with open PR and open child error = %v", err)
	}
	if !strings.Contains(h.out.String(), "skipped children check (--fix-pass): has open child PRJ-124") {
		t.Fatalf("stdout missing skipped children note:\n%s", h.out.String())
	}
}

func TestFixPassWithOpenChildRefusesWithoutClaimOrPR(t *testing.T) {
	t.Parallel()

	t.Run("with --fix-pass", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.snap.Items["PRJ-124"] = source.Item{ID: "PRJ-124", Parent: "PRJ-123", Done: false}
		err := h.start(h.snap, okGate, Options{Apply: true, FixPass: true})
		var oe *OutcomeError
		if !errors.As(err, &oe) || oe.ExitStatus() != ExitRefused {
			t.Fatalf("err = %v, want ExitRefused", err)
		}
		if !strings.Contains(err.Error(), "--fix-pass requires an active claim or an open pull request") {
			t.Fatalf("err = %q", err)
		}
		assertNoClaim(t, h.st, "jira:acme", "PRJ-123")
	})

	t.Run("without --fix-pass", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.snap.Items["PRJ-124"] = source.Item{ID: "PRJ-124", Parent: "PRJ-123", Done: false}
		err := h.start(h.snap, okGate, Options{Apply: true})
		var oe *OutcomeError
		if !errors.As(err, &oe) || oe.ExitStatus() != ExitRefused {
			t.Fatalf("err = %v, want ExitRefused", err)
		}
		if !strings.Contains(err.Error(), "has open child PRJ-124") {
			t.Fatalf("err = %q", err)
		}
		assertNoClaim(t, h.st, "jira:acme", "PRJ-123")
	})
}

func TestFixPassWithOpenChildEnforcesOtherChecks(t *testing.T) {
	t.Parallel()

	t.Run("closed item still refuses", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		it := h.snap.Items["PRJ-123"]
		it.Done = true
		h.snap.Items["PRJ-123"] = it
		h.src.inner.Items["PRJ-123"] = it
		h.snap.Items["PRJ-124"] = source.Item{ID: "PRJ-124", Parent: "PRJ-123", Done: false}
		h.snap.OpenPRs = []gh.PR{{
			Repo: "acme/widgets", Number: 8, URL: "https://github.com/acme/widgets/pull/8",
			Title: "fix [PRJ-123]", Head: "prj-123",
		}}

		err := h.start(h.snap, okGate, Options{Apply: true, FixPass: true})
		var oe *OutcomeError
		if !errors.As(err, &oe) || oe.ExitStatus() != ExitRefused || !strings.Contains(err.Error(), "done") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("open blocker still refuses", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		it := h.snap.Items["PRJ-123"]
		it.BlockedBy = []source.BlockRef{{ID: "PRJ-8"}}
		h.snap.Items["PRJ-123"] = it
		h.src.inner.Items["PRJ-123"] = it
		h.snap.Items["PRJ-8"] = source.Item{ID: "PRJ-8", State: "To Do", Done: false}
		h.snap.Items["PRJ-124"] = source.Item{ID: "PRJ-124", Parent: "PRJ-123", Done: false}
		h.snap.OpenPRs = []gh.PR{{
			Repo: "acme/widgets", Number: 8, URL: "https://github.com/acme/widgets/pull/8",
			Title: "fix [PRJ-123]", Head: "prj-123",
		}}

		err := h.start(h.snap, okGate, Options{Apply: true, FixPass: true})
		var oe *OutcomeError
		if !errors.As(err, &oe) || oe.ExitStatus() != ExitRefused || !strings.Contains(err.Error(), "blocker PRJ-8 is not done") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("live tab still refuses", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.snap.Items["PRJ-124"] = source.Item{ID: "PRJ-124", Parent: "PRJ-123", Done: false}
		h.snap.OpenPRs = []gh.PR{{
			Repo: "acme/widgets", Number: 8, URL: "https://github.com/acme/widgets/pull/8",
			Title: "fix [PRJ-123]", Head: "prj-123",
		}}
		h.herdr.tabs = []herdr.Tab{{ID: "w1:t1", WorkspaceID: "w1", Label: "PRJ-123", AgentStatus: herdr.AgentStatusIdle, PaneCount: 1}}

		err := h.start(h.snap, okGate, Options{Apply: true, FixPass: true})
		var oe *OutcomeError
		if !errors.As(err, &oe) || oe.ExitStatus() != ExitRefused || !strings.Contains(err.Error(), `tab "PRJ-123" already exists`) {
			t.Fatalf("err = %v", err)
		}
	})
}
