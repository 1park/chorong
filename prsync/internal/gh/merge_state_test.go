package gh

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func openPRViewJSON(node string) string {
	return `{"data":{"repository":{"pullRequest":` + node + `}}}`
}

func TestListOpenPRsMergeStateRefetch(t *testing.T) {
	t.Parallel()

	t.Run("search UNKNOWN and view BEHIND gives BEHIND", func(t *testing.T) {
		t.Parallel()
		mock := newGHMock()
		expectPRList(mock).WillSucceed(openPRSearchJSON(`{
			"number":123,
			"title":"[PROJ-123] Fix widget",
			"url":"https://github.com/acme/widgets/pull/123",
			"state":"OPEN",
			"baseRefName":"main",
			"headRefName":"fix-widget",
			"headRefOid":"abc123",
			"updatedAt":"2026-11-01T00:00:00Z",
			"mergeable":"UNKNOWN",
			"mergeStateStatus":"UNKNOWN"
		}`), 0).Once().Build()
		expectOpenPRView(t, mock, "acme/widgets", 123).WillSucceed(openPRViewJSON(`{
			"number":123,
			"title":"[PROJ-123] Fix widget",
			"url":"https://github.com/acme/widgets/pull/123",
			"state":"OPEN",
			"baseRefName":"main",
			"headRefName":"fix-widget",
			"headRefOid":"abc123",
			"updatedAt":"2026-11-01T00:00:00Z",
			"mergeable":"MERGEABLE",
			"mergeStateStatus":"BEHIND",
			"statusCheckRollup":{"contexts":{"nodes":[
				{"name":"ci","status":"COMPLETED","conclusion":"SUCCESS"}
			]}}
		}`), 0).Once().Build()

		client, probe := newProbedClient(t, mock)
		got, err := client.ListOpenPRs(probe.ctx(), "acme/widgets", "alice")
		if err != nil {
			t.Fatalf("ListOpenPRs() unexpected error: %v", err)
		}
		if len(got) != 1 {
			t.Fatalf("len(got) = %d, want 1", len(got))
		}
		if got[0].MergeStateStatus != "BEHIND" || got[0].Mergeable != "MERGEABLE" {
			t.Fatalf("got merge state = (%q, %q), want (BEHIND, MERGEABLE)", got[0].MergeStateStatus, got[0].Mergeable)
		}
		if len(got[0].StatusCheckRollup) != 1 || got[0].StatusCheckRollup[0].Name != "ci" {
			t.Fatalf("rollup = %+v, want ci from single-PR view", got[0].StatusCheckRollup)
		}
		if len(probe.waits) != 0 {
			t.Fatalf("waits = %v, want none", probe.waits)
		}
		if gotCalls := len(mock.Executions()); gotCalls != 2 {
			t.Fatalf("gh calls = %d, want 2 (search + single-PR view)", gotCalls)
		}
	})

	t.Run("empty search merge state triggers single-PR view", func(t *testing.T) {
		t.Parallel()
		mock := newGHMock()
		expectPRList(mock).WillSucceed(openPRSearchJSON(`{
			"number":42,
			"title":"[PROJ-42] Empty state",
			"state":"OPEN",
			"mergeable":"",
			"mergeStateStatus":""
		}`), 0).Once().Build()
		expectOpenPRView(t, mock, "acme/widgets", 42).WillSucceed(openPRViewJSON(`{
			"number":42,
			"title":"[PROJ-42] Empty state",
			"state":"OPEN",
			"mergeable":"CONFLICTING",
			"mergeStateStatus":"DIRTY",
			"statusCheckRollup":{"contexts":{"nodes":[]}}
		}`), 0).Once().Build()

		client, probe := newProbedClient(t, mock)
		got, err := client.ListOpenPRs(probe.ctx(), "acme/widgets", "alice")
		if err != nil {
			t.Fatalf("ListOpenPRs() unexpected error: %v", err)
		}
		if len(got) != 1 || got[0].Mergeable != "CONFLICTING" || got[0].MergeStateStatus != "DIRTY" {
			t.Fatalf("got = %+v, want CONFLICTING/DIRTY", got)
		}
		if len(probe.waits) != 0 {
			t.Fatalf("waits = %v, want none", probe.waits)
		}
	})

	t.Run("retries once after default delay when first view is still UNKNOWN", func(t *testing.T) {
		t.Parallel()
		mock := newGHMock()
		expectPRList(mock).WillSucceed(openPRSearchJSON(`{
			"number":123,
			"state":"OPEN",
			"mergeable":"UNKNOWN",
			"mergeStateStatus":"UNKNOWN"
		}`), 0).Once().Build()
		expectOpenPRView(t, mock, "acme/widgets", 123).WillSucceed(openPRViewJSON(`{
			"number":123,
			"state":"OPEN",
			"mergeable":"UNKNOWN",
			"mergeStateStatus":"UNKNOWN",
			"statusCheckRollup":{"contexts":{"nodes":[]}}
		}`), 0).Once().Build()
		expectOpenPRView(t, mock, "acme/widgets", 123).WillSucceed(openPRViewJSON(`{
			"number":123,
			"state":"OPEN",
			"mergeable":"MERGEABLE",
			"mergeStateStatus":"BEHIND",
			"statusCheckRollup":{"contexts":{"nodes":[]}}
		}`), 0).Once().Build()

		client, probe := newProbedClient(t, mock)
		got, err := client.ListOpenPRs(probe.ctx(), "acme/widgets", "alice")
		if err != nil {
			t.Fatalf("ListOpenPRs() unexpected error: %v", err)
		}
		if len(got) != 1 || got[0].MergeStateStatus != "BEHIND" || got[0].Mergeable != "MERGEABLE" {
			t.Fatalf("got = %+v, want BEHIND/MERGEABLE after retry", got)
		}
		if len(probe.waits) != 1 || probe.waits[0] != 5*time.Second {
			t.Fatalf("waits = %v, want [5s]", probe.waits)
		}
		if gotCalls := len(mock.Executions()); gotCalls != 3 {
			t.Fatalf("gh calls = %d, want 3 (search + 2 views)", gotCalls)
		}
	})

	t.Run("still UNKNOWN after retry keeps UNKNOWN and logs INFO with PR", func(t *testing.T) {
		t.Parallel()
		mock := newGHMock()
		expectPRList(mock).WillSucceed(openPRSearchJSON(`{
			"number":77,
			"state":"OPEN",
			"mergeable":"UNKNOWN",
			"mergeStateStatus":"UNKNOWN"
		}`), 0).Once().Build()
		expectOpenPRView(t, mock, "acme/widgets", 77).WillSucceed(openPRViewJSON(`{
			"number":77,
			"state":"OPEN",
			"mergeable":"UNKNOWN",
			"mergeStateStatus":"UNKNOWN",
			"statusCheckRollup":{"contexts":{"nodes":[]}}
		}`), 0).Times(2).Build()

		client, probe := newProbedClient(t, mock)
		client.WithMergeStateRetryDelay(2 * time.Second)
		got, err := client.ListOpenPRs(probe.ctx(), "acme/widgets", "alice")
		if err != nil {
			t.Fatalf("ListOpenPRs() unexpected error: %v", err)
		}
		if len(got) != 1 || got[0].Mergeable != "UNKNOWN" || got[0].MergeStateStatus != "UNKNOWN" {
			t.Fatalf("got = %+v, want UNKNOWN/UNKNOWN", got)
		}
		if len(probe.waits) != 1 || probe.waits[0] != 2*time.Second {
			t.Fatalf("waits = %v, want [2s]", probe.waits)
		}
		if !hasInfoLogForPR(t, probe.logs.String(), "acme/widgets", 77) {
			t.Fatalf("expected INFO log for acme/widgets#77, got:\n%s", probe.logs.String())
		}
	})

	t.Run("known values from search cause no extra single-PR view query", func(t *testing.T) {
		t.Parallel()
		mock := newGHMock()
		expectPRList(mock).WillSucceed(openPRSearchJSON(
			`{"number":1,"state":"OPEN","mergeable":"MERGEABLE","mergeStateStatus":"CLEAN"}`,
			`{"number":2,"state":"OPEN","mergeable":"MERGEABLE","mergeStateStatus":"BEHIND"}`,
			`{"number":3,"state":"OPEN","mergeable":"CONFLICTING","mergeStateStatus":"DIRTY"}`,
		), 0).Once().Build()
		expectStatusChecks(mock, 1, `{"statusCheckRollup":[]}`).Once().Build()
		expectStatusChecks(mock, 2, `{"statusCheckRollup":[]}`).Once().Build()
		expectStatusChecks(mock, 3, `{"statusCheckRollup":[]}`).Once().Build()

		client, probe := newProbedClient(t, mock)
		got, err := client.ListOpenPRs(probe.ctx(), "acme/widgets", "alice")
		if err != nil {
			t.Fatalf("ListOpenPRs() unexpected error: %v", err)
		}
		if len(got) != 3 {
			t.Fatalf("len(got) = %d, want 3", len(got))
		}
		if len(probe.waits) != 0 {
			t.Fatalf("waits = %v, want none", probe.waits)
		}
		for _, exec := range mock.Executions() {
			for _, arg := range exec.Args {
				if strings.Contains(arg, "pullRequest(number:$num)") {
					t.Fatalf("unexpected single-PR view query for known merge states: %v", exec.Args)
				}
			}
		}
	})

	t.Run("bounded by CallBudget rate limiter", func(t *testing.T) {
		t.Parallel()
		mock := newGHMock()
		expectPRList(mock).WillSucceed(openPRSearchJSON(`{
			"number":123,
			"state":"OPEN",
			"mergeable":"UNKNOWN",
			"mergeStateStatus":"UNKNOWN"
		}`), 0).Once().Build()

		client, probe := newProbedClient(t, mock)
		budget := NewCallBudget(1) // allows search only, refuses the re-fetch
		ctx := WithCallBudget(probe.ctx(), budget)
		_, err := client.ListOpenPRs(ctx, "acme/widgets", "alice")
		if !errors.Is(err, ErrCallCap) {
			t.Fatalf("ListOpenPRs() error = %v, want ErrCallCap", err)
		}
		if gotCalls := len(mock.Executions()); gotCalls != 1 {
			t.Fatalf("gh calls = %d, want 1", gotCalls)
		}
	})

	t.Run("stops cleanly when retry wait is canceled", func(t *testing.T) {
		t.Parallel()
		mock := newGHMock()
		expectPRList(mock).WillSucceed(openPRSearchJSON(`{
			"number":123,
			"state":"OPEN",
			"mergeable":"MERGEABLE",
			"mergeStateStatus":"UNKNOWN"
		}`), 0).Once().Build()
		expectOpenPRView(t, mock, "acme/widgets", 123).WillSucceed(openPRViewJSON(`{
			"number":123,
			"state":"OPEN",
			"mergeable":"MERGEABLE",
			"mergeStateStatus":"UNKNOWN",
			"statusCheckRollup":{"contexts":{"nodes":[]}}
		}`), 0).Once().Build()

		client, probe := newProbedClient(t, mock)
		client.sleep = func(context.Context, time.Duration) error {
			return context.Canceled
		}
		_, err := client.ListOpenPRs(probe.ctx(), "acme/widgets", "alice")
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("ListOpenPRs() error = %v, want context.Canceled", err)
		}
		if gotCalls := len(mock.Executions()); gotCalls != 2 {
			t.Fatalf("gh calls = %d, want 2", gotCalls)
		}
	})
}

func hasInfoLogForPR(t *testing.T, raw, repo string, number int) bool {
	t.Helper()
	for _, line := range strings.Split(strings.TrimSpace(raw), "\n") {
		if line == "" {
			continue
		}
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("decode log line %q: %v", line, err)
		}
		if rec["level"] != "INFO" {
			continue
		}
		if rec["repo"] != repo {
			continue
		}
		if n, ok := rec["pr"].(float64); ok && int(n) == number {
			return true
		}
	}
	return false
}
