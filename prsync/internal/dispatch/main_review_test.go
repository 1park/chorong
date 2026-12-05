package dispatch

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chorong-sh/chorong/prsync/internal/config"
	"github.com/chorong-sh/chorong/prsync/internal/herdr"
	"github.com/chorong-sh/chorong/prsync/internal/scan"
)

func fixtureMainReviewPR(reviews ...scan.MainReview) scan.PR {
	pr := fixtureEligiblePR()
	pr.Unaddressed = false
	pr.BlockingComments = nil
	pr.MainReviews = reviews
	return pr
}

func TestDispatchMainReviewOnceAndDedupe(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	cfg := config.Defaults()
	cfg.DryRun = false
	cfg.StateFile = filepath.Join(dir, "state.json")
	cfg.DispatchMainReviews = config.DispatchMainReviewsOn
	cfg.DedupeTTL = 24 * time.Hour
	cfg.GatePoll = time.Millisecond

	store := FileStore{Path: cfg.StateFile}
	review1 := scan.MainReview{
		ID:        "PRR_1",
		Kind:      scan.MainReviewKindReview,
		State:     "COMMENTED",
		Author:    "alice",
		URL:       "https://github.com/acme/widgets/pull/123#pullrequestreview-1",
		Body:      "Please add error wrapping around the database call.",
		CreatedAt: fixtureNow.Add(-time.Hour),
	}
	pr := fixtureMainReviewPR(review1)

	h := &scriptHerdr{
		lists:   [][]herdr.Agent{{idleAgent("w2:pC", "w2:tC")}},
		prompts: []herdr.PromptOutcome{{Status: herdr.PromptMatched}},
	}
	clk := &fakeClock{now: fixtureNow}
	req := Request{
		Doc:     scan.Document{PRs: []scan.PR{pr}},
		Clock:   clk,
		Sleeper: &fakeSleeper{clock: clk},
	}

	// Round 1: dispatches once and saves body to {body_path}.
	got1, err := Run(context.Background(), h, store, cfg, req, fixtureNow)
	if err != nil {
		t.Fatalf("round 1 Run() error = %v", err)
	}
	if len(got1.Results) != 1 {
		t.Fatalf("round 1 results = %+v, want 1 item", got1.Results)
	}
	item := got1.Results[0]
	if item.Action != ActionDispatched || item.Kind != KindMainReview || item.ReviewID != "PRR_1" {
		t.Fatalf("round 1 item = %+v, want dispatched main_review PRR_1", item)
	}
	if h.promptN != 1 {
		t.Fatalf("sent prompts = %d, want 1", h.promptN)
	}
	prompt := item.RenderedPrompt
	if !strings.Contains(prompt, review1.URL) {
		t.Errorf("prompt missing review URL %q:\n%s", review1.URL, prompt)
	}
	if !strings.Contains(prompt, "alice") || !strings.Contains(prompt, "123") {
		t.Errorf("prompt missing author/number:\n%s", prompt)
	}
	if strings.Contains(prompt, "--add-reviewer") || strings.Contains(strings.ToLower(prompt), "re-request") {
		t.Errorf("prompt must not include reviewer re-request paragraph:\n%s", prompt)
	}
	bodyPath := mainReviewBodyPath(cfg, pr, review1)
	if !strings.Contains(prompt, bodyPath) {
		t.Errorf("prompt missing body_path %q:\n%s", bodyPath, prompt)
	}
	savedBody, err := os.ReadFile(bodyPath)
	if err != nil {
		t.Fatalf("read saved body %s: %v", bodyPath, err)
	}
	if string(savedBody) != review1.Body {
		t.Errorf("saved body = %q, want %q", string(savedBody), review1.Body)
	}

	// Round 2 (within TTL): deduped, no second prompt sent.
	h2 := &scriptHerdr{lists: [][]herdr.Agent{{idleAgent("w2:pC", "w2:tC")}}}
	got2, err := Run(context.Background(), h2, store, cfg, req, fixtureNow.Add(time.Hour))
	if err != nil {
		t.Fatalf("round 2 Run() error = %v", err)
	}
	if len(got2.Results) != 1 || got2.Results[0].Action != ActionSkippedDeduped || got2.Results[0].Kind != KindMainReview {
		t.Fatalf("round 2 results = %+v, want skipped_deduped main_review", got2.Results)
	}
	if h2.promptN != 0 {
		t.Fatalf("round 2 sent %d prompts, want 0", h2.promptN)
	}

	// Round 3: new item from the same reviewer has a new ID -> dispatches.
	review2 := scan.MainReview{
		ID:        "PRR_2",
		Kind:      scan.MainReviewKindReview,
		State:     "CHANGES_REQUESTED",
		Author:    "alice",
		URL:       "https://github.com/acme/widgets/pull/123#pullrequestreview-2",
		Body:      "Second round of feedback.",
		CreatedAt: fixtureNow.Add(2 * time.Hour),
	}
	prNew := fixtureMainReviewPR(review1, review2)
	h3 := &scriptHerdr{
		lists:   [][]herdr.Agent{{idleAgent("w2:pC", "w2:tC")}},
		prompts: []herdr.PromptOutcome{{Status: herdr.PromptMatched}},
	}
	clk3 := &fakeClock{now: fixtureNow.Add(2 * time.Hour)}
	req3 := Request{
		Doc:     scan.Document{PRs: []scan.PR{prNew}},
		Clock:   clk3,
		Sleeper: &fakeSleeper{clock: clk3},
	}
	got3, err := Run(context.Background(), h3, store, cfg, req3, fixtureNow.Add(2*time.Hour))
	if err != nil {
		t.Fatalf("round 3 Run() error = %v", err)
	}
	if len(got3.Results) != 2 {
		t.Fatalf("round 3 results = %+v, want 2 items (PRR_1 deduped, PRR_2 dispatched)", got3.Results)
	}
	if got3.Results[0].Action != ActionSkippedDeduped || got3.Results[0].ReviewID != "PRR_1" {
		t.Errorf("results[0] = %+v, want PRR_1 skipped_deduped", got3.Results[0])
	}
	if got3.Results[1].Action != ActionDispatched || got3.Results[1].ReviewID != "PRR_2" || got3.Results[1].Kind != KindMainReview {
		t.Errorf("results[1] = %+v, want PRR_2 dispatched main_review", got3.Results[1])
	}

	// Round 4 (after TTL expires): PRR_1 dispatches again.
	h4 := &scriptHerdr{
		lists:   [][]herdr.Agent{{idleAgent("w2:pC", "w2:tC")}},
		prompts: []herdr.PromptOutcome{{Status: herdr.PromptMatched}},
	}
	afterTTL := fixtureNow.Add(25 * time.Hour)
	clk4 := &fakeClock{now: afterTTL}
	req4 := Request{
		Doc:     scan.Document{PRs: []scan.PR{pr}},
		Clock:   clk4,
		Sleeper: &fakeSleeper{clock: clk4},
	}
	got4, err := Run(context.Background(), h4, store, cfg, req4, afterTTL)
	if err != nil {
		t.Fatalf("round 4 Run() error = %v", err)
	}
	if len(got4.Results) != 1 || got4.Results[0].Action != ActionDispatched || got4.Results[0].ReviewID != "PRR_1" {
		t.Fatalf("round 4 results = %+v, want PRR_1 dispatched after TTL", got4.Results)
	}
}

func TestDispatchMainReviewSkippedAddressedAndHeld(t *testing.T) {
	t.Parallel()

	t.Run("addressed item is skipped_addressed", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		cfg := config.Defaults()
		cfg.DryRun = false
		cfg.StateFile = filepath.Join(dir, "state.json")
		cfg.DispatchMainReviews = config.DispatchMainReviewsOn

		pr := fixtureMainReviewPR(scan.MainReview{
			ID:              "PRR_1",
			Kind:            scan.MainReviewKindReview,
			State:           "COMMENTED",
			Author:          "alice",
			URL:             "https://github.com/acme/widgets/pull/123#pullrequestreview-1",
			Body:            "Please fix",
			CreatedAt:       fixtureNow.Add(-time.Hour),
			Addressed:       true,
			AddressedReason: "replied by author",
		})
		h := &scriptHerdr{lists: [][]herdr.Agent{{idleAgent("w2:pC", "w2:tC")}}}
		got, err := Run(context.Background(), h, FileStore{Path: cfg.StateFile}, cfg, Request{
			Doc: scan.Document{PRs: []scan.PR{pr}},
		}, fixtureNow)
		if err != nil {
			t.Fatalf("Run() error = %v", err)
		}
		if len(got.Results) != 1 || got.Results[0].Action != ActionSkippedAddressed || got.Results[0].Kind != KindMainReview {
			t.Fatalf("results = %+v, want skipped_addressed main_review", got.Results)
		}
		if h.promptN != 0 {
			t.Fatalf("sent %d prompts, want 0", h.promptN)
		}
	})

	t.Run("held PR is skipped_held", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		holdPath := filepath.Join(dir, "holds.tsv")
		if err := os.WriteFile(holdPath, []byte("acme/widgets#123\twaiting on schema\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg := config.Defaults()
		cfg.DryRun = false
		cfg.StateFile = filepath.Join(dir, "state.json")
		cfg.DispatchMainReviews = config.DispatchMainReviewsOn
		cfg.DispatchHoldFile = holdPath

		pr := fixtureMainReviewPR(scan.MainReview{
			ID:        "PRR_1",
			Kind:      scan.MainReviewKindReview,
			State:     "COMMENTED",
			Author:    "alice",
			URL:       "https://github.com/acme/widgets/pull/123#pullrequestreview-1",
			Body:      "Please fix",
			CreatedAt: fixtureNow.Add(-time.Hour),
		})
		h := &scriptHerdr{lists: [][]herdr.Agent{{idleAgent("w2:pC", "w2:tC")}}}
		got, err := Run(context.Background(), h, FileStore{Path: cfg.StateFile}, cfg, Request{
			Doc: scan.Document{PRs: []scan.PR{pr}},
		}, fixtureNow)
		if err != nil {
			t.Fatalf("Run() error = %v", err)
		}
		if len(got.Results) != 1 || got.Results[0].Action != ActionSkippedHeld || got.Results[0].Kind != KindMainReview {
			t.Fatalf("results = %+v, want skipped_held main_review", got.Results)
		}
		if h.promptN != 0 {
			t.Fatalf("sent %d prompts, want 0", h.promptN)
		}
	})

	t.Run("parallel mode prepends lease instruction and dry-run does not write body file", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		cfg := config.Defaults()
		cfg.DryRun = true
		cfg.StateFile = filepath.Join(dir, "state.json")
		cfg.DispatchMainReviews = config.DispatchMainReviewsOn
		cfg.DispatchMaxParallel = 2
		cfg.GateLease = "required"
		cfg.MainReviewPromptTemplate = "PR #{number} by {author} at {url} body={body_path}"

		mr := scan.MainReview{
			ID:        "IC_99",
			Kind:      scan.MainReviewKindComment,
			Author:    "bob",
			URL:       "https://github.com/acme/widgets/pull/123#issuecomment-99",
			Body:      "Top-level comment body",
			CreatedAt: fixtureNow.Add(-time.Hour),
		}
		pr := fixtureMainReviewPR(mr)
		h := &scriptHerdr{lists: [][]herdr.Agent{{idleAgent("w2:pC", "w2:tC")}}}
		got, err := Run(context.Background(), h, FileStore{Path: cfg.StateFile}, cfg, Request{
			Doc: scan.Document{PRs: []scan.PR{pr}},
		}, fixtureNow)
		if err != nil {
			t.Fatalf("Run() error = %v", err)
		}
		if len(got.Results) != 1 || got.Results[0].Action != ActionWouldDispatch || got.Results[0].Kind != KindMainReview {
			t.Fatalf("results = %+v, want would_dispatch main_review", got.Results)
		}
		prompt := got.Results[0].RenderedPrompt
		if !strings.Contains(prompt, "agentbus lease claim") {
			t.Errorf("parallel main_review prompt missing lease instruction:\n%s", prompt)
		}
		wantPath := mainReviewBodyPath(cfg, pr, mr)
		wantLine := "PR #123 by bob at https://github.com/acme/widgets/pull/123#issuecomment-99 body=" + wantPath
		if !strings.Contains(prompt, wantLine) {
			t.Errorf("prompt missing rendered template %q:\n%s", wantLine, prompt)
		}
		if _, err := os.Stat(wantPath); err == nil {
			t.Errorf("dry-run should not write body file %s", wantPath)
		}
	})

	t.Run("in-flight check skips active main_review PR", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		cfg := config.Defaults()
		cfg.DryRun = false
		cfg.StateFile = filepath.Join(dir, "state.json")
		cfg.DispatchMainReviews = config.DispatchMainReviewsOn

		clk := &fakeClock{now: fixtureNow}
		other := NewFileInFlightRegistry(dir, time.Hour, "other-proc", clk, func(int) bool { return true })
		acquired, _, err := other.TryAcquire(context.Background(), "acme/widgets#123", "w2:tC", "w2:pC")
		if err != nil || !acquired {
			t.Fatalf("TryAcquire() = %v, %v", acquired, err)
		}
		defer func() { _ = other.ReleaseAll(context.Background()) }()

		pr := fixtureMainReviewPR(scan.MainReview{
			ID:        "PRR_1",
			Kind:      scan.MainReviewKindReview,
			State:     "COMMENTED",
			Author:    "alice",
			URL:       "https://github.com/acme/widgets/pull/123#pullrequestreview-1",
			Body:      "Please fix",
			CreatedAt: fixtureNow.Add(-time.Hour),
		})
		h := &scriptHerdr{lists: [][]herdr.Agent{{idleAgent("w2:pC", "w2:tC")}}}
		got, err := Run(context.Background(), h, FileStore{Path: cfg.StateFile}, cfg, Request{
			Doc:          scan.Document{PRs: []scan.PR{pr}},
			Clock:        clk,
			Sleeper:      &fakeSleeper{clock: clk},
			ProcessAlive: func(int) bool { return true },
		}, fixtureNow)
		if err != nil {
			t.Fatalf("Run() error = %v", err)
		}
		if len(got.Results) != 1 || got.Results[0].Action != ActionSkippedInFlight || got.Results[0].Kind != KindMainReview {
			t.Fatalf("results = %+v, want skipped_in_flight main_review", got.Results)
		}
		if h.promptN != 0 {
			t.Fatalf("sent %d prompts, want 0", h.promptN)
		}
	})
}
