package approve

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chorong-sh/chorong/gh-nudge/internal/config"
	"github.com/chorong-sh/chorong/gh-nudge/internal/github"
	"github.com/chorong-sh/chorong/gh-nudge/internal/models"
)

func viewedFile(path, state string) models.File {
	return models.File{Path: path, ViewerViewedState: state}
}

func viewedPR(n int, files ...models.File) github.ApprovalPullRequest {
	pr := prNumber(n)
	pr.Files = files
	pr.NodeID = "PR_node"
	return pr
}

func lockRules() config.ViewedConfig {
	return config.ViewedConfig{
		Enabled:         true,
		MaxMarksPerRun:  config.DefaultMaxMarksPerRun,
		RemarkDismissed: config.DefaultRemarkDismissed,
		Rules: []config.ViewedRule{{
			Name:       "locks",
			PathsMatch: []string{"**/*.lock", "**/go.sum", "**/pnpm-lock.yaml"},
		}},
	}
}

func runViewed(t *testing.T, fake *fakeClient, viewed config.ViewedConfig, opts Options) runResult {
	t.Helper()
	return runConfig(t, fake, config.ApproveConfig{Body: "LGTM", SkipAlreadyApproved: true}, viewed, opts, nil)
}

func TestViewedMarksOnlyUnviewedWhenRemarkDismissedFalse(t *testing.T) {
	pr := viewedPR(1,
		viewedFile("go.sum", models.ViewerUnviewed),
		viewedFile("pnpm-lock.yaml", models.ViewerViewed),
		viewedFile("yarn.lock", models.ViewerDismissed),
		viewedFile("other.lock", models.ViewerUnviewed),
	)
	viewed := lockRules()
	viewed.RemarkDismissed = false
	res := runViewed(t, newFake(pr), viewed, Options{Apply: true})
	if res.err != nil {
		t.Fatal(res.err)
	}
	if res.log[0].Action != ActionMarkViewed || strings.Join(res.log[0].Paths, ",") != "go.sum,other.lock" {
		t.Fatalf("entry = %+v", res.log[0])
	}
	if len(res.fake.marks) != 2 || res.fake.marks[0].path != "go.sum" || res.fake.marks[0].id != "PR_node" || res.fake.marks[1].path != "other.lock" {
		t.Fatalf("marks = %+v", res.fake.marks)
	}
	if !strings.Contains(res.out, "mark_viewed: 2 files") {
		t.Fatalf("out = %s", res.out)
	}
}

func TestViewedRemarkDismissedDefault(t *testing.T) {
	pr := viewedPR(1,
		viewedFile("go.sum", models.ViewerUnviewed),
		viewedFile("pnpm-lock.yaml", models.ViewerViewed),
		viewedFile("yarn.lock", models.ViewerDismissed),
	)
	viewed := lockRules()
	res := runViewed(t, newFake(pr), viewed, Options{Apply: true, Explain: true})
	if res.err != nil {
		t.Fatal(res.err)
	}
	if res.log[0].Action != ActionMarkViewed || strings.Join(res.log[0].Paths, ",") != "go.sum,yarn.lock" {
		t.Fatalf("entry = %+v", res.log[0])
	}
	if res.log[0].PathNotes["yarn.lock"] != "re-mark after change" {
		t.Fatalf("pathNotes = %+v", res.log[0].PathNotes)
	}
	if _, ok := res.log[0].PathNotes["go.sum"]; ok {
		t.Fatalf("unexpected note on UNVIEWED file: %+v", res.log[0].PathNotes)
	}
	if !strings.Contains(res.out, "yarn.lock (re-mark after change)") {
		t.Fatalf("explain output missing re-mark note:\n%s", res.out)
	}
	if len(res.fake.marks) != 2 || res.fake.marks[0].path != "go.sum" || res.fake.marks[1].path != "yarn.lock" {
		t.Fatalf("marks = %+v", res.fake.marks)
	}
}

func TestViewedDryRunIssuesNoMutations(t *testing.T) {
	pr := viewedPR(1, viewedFile("go.sum", models.ViewerUnviewed), viewedFile("yarn.lock", models.ViewerUnviewed))
	res := runViewed(t, newFake(pr), lockRules(), Options{Explain: true})
	if res.err != nil {
		t.Fatal(res.err)
	}
	if len(res.fake.marks) != 0 || res.fake.headReads != 0 {
		t.Fatalf("dry run marked %+v (head reads %d)", res.fake.marks, res.fake.headReads)
	}
	if res.log[0].Action != ActionWouldMarkViewed || strings.Join(res.log[0].Paths, ",") != "go.sum,yarn.lock" {
		t.Fatalf("entry = %+v", res.log[0])
	}
	if !strings.Contains(res.out, "would_mark_viewed: 2 files") || !strings.Contains(res.out, "go.sum") {
		t.Fatalf("out = %s", res.out)
	}
	plain := runViewed(t, newFake(pr), lockRules(), Options{})
	if strings.Contains(plain.out, "      go.sum") {
		t.Fatalf("paths printed without --explain:\n%s", plain.out)
	}
}

func TestViewedApplyHonoursCapAndMovedHead(t *testing.T) {
	first := viewedPR(1,
		viewedFile("a.lock", models.ViewerUnviewed),
		viewedFile("b.lock", models.ViewerUnviewed),
		viewedFile("c.lock", models.ViewerUnviewed),
	)
	second := viewedPR(2, viewedFile("d.lock", models.ViewerUnviewed))
	viewed := lockRules()
	viewed.MaxMarksPerRun = 2
	res := runViewed(t, newFake(first, second), viewed, Options{Apply: true})
	if res.err != nil {
		t.Fatal(res.err)
	}
	if res.log[0].Action != ActionMarkViewed || strings.Join(res.log[0].Paths, ",") != "a.lock,b.lock" || res.log[0].Reason != "mark cap reached" {
		t.Fatalf("first = %+v", res.log[0])
	}
	if res.log[1].Action != ActionManual || len(res.log[1].Paths) != 0 {
		t.Fatalf("second = %+v", res.log[1])
	}
	if len(res.fake.marks) != 2 {
		t.Fatalf("marks = %+v", res.fake.marks)
	}

	moved := newFake(first)
	moved.heads = map[int]string{1: "h2"}
	res = runViewed(t, moved, lockRules(), Options{Apply: true})
	if res.err != nil {
		t.Fatal(res.err)
	}
	if res.log[0].Action != ActionSkipped || !strings.Contains(res.log[0].Reason, "head moved") || len(res.fake.marks) != 0 {
		t.Fatalf("moved = %+v marks %+v", res.log[0], res.fake.marks)
	}
}

func TestViewedReposFilter(t *testing.T) {
	mine := viewedPR(1, viewedFile("go.sum", models.ViewerUnviewed))
	other := viewedPR(2, viewedFile("go.sum", models.ViewerUnviewed))
	other.Ref.Owner, other.Ref.Repo = "other", "lib"
	viewed := lockRules()
	viewed.Rules[0].Repos = []string{"acme/widgets"}
	res := runViewed(t, newFake(mine, other), viewed, Options{Apply: true})
	if res.err != nil {
		t.Fatal(res.err)
	}
	if res.log[0].Action != ActionMarkViewed || res.log[1].Action != ActionManual || len(res.fake.marks) != 1 || res.fake.marks[0].ref.Repo != "widgets" {
		t.Fatalf("log = %+v marks %+v", res.log, res.fake.marks)
	}
}

func TestViewedUnreadableCodeownersMarksNothing(t *testing.T) {
	pr := viewedPR(1, viewedFile("go.sum", models.ViewerUnviewed), viewedFile("other/x.go", models.ViewerUnviewed))
	fake := newFake(pr)
	fake.codeownersErr = errors.New("CODEOWNERS missing")
	viewed := lockRules()
	viewed.Rules = append(viewed.Rules, config.ViewedRule{Name: "not-mine", CodeownersNotMine: true})
	res := runViewed(t, fake, viewed, Options{Apply: true})
	if res.err == nil || res.log[0].Action != ActionError || len(res.fake.marks) != 0 {
		t.Fatalf("err = %v entry %+v marks %+v", res.err, res.log[0], res.fake.marks)
	}
}

func TestViewedCodeownersNotMine(t *testing.T) {
	pr := viewedPR(1,
		viewedFile("dash/a.go", models.ViewerUnviewed),
		viewedFile("other/x.go", models.ViewerUnviewed),
	)
	fake := newFake(pr)
	fake.codeowners = testCodeowners
	viewed := config.ViewedConfig{
		Enabled: true, MaxMarksPerRun: 10,
		Rules: []config.ViewedRule{{Name: "not-mine", CodeownersNotMine: true}},
	}
	res := runViewed(t, fake, viewed, Options{Apply: true})
	if res.err != nil {
		t.Fatal(res.err)
	}
	if strings.Join(res.log[0].Paths, ",") != "other/x.go" {
		t.Fatalf("paths = %+v", res.log[0].Paths)
	}
}

func TestViewedPathsNoneMatchLetsAnotherRuleMark(t *testing.T) {
	pr := viewedPR(1,
		viewedFile("docs/guide.md", models.ViewerUnviewed),
		viewedFile("other/x.go", models.ViewerUnviewed),
		viewedFile("dash/a.go", models.ViewerUnviewed),
	)
	fake := newFake(pr)
	fake.codeowners = testCodeowners
	fake.teams = map[string][]string{"acme/everyone": {"bob", "carol"}}
	viewed := config.ViewedConfig{
		Enabled: true, MaxMarksPerRun: 10,
		Rules: []config.ViewedRule{
			{Name: "not-mine", CodeownersNotMine: true, PathsNoneMatch: []string{"docs/**"}},
			{Name: "docs", PathsMatch: []string{"docs/**"}},
		},
	}
	res := runViewed(t, fake, viewed, Options{Explain: true, Apply: true})
	if res.err != nil {
		t.Fatal(res.err)
	}
	if strings.Join(res.log[0].Paths, ",") != "docs/guide.md,other/x.go" {
		t.Fatalf("paths = %+v", res.log[0].Paths)
	}
	if strings.Contains(res.out, "excluded by") {
		t.Fatalf("a file another rule marked was explained as excluded:\n%s", res.out)
	}

	viewed.Rules = viewed.Rules[:1]
	again := newFake(pr)
	again.codeowners = testCodeowners
	again.teams = map[string][]string{"acme/everyone": {"bob", "carol"}}
	res = runViewed(t, again, viewed, Options{Explain: true})
	if res.err != nil {
		t.Fatal(res.err)
	}
	if strings.Join(res.log[0].Paths, ",") != "other/x.go" || len(res.fake.marks) != 0 {
		t.Fatalf("paths = %+v marks %+v", res.log[0].Paths, res.fake.marks)
	}
	if !strings.Contains(res.out, "docs/guide.md: excluded by rule not-mine paths_none_match docs/**") {
		t.Fatalf("explain = %s", res.out)
	}
	if len(res.log[0].Exclusions) != 0 {
		t.Fatalf("audit log recorded the exclusion: %+v", res.log[0].Exclusions)
	}
	plainFake := newFake(pr)
	plainFake.codeowners = testCodeowners
	plainFake.teams = again.teams
	plain := runViewed(t, plainFake, viewed, Options{})
	if strings.Contains(plain.out, "excluded by") {
		t.Fatalf("exclusion printed without --explain:\n%s", plain.out)
	}
}

func TestViewedNeverMarkBlocksEveryRule(t *testing.T) {
	pr := viewedPR(1,
		viewedFile("a.go", models.ViewerUnviewed),
		viewedFile("docs/b.go", models.ViewerUnviewed),
		viewedFile("README.md", models.ViewerUnviewed),
	)
	viewed := config.ViewedConfig{
		Enabled: true, MaxMarksPerRun: 10,
		NeverMark: []string{"**/*.go", "**/*.py", "**/*.proto"},
		Rules: []config.ViewedRule{{
			Name: "broad", PathsMatch: []string{"**/*"}, PathsNoneMatch: []string{"docs/**"},
		}},
	}
	res := runViewed(t, newFake(pr), viewed, Options{Explain: true, Apply: true})
	if res.err != nil {
		t.Fatal(res.err)
	}
	if strings.Join(res.log[0].Paths, ",") != "README.md" || len(res.fake.marks) != 1 || res.fake.marks[0].path != "README.md" {
		t.Fatalf("paths = %+v marks %+v", res.log[0].Paths, res.fake.marks)
	}
	if !strings.Contains(res.out, "a.go: excluded by viewed.never_mark **/*.go") {
		t.Fatalf("explain = %s", res.out)
	}
	if !strings.Contains(res.out, "docs/b.go: excluded by viewed.never_mark **/*.go") {
		t.Fatalf("never_mark lost to the rule exclusion:\n%s", res.out)
	}
	if strings.Contains(res.out, "paths_none_match") {
		t.Fatalf("rule exclusion won over never_mark:\n%s", res.out)
	}
	if len(res.log[0].Exclusions) != 0 {
		t.Fatalf("audit log recorded exclusions: %+v", res.log[0].Exclusions)
	}
}

func TestViewedSkipsMatchedDraftAndOwnPullRequests(t *testing.T) {
	matched := viewedPR(1, viewedFile("dash/a.go", models.ViewerUnviewed))
	res := runConfig(t, newFake(matched), config.ApproveConfig{
		Body: "LGTM", SkipAlreadyApproved: true, Rules: []config.ApproveRule{dashboardRule},
	}, lockRules(), Options{}, nil)
	if res.err != nil {
		t.Fatal(res.err)
	}
	if res.log[0].Action != ActionWouldApprove || len(res.fake.marks) != 0 {
		t.Fatalf("matched = %+v marks %+v", res.log[0], res.fake.marks)
	}

	draft := viewedPR(1, viewedFile("go.sum", models.ViewerUnviewed))
	draft.Draft = true
	res = runViewed(t, newFake(draft), lockRules(), Options{Apply: true})
	if res.log[0].Action != ActionManual || len(res.fake.marks) != 0 {
		t.Fatalf("draft = %+v marks %+v", res.log[0], res.fake.marks)
	}

	own := viewedPR(1, viewedFile("go.sum", models.ViewerUnviewed))
	own.Author = "me"
	res = runViewed(t, newFake(own), lockRules(), Options{Apply: true})
	if res.log[0].Action != ActionSkipped || len(res.fake.marks) != 0 {
		t.Fatalf("own = %+v marks %+v", res.log[0], res.fake.marks)
	}
}

func TestApplyViewedOnlyMarksWithoutApprovingOrHandingOff(t *testing.T) {
	approvePR := viewedPR(1,
		models.File{Path: "gen/baseline.txt", Additions: 0, Deletions: 3, ViewerViewedState: models.ViewerUnviewed},
		models.File{Path: "src/main.go", Additions: 1, Deletions: 0, ViewerViewedState: models.ViewerUnviewed},
	)
	handoffPR := viewedPR(2,
		viewedFile("tools/dashboard/app.go", models.ViewerUnviewed),
	)
	manualPR := viewedPR(3,
		viewedFile("go.sum", models.ViewerUnviewed),
		viewedFile("yarn.lock", models.ViewerDismissed),
		viewedFile("pnpm-lock.yaml", models.ViewerViewed),
		viewedFile("src/keep.go", models.ViewerUnviewed),
	)

	cfg := config.ApproveConfig{
		Body:                "LGTM",
		SkipAlreadyApproved: true,
		Rules: []config.ApproveRule{
			{
				Name:             "fc-approve",
				Action:           config.ActionApprove,
				PathsAllMatch:    []string{"src/**"},
				MarkViewedOnPass: true,
				FileChecks: map[string]config.FileCheck{
					"**/baseline.txt": {Builtin: config.FileCheckOnlyDeletions},
				},
			},
			{
				Name:          "dash-handoff",
				Action:        config.ActionHandoff,
				Reviewers:     []string{"colleague"},
				PathsAnyMatch: []string{"tools/dashboard/**"},
			},
		},
	}

	fake := newFake(approvePR, handoffPR, manualPR)
	var out, logBuf bytes.Buffer
	runner := &Runner{
		Client: fake,
		Config: cfg,
		Viewed: lockRules(),
		Out:    &out,
		Log:    &logBuf,
		Now:    fixedNow,
	}
	if err := runner.Run(Options{ApplyViewedOnly: true, Explain: true}); err != nil {
		t.Fatal(err)
	}

	if len(fake.approvals) != 0 {
		t.Fatalf("approvals = %+v, want none", fake.approvals)
	}
	if len(fake.writes) != 0 {
		t.Fatalf("handoff writes = %+v, want none", fake.writes)
	}
	if len(fake.marks) != 3 ||
		fake.marks[0].ref.Number != 1 || fake.marks[0].path != "gen/baseline.txt" ||
		fake.marks[1].ref.Number != 3 || fake.marks[1].path != "go.sum" ||
		fake.marks[2].ref.Number != 3 || fake.marks[2].path != "yarn.lock" {
		t.Fatalf("marks = %+v", fake.marks)
	}
	// Head SHA must be pinned before marking PR #1 and PR #3.
	if fake.headReads != 2 {
		t.Fatalf("headReads = %d, want 2", fake.headReads)
	}

	// Output shows real mark_viewed (not would_mark_viewed) alongside dry-run approvals.
	if strings.Contains(out.String(), "would_mark_viewed") {
		t.Fatalf("output unexpectedly contains would_mark_viewed:\n%s", out.String())
	}
	for _, want := range []string{
		"would_approve",
		"would_handoff",
		"mark_viewed: 1 files",
		"mark_viewed: 2 files",
		"yarn.lock (re-mark after change)",
	} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("output missing %q:\n%s", want, out.String())
		}
	}

	// Audit log contains real mark_viewed entries readable by history --action mark_viewed.
	logPath := filepath.Join(t.TempDir(), "approve-log.jsonl")
	if err := os.WriteFile(logPath, logBuf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	var histOut bytes.Buffer
	err := History(HistoryOptions{
		LogPath:   logPath,
		CachePath: filepath.Join(t.TempDir(), "pr-state.json"),
		Days:      7,
		Action:    ActionMarkViewed,
		NoState:   true,
		Now:       fixedNow,
		Out:       &histOut,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"acme/widgets#1", "acme/widgets#3"} {
		if !strings.Contains(histOut.String(), want) {
			t.Fatalf("history --action mark_viewed missing %q:\n%s", want, histOut.String())
		}
	}
	if strings.Contains(histOut.String(), "acme/widgets#2") {
		t.Fatalf("history --action mark_viewed unexpectedly listed PR #2:\n%s", histOut.String())
	}
}

func TestApplyViewedOnlyRemarkDismissedOff(t *testing.T) {
	pr := viewedPR(1,
		viewedFile("go.sum", models.ViewerUnviewed),
		viewedFile("yarn.lock", models.ViewerDismissed),
	)
	viewed := lockRules()
	viewed.RemarkDismissed = false
	res := runViewed(t, newFake(pr), viewed, Options{ApplyViewedOnly: true})
	if res.err != nil {
		t.Fatal(res.err)
	}
	if len(res.fake.marks) != 1 || res.fake.marks[0].path != "go.sum" {
		t.Fatalf("marks = %+v, want only go.sum", res.fake.marks)
	}
}

func TestApplyViewedOnlyMarkErrorContinuesToOtherPRs(t *testing.T) {
	t.Run("viewed rule error does not stop later PR", func(t *testing.T) {
		first := viewedPR(1, viewedFile("go.sum", models.ViewerUnviewed))
		second := viewedPR(2, viewedFile("yarn.lock", models.ViewerUnviewed))
		fake := newFake(first, second)
		fake.markErrByPR = map[int]error{1: errors.New("mark boom")}

		res := runViewed(t, fake, lockRules(), Options{ApplyViewedOnly: true})
		if res.err == nil {
			t.Fatal("expected error from failed PR mark")
		}
		if len(res.log) != 2 {
			t.Fatalf("log = %+v, want 2 entries", res.log)
		}
		if res.log[0].Action != ActionError || !strings.Contains(res.log[0].Reason, "mark boom") {
			t.Fatalf("first entry = %+v, want ActionError with mark boom", res.log[0])
		}
		if res.log[1].Action != ActionMarkViewed || strings.Join(res.log[1].Paths, ",") != "yarn.lock" {
			t.Fatalf("second entry = %+v, want ActionMarkViewed for yarn.lock", res.log[1])
		}
		if len(fake.marks) != 1 || fake.marks[0].ref.Number != 2 || fake.marks[0].path != "yarn.lock" {
			t.Fatalf("marks = %+v, want PR #2 yarn.lock", fake.marks)
		}
	})

	t.Run("would_approve file_checks mark error does not stop later PR", func(t *testing.T) {
		first := viewedPR(1, models.File{Path: "gen/baseline.txt", Additions: 0, Deletions: 2, ViewerViewedState: models.ViewerUnviewed})
		second := viewedPR(2, viewedFile("yarn.lock", models.ViewerUnviewed))
		fake := newFake(first, second)
		fake.markErrByPR = map[int]error{1: errors.New("fc mark boom")}
		cfg := config.ApproveConfig{
			Body:                "LGTM",
			SkipAlreadyApproved: true,
			Rules: []config.ApproveRule{{
				Name:             "fc",
				Action:           config.ActionApprove,
				MarkViewedOnPass: true,
				FileChecks: map[string]config.FileCheck{
					"**/baseline.txt": {Builtin: config.FileCheckOnlyDeletions},
				},
			}},
		}
		res := runConfig(t, fake, cfg, lockRules(), Options{ApplyViewedOnly: true}, nil)
		if res.err == nil {
			t.Fatal("expected error from failed PR mark")
		}
		if len(res.log) != 2 {
			t.Fatalf("log = %+v, want 2 entries", res.log)
		}
		if res.log[0].Action != ActionError || !strings.Contains(res.log[0].Reason, "fc mark boom") {
			t.Fatalf("first entry = %+v, want ActionError with fc mark boom", res.log[0])
		}
		if res.log[1].Action != ActionMarkViewed || strings.Join(res.log[1].Paths, ",") != "yarn.lock" {
			t.Fatalf("second entry = %+v, want ActionMarkViewed for yarn.lock", res.log[1])
		}
		if len(fake.approvals) != 0 {
			t.Fatalf("approvals = %+v, want none", fake.approvals)
		}
	})
}

func TestApplyViewedOnlyNeverMarkAndCap(t *testing.T) {
	first := viewedPR(1,
		viewedFile("a.go", models.ViewerUnviewed),
		viewedFile("a.lock", models.ViewerUnviewed),
		viewedFile("b.lock", models.ViewerUnviewed),
		viewedFile("c.lock", models.ViewerUnviewed),
	)
	second := viewedPR(2, viewedFile("d.lock", models.ViewerUnviewed))
	viewed := config.ViewedConfig{
		Enabled:         true,
		MaxMarksPerRun:  2,
		RemarkDismissed: true,
		NeverMark:       []string{"**/*.go"},
		Rules:           []config.ViewedRule{{Name: "all", PathsMatch: []string{"**/*"}}},
	}
	res := runViewed(t, newFake(first, second), viewed, Options{ApplyViewedOnly: true})
	if res.err != nil {
		t.Fatal(res.err)
	}
	if len(res.fake.marks) != 2 || res.fake.marks[0].path != "a.lock" || res.fake.marks[1].path != "b.lock" {
		t.Fatalf("marks = %+v, want a.lock and b.lock", res.fake.marks)
	}
	if res.log[0].Action != ActionMarkViewed || res.log[0].Reason != "mark cap reached" {
		t.Fatalf("first = %+v", res.log[0])
	}
	if res.log[1].Action != ActionManual || len(res.log[1].Paths) != 0 {
		t.Fatalf("second = %+v", res.log[1])
	}
}

func TestApplyViewedOnlyHeadMovedSkipsMarking(t *testing.T) {
	t.Run("manual PR viewed rule", func(t *testing.T) {
		pr := viewedPR(1, viewedFile("go.sum", models.ViewerUnviewed))
		fake := newFake(pr)
		fake.heads = map[int]string{1: "h2"}
		res := runViewed(t, fake, lockRules(), Options{ApplyViewedOnly: true})
		if res.err != nil {
			t.Fatal(res.err)
		}
		if res.log[0].Action != ActionSkipped || !strings.Contains(res.log[0].Reason, "head moved") || len(fake.marks) != 0 {
			t.Fatalf("entry = %+v marks = %+v", res.log[0], fake.marks)
		}
	})

	t.Run("would_approve PR file_checks mark_viewed_on_pass", func(t *testing.T) {
		pr := viewedPR(1,
			models.File{Path: "gen/baseline.txt", Additions: 0, Deletions: 2, ViewerViewedState: models.ViewerUnviewed},
		)
		fake := newFake(pr)
		fake.heads = map[int]string{1: "h2"}
		cfg := config.ApproveConfig{
			Body:                "LGTM",
			SkipAlreadyApproved: true,
			Rules: []config.ApproveRule{{
				Name:             "fc",
				Action:           config.ActionApprove,
				MarkViewedOnPass: true,
				FileChecks: map[string]config.FileCheck{
					"**/baseline.txt": {Builtin: config.FileCheckOnlyDeletions},
				},
			}},
		}
		res := runConfig(t, fake, cfg, config.ViewedConfig{MaxMarksPerRun: 10}, Options{ApplyViewedOnly: true}, nil)
		if res.err != nil {
			t.Fatal(res.err)
		}
		if res.log[0].Action != ActionSkipped || !strings.Contains(res.log[0].Reason, "head moved") || len(fake.marks) != 0 || len(fake.approvals) != 0 {
			t.Fatalf("entry = %+v marks = %+v approvals = %+v", res.log[0], fake.marks, fake.approvals)
		}
	})
}

func TestApplyViewedOnlyWorksWithSinglePR(t *testing.T) {
	pr := viewedPR(7, viewedFile("go.sum", models.ViewerUnviewed))
	res := runViewed(t, newFake(pr), lockRules(), Options{ApplyViewedOnly: true, PR: "acme/widgets#7"})
	if res.err != nil {
		t.Fatal(res.err)
	}
	if len(res.fake.marks) != 1 || res.fake.marks[0].ref.Number != 7 || res.fake.marks[0].path != "go.sum" {
		t.Fatalf("marks = %+v", res.fake.marks)
	}
	if res.log[0].Action != ActionMarkViewed {
		t.Fatalf("entry = %+v", res.log[0])
	}
}

func TestApplyViewedOnlyRejectsApplyCombination(t *testing.T) {
	pr := viewedPR(1, viewedFile("go.sum", models.ViewerUnviewed))
	res := runViewed(t, newFake(pr), lockRules(), Options{Apply: true, ApplyViewedOnly: true})
	if res.err == nil {
		t.Fatal("expected error when Apply and ApplyViewedOnly are both set")
	}
	if len(res.fake.marks) != 0 || len(res.fake.approvals) != 0 {
		t.Fatalf("unexpected writes: marks=%+v approvals=%+v", res.fake.marks, res.fake.approvals)
	}
}

func TestViewedApplyInDryRunConfig(t *testing.T) {
	approvePR := viewedPR(1, viewedFile("dash/a.go", models.ViewerUnviewed))
	manualPR := viewedPR(2, viewedFile("go.sum", models.ViewerUnviewed))
	cfg := config.ApproveConfig{
		Body:                "LGTM",
		SkipAlreadyApproved: true,
		Rules:               []config.ApproveRule{dashboardRule},
	}
	viewed := lockRules()
	viewed.ApplyInDryRun = true

	t.Run("dry run applies viewed marks without approving", func(t *testing.T) {
		res := runConfig(t, newFake(approvePR, manualPR), cfg, viewed, Options{}, nil)
		if res.err != nil {
			t.Fatal(res.err)
		}
		if len(res.fake.approvals) != 0 {
			t.Fatalf("approvals = %+v, want none", res.fake.approvals)
		}
		if len(res.fake.marks) != 1 || res.fake.marks[0].ref.Number != 2 || res.fake.marks[0].path != "go.sum" {
			t.Fatalf("marks = %+v, want PR #2 go.sum", res.fake.marks)
		}
		if res.log[0].Action != ActionWouldApprove || res.log[1].Action != ActionMarkViewed {
			t.Fatalf("log = %+v", res.log)
		}
	})

	t.Run("full apply still approves and marks viewed", func(t *testing.T) {
		res := runConfig(t, newFake(approvePR, manualPR), cfg, viewed, Options{Apply: true}, nil)
		if res.err != nil {
			t.Fatal(res.err)
		}
		if len(res.fake.approvals) != 1 || res.fake.approvals[0].ref.Number != 1 {
			t.Fatalf("approvals = %+v, want PR #1", res.fake.approvals)
		}
		if len(res.fake.marks) != 1 || res.fake.marks[0].ref.Number != 2 {
			t.Fatalf("marks = %+v, want PR #2", res.fake.marks)
		}
	})
}
