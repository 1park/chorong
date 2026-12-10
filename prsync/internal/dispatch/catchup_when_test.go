package dispatch

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chorong-sh/chorong/prsync/internal/config"
	"github.com/chorong-sh/chorong/prsync/internal/herdr"
	"github.com/chorong-sh/chorong/prsync/internal/ledger"
	"github.com/chorong-sh/chorong/prsync/internal/scan"
)

func catchupFixturePR(mergeState, reviewDecision string, unaddressed bool) scan.PR {
	pr := fixtureEligiblePR()
	pr.HeadSHA = "abc123def456"
	pr.MergeStateStatus = mergeState
	pr.ReviewDecision = reviewDecision
	if mergeState == "DIRTY" {
		pr.Mergeable = "CONFLICTING"
	} else {
		pr.Mergeable = "MERGEABLE"
	}
	pr.Unaddressed = unaddressed
	if !unaddressed {
		pr.BlockingComments = nil
	}
	return pr
}

type testRoundDeduper struct {
	seen map[string]string
}

func newTestRoundDeduper() *testRoundDeduper {
	return &testRoundDeduper{seen: make(map[string]string)}
}

func (d *testRoundDeduper) Deduped(pr scan.PR, kind string) (bool, string) {
	key := prKey(pr.Repo, pr.Number) + "|" + kind
	if sha, ok := d.seen[key]; ok && sha == pr.HeadSHA && pr.HeadSHA != "" {
		return true, "already dispatched in previous round"
	}
	return false, ""
}

func (d *testRoundDeduper) Record(pr scan.PR, kind string) {
	if pr.HeadSHA == "" {
		return
	}
	d.seen[prKey(pr.Repo, pr.Number)+"|"+kind] = pr.HeadSHA
}

func TestDispatchCatchupWhenMatrix(t *testing.T) {
	t.Parallel()

	type wantResult struct {
		action string
		kind   string
	}
	tests := []struct {
		name           string
		when           string
		catchupMethod  string
		pr             scan.PR
		want           []wantResult
		wantConflict   bool
		wantRebaseWord bool
	}{
		// never: today's behavior
		{
			name:          "never/BEHIND approved no threads",
			when:          config.DispatchCatchupWhenNever,
			catchupMethod: "merge",
			pr:            catchupFixturePR("BEHIND", "APPROVED", false),
			want:          []wantResult{{action: ActionWouldDispatch, kind: ""}}, // overridden below: skipped_addressed
		},
		{
			name:          "never/BEHIND unapproved with threads",
			when:          config.DispatchCatchupWhenNever,
			catchupMethod: "merge",
			pr:            catchupFixturePR("BEHIND", "REVIEW_REQUIRED", true),
			want:          []wantResult{{action: ActionWouldDispatch, kind: KindComment}},
		},
		{
			name:          "never/DIRTY approved no threads",
			when:          config.DispatchCatchupWhenNever,
			catchupMethod: "merge",
			pr:            catchupFixturePR("DIRTY", "APPROVED", false),
			want:          []wantResult{{action: ActionSkippedAddressed, kind: KindComment}},
		},
		{
			name:          "never/CLEAN approved no threads",
			when:          config.DispatchCatchupWhenNever,
			catchupMethod: "merge",
			pr:            catchupFixturePR("CLEAN", "APPROVED", false),
			want:          []wantResult{{action: ActionSkippedAddressed, kind: KindComment}},
		},

		// approved
		{
			name:          "approved/BEHIND approved no threads (merge)",
			when:          config.DispatchCatchupWhenApproved,
			catchupMethod: "merge",
			pr:            catchupFixturePR("BEHIND", "APPROVED", false),
			want:          []wantResult{{action: ActionWouldDispatch, kind: KindMerge}},
		},
		{
			name:           "approved/BEHIND approved no threads (rebase)",
			when:           config.DispatchCatchupWhenApproved,
			catchupMethod:  "rebase",
			pr:             catchupFixturePR("BEHIND", "APPROVED", false),
			want:           []wantResult{{action: ActionWouldDispatch, kind: KindRebase}},
			wantRebaseWord: true,
		},
		{
			name:          "approved/BEHIND unapproved with threads",
			when:          config.DispatchCatchupWhenApproved,
			catchupMethod: "merge",
			pr:            catchupFixturePR("BEHIND", "REVIEW_REQUIRED", true),
			want:          []wantResult{{action: ActionWouldDispatch, kind: KindComment}},
		},
		{
			name:          "approved/DIRTY approved no threads (merge)",
			when:          config.DispatchCatchupWhenApproved,
			catchupMethod: "merge",
			pr:            catchupFixturePR("DIRTY", "APPROVED", false),
			want:          []wantResult{{action: ActionWouldDispatch, kind: KindMerge}},
			wantConflict:  true,
		},
		{
			name:           "approved/DIRTY approved no threads (rebase)",
			when:           config.DispatchCatchupWhenApproved,
			catchupMethod:  "rebase",
			pr:             catchupFixturePR("DIRTY", "APPROVED", false),
			want:           []wantResult{{action: ActionWouldDispatch, kind: KindRebase}},
			wantConflict:   true,
			wantRebaseWord: true,
		},
		{
			name:          "approved/CLEAN approved no threads",
			when:          config.DispatchCatchupWhenApproved,
			catchupMethod: "merge",
			pr:            catchupFixturePR("CLEAN", "APPROVED", false),
			want:          []wantResult{{action: ActionSkippedAddressed, kind: KindComment}},
		},
		{
			name:          "approved/BEHIND approved with threads dispatches both",
			when:          config.DispatchCatchupWhenApproved,
			catchupMethod: "merge",
			pr:            catchupFixturePR("BEHIND", "APPROVED", true),
			want: []wantResult{
				{action: ActionWouldDispatch, kind: KindComment},
				{action: ActionWouldDispatch, kind: KindMerge},
			},
		},

		// approved_or_threads
		{
			name:          "approved_or_threads/BEHIND approved no threads",
			when:          config.DispatchCatchupWhenApprovedOrThreads,
			catchupMethod: "merge",
			pr:            catchupFixturePR("BEHIND", "APPROVED", false),
			want:          []wantResult{{action: ActionWouldDispatch, kind: KindMerge}},
		},
		{
			name:          "approved_or_threads/BEHIND unapproved with threads dispatches both",
			when:          config.DispatchCatchupWhenApprovedOrThreads,
			catchupMethod: "merge",
			pr:            catchupFixturePR("BEHIND", "REVIEW_REQUIRED", true),
			want: []wantResult{
				{action: ActionWouldDispatch, kind: KindComment},
				{action: ActionWouldDispatch, kind: KindMerge},
			},
		},
		{
			name:           "approved_or_threads/BEHIND unapproved with threads (rebase)",
			when:           config.DispatchCatchupWhenApprovedOrThreads,
			catchupMethod:  "rebase",
			pr:             catchupFixturePR("BEHIND", "REVIEW_REQUIRED", true),
			want:           []wantResult{{action: ActionWouldDispatch, kind: KindComment}, {action: ActionWouldDispatch, kind: KindRebase}},
			wantRebaseWord: true,
		},
		{
			name:          "approved_or_threads/DIRTY approved no threads",
			when:          config.DispatchCatchupWhenApprovedOrThreads,
			catchupMethod: "merge",
			pr:            catchupFixturePR("DIRTY", "APPROVED", false),
			want:          []wantResult{{action: ActionWouldDispatch, kind: KindMerge}},
			wantConflict:  true,
		},
		{
			name:          "approved_or_threads/CLEAN approved no threads",
			when:          config.DispatchCatchupWhenApprovedOrThreads,
			catchupMethod: "merge",
			pr:            catchupFixturePR("CLEAN", "APPROVED", false),
			want:          []wantResult{{action: ActionSkippedAddressed, kind: KindComment}},
		},
		{
			name:          "approved_or_threads/CLEAN unapproved with threads sends only threads",
			when:          config.DispatchCatchupWhenApprovedOrThreads,
			catchupMethod: "merge",
			pr:            catchupFixturePR("CLEAN", "REVIEW_REQUIRED", true),
			want:          []wantResult{{action: ActionWouldDispatch, kind: KindComment}},
		},

		// conflicts
		{
			name:          "conflicts/BEHIND approved no threads",
			when:          config.DispatchCatchupWhenConflicts,
			catchupMethod: "merge",
			pr:            catchupFixturePR("BEHIND", "APPROVED", false),
			want:          []wantResult{{action: ActionSkippedAddressed, kind: KindComment}},
		},
		{
			name:          "conflicts/BEHIND approved with threads sends only threads",
			when:          config.DispatchCatchupWhenConflicts,
			catchupMethod: "merge",
			pr:            catchupFixturePR("BEHIND", "APPROVED", true),
			want:          []wantResult{{action: ActionWouldDispatch, kind: KindComment}},
		},
		{
			name:          "conflicts/BEHIND unapproved with threads sends only threads",
			when:          config.DispatchCatchupWhenConflicts,
			catchupMethod: "merge",
			pr:            catchupFixturePR("BEHIND", "REVIEW_REQUIRED", true),
			want:          []wantResult{{action: ActionWouldDispatch, kind: KindComment}},
		},
		{
			name:          "conflicts/DIRTY approved no threads (merge)",
			when:          config.DispatchCatchupWhenConflicts,
			catchupMethod: "merge",
			pr:            catchupFixturePR("DIRTY", "APPROVED", false),
			want:          []wantResult{{action: ActionWouldDispatch, kind: KindMerge}},
			wantConflict:  true,
		},
		{
			name:           "conflicts/DIRTY approved no threads (rebase)",
			when:           config.DispatchCatchupWhenConflicts,
			catchupMethod:  "rebase",
			pr:             catchupFixturePR("DIRTY", "APPROVED", false),
			want:           []wantResult{{action: ActionWouldDispatch, kind: KindRebase}},
			wantConflict:   true,
			wantRebaseWord: true,
		},
		{
			name:          "conflicts/CONFLICTING mergeable approved no threads (merge)",
			when:          config.DispatchCatchupWhenConflicts,
			catchupMethod: "merge",
			pr: func() scan.PR {
				p := catchupFixturePR("CLEAN", "APPROVED", false)
				p.Mergeable = "CONFLICTING"
				return p
			}(),
			want: []wantResult{{action: ActionWouldDispatch, kind: KindMerge}},
		},
		{
			name:          "conflicts/BEHIND with mergeable CONFLICTING approved no threads",
			when:          config.DispatchCatchupWhenConflicts,
			catchupMethod: "merge",
			pr: func() scan.PR {
				p := catchupFixturePR("BEHIND", "APPROVED", false)
				p.Mergeable = "CONFLICTING"
				return p
			}(),
			want: []wantResult{{action: ActionWouldDispatch, kind: KindMerge}},
		},
		{
			name:          "conflicts/DIRTY approved with threads dispatches both",
			when:          config.DispatchCatchupWhenConflicts,
			catchupMethod: "merge",
			pr:            catchupFixturePR("DIRTY", "APPROVED", true),
			want: []wantResult{
				{action: ActionWouldDispatch, kind: KindComment},
				{action: ActionWouldDispatch, kind: KindMerge},
			},
			wantConflict: true,
		},
		{
			name:          "conflicts/CONFLICTING mergeable approved with threads dispatches both",
			when:          config.DispatchCatchupWhenConflicts,
			catchupMethod: "merge",
			pr: func() scan.PR {
				p := catchupFixturePR("BEHIND", "APPROVED", true)
				p.Mergeable = "CONFLICTING"
				return p
			}(),
			want: []wantResult{
				{action: ActionWouldDispatch, kind: KindComment},
				{action: ActionWouldDispatch, kind: KindMerge},
			},
		},
		{
			name:          "conflicts/DIRTY unapproved with threads sends only threads",
			when:          config.DispatchCatchupWhenConflicts,
			catchupMethod: "merge",
			pr:            catchupFixturePR("DIRTY", "REVIEW_REQUIRED", true),
			want:          []wantResult{{action: ActionWouldDispatch, kind: KindComment}},
		},
		{
			name:          "conflicts/CLEAN approved no threads",
			when:          config.DispatchCatchupWhenConflicts,
			catchupMethod: "merge",
			pr:            catchupFixturePR("CLEAN", "APPROVED", false),
			want:          []wantResult{{action: ActionSkippedAddressed, kind: KindComment}},
		},
	}
	// Fix expectation for never/BEHIND approved no threads.
	tests[0].want = []wantResult{{action: ActionSkippedAddressed, kind: KindComment}}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cfg := config.Defaults()
			cfg.DispatchCatchupWhen = tt.when
			cfg.DispatchCatchup = tt.catchupMethod
			store := FileStore{Path: filepath.Join(t.TempDir(), "state.json")}
			h := &scriptHerdr{lists: [][]herdr.Agent{{idleAgent("w2:pC", "w2:tC")}}}
			got, err := Run(context.Background(), h, store, cfg, Request{
				Doc: scan.Document{PRs: []scan.PR{tt.pr}},
			}, fixtureNow)
			if err != nil {
				t.Fatalf("Run() error = %v", err)
			}
			if len(got.Results) != len(tt.want) {
				t.Fatalf("results len = %d, want %d: %+v", len(got.Results), len(tt.want), got.Results)
			}
			for i, w := range tt.want {
				r := got.Results[i]
				if r.Action != w.action || r.Kind != w.kind {
					t.Fatalf("result[%d] = (action=%q, kind=%q), want (action=%q, kind=%q)", i, r.Action, r.Kind, w.action, w.kind)
				}
			}
			if tt.wantConflict {
				last := got.Results[len(got.Results)-1]
				if !strings.Contains(strings.ToLower(last.RenderedPrompt), "resolve any conflicts") {
					t.Fatalf("DIRTY prompt missing conflict resolution instruction:\n%s", last.RenderedPrompt)
				}
			}
			if tt.wantRebaseWord {
				last := got.Results[len(got.Results)-1]
				if !strings.Contains(last.RenderedPrompt, "--force-with-lease") {
					t.Fatalf("rebase catchup prompt missing --force-with-lease:\n%s", last.RenderedPrompt)
				}
			}
		})
	}
}

func TestDispatchCatchupWhenLiveDedupeAndLedger(t *testing.T) {
	t.Parallel()

	t.Run("approved BEHIND records merge state, ledger, and round dedupe", func(t *testing.T) {
		t.Parallel()
		cfg, store := liveCfg(t)
		cfg.DispatchCatchup = "merge"
		cfg.DispatchCatchupWhen = config.DispatchCatchupWhenApproved

		lgr := &ledger.Store{Path: filepath.Join(t.TempDir(), "ledger.jsonl")}
		deduper := newTestRoundDeduper()
		h := &scriptHerdr{lists: [][]herdr.Agent{{idleAgent("w2:pC", "w2:tC")}}}

		pr := catchupFixturePR("BEHIND", "APPROVED", false)
		run := func(p scan.PR) Document {
			t.Helper()
			doc, err := Run(context.Background(), h, store, cfg, Request{
				Doc:         scan.Document{PRs: []scan.PR{p}},
				Ledger:      lgr,
				RoundDedupe: deduper,
			}, fixtureNow)
			if err != nil {
				t.Fatalf("Run() error = %v", err)
			}
			return doc
		}

		// Round 1: dispatches KindMerge.
		doc1 := run(pr)
		if len(doc1.Results) != 1 || doc1.Results[0].Action != ActionDispatched || doc1.Results[0].Kind != KindMerge {
			t.Fatalf("round 1 = %+v, want dispatched merge", doc1.Results)
		}
		st, err := LoadFile(store.Path)
		if err != nil {
			t.Fatal(err)
		}
		if st["acme/widgets#123"].DispatchedMergeSHA != "abc123def456" {
			t.Fatalf("DispatchedMergeSHA = %q, want abc123def456", st["acme/widgets#123"].DispatchedMergeSHA)
		}
		entries, err := lgr.Load()
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 1 || entries[0].Kind != KindMerge || entries[0].HeadSHA != "abc123def456" || entries[0].Outcome != ledger.OutcomeDispatched {
			t.Fatalf("ledger entries = %+v, want 1 dispatched merge", entries)
		}

		// Round 2: same head while still BEHIND dedupes via RoundDedupe.
		doc2 := run(pr)
		if len(doc2.Results) != 1 || doc2.Results[0].Action != ActionSkippedDeduped || doc2.Results[0].Kind != KindMerge {
			t.Fatalf("round 2 = %+v, want skipped_deduped merge", doc2.Results)
		}
		if h.promptN != 1 {
			t.Fatalf("prompt count = %d, want 1", h.promptN)
		}

		// Round 3: new head while still BEHIND dispatches again.
		pr.HeadSHA = "fff000111222"
		doc3 := run(pr)
		if len(doc3.Results) != 1 || doc3.Results[0].Action != ActionDispatched || doc3.Results[0].Kind != KindMerge {
			t.Fatalf("round 3 = %+v, want dispatched merge", doc3.Results)
		}
		if h.promptN != 2 {
			t.Fatalf("prompt count = %d, want 2", h.promptN)
		}
	})

	t.Run("approved_or_threads BEHIND unapproved with threads skips catchup when threads already deduped", func(t *testing.T) {
		t.Parallel()
		cfg, store := liveCfg(t)
		cfg.DispatchCatchup = "merge"
		cfg.DispatchCatchupWhen = config.DispatchCatchupWhenApprovedOrThreads

		lgr := &ledger.Store{Path: filepath.Join(t.TempDir(), "ledger.jsonl")}
		deduper := newTestRoundDeduper()
		h := &scriptHerdr{lists: [][]herdr.Agent{{idleAgent("w2:pC", "w2:tC")}}}

		pr := catchupFixturePR("BEHIND", "REVIEW_REQUIRED", true)
		run := func(p scan.PR) Document {
			t.Helper()
			doc, err := Run(context.Background(), h, store, cfg, Request{
				Doc:         scan.Document{PRs: []scan.PR{p}},
				Ledger:      lgr,
				RoundDedupe: deduper,
			}, fixtureNow)
			if err != nil {
				t.Fatalf("Run() error = %v", err)
			}
			return doc
		}

		// Round 1: dispatches threads and catch-up.
		doc1 := run(pr)
		if len(doc1.Results) != 2 {
			t.Fatalf("round 1 len = %d, want 2: %+v", len(doc1.Results), doc1.Results)
		}
		if doc1.Results[0].Action != ActionDispatched || doc1.Results[0].Kind != KindComment {
			t.Fatalf("round 1[0] = %+v, want dispatched comment", doc1.Results[0])
		}
		if doc1.Results[1].Action != ActionDispatched || doc1.Results[1].Kind != KindMerge {
			t.Fatalf("round 1[1] = %+v, want dispatched merge", doc1.Results[1])
		}

		entries, err := lgr.Load()
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 2 || entries[0].Kind != KindComment || entries[1].Kind != KindMerge {
			t.Fatalf("ledger entries = %+v, want comment then merge", entries)
		}

		// Round 2: threads are dispatched_unresolved -> no catch-up in same run.
		doc2 := run(pr)
		if len(doc2.Results) != 1 || doc2.Results[0].Action != ActionDispatchedUnresolved || doc2.Results[0].Kind != KindComment {
			t.Fatalf("round 2 = %+v, want single dispatched_unresolved comment", doc2.Results)
		}
		if h.promptN != 2 {
			t.Fatalf("prompt count = %d, want 2", h.promptN)
		}
	})

	t.Run("never sends no catch-up even when approved BEHIND/DIRTY", func(t *testing.T) {
		t.Parallel()
		cfg, store := liveCfg(t)
		cfg.DispatchCatchup = "merge"
		cfg.DispatchCatchupWhen = config.DispatchCatchupWhenNever

		lgr := &ledger.Store{Path: filepath.Join(t.TempDir(), "ledger.jsonl")}
		h := &scriptHerdr{lists: [][]herdr.Agent{{idleAgent("w2:pC", "w2:tC")}}}

		doc, err := Run(context.Background(), h, store, cfg, Request{
			Doc: scan.Document{PRs: []scan.PR{
				catchupFixturePR("BEHIND", "APPROVED", false),
				func() scan.PR {
					p := catchupFixturePR("DIRTY", "APPROVED", false)
					p.Number = 124
					return p
				}(),
			}},
			Ledger: lgr,
		}, fixtureNow)
		if err != nil {
			t.Fatalf("Run() error = %v", err)
		}
		if h.promptN != 0 {
			t.Fatalf("prompt count = %d, want 0", h.promptN)
		}
		for i, r := range doc.Results {
			if r.Action != ActionSkippedAddressed {
				t.Fatalf("result[%d] = %+v, want skipped_addressed", i, r)
			}
		}
	})

	t.Run("UNKNOWN merge state sends no catch-up even when approved", func(t *testing.T) {
		t.Parallel()
		for _, when := range []string{config.DispatchCatchupWhenApproved, config.DispatchCatchupWhenApprovedOrThreads, config.DispatchCatchupWhenConflicts} {
			cfg, store := liveCfg(t)
			cfg.DispatchCatchup = "merge"
			cfg.DispatchCatchupWhen = when

			lgr := &ledger.Store{Path: filepath.Join(t.TempDir(), "ledger.jsonl")}
			h := &scriptHerdr{lists: [][]herdr.Agent{{idleAgent("w2:pC", "w2:tC")}}}

			pr := catchupFixturePR("UNKNOWN", "APPROVED", false)
			pr.Mergeable = "UNKNOWN"
			doc, err := Run(context.Background(), h, store, cfg, Request{
				Doc:    scan.Document{PRs: []scan.PR{pr}},
				Ledger: lgr,
			}, fixtureNow)
			if err != nil {
				t.Fatalf("when=%s Run() error = %v", when, err)
			}
			if h.promptN != 0 {
				t.Fatalf("when=%s prompt count = %d, want 0", when, h.promptN)
			}
			if len(doc.Results) != 1 || doc.Results[0].Action != ActionSkippedAddressed {
				t.Fatalf("when=%s results = %+v, want skipped_addressed", when, doc.Results)
			}
		}
	})
	t.Run("conflicts live skips BEHIND on both paths and dispatches DIRTY and CONFLICTING", func(t *testing.T) {
		t.Parallel()
		cfg, store := liveCfg(t)
		cfg.DispatchCatchup = "merge"
		cfg.DispatchCatchupWhen = config.DispatchCatchupWhenConflicts

		lgr := &ledger.Store{Path: filepath.Join(t.TempDir(), "ledger.jsonl")}
		h := &scriptHerdr{lists: [][]herdr.Agent{{idleAgent("w2:pC", "w2:tC")}}}

		behindNoThreads := catchupFixturePR("BEHIND", "APPROVED", false)
		behindNoThreads.Number = 121

		behindWithThreads := catchupFixturePR("BEHIND", "APPROVED", true)
		behindWithThreads.Number = 122

		dirtyPR := catchupFixturePR("DIRTY", "APPROVED", false)
		dirtyPR.Number = 123

		conflictingPR := catchupFixturePR("CLEAN", "APPROVED", false)
		conflictingPR.Number = 124
		conflictingPR.Mergeable = "CONFLICTING"

		doc, err := Run(context.Background(), h, store, cfg, Request{
			Doc:    scan.Document{PRs: []scan.PR{behindNoThreads, behindWithThreads, dirtyPR, conflictingPR}},
			Ledger: lgr,
		}, fixtureNow)
		if err != nil {
			t.Fatalf("Run() error = %v", err)
		}
		if len(doc.Results) != 4 {
			t.Fatalf("results len = %d, want 4: %+v", len(doc.Results), doc.Results)
		}
		if doc.Results[0].Number != 121 || doc.Results[0].Action != ActionSkippedAddressed || doc.Results[0].Kind != KindComment {
			t.Fatalf("result[0] = %+v, want PR 121 skipped_addressed comment", doc.Results[0])
		}
		if doc.Results[1].Number != 122 || doc.Results[1].Action != ActionDispatched || doc.Results[1].Kind != KindComment {
			t.Fatalf("result[1] = %+v, want PR 122 dispatched comment (no follow-up catch-up)", doc.Results[1])
		}
		if doc.Results[2].Number != 123 || doc.Results[2].Action != ActionDispatched || doc.Results[2].Kind != KindMerge {
			t.Fatalf("result[2] = %+v, want PR 123 dispatched merge", doc.Results[2])
		}
		if doc.Results[3].Number != 124 || doc.Results[3].Action != ActionDispatched || doc.Results[3].Kind != KindMerge {
			t.Fatalf("result[3] = %+v, want PR 124 dispatched merge", doc.Results[3])
		}
		if h.promptN != 3 {
			t.Fatalf("prompt count = %d, want 3", h.promptN)
		}
	})
}

func TestDispatchCatchupWhenParallelFollowUp(t *testing.T) {
	t.Parallel()

	checkout := gitRepo(t)
	cfg, store := parallelCfg(t, 2, checkout)
	cfg.DispatchCatchup = "merge"
	cfg.DispatchCatchupWhen = config.DispatchCatchupWhenApprovedOrThreads

	lease := &fakeLease{guarded: true, status: LeaseStatus{State: "free"}}
	h := newConcurrentHerdr()
	h.postStatuses["w2:p1"] = "idle"
	h.postStatuses["w2:p2"] = "idle"

	pr1 := numberedEligiblePR(1)
	pr1.MergeStateStatus = "BEHIND"
	pr1.ReviewDecision = "REVIEW_REQUIRED"

	pr2 := numberedEligiblePR(2)
	pr2.Unaddressed = false
	pr2.BlockingComments = nil
	pr2.MergeStateStatus = "DIRTY"
	pr2.Mergeable = "CONFLICTING"
	pr2.ReviewDecision = "APPROVED"

	lgr := &ledger.Store{}
	ctx := WithProbes(context.Background(), Probes{Lease: lease})
	doc, err := Run(ctx, h, store, cfg, Request{
		Doc:    scan.Document{PRs: []scan.PR{pr1, pr2}},
		Ledger: lgr,
	}, fixtureNow)
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if len(doc.Results) != 3 {
		t.Fatalf("results len = %d, want 3: %+v", len(doc.Results), doc.Results)
	}
	if doc.Results[0].Number != 1 || doc.Results[0].Kind != KindComment || doc.Results[0].Action != ActionDispatched {
		t.Fatalf("result[0] = %+v, want PR 1 dispatched comment", doc.Results[0])
	}
	if doc.Results[1].Number != 2 || doc.Results[1].Kind != KindMerge || doc.Results[1].Action != ActionDispatched {
		t.Fatalf("result[1] = %+v, want PR 2 dispatched merge", doc.Results[1])
	}
	if doc.Results[2].Number != 1 || doc.Results[2].Kind != KindMerge || doc.Results[2].Action != ActionDispatched {
		t.Fatalf("result[2] = %+v, want PR 1 follow-up dispatched merge", doc.Results[2])
	}
	if h.promptCalls["w2:p1"] != 2 || h.promptCalls["w2:p2"] != 1 {
		t.Fatalf("prompt calls = %v, want p1=2 p2=1", h.promptCalls)
	}
	entries, err := lgr.Load()
	if err != nil || len(entries) != 3 {
		t.Fatalf("ledger entries = %+v (err=%v), want 3", entries, err)
	}
}

func TestDispatchCatchupRetryLiveRounds(t *testing.T) {
	t.Parallel()

	t.Run("window set skips inside window, retries after window even with RoundDedupe, and sends on new head", func(t *testing.T) {
		t.Parallel()
		cfg, store := liveCfg(t)
		cfg.DispatchCatchup = "merge"
		cfg.DispatchCatchupWhen = config.DispatchCatchupWhenConflicts
		cfg.DispatchCatchupRetry = 30 * time.Minute

		deduper := newTestRoundDeduper()
		h := &scriptHerdr{lists: [][]herdr.Agent{{idleAgent("w2:pC", "w2:tC")}}}
		pr := catchupFixturePR("DIRTY", "APPROVED", false)

		runAt := func(p scan.PR, at time.Time) Item {
			t.Helper()
			doc, err := Run(context.Background(), h, store, cfg, Request{
				Doc:         scan.Document{PRs: []scan.PR{p}},
				RoundDedupe: deduper,
			}, at)
			if err != nil {
				t.Fatalf("Run(%s) error = %v", at.Format(time.RFC3339), err)
			}
			if len(doc.Results) != 1 {
				t.Fatalf("results len = %d, want 1: %+v", len(doc.Results), doc.Results)
			}
			return doc.Results[0]
		}

		// Round 1 at t0: dispatches merge.
		r1 := runAt(pr, fixtureNow)
		if r1.Action != ActionDispatched || r1.Kind != KindMerge {
			t.Fatalf("round 1 = %+v, want dispatched merge", r1)
		}

		// Round 2 at t0+10m: same head inside window -> skipped_deduped with SHA and timestamp.
		r2 := runAt(pr, fixtureNow.Add(10*time.Minute))
		if r2.Action != ActionSkippedDeduped || r2.Kind != KindMerge {
			t.Fatalf("round 2 = %+v, want skipped_deduped merge", r2)
		}
		if !strings.Contains(r2.Detail, pr.HeadSHA) || !strings.Contains(r2.Detail, fixtureNow.Format(time.RFC3339)) {
			t.Fatalf("round 2 detail = %q, want SHA %q and time %q", r2.Detail, pr.HeadSHA, fixtureNow.Format(time.RFC3339))
		}
		if h.promptN != 1 {
			t.Fatalf("prompt count after round 2 = %d, want 1", h.promptN)
		}

		// Round 3 at t0+35m: after retry window -> dispatched again even though RoundDedupe saw sha1.
		t3 := fixtureNow.Add(35 * time.Minute)
		r3 := runAt(pr, t3)
		if r3.Action != ActionDispatched || r3.Kind != KindMerge {
			t.Fatalf("round 3 = %+v, want dispatched merge", r3)
		}
		if h.promptN != 2 {
			t.Fatalf("prompt count after round 3 = %d, want 2", h.promptN)
		}

		// Round 4 at t0+40m: inside new retry window from t3 -> skipped_deduped referencing t3.
		r4 := runAt(pr, fixtureNow.Add(40*time.Minute))
		if r4.Action != ActionSkippedDeduped || r4.Kind != KindMerge {
			t.Fatalf("round 4 = %+v, want skipped_deduped merge", r4)
		}
		if !strings.Contains(r4.Detail, pr.HeadSHA) || !strings.Contains(r4.Detail, t3.Format(time.RFC3339)) {
			t.Fatalf("round 4 detail = %q, want SHA %q and time %q", r4.Detail, pr.HeadSHA, t3.Format(time.RFC3339))
		}

		// Round 5 at t0+45m: new head inside window -> dispatched immediately.
		pr.HeadSHA = "fff000111222"
		r5 := runAt(pr, fixtureNow.Add(45*time.Minute))
		if r5.Action != ActionDispatched || r5.Kind != KindMerge {
			t.Fatalf("round 5 = %+v, want dispatched merge", r5)
		}
		if h.promptN != 3 {
			t.Fatalf("prompt count after round 5 = %d, want 3", h.promptN)
		}
	})

	t.Run("window unset (0) dispatches conflicting PR every eligible round", func(t *testing.T) {
		t.Parallel()
		cfg, store := liveCfg(t)
		cfg.DispatchCatchup = "merge"
		cfg.DispatchCatchupWhen = config.DispatchCatchupWhenConflicts
		cfg.DispatchCatchupRetry = 0

		h := &scriptHerdr{lists: [][]herdr.Agent{{idleAgent("w2:pC", "w2:tC")}}}
		pr := catchupFixturePR("DIRTY", "APPROVED", false)

		for round := 1; round <= 2; round++ {
			doc, err := Run(context.Background(), h, store, cfg, Request{
				Doc: scan.Document{PRs: []scan.PR{pr}},
			}, fixtureNow.Add(time.Duration(round)*time.Minute))
			if err != nil {
				t.Fatalf("round %d Run() error = %v", round, err)
			}
			if len(doc.Results) != 1 || doc.Results[0].Action != ActionDispatched || doc.Results[0].Kind != KindMerge {
				t.Fatalf("round %d = %+v, want dispatched merge", round, doc.Results)
			}
		}
		if h.promptN != 2 {
			t.Fatalf("prompt count = %d, want 2", h.promptN)
		}
	})
}
