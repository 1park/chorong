package ghlimit

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestPointsBudgetWaitsForWindow(t *testing.T) {
	clock := newFakeClock()
	l, sink := newLimiter(t, clock)
	l.Config.PointsPerMin = 10
	var starts []time.Time
	run := func(context.Context) (Result, error) {
		starts = append(starts, clock.Now())
		return Result{}, nil
	}
	for range 11 {
		if _, err := l.Run(context.Background(), strings.Fields("api repos/o/r"), run); err != nil {
			t.Fatal(err)
		}
	}
	if gap := starts[9].Sub(starts[0]); gap >= time.Second {
		t.Fatalf("the 10th call waited %v; it fits the budget", gap)
	}
	if gap := starts[10].Sub(starts[0]); gap < time.Minute || gap > time.Minute+time.Second {
		t.Fatalf("the 11th call started %v after the first, want about 1m", gap)
	}
	entries := sink.Entries()
	if len(entries) != 1 || entries[0].Reason != ReasonPointsBudget || entries[0].WaitMS < 59000 {
		t.Fatalf("log = %+v, want one points_budget wait", entries)
	}
}

func TestPointsBudgetIsSharedAcrossLimiters(t *testing.T) {
	clock := newFakeClock()
	a, _ := newLimiter(t, clock)
	a.Config.PointsPerMin = 5
	b := &Limiter{Dir: a.Dir, Config: a.Config, Now: clock.Now, Sleep: clock.Sleep}
	run := func(context.Context) (Result, error) { return Result{}, nil }
	if _, err := a.Run(context.Background(), strings.Fields("pr merge 1"), run); err != nil {
		t.Fatal(err)
	}
	before := clock.Now()
	if _, err := b.Run(context.Background(), strings.Fields("pr view 1"), run); err != nil {
		t.Fatal(err)
	}
	if waited := clock.Now().Sub(before); waited < 59*time.Second {
		t.Fatalf("second limiter waited %v after a 5-point mutation, want about 1m", waited)
	}
}

func TestGraphQLTimeBudget(t *testing.T) {
	clock := newFakeClock()
	l, sink := newLimiter(t, clock)
	l.Config.GraphQLTimePerMin = 2 * time.Second
	var starts []time.Time
	run := func(context.Context) (Result, error) {
		starts = append(starts, clock.Now())
		clock.Sleep(1500 * time.Millisecond)
		return Result{}, nil
	}
	args := []string{"api", "graphql", "-f", "query={ viewer { login } }"}
	for range 2 {
		if _, err := l.Run(context.Background(), args, run); err != nil {
			t.Fatal(err)
		}
	}
	if gap := starts[1].Sub(starts[0]); gap < time.Minute {
		t.Fatalf("second GraphQL call started %v after the first, want it to wait for the window", gap)
	}
	entries := sink.Entries()
	if len(entries) != 1 || entries[0].Reason != ReasonGraphQLTimeBudget {
		t.Fatalf("log = %+v, want one graphql_time_budget wait", entries)
	}

	// REST calls do not count against the GraphQL time budget.
	before := clock.Now()
	for range 3 {
		if _, err := l.Run(context.Background(), strings.Fields("api repos/o/r"), run); err != nil {
			t.Fatal(err)
		}
	}
	if took := clock.Now().Sub(before); took != 3*1500*time.Millisecond {
		t.Fatalf("REST calls took %v, want no budget wait", took)
	}
}

func TestZeroDisablesBudgets(t *testing.T) {
	clock := newFakeClock()
	l, _ := newLimiter(t, clock)
	l.Config.PointsPerMin = 0
	l.Config.GraphQLTimePerMin = 0
	run := func(context.Context) (Result, error) {
		clock.Sleep(10 * time.Second)
		return Result{}, nil
	}
	for range 3000 / 100 {
		if _, err := l.Run(context.Background(), strings.Fields("pr view 1"), run); err != nil {
			t.Fatal(err)
		}
	}
	for _, d := range clock.slept {
		if d != 10*time.Second {
			t.Fatalf("slept %v outside the calls; budgets are off", d)
		}
	}
}

func TestBudgetConfigFromEnv(t *testing.T) {
	cfg, err := ConfigFromEnv(func(string) string { return "" })
	if err != nil || cfg.PointsPerMin != 1500 || cfg.SearchPerMin != 20 || cfg.SearchMinGap != 3*time.Second || cfg.GraphQLTimePerMin != 40*time.Second {
		t.Fatalf("defaults = %+v, %v", cfg, err)
	}
	env := map[string]string{EnvPointsPerMin: "0", EnvGraphQLSecsPerMin: "2.5", EnvSearchMinGap: "1500ms"}
	cfg, err = ConfigFromEnv(func(k string) string { return env[k] })
	if err != nil || cfg.PointsPerMin != 0 || cfg.GraphQLTimePerMin != 2500*time.Millisecond || cfg.SearchMinGap != 1500*time.Millisecond {
		t.Fatalf("cfg = %+v, %v", cfg, err)
	}
	for _, tc := range []struct {
		name    string
		env     map[string]string
		wantGap time.Duration
	}{
		{"explicit zero disables spacing", map[string]string{EnvSearchMinGap: "0"}, 0},
		{"numeric seconds", map[string]string{EnvSearchMinGap: "2.5"}, 2500 * time.Millisecond},
		{"derived from lower SearchPerMin", map[string]string{EnvSearchPerMin: "10"}, 6 * time.Second},
		{"derived zero when SearchPerMin is zero", map[string]string{EnvSearchPerMin: "0"}, 0},
		{"explicit gap overrides SearchPerMin zero", map[string]string{EnvSearchPerMin: "0", EnvSearchMinGap: "2s"}, 2 * time.Second},
		{"explicit zero overrides derived gap", map[string]string{EnvSearchPerMin: "10", EnvSearchMinGap: "0"}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ConfigFromEnv(func(k string) string { return tc.env[k] })
			if err != nil {
				t.Fatalf("ConfigFromEnv(%v) error = %v", tc.env, err)
			}
			if got.SearchMinGap != tc.wantGap {
				t.Fatalf("SearchMinGap = %v, want %v", got.SearchMinGap, tc.wantGap)
			}
		})
	}
	for _, bad := range []map[string]string{
		{EnvPointsPerMin: "-1"},
		{EnvPointsPerMin: "x"},
		{EnvGraphQLSecsPerMin: "-3"},
		{EnvSearchPerMin: "-1"},
		{EnvSearchMinGap: "-1s"},
		{EnvSearchMinGap: "bogus"},
		{EnvPaginateTimeout: "-1s"},
	} {
		if _, err := ConfigFromEnv(func(k string) string { return bad[k] }); err == nil {
			t.Errorf("ConfigFromEnv(%v) accepted a bad value", bad)
		}
	}
}

func TestSearchBudgetWaitsForWindow(t *testing.T) {
	clock := newFakeClock()
	l, sink := newLimiter(t, clock)
	l.Config.SearchPerMin = 2
	l.Config.SearchMinGap = 0
	l.Config.PointsPerMin = 100
	var starts []time.Time
	run := func(context.Context) (Result, error) {
		starts = append(starts, clock.Now())
		return Result{}, nil
	}
	// Two search calls fit (REST + GraphQL search share the search budget).
	if _, err := l.Run(context.Background(), []string{"api", "search/issues?q=is:open"}, run); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Run(context.Background(), []string{"api", "graphql", "-f", "query={ search(query: \"x\", type: ISSUE, first: 1) { issueCount } }"}, run); err != nil {
		t.Fatal(err)
	}
	// A non-search call does NOT draw from the search budget.
	if _, err := l.Run(context.Background(), []string{"api", "repos/o/r"}, run); err != nil {
		t.Fatal(err)
	}
	if gap := starts[2].Sub(starts[0]); gap >= time.Second {
		t.Fatalf("non-search call waited %v; search budget must only throttle search", gap)
	}
	// A 3rd search call must wait for the 60s window.
	if _, err := l.Run(context.Background(), []string{"search", "prs", "--author", "@me"}, run); err != nil {
		t.Fatal(err)
	}
	if gap := starts[3].Sub(starts[0]); gap < time.Minute {
		t.Fatalf("3rd search call started %v after the 1st, want >= 1m", gap)
	}
	entries := sink.Entries()
	if len(entries) != 1 || entries[0].Reason != ReasonSearchBudget {
		t.Fatalf("log = %+v, want one search_budget wait", entries)
	}
}

func TestSearchBudgetPaginateChargesPages(t *testing.T) {
	clock := newFakeClock()
	l, _ := newLimiter(t, clock)
	l.Config.SearchPerMin = 4
	l.Config.PointsPerMin = 100

	// A 4-page paginated search exhausts the SearchPerMin=4 budget in one call.
	if _, err := l.Run(context.Background(), []string{"api", "--paginate", "search/issues?q=x"}, func(context.Context) (Result, error) {
		out := `{"items":[1]}{"items":[2]}{"items":[3]}{"items":[4]}`
		return Result{Stdout: []byte(out), StdoutKept: true, StdoutLen: int64(len(out))}, nil
	}); err != nil {
		t.Fatal(err)
	}
	before := clock.Now()
	if _, err := l.Run(context.Background(), []string{"search", "prs", "--author", "@me"}, func(context.Context) (Result, error) {
		return Result{}, nil
	}); err != nil {
		t.Fatal(err)
	}
	if waited := clock.Now().Sub(before); waited < 59*time.Second {
		t.Fatalf("next search waited %v after 4-page paginated search, want ~1m", waited)
	}
}

func TestSearchSpacingSpreadsBurst(t *testing.T) {
	clock := newFakeClock()
	base, sink := newLimiter(t, clock)
	base.Config.SearchPerMin = 20
	base.Config.SearchMinGap = 3 * time.Second

	limiters := []*Limiter{base}
	for range 3 {
		limiters = append(limiters, &Limiter{
			Dir:    base.Dir,
			Config: base.Config,
			Now:    clock.Now,
			Sleep:  clock.Sleep,
			Log:    sink.Log,
		})
	}
	searchCalls := [][]string{
		{"api", "search/issues?q=is:open"},
		{"search", "prs", "--author", "@me"},
		{"api", "graphql", "-f", `query={ search(query: "is:pr", type: ISSUE, first: 1) { issueCount } }`},
		{"api", "/search/code?q=foo"},
	}

	var starts []time.Time
	run := func(context.Context) (Result, error) {
		starts = append(starts, clock.Now())
		return Result{}, nil
	}
	for i := range 8 {
		l := limiters[i%len(limiters)]
		args := searchCalls[i%len(searchCalls)]
		if _, err := l.Run(context.Background(), args, run); err != nil {
			t.Fatalf("call %d: %v", i, err)
		}
	}
	if len(starts) != 8 {
		t.Fatalf("completed %d search calls, want 8", len(starts))
	}
	for i := 1; i < len(starts); i++ {
		if gap := starts[i].Sub(starts[i-1]); gap < 3*time.Second {
			t.Fatalf("gap between search %d and %d = %v, want >= 3s", i-1, i, gap)
		}
	}
	entries := sink.Entries()
	if len(entries) != 7 {
		t.Fatalf("wait log entries = %d (%+v), want 7", len(entries), entries)
	}
	for i, e := range entries {
		if e.Reason != ReasonSearchSpacing || e.WaitMS < 3000 {
			t.Errorf("entry %d = %+v, want reason=%q waitMs>=3000", i, e, ReasonSearchSpacing)
		}
	}
}

func TestSearchSpacingConcurrentCallers(t *testing.T) {
	dir := t.TempDir()
	sink := &logSink{}
	const (
		n   = 8
		gap = 80 * time.Millisecond
	)
	cfg := DefaultConfig()
	cfg.SearchPerMin = 20
	cfg.SearchMinGap = gap

	ready := make(chan struct{})
	var (
		wg   sync.WaitGroup
		errs = make([]error, n)
	)
	for i := range n {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			l := &Limiter{Dir: dir, Config: cfg, Log: sink.Log}
			<-ready
			_, errs[idx] = l.Run(context.Background(), []string{"search", "prs", "--author", "@me"}, func(context.Context) (Result, error) {
				return Result{}, nil
			})
		}(i)
	}
	close(ready)
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("caller %d failed: %v", i, err)
		}
	}

	raw, err := os.ReadFile(filepath.Join(dir, "budget.json"))
	if err != nil {
		t.Fatalf("read budget.json: %v", err)
	}
	var state budgetState
	if err := json.Unmarshal(raw, &state); err != nil {
		t.Fatalf("unmarshal budget.json: %v", err)
	}
	var searchStarts []int64
	for _, c := range state.Calls {
		if c.Search > 0 {
			searchStarts = append(searchStarts, c.Start)
		}
	}
	if len(searchStarts) != n {
		t.Fatalf("recorded %d search calls, want %d", len(searchStarts), n)
	}
	slices.Sort(searchStarts)
	for i := 1; i < len(searchStarts); i++ {
		d := time.Duration(searchStarts[i] - searchStarts[i-1])
		if d < gap {
			t.Fatalf("search %d and %d spaced by %v, want >= %v", i-1, i, d, gap)
		}
	}

	entries := sink.Entries()
	if len(entries) == 0 {
		t.Fatal("expected search_spacing entries in wait log, got none")
	}
	for _, e := range entries {
		if !strings.Contains(e.Reason, ReasonSearchSpacing) {
			t.Errorf("wait log entry %+v missing reason %q", e, ReasonSearchSpacing)
		}
		if strings.Count(e.Reason, ReasonSearchSpacing) > 1 {
			t.Errorf("wait log entry %+v repeated reason %q", e, ReasonSearchSpacing)
		}
	}
}

func TestSearchSpacingDoesNotDelayNonSearch(t *testing.T) {
	clock := newFakeClock()
	l, sink := newLimiter(t, clock)
	l.Config.SearchMinGap = 5 * time.Second

	var starts []time.Time
	run := func(context.Context) (Result, error) {
		starts = append(starts, clock.Now())
		return Result{}, nil
	}
	if _, err := l.Run(context.Background(), []string{"search", "prs"}, run); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"api", "repos/o/r"},
		{"pr", "view", "1"},
		{"api", "graphql", "-f", "query={ viewer { login } }"},
	} {
		if _, err := l.Run(context.Background(), args, run); err != nil {
			t.Fatalf("Run(%v): %v", args, err)
		}
	}
	for i := 1; i < len(starts); i++ {
		if gap := starts[i].Sub(starts[0]); gap != 0 {
			t.Fatalf("non-search call %d delayed by %v, want 0", i, gap)
		}
	}
	if entries := sink.Entries(); len(entries) != 0 {
		t.Fatalf("unexpected wait log entries for non-search calls: %+v", entries)
	}

	// Verify a search caller waiting on search_spacing does not hold the slot lock,
	// so a concurrent non-search call completes immediately even with MaxConcurrent=1.
	dir := t.TempDir()
	inSpacing := make(chan struct{})
	resumeSpacing := make(chan struct{})
	var closeOnce sync.Once
	cfg := DefaultConfig()
	cfg.MaxConcurrent = 1
	cfg.SearchMinGap = 5 * time.Second

	l1 := &Limiter{
		Dir:    dir,
		Config: cfg,
		Sleep: func(d time.Duration) {
			if d >= time.Second {
				closeOnce.Do(func() { close(inSpacing) })
				<-resumeSpacing
			}
		},
	}
	if _, err := l1.Run(context.Background(), []string{"search", "prs"}, func(context.Context) (Result, error) {
		return Result{}, nil
	}); err != nil {
		t.Fatal(err)
	}

	ctx1, cancel1 := context.WithCancel(context.Background())
	defer cancel1()

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, _ = l1.Run(ctx1, []string{"search", "prs"}, func(context.Context) (Result, error) {
			return Result{}, nil
		})
	}()

	select {
	case <-inSpacing:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for search_spacing sleep")
	}

	l2 := &Limiter{Dir: dir, Config: cfg}
	done := make(chan error, 1)
	go func() {
		_, err := l2.Run(context.Background(), []string{"pr", "view", "1"}, func(context.Context) (Result, error) {
			return Result{}, nil
		})
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("concurrent non-search call failed: %v", err)
		}
	case <-time.After(2 * time.Second):
		cancel1()
		close(resumeSpacing)
		t.Fatal("non-search call blocked while another caller waited for search_spacing")
	}
	cancel1()
	close(resumeSpacing)
	wg.Wait()
}

func TestSearchSpacingZeroDisablesSpacing(t *testing.T) {
	clock := newFakeClock()
	l, sink := newLimiter(t, clock)
	l.Config.SearchPerMin = 20
	l.Config.SearchMinGap = 0

	var starts []time.Time
	run := func(context.Context) (Result, error) {
		starts = append(starts, clock.Now())
		return Result{}, nil
	}
	for range 8 {
		if _, err := l.Run(context.Background(), []string{"search", "prs"}, run); err != nil {
			t.Fatal(err)
		}
	}
	if gap := starts[7].Sub(starts[0]); gap != 0 {
		t.Fatalf("8 search calls with SearchMinGap=0 spanned %v, want 0", gap)
	}
	if entries := sink.Entries(); len(entries) != 0 {
		t.Fatalf("log = %+v, want no wait entries when SearchMinGap=0", entries)
	}
}

func TestSearchSpacingStandaloneAndBeyondWindow(t *testing.T) {
	clock := newFakeClock()
	l, sink := newLimiter(t, clock)
	l.Config.PointsPerMin = 0
	l.Config.SearchPerMin = 0
	l.Config.GraphQLTimePerMin = 0
	l.Config.SearchMinGap = 90 * time.Second

	var starts []time.Time
	run := func(context.Context) (Result, error) {
		starts = append(starts, clock.Now())
		return Result{}, nil
	}
	for range 2 {
		if _, err := l.Run(context.Background(), []string{"api", "search/issues?q=x"}, run); err != nil {
			t.Fatal(err)
		}
	}
	if gap := starts[1].Sub(starts[0]); gap != 90*time.Second {
		t.Fatalf("2nd search started %v after 1st, want 90s", gap)
	}
	entries := sink.Entries()
	if len(entries) != 1 || entries[0].Reason != ReasonSearchSpacing || entries[0].WaitMS != 90000 {
		t.Fatalf("log = %+v, want one 90000ms search_spacing wait", entries)
	}
}
