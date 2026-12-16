package scan

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/chorong-sh/chorong/prsync/internal/config"
	"github.com/chorong-sh/chorong/prsync/internal/gh"
	"github.com/chorong-sh/chorong/prsync/internal/roundcache"
	"github.com/chorong-sh/chorong/prsync/internal/runlog"
)

func TestRunPopulatesDefaultBranchOncePerRepoAndCaches(t *testing.T) {
	t.Parallel()

	clock := fixtureNow
	cache := newRoundCache(t, &clock)

	pr1 := fixturePRs()[0]
	pr1.Number = 101
	pr1.BaseRefName = "trunk"
	pr2 := fixturePRs()[0]
	pr2.Number = 102
	pr2.BaseRefName = "feature-x"

	g1 := &scriptGH{
		list: map[string]listResult{
			"acme/widgets": {prs: []gh.PRListItem{pr1, pr2}},
			"acme/empty":   {prs: []gh.PRListItem{}},
		},
		defaultBranches: map[string]string{
			"acme/widgets": "trunk",
			"acme/empty":   "main",
		},
		threads: map[int][]gh.Thread{},
	}
	cfg := config.Defaults()
	cfg.Author = "alice"
	deps := depsWith(g1, fixtureHerdr{})
	deps.DefaultBranches = cache

	var logs bytes.Buffer
	ctx := runlog.WithLogger(context.Background(), slog.New(slog.NewJSONHandler(&logs, nil)))
	doc, err := Run(ctx, deps, cfg, []string{"acme/widgets", "acme/empty"}, clock)
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if len(doc.PRs) != 2 {
		t.Fatalf("len(PRs) = %d, want 2", len(doc.PRs))
	}
	for _, pr := range doc.PRs {
		if pr.DefaultBranch != "trunk" {
			t.Fatalf("PR #%d DefaultBranch = %q, want %q", pr.Number, pr.DefaultBranch, "trunk")
		}
	}
	if g1.defaultBranchCalls["acme/widgets"] != 1 {
		t.Fatalf("defaultBranchCalls[acme/widgets] = %d, want 1", g1.defaultBranchCalls["acme/widgets"])
	}
	if g1.defaultBranchCalls["acme/empty"] != 0 {
		t.Fatalf("defaultBranchCalls[acme/empty] = %d, want 0 (no open PRs)", g1.defaultBranchCalls["acme/empty"])
	}
	if !strings.Contains(logs.String(), "default branch 0 hits/1 calls") {
		t.Fatalf("logs = %s, want default branch summary", logs.String())
	}

	// Second round reuses the cached default branch without calling GitHub.
	g2 := &scriptGH{
		list: map[string]listResult{
			"acme/widgets": {prs: []gh.PRListItem{pr1}},
		},
		threads: map[int][]gh.Thread{},
	}
	deps2 := depsWith(g2, fixtureHerdr{})
	deps2.DefaultBranches = cache
	logs.Reset()
	ctx2 := runlog.WithLogger(context.Background(), slog.New(slog.NewJSONHandler(&logs, nil)))
	doc2, err := Run(ctx2, deps2, cfg, []string{"acme/widgets"}, clock)
	if err != nil {
		t.Fatalf("second Run() error = %v", err)
	}
	if g2.defaultBranchCalls["acme/widgets"] != 0 {
		t.Fatalf("second round defaultBranchCalls = %d, want 0", g2.defaultBranchCalls["acme/widgets"])
	}
	if len(doc2.PRs) != 1 || doc2.PRs[0].DefaultBranch != "trunk" {
		t.Fatalf("second round PRs = %+v, want DefaultBranch=trunk", doc2.PRs)
	}
	if !strings.Contains(logs.String(), "default branch 1 hits/0 calls") {
		t.Fatalf("second round logs = %s, want 1 hit", logs.String())
	}

	// Past cache TTL, it refetches.
	clock = clock.Add(roundcache.KeepTTL + time.Second)
	g3 := &scriptGH{
		list: map[string]listResult{
			"acme/widgets": {prs: []gh.PRListItem{pr1}},
		},
		defaultBranches: map[string]string{"acme/widgets": "develop"},
		threads:         map[int][]gh.Thread{},
	}
	deps3 := depsWith(g3, fixtureHerdr{})
	deps3.DefaultBranches = cache
	doc3, err := Run(context.Background(), deps3, cfg, []string{"acme/widgets"}, clock)
	if err != nil {
		t.Fatalf("third Run() error = %v", err)
	}
	if g3.defaultBranchCalls["acme/widgets"] != 1 {
		t.Fatalf("third round defaultBranchCalls = %d, want 1", g3.defaultBranchCalls["acme/widgets"])
	}
	if doc3.PRs[0].DefaultBranch != "develop" {
		t.Fatalf("third round DefaultBranch = %q, want %q", doc3.PRs[0].DefaultBranch, "develop")
	}
}

func TestRunDefaultBranchErrorDegradesToEmptyWithoutCaching(t *testing.T) {
	t.Parallel()

	clock := fixtureNow
	cache := newRoundCache(t, &clock)

	pr1 := fixturePRs()[0]
	pr1.Number = 101
	pr2 := fixturePRs()[0]
	pr2.Number = 102

	g1 := &scriptGH{
		list:             map[string]listResult{"acme/widgets": {prs: []gh.PRListItem{pr1, pr2}}},
		defaultBranchErr: errors.New("graphql: transient error"),
		threads:          map[int][]gh.Thread{},
	}
	cfg := config.Defaults()
	cfg.Author = "alice"
	deps := depsWith(g1, fixtureHerdr{})
	deps.DefaultBranches = cache

	doc, err := Run(context.Background(), deps, cfg, []string{"acme/widgets"}, clock)
	if err != nil {
		t.Fatalf("Run() error = %v, want scan to succeed when default branch fetch fails", err)
	}
	if len(doc.PRs) != 2 {
		t.Fatalf("len(PRs) = %d, want 2", len(doc.PRs))
	}
	for _, pr := range doc.PRs {
		if pr.DefaultBranch != "" {
			t.Fatalf("PR #%d DefaultBranch = %q, want empty on fetch error", pr.Number, pr.DefaultBranch)
		}
	}
	if g1.defaultBranchCalls["acme/widgets"] != 1 {
		t.Fatalf("defaultBranchCalls = %d, want 1 (deduped within round even on error)", g1.defaultBranchCalls["acme/widgets"])
	}
	if _, ok := cache.DefaultBranch("acme/widgets"); ok {
		t.Fatal("failed default branch fetch must not be cached")
	}

	// Next round retries and succeeds.
	g2 := &scriptGH{
		list:            map[string]listResult{"acme/widgets": {prs: []gh.PRListItem{pr1}}},
		defaultBranches: map[string]string{"acme/widgets": "trunk"},
		threads:         map[int][]gh.Thread{},
	}
	deps2 := depsWith(g2, fixtureHerdr{})
	deps2.DefaultBranches = cache
	doc2, err := Run(context.Background(), deps2, cfg, []string{"acme/widgets"}, clock)
	if err != nil {
		t.Fatalf("second Run() error = %v", err)
	}
	if doc2.PRs[0].DefaultBranch != "trunk" {
		t.Fatalf("second round DefaultBranch = %q, want %q", doc2.PRs[0].DefaultBranch, "trunk")
	}
}

func TestRunTargetsPopulatesDefaultBranchOncePerRepo(t *testing.T) {
	t.Parallel()

	pr1 := fixturePRs()[0]
	pr1.Number = 101
	pr1.BaseRefName = "trunk"
	pr2 := fixturePRs()[0]
	pr2.Number = 102
	pr2.BaseRefName = "feature-x"

	g := &scriptGH{
		view: map[string]viewResult{
			"acme/widgets#101": {item: pr1},
			"acme/widgets#102": {item: pr2},
		},
		defaultBranches: map[string]string{"acme/widgets": "trunk"},
		threads:         map[int][]gh.Thread{},
	}
	cfg := config.Defaults()
	cfg.Author = "alice"
	doc, err := RunTargets(context.Background(), depsWith(g, fixtureHerdr{}), cfg, []Target{
		{Repo: "acme/widgets", Number: 101},
		{Repo: "acme/widgets", Number: 102},
	}, fixtureNow)
	if err != nil {
		t.Fatalf("RunTargets() error = %v", err)
	}
	if len(doc.PRs) != 2 {
		t.Fatalf("len(PRs) = %d, want 2", len(doc.PRs))
	}
	for _, pr := range doc.PRs {
		if pr.DefaultBranch != "trunk" {
			t.Fatalf("PR #%d DefaultBranch = %q, want %q", pr.Number, pr.DefaultBranch, "trunk")
		}
	}
	if g.defaultBranchCalls["acme/widgets"] != 1 {
		t.Fatalf("defaultBranchCalls = %d, want 1", g.defaultBranchCalls["acme/widgets"])
	}
}

func TestIsStacked(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name            string
		pr              PR
		defaultBranches []string
		want            bool
	}{
		{name: "empty base", pr: PR{Base: "", DefaultBranch: "main"}, defaultBranches: []string{"main"}, want: false},
		{name: "matches default branch", pr: PR{Base: "trunk", DefaultBranch: "trunk"}, defaultBranches: []string{"main"}, want: false},
		{name: "differs from default branch", pr: PR{Base: "feat-parent", DefaultBranch: "trunk"}, defaultBranches: []string{"main"}, want: true},
		{name: "fallback default branch matches", pr: PR{Base: "main"}, defaultBranches: []string{"main", "master"}, want: false},
		{name: "fallback default branch stacked", pr: PR{Base: "feat-parent"}, defaultBranches: []string{"main", "master"}, want: true},
		{name: "no default branch info", pr: PR{Base: "feat-parent"}, defaultBranches: nil, want: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := IsStacked(tc.pr, tc.defaultBranches); got != tc.want {
				t.Fatalf("IsStacked(%+v, %v) = %v, want %v", tc.pr, tc.defaultBranches, got, tc.want)
			}
		})
	}
}
