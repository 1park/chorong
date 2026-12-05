package scan

import (
	"context"
	"regexp"
	"testing"
	"time"

	"github.com/chorong-sh/chorong/prsync/internal/config"
	"github.com/chorong-sh/chorong/prsync/internal/gh"
)

type mainReviewTestGH struct {
	fixtureGH
	prs          map[string][]gh.PRListItem
	timelines    map[int]gh.MainReviewTimeline
	timelineHits map[int]int
	teamMembers  map[string][]gh.TeamMember
	teamCalls    map[string]int
}

func (g *mainReviewTestGH) ListOpenPRs(_ context.Context, repo, _ string) ([]gh.PRListItem, error) {
	return g.prs[repo], nil
}

func (g *mainReviewTestGH) ReviewThreads(context.Context, string, string, int) ([]gh.Thread, error) {
	return nil, nil
}

func (g *mainReviewTestGH) MainReviewTimeline(_ context.Context, _, _ string, number int) (gh.MainReviewTimeline, error) {
	if g.timelineHits == nil {
		g.timelineHits = map[int]int{}
	}
	g.timelineHits[number]++
	return g.timelines[number], nil
}

func (g *mainReviewTestGH) TeamMembers(_ context.Context, org, slug string) ([]gh.TeamMember, error) {
	if g.teamCalls == nil {
		g.teamCalls = map[string]int{}
	}
	key := org + "/" + slug
	g.teamCalls[key]++
	return g.teamMembers[key], nil
}

func TestEvaluateMainReviews(t *testing.T) {
	t.Parallel()

	t0 := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)

	t.Run("COMMENTED review with body counts and empty body is ignored", func(t *testing.T) {
		t.Parallel()
		cfg := config.Defaults()
		cfg.DispatchMainReviews = config.DispatchMainReviewsOn
		tl := gh.MainReviewTimeline{
			Reviews: []gh.PRReview{
				{ID: "PRR_empty", Author: "alice", AuthorType: "User", State: "COMMENTED", Body: "   \n\t ", URL: "https://example/r/0", SubmittedAt: t0},
				{ID: "PRR_1", Author: "alice", AuthorType: "User", State: "COMMENTED", Body: "Please split this function.", URL: "https://example/r/1", SubmittedAt: t0.Add(time.Minute)},
				{ID: "PRR_bot", Author: "coderabbitai", AuthorType: "Bot", State: "COMMENTED", Body: "Bot summary", URL: "https://example/r/2", SubmittedAt: t0.Add(2 * time.Minute)},
				{ID: "PRR_bot2", Author: "my-ci[bot]", AuthorType: "User", State: "CHANGES_REQUESTED", Body: "Lint failed", URL: "https://example/r/3", SubmittedAt: t0.Add(3 * time.Minute)},
				{ID: "PRR_self", Author: "pr-owner", AuthorType: "User", State: "COMMENTED", Body: "Self note", URL: "https://example/r/4", SubmittedAt: t0.Add(4 * time.Minute)},
			},
		}

		got := EvaluateMainReviews(tl, "pr-owner", nil, false, cfg)
		if len(got) != 1 {
			t.Fatalf("len(got) = %d, want 1: %+v", len(got), got)
		}
		if got[0].ID != "PRR_1" || got[0].Author != "alice" || got[0].Addressed || got[0].Kind != MainReviewKindReview {
			t.Fatalf("got[0] = %+v", got[0])
		}
	})

	t.Run("later author comment marks addressed unless matching ignore pattern", func(t *testing.T) {
		t.Parallel()
		cfg := config.Defaults()
		cfg.DispatchMainReviews = config.DispatchMainReviewsOn
		cfg.MainReviewIgnorePatterns = []*regexp.Regexp{
			regexp.MustCompile(`^/retest\b`),
			regexp.MustCompile(`^@coderabbitai\s+review`),
		}

		tlIgnoredOnly := gh.MainReviewTimeline{
			Reviews: []gh.PRReview{
				{ID: "PRR_1", Author: "alice", AuthorType: "User", State: "CHANGES_REQUESTED", Body: "Fix error handling", URL: "https://example/r/1", SubmittedAt: t0},
			},
			Comments: []gh.PRComment{
				{ID: "IC_before", Author: "pr-owner", AuthorType: "User", Body: "Earlier comment", CreatedAt: t0.Add(-time.Minute)},
				{ID: "IC_retest", Author: "pr-owner", AuthorType: "User", Body: "/retest all", CreatedAt: t0.Add(time.Minute)},
				{ID: "IC_botcmd", Author: "pr-owner", AuthorType: "User", Body: "@coderabbitai review", CreatedAt: t0.Add(2 * time.Minute)},
			},
		}
		got := EvaluateMainReviews(tlIgnoredOnly, "pr-owner", nil, false, cfg)
		if len(got) != 1 || got[0].Addressed {
			t.Fatalf("ignored author comments must not mark addressed: %+v", got)
		}

		tlAnswered := tlIgnoredOnly
		tlAnswered.Comments = append(tlAnswered.Comments, gh.PRComment{
			ID: "IC_reply", Author: "pr-owner", AuthorType: "User", Body: "Updated error handling in abc123.", CreatedAt: t0.Add(3 * time.Minute),
		})
		got = EvaluateMainReviews(tlAnswered, "pr-owner", nil, false, cfg)
		if len(got) != 1 || !got[0].Addressed {
			t.Fatalf("non-ignored author comment after item should mark addressed: %+v", got)
		}
	})

	t.Run("later APPROVED review by same reviewer marks addressed", func(t *testing.T) {
		t.Parallel()
		cfg := config.Defaults()
		cfg.DispatchMainReviews = config.DispatchMainReviewsOn

		tlOtherApprover := gh.MainReviewTimeline{
			Reviews: []gh.PRReview{
				{ID: "PRR_1", Author: "alice", AuthorType: "User", State: "COMMENTED", Body: "Need tests", URL: "https://example/r/1", SubmittedAt: t0},
				{ID: "PRR_2", Author: "bob", AuthorType: "User", State: "APPROVED", Body: "", URL: "https://example/r/2", SubmittedAt: t0.Add(time.Minute)},
			},
		}
		got := EvaluateMainReviews(tlOtherApprover, "pr-owner", nil, false, cfg)
		if len(got) != 1 || got[0].Addressed {
			t.Fatalf("approval by different reviewer must not mark addressed: %+v", got)
		}

		tlSameApprover := tlOtherApprover
		tlSameApprover.Reviews = append(tlSameApprover.Reviews, gh.PRReview{
			ID: "PRR_3", Author: "Alice", AuthorType: "User", State: "APPROVED", Body: "", URL: "https://example/r/3", SubmittedAt: t0.Add(2 * time.Minute),
		})
		got = EvaluateMainReviews(tlSameApprover, "pr-owner", nil, false, cfg)
		if len(got) != 1 || !got[0].Addressed {
			t.Fatalf("later APPROVED review by same reviewer should mark addressed: %+v", got)
		}
	})

	t.Run("main_review_comments enables top-level comments", func(t *testing.T) {
		t.Parallel()
		tl := gh.MainReviewTimeline{
			Comments: []gh.PRComment{
				{ID: "IC_1", Author: "alice", AuthorType: "User", Body: "Can we rename this flag?", URL: "https://example/c/1", CreatedAt: t0},
				{ID: "IC_bot", Author: "dependabot", AuthorType: "Bot", Body: "Bump", URL: "https://example/c/2", CreatedAt: t0.Add(time.Minute)},
			},
		}

		cfgOff := config.Defaults()
		cfgOff.DispatchMainReviews = config.DispatchMainReviewsOn
		cfgOff.MainReviewComments = false
		if got := EvaluateMainReviews(tl, "pr-owner", nil, false, cfgOff); len(got) != 0 {
			t.Fatalf("main_review_comments=false returned %+v, want empty", got)
		}

		cfgOn := cfgOff
		cfgOn.MainReviewComments = true
		got := EvaluateMainReviews(tl, "pr-owner", nil, false, cfgOn)
		if len(got) != 1 || got[0].ID != "IC_1" || got[0].Kind != MainReviewKindComment || got[0].Addressed {
			t.Fatalf("main_review_comments=true returned %+v", got)
		}
	})
}

func TestCollectMainReviewsTeamAndLabelFiltering(t *testing.T) {
	t.Parallel()

	t0 := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)

	t.Run("team and login filtering with label qualification", func(t *testing.T) {
		t.Parallel()
		mockGH := &mainReviewTestGH{
			prs: map[string][]gh.PRListItem{
				"acme/widgets": {
					{Number: 1, Title: "[PR-1] Labeled", URL: "https://example/1", State: "open", HeadRefOid: "h1", Labels: []string{"needs-review"}},
					{Number: 2, Title: "[PR-2] Unlabeled", URL: "https://example/2", State: "open", HeadRefOid: "h2", Labels: []string{"other"}},
				},
			},
			teamMembers: map[string][]gh.TeamMember{
				"acme/core": {
					{Login: "alice", Type: "User"},
					{Login: "bot-member", Type: "Bot"},
				},
			},
			timelines: map[int]gh.MainReviewTimeline{
				1: {
					Reviews: []gh.PRReview{
						{ID: "PRR_team", Author: "alice", AuthorType: "User", State: "COMMENTED", Body: "From core team", URL: "https://example/1#r1", SubmittedAt: t0},
						{ID: "PRR_login", Author: "carol", AuthorType: "User", State: "COMMENTED", Body: "From explicit login", URL: "https://example/1#r2", SubmittedAt: t0.Add(time.Minute)},
						{ID: "PRR_outsider", Author: "dave", AuthorType: "User", State: "COMMENTED", Body: "Not in team or logins", URL: "https://example/1#r3", SubmittedAt: t0.Add(2 * time.Minute)},
						{ID: "PRR_bot", Author: "bot-member", AuthorType: "Bot", State: "COMMENTED", Body: "Bot in team", URL: "https://example/1#r4", SubmittedAt: t0.Add(3 * time.Minute)},
					},
				},
				2: {
					Reviews: []gh.PRReview{
						{ID: "PRR_skip", Author: "alice", AuthorType: "User", State: "COMMENTED", Body: "Should not fetch", URL: "https://example/2#r1", SubmittedAt: t0},
					},
				},
			},
		}

		cfg := config.Defaults()
		cfg.Author = "pr-owner"
		cfg.Repos = []string{"acme/widgets"}
		cfg.DispatchMainReviews = config.DispatchMainReviewsOn
		cfg.MainReviewTeams = []string{"acme/core"}
		cfg.MainReviewLogins = []string{"carol"}
		cfg.MainReviewLabels = []string{"needs-review"}

		doc, err := Run(context.Background(), Deps{GH: mockGH, Herdr: fixtureHerdr{}}, cfg, nil, t0)
		if err != nil {
			t.Fatalf("Run() error = %v", err)
		}
		if len(doc.PRs) != 2 {
			t.Fatalf("len(doc.PRs) = %d, want 2", len(doc.PRs))
		}
		if mockGH.timelineHits[1] != 1 {
			t.Errorf("timelineHits[1] = %d, want 1", mockGH.timelineHits[1])
		}
		if mockGH.timelineHits[2] != 0 {
			t.Errorf("timelineHits[2] = %d, want 0 (label did not match)", mockGH.timelineHits[2])
		}
		if mockGH.teamCalls["acme/core"] != 1 {
			t.Errorf("teamCalls[acme/core] = %d, want 1", mockGH.teamCalls["acme/core"])
		}
		got := doc.PRs[0].MainReviews
		if len(got) != 2 || got[0].ID != "PRR_team" || got[1].ID != "PRR_login" {
			t.Fatalf("PR #1 MainReviews = %+v, want [PRR_team PRR_login]", got)
		}
		if len(doc.PRs[1].MainReviews) != 0 {
			t.Fatalf("PR #2 MainReviews = %+v, want empty", doc.PRs[1].MainReviews)
		}
	})

	t.Run("off by default makes zero timeline or team calls", func(t *testing.T) {
		t.Parallel()
		mockGH := &mainReviewTestGH{
			prs: map[string][]gh.PRListItem{
				"acme/widgets": {
					{Number: 1, Title: "[PR-1] Open", URL: "https://example/1", State: "open", HeadRefOid: "h1"},
				},
			},
		}
		cfg := config.Defaults()
		cfg.Author = "pr-owner"
		cfg.Repos = []string{"acme/widgets"}
		cfg.MainReviewTeams = []string{"acme/core"}

		doc, err := Run(context.Background(), Deps{GH: mockGH, Herdr: fixtureHerdr{}}, cfg, nil, t0)
		if err != nil {
			t.Fatalf("Run() error = %v", err)
		}
		if len(mockGH.timelineHits) != 0 || len(mockGH.teamCalls) != 0 {
			t.Fatalf("off mode made unexpected calls: timelines=%v teams=%v", mockGH.timelineHits, mockGH.teamCalls)
		}
		if len(doc.PRs[0].MainReviews) != 0 {
			t.Fatalf("MainReviews = %+v, want nil/empty", doc.PRs[0].MainReviews)
		}
	})
}
