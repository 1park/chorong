package cli

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/chorong-sh/chorong/factory/internal/source"
	"github.com/chorong-sh/chorong/factory/internal/store"
)

func pinNowUTC(t *testing.T, now time.Time) {
	t.Helper()
	prev := nowUTC
	nowUTC = func() time.Time { return now }
	t.Cleanup(func() { nowUTC = prev })
}

func deferredFixture(t *testing.T) (string, string) {
	t.Helper()
	cfgPath, dbPath := rankingFixture(t)
	date := func(y int, m time.Month, d int) *time.Time {
		v := time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
		return &v
	}
	later := rankItem("jira:acme", "PRJ-20", "Later", "Task", "To Do", "EPIC-A", "alice", 2, false, day1, []string{"agent-ready"})
	later.NotBefore = date(2026, 11, 10)
	soon := rankItem("jira:acme", "PRJ-21", "Sooner", "Task", "To Do", "EPIC-A", "alice", 2, false, day1, []string{"agent-ready"})
	soon.NotBefore = date(2026, 11, 2)
	past := rankItem("jira:acme", "PRJ-22", "Deferral passed", "Task", "To Do", "EPIC-A", "alice", 2, false, day1, []string{"agent-ready"})
	past.NotBefore = date(2026, 10, 31)
	seedDB(t, dbPath, func(st *store.Store) {
		if err := st.UpsertItems(context.Background(), "jira:acme", []source.Item{later, soon, past}); err != nil {
			t.Fatal(err)
		}
	})
	return cfgPath, dbPath
}

func TestNextDeferredSummary(t *testing.T) {
	cfgPath, dbPath := deferredFixture(t)
	cutoff := time.Date(2026, 11, 2, 0, 0, 0, 0, time.Local)

	// Before cutoff (cutoff - 1s): PRJ-21 (2026-11-02) and PRJ-20 (2026-11-10) are deferred.
	pinNowUTC(t, cutoff.Add(-time.Second))
	useHerdrGH(t, rankWorkspaces, rankTabs, rankPRs)
	stdout, stderr, code := runCmd(t, "next", "--config", cfgPath, "--db", dbPath)
	if code != ExitOK || stderr != "" {
		t.Fatalf("exit = %d, stderr = %s", code, stderr)
	}
	if strings.Contains(stdout, "PRJ-20") || strings.Contains(stdout, "PRJ-21") {
		t.Fatalf("deferred item listed as ready:\n%s", stdout)
	}
	if !strings.Contains(stdout, "PRJ-22") {
		t.Fatalf("item whose date passed is not ready:\n%s", stdout)
	}
	if !strings.HasSuffix(stdout, "2 deferred (earliest 2026-11-02); factory next --deferred lists them\n") {
		t.Fatalf("missing summary:\n%s", stdout)
	}

	// On cutoff: PRJ-21 (2026-11-02) becomes ready; only PRJ-20 remains deferred.
	pinNowUTC(t, cutoff)
	useHerdrGH(t, rankWorkspaces, rankTabs, rankPRs)
	stdout, stderr, code = runCmd(t, "next", "--config", cfgPath, "--db", dbPath)
	if code != ExitOK || stderr != "" {
		t.Fatalf("exit = %d, stderr = %s", code, stderr)
	}
	if !strings.Contains(stdout, "PRJ-21") || strings.Contains(stdout, "PRJ-20") {
		t.Fatalf("on cutoff ready items:\n%s", stdout)
	}
	if !strings.HasSuffix(stdout, "1 deferred (earliest 2026-11-10); factory next --deferred lists them\n") {
		t.Fatalf("on cutoff summary:\n%s", stdout)
	}

	// After later cutoff: all items are ready and no deferred summary is shown.
	pinNowUTC(t, time.Date(2026, 11, 10, 0, 0, 1, 0, time.Local))
	useHerdrGH(t, rankWorkspaces, rankTabs, rankPRs)
	stdout, stderr, code = runCmd(t, "next", "--config", cfgPath, "--db", dbPath)
	if code != ExitOK || stderr != "" {
		t.Fatalf("exit = %d, stderr = %s", code, stderr)
	}
	if !strings.Contains(stdout, "PRJ-20") || strings.Contains(stdout, "deferred") {
		t.Fatalf("after cutoff:\n%s", stdout)
	}
}

func TestNextDeferredListing(t *testing.T) {
	cfgPath, dbPath := deferredFixture(t)
	pinNowUTC(t, time.Date(2026, 11, 1, 12, 0, 0, 0, time.Local))
	useHerdrGH(t, rankWorkspaces, rankTabs, rankPRs)
	stdout, stderr, code := runCmd(t, "next", "--deferred", "--config", cfgPath, "--db", dbPath)
	if code != ExitOK || stderr != "" {
		t.Fatalf("exit = %d, stderr = %s", code, stderr)
	}
	lines := dataLines(stdout)
	if len(lines) != 2 || !strings.Contains(lines[0], "PRJ-21") || !strings.Contains(lines[0], "2026-11-02") ||
		!strings.Contains(lines[1], "PRJ-20") || !strings.Contains(lines[1], "2026-11-10") {
		t.Fatalf("listing:\n%s", stdout)
	}

	useHerdrGH(t, rankWorkspaces, rankTabs, rankPRs)
	stdout, _, code = runCmd(t, "next", "--deferred", "--json", "--config", cfgPath, "--db", dbPath)
	if code != ExitOK || !strings.Contains(stdout, `"notBefore": "2026-11-02"`) {
		t.Fatalf("json exit = %d:\n%s", code, stdout)
	}

	useHerdrGH(t, rankWorkspaces, rankTabs, rankPRs)
	stdout, _, code = runCmd(t, "next", "--explain", "PRJ-20", "--config", cfgPath, "--db", dbPath)
	if code != ExitOK || !strings.Contains(stdout, "FAIL not_before  deferred until 2026-11-10\n") {
		t.Fatalf("explain exit = %d:\n%s", code, stdout)
	}
}
