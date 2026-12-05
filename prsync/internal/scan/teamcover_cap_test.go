package scan

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/chorong-sh/chorong/prsync/internal/config"
	"github.com/chorong-sh/chorong/prsync/internal/gh"
	"github.com/chorong-sh/chorong/prsync/internal/roundcache"
)

func manyPaths(n int) []string {
	paths := make([]string, n)
	for i := range paths {
		paths[i] = fmt.Sprintf("src/f%03d.go", i)
	}
	return paths
}

// capRound runs one round for one PR that touches paths and needs cover
// for acme/foo, ranking by history with team_cover_max_calls=40.
func capRound(t *testing.T, cache HistoryCache, paths []string) (*scriptGH, Document) {
	t.Helper()
	return historyCapRound(t, cache, paths, paths[len(paths)-1], 40)
}

// historyCapRound is capRound with carol the author of authored and the
// cap at maxCalls.
func historyCapRound(t *testing.T, cache HistoryCache, paths []string, authored string, maxCalls int) (*scriptGH, Document) {
	t.Helper()
	g := teamCoverGH(map[string]memberCall{
		"acme/foo": {members: []gh.TeamMember{{Login: "bob", Type: "User"}, {Login: "carol", Type: "User"}}},
	})
	g.files = map[string][]string{"acme/widgets#1": paths}
	g.history = map[string]gh.PathHistory{"acme/widgets\x00" + authored: {Authors: []string{"carol"}}}
	cfg := teamCoverCfg()
	cfg.TeamCoverSignals = []string{"history"}
	cfg.TeamCoverMaxCalls = maxCalls
	deps := depsWith(g, fixtureHerdr{})
	deps.History = cache
	doc, err := Run(context.Background(), deps, cfg, []string{"acme/widgets"}, fixtureNow)
	if err != nil {
		t.Fatal(err)
	}
	return g, doc
}

func TestRunTeamCoverCallCapDefersPathsToNextRound(t *testing.T) {
	t.Parallel()

	cache := &mapHistoryCache{entries: map[string]gh.PathHistory{}}
	paths := manyPaths(300)
	first, doc := capRound(t, cache, paths)
	if first.coverCalls != 40 {
		t.Fatalf("calls = %d, want exactly the cap of 40", first.coverCalls)
	}
	// Snapshot, members and files take 3 calls; 37 batches of 5 follow.
	if !slices.Contains(doc.TeamCoverNotes, "team-cover: call cap 40 reached during history; 115 paths deferred") {
		t.Fatalf("notes = %q, want the cap line", doc.TeamCoverNotes)
	}
	// The PR ranks with the history it has and says what is missing.
	partial := doc.PRs[0].TeamReviewSuggestions
	if len(partial) != 1 || len(partial[0].Suggest) != 1 || partial[0].Suggest[0].Login != "bob" ||
		!slices.Equal(partial[0].Suggest[0].Reasons, []string{"history partial (115 of 300 paths deferred)"}) {
		t.Fatalf("suggestions = %+v, want bob on partial history", partial)
	}

	second, doc := capRound(t, cache, paths)
	if len(second.historyPaths) != 1 || !slices.Equal(second.historyPaths[0], paths[185:]) {
		t.Fatalf("second round history paths = %d, want the 115 deferred ones", len(second.historyPaths[0]))
	}
	if second.coverCalls != 3+23 {
		t.Fatalf("second round calls = %d, want 26", second.coverCalls)
	}
	got := doc.PRs[0].TeamReviewSuggestions
	if len(got) != 1 || len(got[0].Suggest) != 1 || got[0].Suggest[0].Login != "carol" {
		t.Fatalf("suggestions = %+v, want carol once the history is complete", got)
	}
	want := "team-cover: paths 115/300 need history (185 hits); team members 0 hits/1 calls; files 0/1; reviews 0/1; refresh 0; calls 26 (cap 40)"
	if !slices.Contains(doc.TeamCoverNotes, want) {
		t.Fatalf("notes = %q, want %q", doc.TeamCoverNotes, want)
	}
}

func TestRunTeamCoverRateLimitStopsRound(t *testing.T) {
	t.Parallel()

	g := teamCoverGH(map[string]memberCall{
		"acme/foo": {members: []gh.TeamMember{{Login: "bob", Type: "User"}}},
	})
	g.list["acme/widgets"] = listResult{prs: []gh.PRListItem{teamPR(1), teamPR(2)}}
	g.snapshots = map[string]snapResult{
		"acme/widgets#1": {err: fmt.Errorf("%w: You have exceeded a secondary rate limit", gh.ErrRateLimited)},
	}
	cfg := teamCoverCfg()
	cfg.TeamCoverSignals = []string{"codeowners", "history", "load"}
	doc, err := Run(context.Background(), depsWith(g, fixtureHerdr{}), cfg, []string{"acme/widgets"}, fixtureNow)
	if err != nil {
		t.Fatal(err)
	}
	if g.coverCalls != 1 {
		t.Fatalf("calls = %d, want none after the rate limit", g.coverCalls)
	}
	for _, pr := range doc.PRs {
		assertSkipped(t, pr.TeamReviewSuggestions, "skipped: rate limited", "acme/foo")
	}
	if !slices.Contains(doc.TeamCoverNotes, "team-cover: stopped (rate limited)") {
		t.Fatalf("notes = %q, want the stopped line", doc.TeamCoverNotes)
	}
	if countSubstr(doc.Warnings, "team-cover: stopped (rate limited)") != 1 {
		t.Fatalf("warnings = %q", doc.Warnings)
	}
}

func TestRunTeamCoverLoadCachedAcrossRounds(t *testing.T) {
	t.Parallel()

	clock := fixtureNow
	cache, err := roundcache.Load(filepath.Join(t.TempDir(), "cache.json"), func() time.Time { return clock })
	if err != nil {
		t.Fatal(err)
	}
	cache.SetLoadTTL(time.Hour)
	round := func(now time.Time) *scriptGH {
		t.Helper()
		g := teamCoverGH(map[string]memberCall{
			"acme/foo": {members: []gh.TeamMember{{Login: "bob", Type: "User"}}},
		})
		g.load = map[string]int{"acme/bob": 2}
		cfg := teamCoverCfg()
		cfg.TeamCoverSignals = []string{"load"}
		deps := depsWith(g, fixtureHerdr{})
		deps.History = cache
		doc, err := Run(context.Background(), deps, cfg, []string{"acme/widgets"}, now)
		if err != nil {
			t.Fatal(err)
		}
		got := doc.PRs[0].TeamReviewSuggestions
		if len(got) != 1 || len(got[0].Suggest) != 1 || !slices.Contains(got[0].Suggest[0].Reasons, "2 open direct requests") {
			t.Fatalf("suggestions = %+v, want bob with his load", got)
		}
		return g
	}
	if g := round(clock); g.loadCalls != 1 {
		t.Fatalf("first round searches = %d, want 1", g.loadCalls)
	}
	clock = fixtureNow.Add(30 * time.Minute)
	if g := round(clock); g.loadCalls != 0 {
		t.Fatalf("within the load TTL: searches = %d, want 0", g.loadCalls)
	}
	clock = fixtureNow.Add(61 * time.Minute)
	if g := round(clock); g.loadCalls != 1 {
		t.Fatalf("past the load TTL: searches = %d, want 1", g.loadCalls)
	}
}

func TestRunTeamCoverLoadRateLimitRanksWithoutLoad(t *testing.T) {
	t.Parallel()

	clock := fixtureNow
	cache := newRoundCache(t, &clock)
	cache.SetLoadTTL(time.Hour)

	g := teamCoverGH(map[string]memberCall{
		"acme/big": {members: []gh.TeamMember{
			{Login: "bob", Type: "User"},
			{Login: "carol", Type: "User"},
			{Login: "dave", Type: "User"},
		}},
		"acme/other": {members: []gh.TeamMember{
			{Login: "erin", Type: "User"},
		}},
		"acme/small": {members: []gh.TeamMember{
			{Login: "bob", Type: "User"},
		}},
	})
	g.list["acme/widgets"] = listResult{prs: []gh.PRListItem{
		teamPRSlug(1, "big"),
		teamPRSlug(2, "other"),
		teamPRSlug(3, "small"),
	}}
	g.files = map[string][]string{
		"acme/widgets#1": {"src/a.go"},
		"acme/widgets#2": {"src/b.go"},
		"acme/widgets#3": {"src/c.go"},
	}
	g.history = map[string]gh.PathHistory{
		"acme/widgets\x00src/a.go": {Authors: []string{"carol"}},
	}
	g.load = map[string]int{"acme/bob": 5}
	g.loadErr = gh.ErrRateLimited
	g.loadErrAfter = 1

	cfg := teamCoverCfg()
	cfg.TeamCoverSignals = []string{"history", "load"}
	deps := depsWith(g, fixtureHerdr{})
	deps.History = cache
	doc, err := Run(context.Background(), deps, cfg, []string{"acme/widgets"}, clock)
	if err != nil {
		t.Fatal(err)
	}
	// bob succeeded, carol hit rate limit; dave and erin were not queried.
	if !slices.Equal(g.loadLogins, []string{"bob", "carol"}) {
		t.Fatalf("load logins = %q, want [bob carol]", g.loadLogins)
	}
	// bob's count fetched before the stop stays cached.
	if got, ok := cache.ReviewLoad("acme", "bob"); !ok || got != 5 {
		t.Fatalf("cached bob load = %d, %v; want 5, true", got, ok)
	}
	// PR 1 ranks by history without load and says load was skipped.
	got1 := doc.PRs[0].TeamReviewSuggestions
	want1 := []string{"authored 1 recent change", "load skipped (rate limited)"}
	if len(got1) != 1 || got1[0].UncoveredReason != "" || len(got1[0].Suggest) != 1 ||
		got1[0].Suggest[0].Login != "carol" || !slices.Equal(got1[0].Suggest[0].Reasons, want1) {
		t.Fatalf("PR 1 suggestions = %+v, want carol with %q", got1, want1)
	}
	// PR 2 has an uncached candidate and also ranks without load (not skipped).
	got2 := doc.PRs[1].TeamReviewSuggestions
	want2 := []string{"load skipped (rate limited)"}
	if len(got2) != 1 || got2[0].UncoveredReason != "" || len(got2[0].Suggest) != 1 ||
		got2[0].Suggest[0].Login != "erin" || !slices.Equal(got2[0].Suggest[0].Reasons, want2) {
		t.Fatalf("PR 2 suggestions = %+v, want erin with %q", got2, want2)
	}
	// PR 3's only candidate (bob) is already cached, so it uses load with 0 calls.
	got3 := doc.PRs[2].TeamReviewSuggestions
	want3 := []string{"5 open direct requests"}
	if len(got3) != 1 || got3[0].UncoveredReason != "" || len(got3[0].Suggest) != 1 ||
		got3[0].Suggest[0].Login != "bob" || !slices.Equal(got3[0].Suggest[0].Reasons, want3) {
		t.Fatalf("PR 3 suggestions = %+v, want bob with %q", got3, want3)
	}
	if countSubstr(doc.Warnings, "team-cover: stopped (rate limited)") != 1 {
		t.Fatalf("warnings = %q, want the stopped warning once", doc.Warnings)
	}
}

func TestRunTeamCoverLoadCallCapRanksWithoutLoad(t *testing.T) {
	t.Parallel()

	clock := fixtureNow
	cache := newRoundCache(t, &clock)
	cache.SetLoadTTL(time.Hour)

	g := teamCoverGH(map[string]memberCall{
		"acme/foo": {members: []gh.TeamMember{
			{Login: "bob", Type: "User"},
			{Login: "carol", Type: "User"},
			{Login: "dave", Type: "User"},
		}},
	})
	g.files = map[string][]string{"acme/widgets#1": {"src/a.go"}}
	g.codeowners = map[string]string{"acme/widgets@main": "/src/a.go @carol\n"}
	g.load = map[string]int{"acme/bob": 9, "acme/carol": 1, "acme/dave": 2}

	cfg := teamCoverCfg()
	cfg.TeamCoverSignals = []string{"codeowners", "load"}
	// Snapshot(1) + members(1) + files(1) + codeowners(1) + bob load(1) = 5;
	// carol hits the call cap.
	cfg.TeamCoverMaxCalls = 5
	deps := depsWith(g, fixtureHerdr{})
	deps.History = cache
	doc, err := Run(context.Background(), deps, cfg, []string{"acme/widgets"}, clock)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(g.loadLogins, []string{"bob"}) {
		t.Fatalf("load logins = %q, want [bob] before cap", g.loadLogins)
	}
	if got, ok := cache.ReviewLoad("acme", "bob"); !ok || got != 9 {
		t.Fatalf("cached bob load = %d, %v; want 9, true", got, ok)
	}
	got := doc.PRs[0].TeamReviewSuggestions
	wantReasons := []string{"codeowner: /src/a.go", "load skipped (call cap)"}
	if len(got) != 1 || got[0].UncoveredReason != "" || len(got[0].Suggest) != 1 ||
		got[0].Suggest[0].Login != "carol" || !slices.Equal(got[0].Suggest[0].Reasons, wantReasons) {
		t.Fatalf("suggestions = %+v, want carol with %q", got, wantReasons)
	}
	wantNote := "team-cover: call cap 5 reached during load; 2 logins deferred"
	if !slices.Contains(doc.TeamCoverNotes, wantNote) {
		t.Fatalf("notes = %q, want %q", doc.TeamCoverNotes, wantNote)
	}
}

func TestRunTeamCoverLoadReusesCachedAndFetchesMissingAcrossRounds(t *testing.T) {
	t.Parallel()

	clock := fixtureNow
	cache := newRoundCache(t, &clock)
	cache.SetLoadTTL(time.Hour)

	runRound := func(loadErr error, errAfter int) (*scriptGH, Document) {
		t.Helper()
		g := teamCoverGH(map[string]memberCall{
			"acme/foo": {members: []gh.TeamMember{
				{Login: "bob", Type: "User"},
				{Login: "carol", Type: "User"},
				{Login: "dave", Type: "User"},
				{Login: "erin", Type: "User"},
			}},
		})
		g.load = map[string]int{
			"acme/bob":   10,
			"acme/carol": 8,
			"acme/dave":  1,
			"acme/erin":  5,
		}
		g.loadErr = loadErr
		g.loadErrAfter = errAfter
		cfg := teamCoverCfg()
		cfg.TeamCoverSignals = []string{"load"}
		deps := depsWith(g, fixtureHerdr{})
		deps.History = cache
		doc, err := Run(context.Background(), deps, cfg, []string{"acme/widgets"}, clock)
		if err != nil {
			t.Fatal(err)
		}
		return g, doc
	}

	// Round 1: bob and carol succeed, dave hits rate limit.
	// Ranks without load -> login order picks bob (partial load does not
	// distort ranking against uncached logins).
	g1, doc1 := runRound(gh.ErrRateLimited, 2)
	if !slices.Equal(g1.loadLogins, []string{"bob", "carol", "dave"}) {
		t.Fatalf("round 1 load logins = %q, want [bob carol dave]", g1.loadLogins)
	}
	got1 := doc1.PRs[0].TeamReviewSuggestions
	if len(got1) != 1 || got1[0].UncoveredReason != "" || len(got1[0].Suggest) != 1 ||
		got1[0].Suggest[0].Login != "bob" ||
		!slices.Equal(got1[0].Suggest[0].Reasons, []string{"load skipped (rate limited)"}) {
		t.Fatalf("round 1 suggestions = %+v, want bob without load", got1)
	}

	// Round 2: bob and carol are reused from cache; only dave and erin are
	// missing. dave succeeds, erin hits rate limit.
	clock = fixtureNow.Add(20 * time.Minute)
	g2, doc2 := runRound(gh.ErrRateLimited, 1)
	if !slices.Equal(g2.loadLogins, []string{"dave", "erin"}) {
		t.Fatalf("round 2 load logins = %q, want [dave erin]", g2.loadLogins)
	}
	got2 := doc2.PRs[0].TeamReviewSuggestions
	if len(got2) != 1 || got2[0].UncoveredReason != "" || len(got2[0].Suggest) != 1 ||
		got2[0].Suggest[0].Login != "bob" ||
		!slices.Equal(got2[0].Suggest[0].Reasons, []string{"load skipped (rate limited)"}) {
		t.Fatalf("round 2 suggestions = %+v, want bob without load", got2)
	}

	// Round 3: bob, carol, dave are reused from cache; only erin is fetched.
	// Full load is now available and dave (load 1) wins.
	clock = fixtureNow.Add(40 * time.Minute)
	g3, doc3 := runRound(nil, 0)
	if !slices.Equal(g3.loadLogins, []string{"erin"}) {
		t.Fatalf("round 3 load logins = %q, want [erin]", g3.loadLogins)
	}
	got3 := doc3.PRs[0].TeamReviewSuggestions
	if len(got3) != 1 || got3[0].UncoveredReason != "" || len(got3[0].Suggest) != 1 ||
		got3[0].Suggest[0].Login != "dave" ||
		!slices.Equal(got3[0].Suggest[0].Reasons, []string{"1 open direct request"}) {
		t.Fatalf("round 3 suggestions = %+v, want dave with 1 open direct request", got3)
	}
}

// pathHistoryLife is the age at which path stops being a hit.
func pathHistoryLife(c *roundcache.Cache, clock *time.Time, start time.Time, repo, ref, path, version string, ttl time.Duration) time.Duration {
	lo, hi := time.Duration(0), ttl
	for hi-lo > time.Millisecond {
		mid := lo + (hi-lo)/2
		*clock = start.Add(mid)
		if _, ok := c.PathHistory(repo, ref, path, version); ok {
			lo = mid
			continue
		}
		hi = mid
	}
	*clock = start
	return hi
}

// historyRefreshFixture stores paths at one instant and returns them nearest
// expiry first. The PR in the round is already covered, so team-cover's own
// history fetch is empty and only an early refresh calls PathHistories.
func historyRefreshFixture(t *testing.T) (clock time.Time, cache *roundcache.Cache, order []string, version string) {
	t.Helper()
	clock = fixtureNow
	cache = newRoundCache(t, &clock)
	const ttl = 6 * time.Hour
	cache.SetHistoryTTL(ttl)
	version = "since:" + clock.AddDate(0, 0, -90).UTC().Format(time.DateOnly)
	paths := make([]string, 8)
	for i := range paths {
		paths[i] = fmt.Sprintf("src/p%02d.go", i)
		cache.PutPathHistory("acme/widgets", "main", paths[i], version, gh.PathHistory{Authors: []string{"old"}})
	}
	start := clock
	lives := make(map[string]time.Duration, len(paths))
	for _, path := range paths {
		lives[path] = pathHistoryLife(cache, &clock, start, "acme/widgets", "main", path, version, ttl)
	}
	order = slices.Clone(paths)
	slices.SortFunc(order, func(a, b string) int {
		if lives[a] != lives[b] {
			if lives[a] < lives[b] {
				return -1
			}
			return 1
		}
		return strings.Compare(a, b)
	})
	return clock, cache, order, version
}

func runCoveredHistoryRound(t *testing.T, cache *roundcache.Cache, now time.Time, paths []string, maxCalls, batch int, refresh bool, refreshMax int) (*scriptGH, Document) {
	t.Helper()
	g := teamCoverGH(map[string]memberCall{
		"acme/foo": {members: []gh.TeamMember{{Login: "someone", Type: "User"}, {Login: "carol", Type: "User"}}},
	})
	g.history = map[string]gh.PathHistory{}
	for _, path := range paths {
		g.history["acme/widgets\x00"+path] = gh.PathHistory{Authors: []string{"new"}}
	}
	cfg := teamCoverCfg()
	cfg.TeamCoverSignals = []string{"history"}
	cfg.TeamCoverMaxCalls = maxCalls
	cfg.TeamCoverBatchPaths = batch
	cfg.TeamCoverHistoryTTL = 6 * time.Hour
	if refreshMax > 0 {
		cfg.TeamCoverRefreshMaxCalls = refreshMax
	}
	deps := depsWith(g, fixtureHerdr{})
	deps.History = cache
	deps.HistoryRefresh = refresh
	doc, err := Run(context.Background(), deps, cfg, []string{"acme/widgets"}, now)
	if err != nil {
		t.Fatal(err)
	}
	got := doc.PRs[0].TeamReviewSuggestions
	if len(got) != 1 || got[0].CoveredBy == nil || *got[0].CoveredBy != "someone" {
		t.Fatalf("suggestions = %+v, want the team covered by someone", got)
	}
	return g, doc
}

func TestRunTeamCoverSpareBudgetRefreshesNearestHistory(t *testing.T) {
	t.Parallel()

	// Snapshot and members take 2 calls. Two calls remain, one path per
	// batch, so the two entries nearest expiry are refreshed and the cap holds.
	const maxCalls = 4
	const spare = 2
	clock, cache, order, version := historyRefreshFixture(t)
	g, doc := runCoveredHistoryRound(t, cache, clock, order, maxCalls, 1, true, 0)
	if g.coverCalls != maxCalls {
		t.Fatalf("calls = %d, want exactly the cap of %d", g.coverCalls, maxCalls)
	}
	if g.historyCalls != 1 || !slices.Equal(g.historyPaths[0], order) {
		t.Fatalf("history calls = %d paths = %#v, want one batched refresh, nearest first %v", g.historyCalls, g.historyPaths, order)
	}
	for i, path := range order {
		got, ok := cache.PathHistory("acme/widgets", "main", path, version)
		if !ok {
			t.Fatalf("%s missing after the round", path)
		}
		want := "old"
		if i < spare {
			want = "new"
		}
		if len(got.Authors) != 1 || got.Authors[0] != want {
			t.Fatalf("%s authors = %v, want %s", path, got.Authors, want)
		}
	}
	if !strings.Contains(strings.Join(doc.TeamCoverNotes, "\n"), "refresh 2") {
		t.Fatalf("notes = %q, want the refresh count", doc.TeamCoverNotes)
	}
}

func TestRunTeamCoverScopedRunSkipsHistoryRefresh(t *testing.T) {
	t.Parallel()

	// A single-PR scan has spare budget and entries near expiry, and
	// still refetches nothing. RunTargets is that scan.
	clock, cache, order, version := historyRefreshFixture(t)
	g := teamCoverGH(map[string]memberCall{
		"acme/foo": {members: []gh.TeamMember{{Login: "someone", Type: "User"}, {Login: "carol", Type: "User"}}},
	})
	g.view = map[string]viewResult{"acme/widgets#1": {item: teamPR(1)}}
	cfg := teamCoverCfg()
	cfg.TeamCoverSignals = []string{"history"}
	cfg.TeamCoverMaxCalls = 40
	cfg.TeamCoverHistoryTTL = 6 * time.Hour
	deps := depsWith(g, fixtureHerdr{})
	deps.History = cache
	deps.HistoryRefresh = true
	doc, err := RunTargets(context.Background(), deps, cfg, []Target{{Repo: "acme/widgets", Number: 1}}, clock)
	if err != nil {
		t.Fatal(err)
	}
	if g.historyCalls != 0 {
		t.Fatalf("history calls = %d paths = %#v, want no early refresh", g.historyCalls, g.historyPaths)
	}
	for _, path := range order {
		got, ok := cache.PathHistory("acme/widgets", "main", path, version)
		if !ok || len(got.Authors) != 1 || got.Authors[0] != "old" {
			t.Fatalf("%s = %+v, %v; want the stored history left as it was", path, got, ok)
		}
	}
	if !strings.Contains(strings.Join(doc.TeamCoverNotes, "\n"), "refresh 0") {
		t.Fatalf("notes = %q, want refresh 0", doc.TeamCoverNotes)
	}
}

func TestRunTeamCoverRefreshCapLimitsSpareBudget(t *testing.T) {
	t.Parallel()

	// The covered PR leaves far more than the refresh cap. Only the cap's
	// worth of nearest entries is refetched, and those calls count.
	const refreshMax = 2
	clock, cache, order, version := historyRefreshFixture(t)
	g, doc := runCoveredHistoryRound(t, cache, clock, order, 40, 1, true, refreshMax)
	if g.historyCalls != 1 || !slices.Equal(g.historyPaths[0], order) {
		t.Fatalf("history calls = %d paths = %#v, want one batched refresh, nearest first %v", g.historyCalls, g.historyPaths, order)
	}
	if g.coverCalls != 2+refreshMax {
		t.Fatalf("calls = %d, want the two setup calls plus the refresh cap", g.coverCalls)
	}
	for i, path := range order {
		got, ok := cache.PathHistory("acme/widgets", "main", path, version)
		if !ok {
			t.Fatalf("%s missing after the round", path)
		}
		want := "old"
		if i < refreshMax {
			want = "new"
		}
		if len(got.Authors) != 1 || got.Authors[0] != want {
			t.Fatalf("%s authors = %v, want %s", path, got.Authors, want)
		}
	}
	if !strings.Contains(strings.Join(doc.TeamCoverNotes, "\n"), "refresh 2") {
		t.Fatalf("notes = %q, want the refresh count", doc.TeamCoverNotes)
	}
}

func TestRunTeamCoverNoSpareBudgetSkipsHistoryRefresh(t *testing.T) {
	t.Parallel()

	// The covered PR uses the whole cap on its snapshot and member lookup.
	const maxCalls = 2
	clock, cache, order, version := historyRefreshFixture(t)
	g, _ := runCoveredHistoryRound(t, cache, clock, order, maxCalls, 1, true, 0)
	if g.coverCalls != maxCalls {
		t.Fatalf("calls = %d, want the cap of %d with nothing past it", g.coverCalls, maxCalls)
	}
	if g.historyCalls != 0 {
		t.Fatalf("history calls = %d paths = %#v, want no early refresh", g.historyCalls, g.historyPaths)
	}
	for _, path := range order {
		got, ok := cache.PathHistory("acme/widgets", "main", path, version)
		if !ok || len(got.Authors) != 1 || got.Authors[0] != "old" {
			t.Fatalf("%s = %+v, %v; want the stored history left as it was", path, got, ok)
		}
	}
}

func TestRefreshGroupsDoNotSkipANearerRepo(t *testing.T) {
	t.Parallel()

	got := refreshGroups([]refreshPath{
		{repo: "acme/a", ref: "main", path: "near.go"},
		{repo: "acme/b", ref: "main", path: "mid.go"},
		{repo: "acme/a", ref: "main", path: "far.go"},
		{repo: "acme/a", ref: "main", path: "also-far.go"},
	})
	want := []historyGroup{
		{repo: "acme/a", base: "main", paths: []string{"near.go"}},
		{repo: "acme/b", base: "main", paths: []string{"mid.go"}},
		{repo: "acme/a", base: "main", paths: []string{"far.go", "also-far.go"}},
	}
	if len(got) != len(want) {
		t.Fatalf("groups = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i].repo != want[i].repo || got[i].base != want[i].base || !slices.Equal(got[i].paths, want[i].paths) {
			t.Fatalf("group %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestRunTeamCoverSummaryNote(t *testing.T) {
	t.Parallel()

	g, doc, _ := historyRound(t, &mapHistoryCache{entries: map[string]gh.PathHistory{}}, "h", "base1")
	want := fmt.Sprintf("team-cover: paths 2/2 need history (0 hits); team members 0 hits/1 calls; files 0/2; reviews 0/2; refresh 0; calls %d (cap 40)", g.coverCalls)
	if !slices.Equal(doc.TeamCoverNotes, []string{want}) {
		t.Fatalf("notes = %q, want %q", doc.TeamCoverNotes, want)
	}
	for _, warning := range doc.Warnings {
		if strings.Contains(warning, "need history") {
			t.Fatalf("warnings = %q, want the summary only in the round output", doc.Warnings)
		}
	}
}

func TestRunTeamCoverRanksWithPartialHistory(t *testing.T) {
	t.Parallel()

	cache := &mapHistoryCache{entries: map[string]gh.PathHistory{}}
	paths := manyPaths(5)
	// The first round stores the history of four paths.
	historyCapRound(t, cache, paths[:4], paths[0], 40)
	// Snapshot, members and files use the cap of 3; the fifth path waits.
	_, doc := historyCapRound(t, cache, paths, paths[0], 3)
	if !slices.Contains(doc.TeamCoverNotes, "team-cover: call cap 3 reached during history; 1 paths deferred") {
		t.Fatalf("notes = %q, want the cap line", doc.TeamCoverNotes)
	}
	got := doc.PRs[0].TeamReviewSuggestions
	want := []string{"authored 1 recent change", "history partial (1 of 5 paths deferred)"}
	if len(got) != 1 || got[0].UncoveredReason != "" || len(got[0].Suggest) != 1 ||
		got[0].Suggest[0].Login != "carol" || !slices.Equal(got[0].Suggest[0].Reasons, want) {
		t.Fatalf("suggestions = %+v, want carol with %q", got, want)
	}
}

func TestRunTeamCoverAllHistoryDeferredSkipsPR(t *testing.T) {
	t.Parallel()

	paths := manyPaths(5)
	_, doc := historyCapRound(t, &mapHistoryCache{entries: map[string]gh.PathHistory{}}, paths, paths[0], 3)
	assertSkipped(t, doc.PRs[0].TeamReviewSuggestions, "skipped: call cap", "acme/foo")
}

// assertTeamsExplained checks that every requested team of each PR, not
// skip-listed, has exactly one entry with a cover, a suggestion, an error
// or a reason.
func assertTeamsExplained(t *testing.T, cfg config.Config, doc Document) {
	t.Helper()
	for _, pr := range doc.PRs {
		org, _, _ := splitRepo(pr.Repo)
		teams, _ := teamRequests(pr.ReviewRequests, org, cfg.TeamCoverSkipTeams)
		if len(pr.TeamReviewSuggestions) != len(teams) {
			t.Fatalf("%s#%d entries = %+v, want one for each of %q", pr.Repo, pr.Number, pr.TeamReviewSuggestions, teams)
		}
		for _, team := range teams {
			n := 0
			for _, item := range pr.TeamReviewSuggestions {
				if item.Team != team {
					continue
				}
				n++
				if item.CoveredBy == nil && len(item.Suggest) == 0 && item.Error == "" && item.UncoveredReason == "" {
					t.Fatalf("%s#%d %s entry = %+v, want a cover, suggestion, error or reason", pr.Repo, pr.Number, team, item)
				}
			}
			if n != 1 {
				t.Fatalf("%s#%d %s entries = %d, want 1", pr.Repo, pr.Number, team, n)
			}
		}
	}
}

func TestRunTeamCoverExplainsEveryTeam(t *testing.T) {
	t.Parallel()

	twoMembers := []gh.TeamMember{{Login: "bob", Type: "User"}, {Login: "carol", Type: "User"}}
	cases := []struct {
		name  string
		setup func(g *scriptGH, cfg *config.Config)
	}{
		{"call cap", func(g *scriptGH, cfg *config.Config) {
			g.list["acme/widgets"] = listResult{prs: []gh.PRListItem{teamPRSlug(1, "foo", "bar"), teamPR(2)}}
			cfg.TeamCoverMaxCalls = 2
		}},
		{"history cap", func(g *scriptGH, cfg *config.Config) {
			g.files = map[string][]string{"acme/widgets#1": manyPaths(5)}
			cfg.TeamCoverSignals = []string{"history"}
			cfg.TeamCoverMaxCalls = 3
		}},
		{"rate limit", func(g *scriptGH, _ *config.Config) {
			g.list["acme/widgets"] = listResult{prs: []gh.PRListItem{teamPR(1), teamPR(2)}}
			g.snapshots = map[string]snapResult{
				"acme/widgets#1": {err: fmt.Errorf("%w: secondary rate limit", gh.ErrRateLimited)},
			}
		}},
		{"review snapshot error", func(g *scriptGH, _ *config.Config) {
			g.snapshots = map[string]snapResult{"acme/widgets#1": {err: errors.New("HTTP 500")}}
		}},
		{"member error", func(g *scriptGH, _ *config.Config) {
			g.members["acme/foo"] = memberCall{err: errors.New("HTTP 404")}
		}},
		{"all excluded", func(g *scriptGH, _ *config.Config) {
			g.members["acme/foo"] = memberCall{members: []gh.TeamMember{{Login: "alice", Type: "User"}}}
		}},
		{"no members", func(g *scriptGH, _ *config.Config) {
			g.members["acme/foo"] = memberCall{members: []gh.TeamMember{}}
		}},
		{"skip-listed team", func(g *scriptGH, cfg *config.Config) {
			g.list["acme/widgets"] = listResult{prs: []gh.PRListItem{teamPRSlug(1, "foo", "bar")}}
			cfg.TeamCoverSkipTeams = []string{"acme/bar"}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := teamCoverGH(map[string]memberCall{
				"acme/foo": {members: twoMembers},
				"acme/bar": {members: twoMembers},
			})
			cfg := teamCoverCfg()
			tc.setup(g, &cfg)
			doc, err := Run(context.Background(), depsWith(g, fixtureHerdr{}), cfg, []string{"acme/widgets"}, fixtureNow)
			if err != nil {
				t.Fatal(err)
			}
			assertTeamsExplained(t, cfg, doc)
		})
	}
}

func TestExplainTeamsFillsAGap(t *testing.T) {
	t.Parallel()

	cfg := teamCoverCfg()
	cfg.TeamCoverSkipTeams = []string{"acme/skip"}
	reason := "no members"
	doc := Document{PRs: []PR{
		{Repo: "acme/widgets", Number: 1, ReviewRequests: []string{"User:someone", "Team:foo", "Team:skip"}},
		{Repo: "acme/widgets", Number: 2, ReviewRequests: []string{"Team:foo", "Team:bar"}, TeamReviewSuggestions: []TeamReviewSuggestion{
			{Team: "acme/foo", Suggest: []SuggestedReviewer{}, UncoveredReason: reason},
		}},
		{Repo: "acme/widgets", Number: 3, ReviewRequests: []string{"User:someone"}},
	}}
	explainTeams(cfg, &doc)
	assertTeamsExplained(t, cfg, doc)
	gap := TeamReviewSuggestion{Suggest: []SuggestedReviewer{}, UncoveredReason: "not evaluated this round"}
	want := [][]TeamReviewSuggestion{
		{withTeam(gap, "acme/foo")},
		{{Team: "acme/foo", Suggest: []SuggestedReviewer{}, UncoveredReason: reason}, withTeam(gap, "acme/bar")},
		nil,
	}
	for i, pr := range doc.PRs {
		if !reflect.DeepEqual(pr.TeamReviewSuggestions, want[i]) {
			t.Fatalf("PR %d entries = %+v, want %+v", pr.Number, pr.TeamReviewSuggestions, want[i])
		}
	}
	if countSubstr(doc.Warnings, "not evaluated this round") != 2 {
		t.Fatalf("warnings = %q, want one for each gap", doc.Warnings)
	}
}

func withTeam(item TeamReviewSuggestion, team string) TeamReviewSuggestion {
	item.Team = team
	return item
}
