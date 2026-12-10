package dispatch

import (
	"strings"
	"testing"
	"time"

	"github.com/chorong-sh/chorong/prsync/internal/config"
	"github.com/chorong-sh/chorong/prsync/internal/scan"
)

func TestEligibleSkipReasons(t *testing.T) {
	t.Parallel()

	cfg := config.Defaults()
	conflictsCfg := config.Defaults()
	conflictsCfg.DispatchCatchupWhen = config.DispatchCatchupWhenConflicts
	tests := []struct {
		name       string
		c          Candidate
		cfg        config.Config
		st         State
		rebase     bool
		merge      bool
		ciFix      bool
		force      bool
		want       string
		wantDetail string
	}{
		{
			name: "not found",
			c:    Candidate{Repo: "acme/missing", Number: 9},
			cfg:  cfg,
			want: ActionSkippedNotFound,
		},
		{
			name: "addressed",
			c:    Candidate{Repo: "acme/widgets", Number: 1, PR: prWith(func(p *scan.PR) { p.Unaddressed = false; p.BlockingComments = nil })},
			cfg:  cfg,
			want: ActionSkippedAddressed,
		},
		{
			name:   "rebase skips addressed gate",
			c:      Candidate{Repo: "acme/widgets", Number: 1, PR: prWith(func(p *scan.PR) { p.Unaddressed = false; p.BlockingComments = nil })},
			cfg:    cfg,
			rebase: true,
			want:   "",
		},
		{
			name:   "rebase still skips no tab",
			c:      Candidate{Repo: "acme/widgets", Number: 1, PR: prWith(func(p *scan.PR) { p.Unaddressed = false; p.Tab = nil })},
			cfg:    cfg,
			rebase: true,
			want:   ActionSkippedNoTab,
		},
		{
			name:   "rebase still skips draft",
			c:      Candidate{Repo: "acme/widgets", Number: 1, PR: prWith(func(p *scan.PR) { p.Unaddressed = false; p.IsDraft = true })},
			cfg:    cfg,
			rebase: true,
			want:   ActionSkippedDraft,
		},
		{
			name:  "ci-fix skips addressed gate",
			c:     Candidate{Repo: "acme/widgets", Number: 1, PR: prWith(func(p *scan.PR) { p.Unaddressed = false; p.BlockingComments = nil })},
			cfg:   cfg,
			ciFix: true,
			want:  "",
		},
		{
			name:  "ci-fix still skips no tab",
			c:     Candidate{Repo: "acme/widgets", Number: 1, PR: prWith(func(p *scan.PR) { p.Unaddressed = false; p.Tab = nil })},
			cfg:   cfg,
			ciFix: true,
			want:  ActionSkippedNoTab,
		},
		{
			name:  "ci-fix still skips draft",
			c:     Candidate{Repo: "acme/widgets", Number: 1, PR: prWith(func(p *scan.PR) { p.Unaddressed = false; p.IsDraft = true })},
			cfg:   cfg,
			ciFix: true,
			want:  ActionSkippedDraft,
		},
		{
			name:  "ci-fix not deduped by comment ids",
			c:     Candidate{Repo: "acme/widgets", Number: 123, PR: prWith(func(p *scan.PR) { p.Unaddressed = false; p.HeadSHA = "abc123" })},
			cfg:   cfg,
			st:    State{"acme/widgets#123": {DispatchedCommentIDs: []string{"PRRC_widget"}}},
			ciFix: true,
			want:  "",
		},
		{
			name:  "ci-fix not deduped by rebase head SHA",
			c:     Candidate{Repo: "acme/widgets", Number: 123, PR: prWith(func(p *scan.PR) { p.Unaddressed = false; p.HeadSHA = "abc123" })},
			cfg:   cfg,
			st:    State{"acme/widgets#123": {DispatchedHeadSHA: "abc123"}},
			ciFix: true,
			want:  "",
		},
		{
			name:       "ci-fix deduped by ci-fix SHA",
			c:          Candidate{Repo: "acme/widgets", Number: 123, PR: prWith(func(p *scan.PR) { p.Unaddressed = false; p.HeadSHA = "abc123" })},
			cfg:        cfg,
			st:         State{"acme/widgets#123": {DispatchedCIFixSHA: "abc123"}},
			ciFix:      true,
			want:       ActionSkippedDeduped,
			wantDetail: "recorded at abc123, ci_state=",
		},
		{
			name:  "ci-fix retries when still failing",
			c:     Candidate{Repo: "acme/widgets", Number: 123, PR: prWith(func(p *scan.PR) { p.Unaddressed = false; p.HeadSHA = "abc123"; p.CIState = "failing" })},
			cfg:   cfg,
			st:    State{"acme/widgets#123": {DispatchedCIFixSHA: "abc123"}},
			ciFix: true,
			want:  "",
		},
		{
			name:       "ci-fix still deduped when green",
			c:          Candidate{Repo: "acme/widgets", Number: 123, PR: prWith(func(p *scan.PR) { p.Unaddressed = false; p.HeadSHA = "abc123"; p.CIState = "green" })},
			cfg:        cfg,
			st:         State{"acme/widgets#123": {DispatchedCIFixSHA: "abc123"}},
			ciFix:      true,
			want:       ActionSkippedDeduped,
			wantDetail: "recorded at abc123, ci_state=green",
		},
		{
			name:  "ci-fix new head is not deduped when green",
			c:     Candidate{Repo: "acme/widgets", Number: 123, PR: prWith(func(p *scan.PR) { p.Unaddressed = false; p.HeadSHA = "fff000"; p.CIState = "green" })},
			cfg:   cfg,
			st:    State{"acme/widgets#123": {DispatchedCIFixSHA: "abc123"}},
			ciFix: true,
			want:  "",
		},
		{
			name:  "ci-fix new head pending is not deduped",
			c:     Candidate{Repo: "acme/widgets", Number: 123, PR: prWith(func(p *scan.PR) { p.Unaddressed = false; p.HeadSHA = "fff000"; p.CIState = "pending" })},
			cfg:   cfg,
			st:    State{"acme/widgets#123": {DispatchedCIFixSHA: "abc123"}},
			ciFix: true,
			want:  "",
		},
		{
			name:  "ci-fix new head none is not deduped",
			c:     Candidate{Repo: "acme/widgets", Number: 123, PR: prWith(func(p *scan.PR) { p.Unaddressed = false; p.HeadSHA = "fff000"; p.CIState = "none" })},
			cfg:   cfg,
			st:    State{"acme/widgets#123": {DispatchedCIFixSHA: "abc123"}},
			ciFix: true,
			want:  "",
		},
		{
			name:       "ci-fix same head pending stays deduped",
			c:          Candidate{Repo: "acme/widgets", Number: 123, PR: prWith(func(p *scan.PR) { p.Unaddressed = false; p.HeadSHA = "abc123"; p.CIState = "pending" })},
			cfg:        cfg,
			st:         State{"acme/widgets#123": {DispatchedCIFixSHA: "abc123"}},
			ciFix:      true,
			want:       ActionSkippedDeduped,
			wantDetail: "recorded at abc123, ci_state=pending",
		},
		{
			name:       "ci-fix same head unknown stays deduped",
			c:          Candidate{Repo: "acme/widgets", Number: 123, PR: prWith(func(p *scan.PR) { p.Unaddressed = false; p.HeadSHA = "abc123"; p.CIState = "unknown" })},
			cfg:        cfg,
			st:         State{"acme/widgets#123": {DispatchedCIFixSHA: "abc123"}},
			ciFix:      true,
			want:       ActionSkippedDeduped,
			wantDetail: "recorded at abc123, ci_state=unknown",
		},
		{
			name:       "ci-fix same head none stays deduped",
			c:          Candidate{Repo: "acme/widgets", Number: 123, PR: prWith(func(p *scan.PR) { p.Unaddressed = false; p.HeadSHA = "abc123"; p.CIState = "none" })},
			cfg:        cfg,
			st:         State{"acme/widgets#123": {DispatchedCIFixSHA: "abc123"}},
			ciFix:      true,
			want:       ActionSkippedDeduped,
			wantDetail: "recorded at abc123, ci_state=none",
		},
		{
			name:  "ci-fix force redispatches same head",
			c:     Candidate{Repo: "acme/widgets", Number: 123, PR: prWith(func(p *scan.PR) { p.Unaddressed = false; p.HeadSHA = "abc123"; p.CIState = "green" })},
			cfg:   cfg,
			st:    State{"acme/widgets#123": {DispatchedCIFixSHA: "abc123"}},
			ciFix: true,
			force: true,
			want:  "",
		},
		{
			name: "comment mode not deduped by ci-fix SHA",
			c:    Candidate{Repo: "acme/widgets", Number: 123, PR: prWith(func(p *scan.PR) { p.HeadSHA = "abc123" })},
			cfg:  cfg,
			st:   State{"acme/widgets#123": {DispatchedCIFixSHA: "abc123"}},
			want: "",
		},
		{
			name:   "rebase not deduped by comment ids",
			c:      Candidate{Repo: "acme/widgets", Number: 123, PR: prWith(func(p *scan.PR) { p.Unaddressed = false; p.HeadSHA = "abc123" })},
			cfg:    cfg,
			st:     State{"acme/widgets#123": {DispatchedCommentIDs: []string{"PRRC_widget"}}},
			rebase: true,
			want:   "",
		},
		{
			name:       "rebase deduped by head SHA",
			c:          Candidate{Repo: "acme/widgets", Number: 123, PR: prWith(func(p *scan.PR) { p.Unaddressed = false; p.HeadSHA = "abc123" })},
			cfg:        cfg,
			st:         State{"acme/widgets#123": {DispatchedHeadSHA: "abc123"}},
			rebase:     true,
			want:       ActionSkippedDeduped,
			wantDetail: "recorded at abc123, merge_state=",
		},
		{
			name:   "rebase retries when still behind",
			c:      Candidate{Repo: "acme/widgets", Number: 123, PR: prWith(func(p *scan.PR) { p.Unaddressed = false; p.HeadSHA = "abc123"; p.MergeStateStatus = "BEHIND" })},
			cfg:    cfg,
			st:     State{"acme/widgets#123": {DispatchedHeadSHA: "abc123"}},
			rebase: true,
			want:   "",
		},
		{
			name: "rebase deduped when behind under conflicts",
			c: Candidate{Repo: "acme/widgets", Number: 123, PR: prWith(func(p *scan.PR) {
				p.Unaddressed = false
				p.HeadSHA = "abc123"
				p.MergeStateStatus = "BEHIND"
				p.Mergeable = "MERGEABLE"
			})},
			cfg:        conflictsCfg,
			st:         State{"acme/widgets#123": {DispatchedHeadSHA: "abc123"}},
			rebase:     true,
			want:       ActionSkippedDeduped,
			wantDetail: "recorded at abc123, merge_state=BEHIND",
		},
		{
			name: "merge deduped when behind under conflicts",
			c: Candidate{Repo: "acme/widgets", Number: 123, PR: prWith(func(p *scan.PR) {
				p.Unaddressed = false
				p.HeadSHA = "abc123"
				p.MergeStateStatus = "BEHIND"
				p.Mergeable = "MERGEABLE"
			})},
			cfg:        conflictsCfg,
			st:         State{"acme/widgets#123": {DispatchedMergeSHA: "abc123"}},
			merge:      true,
			want:       ActionSkippedDeduped,
			wantDetail: "recorded at abc123, merge_state=BEHIND",
		},
		{
			name: "rebase retries when behind and mergeable conflicting under conflicts",
			c: Candidate{Repo: "acme/widgets", Number: 123, PR: prWith(func(p *scan.PR) {
				p.Unaddressed = false
				p.HeadSHA = "abc123"
				p.MergeStateStatus = "BEHIND"
				p.Mergeable = "CONFLICTING"
			})},
			cfg:    conflictsCfg,
			st:     State{"acme/widgets#123": {DispatchedHeadSHA: "abc123"}},
			rebase: true,
			want:   "",
		},
		{
			name:   "rebase retries when dirty under conflicts",
			c:      Candidate{Repo: "acme/widgets", Number: 123, PR: prWith(func(p *scan.PR) { p.Unaddressed = false; p.HeadSHA = "abc123"; p.MergeStateStatus = "DIRTY" })},
			cfg:    conflictsCfg,
			st:     State{"acme/widgets#123": {DispatchedHeadSHA: "abc123"}},
			rebase: true,
			want:   "",
		},
		{
			name:   "rebase retries when unknown under conflicts",
			c:      Candidate{Repo: "acme/widgets", Number: 123, PR: prWith(func(p *scan.PR) { p.Unaddressed = false; p.HeadSHA = "abc123"; p.MergeStateStatus = "UNKNOWN" })},
			cfg:    conflictsCfg,
			st:     State{"acme/widgets#123": {DispatchedHeadSHA: "abc123"}},
			rebase: true,
			want:   "",
		},
		{
			name:   "rebase retries when still dirty",
			c:      Candidate{Repo: "acme/widgets", Number: 123, PR: prWith(func(p *scan.PR) { p.Unaddressed = false; p.HeadSHA = "abc123"; p.MergeStateStatus = "DIRTY" })},
			cfg:    cfg,
			st:     State{"acme/widgets#123": {DispatchedHeadSHA: "abc123"}},
			rebase: true,
			want:   "",
		},
		{
			name: "rebase still deduped when clean",
			c: Candidate{Repo: "acme/widgets", Number: 123, PR: prWith(func(p *scan.PR) {
				p.Unaddressed = false
				p.HeadSHA = "abc123"
				p.MergeStateStatus = "CLEAN"
				p.Mergeable = "MERGEABLE"
			})},
			cfg:        cfg,
			st:         State{"acme/widgets#123": {DispatchedHeadSHA: "abc123"}},
			rebase:     true,
			want:       ActionSkippedDeduped,
			wantDetail: "recorded at abc123, merge_state=CLEAN",
		},
		{
			name:   "rebase new head is not deduped when clean",
			c:      Candidate{Repo: "acme/widgets", Number: 123, PR: prWith(func(p *scan.PR) { p.Unaddressed = false; p.HeadSHA = "fff000"; p.MergeStateStatus = "CLEAN" })},
			cfg:    cfg,
			st:     State{"acme/widgets#123": {DispatchedHeadSHA: "abc123"}},
			rebase: true,
			want:   "",
		},
		{
			name:   "rebase retries when merge state unknown",
			c:      Candidate{Repo: "acme/widgets", Number: 123, PR: prWith(func(p *scan.PR) { p.Unaddressed = false; p.HeadSHA = "abc123"; p.MergeStateStatus = "UNKNOWN" })},
			cfg:    cfg,
			st:     State{"acme/widgets#123": {DispatchedHeadSHA: "abc123"}},
			rebase: true,
			want:   "",
		},
		{
			name: "rebase retries when mergeable conflicting",
			c: Candidate{Repo: "acme/widgets", Number: 123, PR: prWith(func(p *scan.PR) {
				p.Unaddressed = false
				p.HeadSHA = "abc123"
				p.MergeStateStatus = "CLEAN"
				p.Mergeable = "CONFLICTING"
			})},
			cfg:    cfg,
			st:     State{"acme/widgets#123": {DispatchedHeadSHA: "abc123"}},
			rebase: true,
			want:   "",
		},
		{
			name:   "rebase force redispatches same head",
			c:      Candidate{Repo: "acme/widgets", Number: 123, PR: prWith(func(p *scan.PR) { p.Unaddressed = false; p.HeadSHA = "abc123"; p.MergeStateStatus = "CLEAN" })},
			cfg:    cfg,
			st:     State{"acme/widgets#123": {DispatchedHeadSHA: "abc123"}},
			rebase: true,
			force:  true,
			want:   "",
		},
		{
			name:  "comment force redispatches same comments",
			c:     Candidate{Repo: "acme/widgets", Number: 123, PR: prWith(nil)},
			cfg:   cfg,
			st:    State{"acme/widgets#123": {DispatchedCommentIDs: []string{"PRRC_widget"}}},
			force: true,
			want:  "",
		},
		{
			name: "comment mode not deduped by head SHA",
			c:    Candidate{Repo: "acme/widgets", Number: 123, PR: prWith(func(p *scan.PR) { p.HeadSHA = "abc123" })},
			cfg:  cfg,
			st:   State{"acme/widgets#123": {DispatchedHeadSHA: "abc123"}},
			want: "",
		},
		{
			name: "draft",
			c:    Candidate{Repo: "acme/widgets", Number: 1, PR: prWith(func(p *scan.PR) { p.IsDraft = true })},
			cfg:  cfg,
			want: ActionSkippedDraft,
		},
		{
			name: "no tab",
			c:    Candidate{Repo: "acme/widgets", Number: 1, PR: prWith(func(p *scan.PR) { p.Tab = nil })},
			cfg:  cfg,
			want: ActionSkippedNoTab,
		},
		{
			name: "no agent",
			c:    Candidate{Repo: "acme/widgets", Number: 1, PR: prWith(func(p *scan.PR) { p.Tab.PaneID = nil })},
			cfg:  cfg,
			want: ActionSkippedNoAgent,
		},
		{
			name: "busy working",
			c:    Candidate{Repo: "acme/widgets", Number: 1, PR: prWith(func(p *scan.PR) { p.Tab.AgentStatus = "working" })},
			cfg:  cfg,
			want: ActionSkippedBusy,
		},
		{
			name: "busy blocked",
			c:    Candidate{Repo: "acme/widgets", Number: 1, PR: prWith(func(p *scan.PR) { p.Tab.AgentStatus = "blocked" })},
			cfg:  cfg,
			want: ActionSkippedBusy,
		},
		{
			name: "deduped",
			c:    Candidate{Repo: "acme/widgets", Number: 123, PR: prWith(nil)},
			cfg:  cfg,
			st: State{"acme/widgets#123": {
				DispatchedCommentIDs: []string{"PRRC_widget"},
				DispatchedAt:         "2026-01-01T09:00:00Z",
			}},
			want:       ActionDispatchedUnresolved,
			wantDetail: "recorded at 2026-01-01T09:00:00Z",
		},
		{
			name: "eligible idle",
			c:    Candidate{Repo: "acme/widgets", Number: 123, PR: prWith(nil)},
			cfg:  cfg,
			want: "",
		},
		{
			name: "eligible done",
			c:    Candidate{Repo: "acme/widgets", Number: 123, PR: prWith(func(p *scan.PR) { p.Tab.AgentStatus = "done" })},
			cfg:  cfg,
			want: "",
		},
		{
			name: "include drafts",
			c:    Candidate{Repo: "acme/widgets", Number: 123, PR: prWith(func(p *scan.PR) { p.IsDraft = true })},
			cfg:  func() config.Config { c := config.Defaults(); c.IncludeDrafts = true; return c }(),
			want: "",
		},
		{
			name: "merge-queue-fix skips addressed gate",
			c:    Candidate{Repo: "acme/widgets", Number: 123, PR: mergeQueuePR(nil)},
			cfg:  cfg,
			want: "",
		},
		{
			name: "merge-queue-fix still skips no tab",
			c:    Candidate{Repo: "acme/widgets", Number: 123, PR: mergeQueuePR(func(p *scan.PR) { p.Tab = nil })},
			cfg:  cfg,
			want: ActionSkippedNoTab,
		},
		{
			name: "merge-queue-fix still skips draft",
			c:    Candidate{Repo: "acme/widgets", Number: 123, PR: mergeQueuePR(func(p *scan.PR) { p.IsDraft = true })},
			cfg:  cfg,
			want: ActionSkippedDraft,
		},
		{
			name: "merge-queue-fix still skips busy",
			c:    Candidate{Repo: "acme/widgets", Number: 123, PR: mergeQueuePR(func(p *scan.PR) { p.Tab.AgentStatus = "working" })},
			cfg:  cfg,
			want: ActionSkippedBusy,
		},
		{
			name: "merge-queue-fix not deduped by comment ids",
			c:    Candidate{Repo: "acme/widgets", Number: 123, PR: mergeQueuePR(nil)},
			cfg:  cfg,
			st:   State{"acme/widgets#123": {DispatchedCommentIDs: []string{"PRRC_widget"}}},
			want: "",
		},
		{
			name: "merge-queue-fix not deduped by rebase or ci-fix SHA",
			c:    Candidate{Repo: "acme/widgets", Number: 123, PR: mergeQueuePR(nil)},
			cfg:  cfg,
			st:   State{"acme/widgets#123": {DispatchedHeadSHA: "abc123", DispatchedCIFixSHA: "abc123"}},
			want: "",
		},
		{
			name:       "merge-queue-fix deduped by its SHA",
			c:          Candidate{Repo: "acme/widgets", Number: 123, PR: mergeQueuePR(nil)},
			cfg:        cfg,
			st:         State{"acme/widgets#123": {DispatchedMergeQueueFixSHA: "abc123"}},
			want:       ActionSkippedDeduped,
			wantDetail: "recorded at abc123",
		},
		{
			name: "merge-queue-fix new head is not deduped",
			c:    Candidate{Repo: "acme/widgets", Number: 123, PR: mergeQueuePR(func(p *scan.PR) { p.HeadSHA = "def456" })},
			cfg:  cfg,
			st:   State{"acme/widgets#123": {DispatchedMergeQueueFixSHA: "abc123"}},
			want: "",
		},
		{
			name: "merge-queue-fix still deduped when conflicting",
			c: Candidate{Repo: "acme/widgets", Number: 123, PR: mergeQueuePR(func(p *scan.PR) {
				p.Mergeable = "CONFLICTING"
				p.MergeStateStatus = "DIRTY"
			})},
			cfg:        cfg,
			st:         State{"acme/widgets#123": {DispatchedMergeQueueFixSHA: "abc123"}},
			want:       ActionSkippedDeduped,
			wantDetail: "recorded at abc123",
		},
		{
			name:  "merge-queue-fix force redispatches same head",
			c:     Candidate{Repo: "acme/widgets", Number: 123, PR: mergeQueuePR(nil)},
			cfg:   cfg,
			st:    State{"acme/widgets#123": {DispatchedMergeQueueFixSHA: "abc123"}},
			force: true,
			want:  "",
		},
		{
			name:  "ci-fix ignores merge-queue-fix SHA",
			c:     Candidate{Repo: "acme/widgets", Number: 123, PR: mergeQueuePR(nil)},
			cfg:   cfg,
			st:    State{"acme/widgets#123": {DispatchedMergeQueueFixSHA: "abc123"}},
			ciFix: true,
			want:  "",
		},
		{
			name: "other action does not skip addressed gate",
			c: Candidate{Repo: "acme/widgets", Number: 123, PR: prWith(func(p *scan.PR) {
				p.Unaddressed = false
				p.BlockingComments = nil
				p.Actions = []scan.Action{{Name: "other"}}
			})},
			cfg:  cfg,
			want: ActionSkippedAddressed,
		},
	}
	now := time.Date(2026, 1, 1, 9, 0, 0, 0, time.UTC)
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := Evaluate(tc.c, tc.cfg, tc.st, Request{Rebase: tc.rebase, Merge: tc.merge, CIFix: tc.ciFix, Force: tc.force}, now)
			if got.Action != tc.want {
				t.Fatalf("action = %q, want %q", got.Action, tc.want)
			}
			if got.Detail != tc.wantDetail {
				t.Fatalf("detail = %q, want %q", got.Detail, tc.wantDetail)
			}
			if got.Repo != tc.c.Repo || got.Number != tc.c.Number {
				t.Fatalf("result = %+v, want repo/number from candidate", got)
			}
		})
	}
}

func TestEligibleConflictingCatchupRetryWindow(t *testing.T) {
	t.Parallel()

	t0 := time.Date(2026, 1, 1, 9, 0, 0, 0, time.UTC)
	t0Str := t0.Format(time.RFC3339)

	retryCfg := func(retry time.Duration, when, catchup string) config.Config {
		c := config.Defaults()
		c.DispatchCatchupRetry = retry
		c.DispatchCatchupWhen = when
		c.DispatchCatchup = catchup
		return c
	}

	dirtyPR := func(head string) *scan.PR {
		return prWith(func(p *scan.PR) {
			p.Unaddressed = false
			p.BlockingComments = nil
			p.HeadSHA = head
			p.MergeStateStatus = "DIRTY"
			p.Mergeable = "CONFLICTING"
			p.ReviewDecision = "APPROVED"
		})
	}

	tests := []struct {
		name       string
		pr         *scan.PR
		cfg        config.Config
		st         State
		req        Request
		now        time.Time
		want       string
		wantDetail string
	}{
		{
			name:       "merge dirty same head inside retry window is deduped",
			pr:         dirtyPR("abc123"),
			cfg:        retryCfg(30*time.Minute, config.DispatchCatchupWhenConflicts, "merge"),
			st:         State{"acme/widgets#123": {DispatchedMergeSHA: "abc123", DispatchedMergeAt: t0Str}},
			now:        t0.Add(10 * time.Minute),
			want:       ActionSkippedDeduped,
			wantDetail: "recorded abc123 at " + t0Str + ", merge_state=DIRTY",
		},
		{
			name:       "rebase dirty same head inside retry window is deduped",
			pr:         dirtyPR("abc123"),
			cfg:        retryCfg(30*time.Minute, config.DispatchCatchupWhenConflicts, "rebase"),
			st:         State{"acme/widgets#123": {DispatchedHeadSHA: "abc123", DispatchedHeadAt: t0Str}},
			now:        t0.Add(29*time.Minute + 59*time.Second),
			want:       ActionSkippedDeduped,
			wantDetail: "recorded abc123 at " + t0Str + ", merge_state=DIRTY",
		},
		{
			name: "merge BEHIND+CONFLICTING same head inside retry window shows mergeable",
			pr: prWith(func(p *scan.PR) {
				p.Unaddressed = false
				p.BlockingComments = nil
				p.HeadSHA = "abc123"
				p.MergeStateStatus = "BEHIND"
				p.Mergeable = "CONFLICTING"
				p.ReviewDecision = "APPROVED"
			}),
			cfg:        retryCfg(30*time.Minute, config.DispatchCatchupWhenConflicts, "merge"),
			st:         State{"acme/widgets#123": {DispatchedMergeSHA: "abc123", DispatchedMergeAt: t0Str}},
			now:        t0.Add(5 * time.Minute),
			want:       ActionSkippedDeduped,
			wantDetail: "recorded abc123 at " + t0Str + ", merge_state=BEHIND, mergeable=CONFLICTING",
		},
		{
			name:       "legacy state without DispatchedMergeAt falls back to DispatchedAt",
			pr:         dirtyPR("abc123"),
			cfg:        retryCfg(30*time.Minute, config.DispatchCatchupWhenConflicts, "merge"),
			st:         State{"acme/widgets#123": {DispatchedMergeSHA: "abc123", DispatchedAt: t0Str}},
			now:        t0.Add(15 * time.Minute),
			want:       ActionSkippedDeduped,
			wantDetail: "recorded abc123 at " + t0Str + ", merge_state=DIRTY",
		},
		{
			name: "expired DispatchedMergeAt is not kept alive by later comment DispatchedAt",
			pr:   dirtyPR("abc123"),
			cfg:  retryCfg(30*time.Minute, config.DispatchCatchupWhenConflicts, "merge"),
			st: State{"acme/widgets#123": {
				DispatchedMergeSHA: "abc123",
				DispatchedMergeAt:  t0Str,
				DispatchedAt:       t0.Add(30 * time.Minute).Format(time.RFC3339),
			}},
			now:  t0.Add(35 * time.Minute),
			want: "",
		},
		{
			name: "same head at exact window boundary is eligible again",
			pr:   dirtyPR("abc123"),
			cfg:  retryCfg(30*time.Minute, config.DispatchCatchupWhenConflicts, "merge"),
			st:   State{"acme/widgets#123": {DispatchedMergeSHA: "abc123", DispatchedMergeAt: t0Str}},
			now:  t0.Add(30 * time.Minute),
			want: "",
		},
		{
			name: "same head after window is eligible again",
			pr:   dirtyPR("abc123"),
			cfg:  retryCfg(30*time.Minute, config.DispatchCatchupWhenConflicts, "merge"),
			st:   State{"acme/widgets#123": {DispatchedMergeSHA: "abc123", DispatchedMergeAt: t0Str}},
			now:  t0.Add(31 * time.Minute),
			want: "",
		},
		{
			name: "new head inside retry window is eligible",
			pr:   dirtyPR("def456"),
			cfg:  retryCfg(30*time.Minute, config.DispatchCatchupWhenConflicts, "merge"),
			st:   State{"acme/widgets#123": {DispatchedMergeSHA: "abc123", DispatchedMergeAt: t0Str}},
			now:  t0.Add(5 * time.Minute),
			want: "",
		},
		{
			name: "retry window unset (0) keeps today behavior and dispatches immediately",
			pr:   dirtyPR("abc123"),
			cfg:  retryCfg(0, config.DispatchCatchupWhenConflicts, "merge"),
			st:   State{"acme/widgets#123": {DispatchedMergeSHA: "abc123", DispatchedMergeAt: t0Str}},
			now:  t0.Add(1 * time.Minute),
			want: "",
		},
		{
			name: "force bypasses retry window",
			pr:   dirtyPR("abc123"),
			cfg:  retryCfg(30*time.Minute, config.DispatchCatchupWhenConflicts, "merge"),
			st:   State{"acme/widgets#123": {DispatchedMergeSHA: "abc123", DispatchedMergeAt: t0Str}},
			req:  Request{Force: true},
			now:  t0.Add(5 * time.Minute),
			want: "",
		},
		{
			name: "rebase record does not dedupe merge inside retry window",
			pr:   dirtyPR("abc123"),
			cfg:  retryCfg(30*time.Minute, config.DispatchCatchupWhenConflicts, "merge"),
			st:   State{"acme/widgets#123": {DispatchedHeadSHA: "abc123", DispatchedHeadAt: t0Str}},
			now:  t0.Add(5 * time.Minute),
			want: "",
		},
		{
			name: "non-conflicting BEHIND is not deduped by conflict retry window",
			pr: prWith(func(p *scan.PR) {
				p.Unaddressed = false
				p.BlockingComments = nil
				p.HeadSHA = "abc123"
				p.MergeStateStatus = "BEHIND"
				p.Mergeable = "MERGEABLE"
				p.ReviewDecision = "APPROVED"
			}),
			cfg:  retryCfg(30*time.Minute, config.DispatchCatchupWhenApproved, "merge"),
			st:   State{"acme/widgets#123": {DispatchedMergeSHA: "abc123", DispatchedMergeAt: t0Str}},
			now:  t0.Add(5 * time.Minute),
			want: "",
		},
		{
			name: "non-conflicting UNKNOWN with explicit rebase is not deduped by conflict retry window",
			pr: prWith(func(p *scan.PR) {
				p.Unaddressed = false
				p.BlockingComments = nil
				p.HeadSHA = "abc123"
				p.MergeStateStatus = "UNKNOWN"
				p.Mergeable = "UNKNOWN"
			}),
			cfg:  retryCfg(30*time.Minute, config.DispatchCatchupWhenNever, "rebase"),
			st:   State{"acme/widgets#123": {DispatchedHeadSHA: "abc123", DispatchedHeadAt: t0Str}},
			req:  Request{Rebase: true},
			now:  t0.Add(5 * time.Minute),
			want: "",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := Candidate{Repo: tc.pr.Repo, Number: tc.pr.Number, PR: tc.pr}
			got := Evaluate(c, tc.cfg, tc.st, tc.req, tc.now)
			if got.Action != tc.want {
				t.Fatalf("action = %q, want %q (detail=%q)", got.Action, tc.want, got.Detail)
			}
			if got.Detail != tc.wantDetail {
				t.Fatalf("detail = %q, want %q", got.Detail, tc.wantDetail)
			}
		})
	}
}

func TestParsePR(t *testing.T) {
	t.Parallel()

	repo, n, err := ParsePR("acme/widgets#123")
	if err != nil {
		t.Fatalf("ParsePR() error = %v", err)
	}
	if repo != "acme/widgets" || n != 123 {
		t.Fatalf("ParsePR() = %s #%d", repo, n)
	}
}

func TestParsePRInvalid(t *testing.T) {
	t.Parallel()

	for _, in := range []string{"widgets#123", "acme/widgets", "acme/widgets#", "acme/widgets#x", "#123", "acme/#1"} {
		if _, _, err := ParsePR(in); err == nil {
			t.Fatalf("ParsePR(%q) error = nil, want error", in)
		}
	}
}

func TestCandidatesFromDocument(t *testing.T) {
	t.Parallel()

	doc := scan.Document{PRs: []scan.PR{
		{Repo: "acme/widgets", Number: 200},
		{Repo: "acme/gizmos", Number: 50},
		{Repo: "acme/widgets", Number: 123},
	}}
	got, err := Candidates(doc, nil)
	if err != nil {
		t.Fatalf("Candidates() error = %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("len = %d, want 3", len(got))
	}
	if got[0].Repo != "acme/gizmos" || got[0].Number != 50 {
		t.Fatalf("first = %s#%d, want acme/gizmos#50", got[0].Repo, got[0].Number)
	}
	if got[1].Repo != "acme/widgets" || got[1].Number != 123 {
		t.Fatalf("second = %s#%d, want acme/widgets#123", got[1].Repo, got[1].Number)
	}
	if got[2].Repo != "acme/widgets" || got[2].Number != 200 {
		t.Fatalf("third = %s#%d, want acme/widgets#200", got[2].Repo, got[2].Number)
	}
}

func TestCandidatesFromFlagsIncludesMissing(t *testing.T) {
	t.Parallel()

	doc := scan.Document{PRs: []scan.PR{{Repo: "acme/widgets", Number: 123}}}
	got, err := Candidates(doc, []string{"acme/missing#9", "acme/widgets#123"})
	if err != nil {
		t.Fatalf("Candidates() error = %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("len = %d, want 2 (never drop --pr)", len(got))
	}
	if got[0].Repo != "acme/missing" || got[0].PR != nil {
		t.Fatalf("first = %+v, want missing not found", got[0])
	}
	if got[1].PR == nil || got[1].Number != 123 {
		t.Fatalf("second = %+v, want widgets#123", got[1])
	}
}

func TestCandidatesBadFlag(t *testing.T) {
	t.Parallel()

	_, err := Candidates(scan.Document{}, []string{"nope"})
	if err == nil {
		t.Fatal("Candidates(bad --pr) error = nil, want error")
	}
}

func TestEvaluateAmbiguousTabSkipsWithoutDispatch(t *testing.T) {
	t.Parallel()

	cfg := config.Defaults()
	cfg.OpenMissingTabs = true
	pr := fixtureEligiblePR()
	pr.Tab = nil
	pr.TabAmbiguous = true
	got := Evaluate(Candidate{Repo: pr.Repo, Number: pr.Number, PR: &pr}, cfg, State{}, Request{
		Doc: scan.Document{
			Warnings: []string{"PROJ-123: ambiguous herdr tab label 'PROJ-123' matches w2:t1, w3:t2"},
		},
	}, fixtureNow)
	if got.Action != "skipped_ambiguous_tab" {
		t.Fatalf("Action = %q, want skipped_ambiguous_tab", got.Action)
	}
	if !strings.Contains(got.Detail, "PROJ-123") {
		t.Fatalf("Detail = %q, want ambiguous tab detail", got.Detail)
	}
}

func fixtureEligiblePR() scan.PR {
	line := 42
	id := "PROJ-123"
	pane := "w2:pC"
	return scan.PR{
		Repo:        "acme/widgets",
		Number:      123,
		Title:       "[PROJ-123] Fix the widget",
		URL:         "https://github.com/acme/widgets/pull/123",
		State:       "open",
		Identifier:  &id,
		Head:        "fix-widget",
		Base:        "main",
		HeadSHA:     "abc123def456",
		Unaddressed: true,
		BlockingComments: []scan.Comment{{
			ThreadID:  "PRRT_widget",
			CommentID: "PRRC_widget",
			Author:    "reviewer-login",
			Path:      "src/widget.go",
			Line:      &line,
			URL:       "https://github.com/acme/widgets/pull/123#discussion_r1",
			Body:      "This should handle the nil case.",
		}},
		Tab: &scan.Tab{
			TabID:       "w2:tC",
			PaneID:      &pane,
			WorkspaceID: "w2",
			Label:       "PROJ-123",
			AgentStatus: "idle",
		},
	}
}

func prWith(edit func(*scan.PR)) *scan.PR {
	p := fixtureEligiblePR()
	if edit != nil {
		edit(&p)
	}
	return &p
}

func mergeQueuePR(edit func(*scan.PR)) *scan.PR {
	return prWith(func(p *scan.PR) {
		p.Unaddressed = false
		p.BlockingComments = nil
		p.HeadSHA = "abc123"
		p.Actions = []scan.Action{{
			Name:       scan.ActionMergeQueueFix,
			EventID:    "EVT",
			Class:      "our-code",
			CommentURL: "https://github.com/acme/widgets/pull/123#issuecomment-1",
		}}
		if edit != nil {
			edit(p)
		}
	})
}
