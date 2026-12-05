package loop

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/chorong-sh/chorong/prsync/internal/dispatch"
	"github.com/chorong-sh/chorong/prsync/internal/herdr"
	"github.com/chorong-sh/chorong/prsync/internal/scan"
)

func dedupeFixturePR(headSHA string, comments ...scan.Comment) scan.PR {
	pane := "w1:p1"
	id := "PROJ-123"
	return scan.PR{
		Repo:             "acme/widgets",
		Number:           123,
		Title:            "[PROJ-123] Fix widget",
		URL:              "https://github.com/acme/widgets/pull/123",
		State:            "open",
		Identifier:       &id,
		Base:             "main",
		Head:             "fix-widget",
		HeadSHA:          headSHA,
		MergeStateStatus: "CLEAN",
		Mergeable:        "MERGEABLE",
		CIState:          "green",
		Unaddressed:      len(comments) > 0,
		BlockingComments: comments,
		Tab: &scan.Tab{
			TabID:       "w1:t1",
			PaneID:      &pane,
			WorkspaceID: "w1",
			Label:       "PROJ-123",
			AgentStatus: "idle",
		},
	}
}

func TestRoundDeduperAcrossRounds(t *testing.T) {
	t.Parallel()

	d := NewRoundDeduper()
	c1 := scan.Comment{ThreadID: "PRRT_1", CommentID: "PRRC_1"}
	c2 := scan.Comment{ThreadID: "PRRT_2", CommentID: "PRRC_2"}
	pr := dedupeFixturePR("sha1", c1, c2)

	// Before recording, not deduped.
	if dup, _ := d.Deduped(pr, dispatch.KindComment); dup {
		t.Fatal("fresh deduper must not dedupe")
	}

	// Record threads dispatch.
	d.Record(pr, dispatch.KindComment)

	// Identical state (even with comments in reversed order) is deduped.
	if dup, _ := d.Deduped(dedupeFixturePR("sha1", c2, c1), dispatch.KindComment); !dup {
		t.Fatal("identical thread state in different order must be deduped")
	}

	// Subset of already-sent threads at same head is deduped.
	if dup, _ := d.Deduped(dedupeFixturePR("sha1", c1), dispatch.KindComment); !dup {
		t.Fatal("subset of sent threads at same head must be deduped")
	}

	// New comment on existing thread re-sends.
	c1New := scan.Comment{ThreadID: "PRRT_1", CommentID: "PRRC_1_new"}
	if dup, _ := d.Deduped(dedupeFixturePR("sha1", c1New, c2), dispatch.KindComment); dup {
		t.Fatal("new comment id must not be deduped")
	}

	// New thread re-sends.
	c3 := scan.Comment{ThreadID: "PRRT_3", CommentID: "PRRC_3"}
	if dup, _ := d.Deduped(dedupeFixturePR("sha1", c1, c2, c3), dispatch.KindComment); dup {
		t.Fatal("new thread must not be deduped")
	}

	// New head SHA re-sends.
	if dup, _ := d.Deduped(dedupeFixturePR("sha2", c1, c2), dispatch.KindComment); dup {
		t.Fatal("new head SHA must not be deduped")
	}

	// Different job kinds on the same PR are independent.
	if dup, _ := d.Deduped(pr, dispatch.KindMerge); dup {
		t.Fatal("threads record must not dedupe merge")
	}
	if dup, _ := d.Deduped(pr, dispatch.KindCIFix); dup {
		t.Fatal("threads record must not dedupe ci-fix")
	}

	// Merge and ci-fix dedupe on same head SHA and re-send on new head SHA.
	d.Record(pr, dispatch.KindMerge)
	d.Record(pr, dispatch.KindCIFix)
	if dup, _ := d.Deduped(dedupeFixturePR("sha1"), dispatch.KindMerge); !dup {
		t.Fatal("identical merge head SHA must be deduped")
	}
	if dup, _ := d.Deduped(dedupeFixturePR("sha2"), dispatch.KindMerge); dup {
		t.Fatal("new merge head SHA must not be deduped")
	}
	if dup, _ := d.Deduped(dedupeFixturePR("sha1"), dispatch.KindCIFix); !dup {
		t.Fatal("identical ci-fix head SHA must be deduped")
	}
	if dup, _ := d.Deduped(dedupeFixturePR("sha2"), dispatch.KindCIFix); dup {
		t.Fatal("new ci-fix head SHA must not be deduped")
	}

	// Prune removes closed PRs.
	d.Prune(map[string]struct{}{"acme/widgets#999": {}})
	if dup, _ := d.Deduped(pr, dispatch.KindComment); dup {
		t.Fatal("pruned PR must not remain deduped")
	}
	if dup, _ := d.Deduped(pr, dispatch.KindCIFix); dup {
		t.Fatal("pruned PR ci-fix must not remain deduped")
	}

	// main_review is deduped per (PR, item ID) in state_file with dedupe_ttl,
	// never by head SHA in RoundDeduper.
	d.Record(pr, dispatch.KindMainReview)
	if dup, _ := d.Deduped(pr, dispatch.KindMainReview); dup {
		t.Fatal("RoundDeduper must not dedupe main_review by head SHA")
	}
}

func TestDispatchWithRoundDeduperAcrossRounds(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)

	t.Run("threads: no identical resend, new comment or new head resends", func(t *testing.T) {
		t.Parallel()
		cfg := testCfg(t, "dedupe-threads.config")
		cfg.DedupeTTL = 0 // Force state_file TTL expiry to verify loop dedupe sits on top.
		cfg.GatePoll = time.Millisecond
		cfg.GateLease = "off"
		cfg.GatePendingQuestion = "off"
		cfg.GateBuildTools = nil
		cfg.WakeBeforePrompt = "off"

		store := dispatch.FileStore{Path: filepath.Join(t.TempDir(), "state.json")}
		h := &stubDispatchHerdr{}
		deduper := NewRoundDeduper()

		runRound := func(pr scan.PR) dispatch.Item {
			t.Helper()
			doc, err := dispatch.Run(context.Background(), h, store, cfg, dispatch.Request{
				Doc:         scan.Document{PRs: []scan.PR{pr}},
				RoundDedupe: deduper,
				Clock:       &fakeClock{now: now},
				Sleeper:     noopSleeper{},
			}, now)
			if err != nil {
				t.Fatalf("dispatch.Run() error = %v", err)
			}
			if len(doc.Results) != 1 {
				t.Fatalf("results = %+v, want 1", doc.Results)
			}
			return doc.Results[0]
		}

		pr1 := dedupeFixturePR("sha1", scan.Comment{ThreadID: "PRRT_1", CommentID: "PRRC_1", Author: "rev", Body: "fix"})
		if got := runRound(pr1); got.Action != dispatch.ActionDispatched {
			t.Fatalf("round 1 = %+v, want dispatched", got)
		}
		if got := runRound(pr1); got.Action != dispatch.ActionSkippedDeduped {
			t.Fatalf("round 2 identical = %+v, want skipped_deduped", got)
		}
		prNewComment := dedupeFixturePR("sha1", scan.Comment{ThreadID: "PRRT_1", CommentID: "PRRC_2", Author: "rev", Body: "also fix"})
		if got := runRound(prNewComment); got.Action != dispatch.ActionDispatched {
			t.Fatalf("round 3 new comment = %+v, want dispatched", got)
		}
		prNewHead := dedupeFixturePR("sha2", scan.Comment{ThreadID: "PRRT_1", CommentID: "PRRC_2", Author: "rev", Body: "also fix"})
		if got := runRound(prNewHead); got.Action != dispatch.ActionDispatched {
			t.Fatalf("round 4 new head = %+v, want dispatched", got)
		}
		if h.prompts != 3 {
			t.Fatalf("prompt count = %d, want 3", h.prompts)
		}
	})

	t.Run("merge and ci-fix: no identical resend even while incomplete, new head resends", func(t *testing.T) {
		t.Parallel()
		cfg := testCfg(t, "dedupe-jobs.config")
		cfg.GatePoll = time.Millisecond
		cfg.GateLease = "off"
		cfg.GatePendingQuestion = "off"
		cfg.GateBuildTools = nil
		cfg.WakeBeforePrompt = "off"

		store := dispatch.FileStore{Path: filepath.Join(t.TempDir(), "state.json")}
		h := &stubDispatchHerdr{}
		deduper := NewRoundDeduper()

		runJob := func(pr scan.PR, merge, ciFix bool) dispatch.Item {
			t.Helper()
			doc, err := dispatch.Run(context.Background(), h, store, cfg, dispatch.Request{
				Doc:         scan.Document{PRs: []scan.PR{pr}},
				Merge:       merge,
				CIFix:       ciFix,
				RoundDedupe: deduper,
				Clock:       &fakeClock{now: now},
				Sleeper:     noopSleeper{},
			}, now)
			if err != nil {
				t.Fatalf("dispatch.Run() error = %v", err)
			}
			return doc.Results[0]
		}

		// Merge while still BEHIND: round 1 sends, round 2 dedupes, round 3 new head sends.
		behind1 := dedupeFixturePR("sha1")
		behind1.MergeStateStatus = "BEHIND"
		if got := runJob(behind1, true, false); got.Action != dispatch.ActionDispatched {
			t.Fatalf("merge round 1 = %+v, want dispatched", got)
		}
		if got := runJob(behind1, true, false); got.Action != dispatch.ActionSkippedDeduped {
			t.Fatalf("merge round 2 same head = %+v, want skipped_deduped", got)
		}
		behind2 := dedupeFixturePR("sha2")
		behind2.MergeStateStatus = "BEHIND"
		if got := runJob(behind2, true, false); got.Action != dispatch.ActionDispatched {
			t.Fatalf("merge round 3 new head = %+v, want dispatched", got)
		}

		// CI-fix while still failing on sha1 (independent of merge): round 1 sends, round 2 dedupes, round 3 new head sends.
		fail1 := dedupeFixturePR("sha1")
		fail1.CIState = "failing"
		if got := runJob(fail1, false, true); got.Action != dispatch.ActionDispatched {
			t.Fatalf("ci-fix round 1 = %+v, want dispatched", got)
		}
		if got := runJob(fail1, false, true); got.Action != dispatch.ActionSkippedDeduped {
			t.Fatalf("ci-fix round 2 same head = %+v, want skipped_deduped", got)
		}
		fail2 := dedupeFixturePR("sha2")
		fail2.CIState = "failing"
		if got := runJob(fail2, false, true); got.Action != dispatch.ActionDispatched {
			t.Fatalf("ci-fix round 3 new head = %+v, want dispatched", got)
		}
		if h.prompts != 4 {
			t.Fatalf("prompt count = %d, want 4", h.prompts)
		}
	})
}

type noopSleeper struct{}

func (noopSleeper) Sleep(_ context.Context, _ time.Duration) error { return nil }

type stubDispatchHerdr struct {
	prompts int
}

func (*stubDispatchHerdr) RequireMin(_ context.Context, _ string) error { return nil }

func (*stubDispatchHerdr) AgentList(_ context.Context) ([]herdr.Agent, error) {
	return []herdr.Agent{{PaneID: "w1:p1", TabID: "w1:t1", AgentStatus: "idle"}}, nil
}

func (s *stubDispatchHerdr) Prompt(_ context.Context, _, _ string, _ []string, _ time.Duration) herdr.PromptOutcome {
	s.prompts++
	return herdr.PromptOutcome{Status: herdr.PromptMatched}
}

func (*stubDispatchHerdr) Wait(_ context.Context, _ string, _ []string, _ time.Duration) herdr.PromptOutcome {
	return herdr.PromptOutcome{Status: herdr.PromptMatched}
}
