package dispatch

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chorong-sh/chorong/prsync/internal/config"
	"github.com/chorong-sh/chorong/prsync/internal/herdr"
	"github.com/chorong-sh/chorong/prsync/internal/runlog"
	"github.com/chorong-sh/chorong/prsync/internal/scan"
)

func TestLoadHoldFileMissingHoldsNothing(t *testing.T) {
	t.Parallel()

	var logBuf bytes.Buffer
	ctx := runlog.WithLogger(context.Background(), slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelWarn})))
	missing := filepath.Join(t.TempDir(), "does-not-exist.tsv")

	held := LoadHoldFile(ctx, missing)
	if held.Contains("acme/widgets", 123) {
		t.Fatal("missing hold file must not hold any PR")
	}
	if logBuf.Len() != 0 {
		t.Fatalf("missing hold file must not log warnings, got: %s", logBuf.String())
	}
}

func TestLoadHoldFileExtraTabFieldsCommentsAndFormats(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	holdPath := filepath.Join(dir, "holds.tsv")
	content := strings.Join([]string{
		"# Header comment",
		"",
		"   ",
		"  # Indented comment",
		"octo/repo#42\treason\tset-by\t2026-12-01",
		"Acme/Widgets#10\thandling manually",
		"https://github.com/acme/widgets/pull/11\turl hold\talice",
		"99\tbare number hold",
		"acme/widgets#12",
	}, "\r\n") + "\r\n"
	if err := os.WriteFile(holdPath, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	var logBuf bytes.Buffer
	ctx := runlog.WithLogger(context.Background(), slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelWarn})))
	held := LoadHoldFile(ctx, holdPath)

	if logBuf.Len() != 0 {
		t.Fatalf("unexpected warnings: %s", logBuf.String())
	}
	for _, tc := range []struct {
		repo string
		num  int
		want bool
	}{
		{"octo/repo", 42, true},
		{"acme/widgets", 10, true},
		{"acme/widgets", 11, true},
		{"acme/widgets", 12, true},
		{"any/repo", 99, true},
		{"octo/repo", 43, false},
		{"acme/widgets", 13, false},
	} {
		if got := held.Contains(tc.repo, tc.num); got != tc.want {
			t.Errorf("Contains(%q, %d) = %v, want %v", tc.repo, tc.num, got, tc.want)
		}
	}
}

func TestLoadHoldFileMalformedLineLogsWarningAndAppliesOtherLines(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	holdPath := filepath.Join(dir, "holds.tsv")
	content := strings.Join([]string{
		"acme/widgets#1\tvalid before",
		"not-a-valid-key\treason",
		"acme/widgets#abc\tbad number",
		"acme/widgets#0\tzero number",
		"acme/widgets#2 space-not-tab",
		"acme/widgets#3\tvalid after",
	}, "\n") + "\n"
	if err := os.WriteFile(holdPath, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	var logBuf bytes.Buffer
	ctx := runlog.WithLogger(context.Background(), slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelWarn})))
	held := LoadHoldFile(ctx, holdPath)

	if !held.Contains("acme/widgets", 1) {
		t.Fatal("acme/widgets#1 should be held")
	}
	if !held.Contains("acme/widgets", 3) {
		t.Fatal("acme/widgets#3 should be held")
	}
	if held.Contains("acme/widgets", 2) {
		t.Fatal("malformed space-separated line must not hold acme/widgets#2")
	}

	lines := strings.Split(strings.TrimSpace(logBuf.String()), "\n")
	if len(lines) != 4 {
		t.Fatalf("warning log lines = %d, want 4:\n%s", len(lines), logBuf.String())
	}
	wantSubstrings := []string{
		"not-a-valid-key",
		"acme/widgets#abc",
		"acme/widgets#0",
		"acme/widgets#2 space-not-tab",
	}
	for i, want := range wantSubstrings {
		var rec map[string]any
		if err := json.Unmarshal([]byte(lines[i]), &rec); err != nil {
			t.Fatalf("log line %d invalid JSON: %v", i, err)
		}
		if rec["level"] != "WARN" {
			t.Errorf("log line %d level = %v, want WARN", i, rec["level"])
		}
		if !strings.Contains(lines[i], want) {
			t.Errorf("log line %d = %s, want to name %q", i, lines[i], want)
		}
	}
}

func TestDispatchSkippedHeldEveryKindAndLabel(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	id := "PROJ-123"
	pane := "w1:p1"

	makePR := func(withTab bool, labels ...string) scan.PR {
		pr := scan.PR{
			Repo:             "acme/widgets",
			Number:           123,
			Title:            "[PROJ-123] Fix widget",
			URL:              "https://github.com/acme/widgets/pull/123",
			State:            "open",
			Identifier:       &id,
			Base:             "main",
			Head:             "feat/widget",
			HeadSHA:          "sha1",
			MergeStateStatus: "BEHIND",
			Mergeable:        "MERGEABLE",
			ReviewDecision:   "APPROVED",
			CIState:          "failing",
			Unaddressed:      true,
			BlockingComments: []scan.Comment{{
				ThreadID:  "T1",
				CommentID: "C1",
				Author:    "bob",
				Path:      "a.go",
				Body:      "fix this",
			}},
			Labels: labels,
		}
		if withTab {
			pr.Tab = &scan.Tab{
				TabID:       "w1:t1",
				PaneID:      &pane,
				Label:       "PROJ-123",
				AgentStatus: "idle",
			}
		}
		return pr
	}

	writeHold := func(t *testing.T, body string) string {
		t.Helper()
		p := filepath.Join(t.TempDir(), "holds.tsv")
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}

	for _, source := range []string{"file", "label"} {
		t.Run("source="+source, func(t *testing.T) {
			t.Parallel()

			newCfg := func(t *testing.T) (config.Config, []string) {
				cfg := config.Defaults()
				cfg.DryRun = false
				cfg.StateFile = filepath.Join(t.TempDir(), "state.json")
				if source == "file" {
					cfg.DispatchHoldFile = writeHold(t, "acme/widgets#123\talice\thandling manually\n")
					return cfg, nil
				}
				cfg.Policy.HoldLabels = []string{"do-not-merge", "hold"}
				return cfg, []string{"HOLD"}
			}

			t.Run("threads", func(t *testing.T) {
				cfg, labels := newCfg(t)
				pr := makePR(true, labels...)
				h := &scriptHerdr{}
				store := FileStore{Path: cfg.StateFile}
				doc, err := Run(context.Background(), h, store, cfg, Request{
					Doc: scan.Document{PRs: []scan.PR{pr}},
				}, now)
				if err != nil {
					t.Fatalf("Run() error = %v", err)
				}
				if len(doc.Results) != 1 || doc.Results[0].Action != ActionSkippedHeld || doc.Results[0].Kind != KindComment {
					t.Fatalf("results = %+v, want single skipped_held comment", doc.Results)
				}
				if h.promptN != 0 {
					t.Fatalf("prompts sent = %d, want 0", h.promptN)
				}
			})

			t.Run("catch-up", func(t *testing.T) {
				cfg, labels := newCfg(t)
				cfg.DispatchCatchupWhen = config.DispatchCatchupWhenApproved
				pr := makePR(true, labels...)
				pr.Unaddressed = false
				pr.BlockingComments = nil
				h := &scriptHerdr{}
				store := FileStore{Path: cfg.StateFile}
				doc, err := Run(context.Background(), h, store, cfg, Request{
					Doc: scan.Document{PRs: []scan.PR{pr}},
				}, now)
				if err != nil {
					t.Fatalf("Run() error = %v", err)
				}
				if len(doc.Results) != 1 || doc.Results[0].Action != ActionSkippedHeld || doc.Results[0].Kind != KindRebase {
					t.Fatalf("results = %+v, want single skipped_held rebase", doc.Results)
				}
				if h.promptN != 0 {
					t.Fatalf("prompts sent = %d, want 0", h.promptN)
				}
			})

			t.Run("ci-fix direct", func(t *testing.T) {
				cfg, labels := newCfg(t)
				pr := makePR(true, labels...)
				h := &scriptHerdr{}
				store := FileStore{Path: cfg.StateFile}
				doc, err := Run(context.Background(), h, store, cfg, Request{
					Doc:   scan.Document{PRs: []scan.PR{pr}},
					CIFix: true,
					Hint:  "unit test failed",
				}, now)
				if err != nil {
					t.Fatalf("Run() error = %v", err)
				}
				if len(doc.Results) != 1 || doc.Results[0].Action != ActionSkippedHeld || doc.Results[0].Kind != KindCIFix {
					t.Fatalf("results = %+v, want single skipped_held ci-fix", doc.Results)
				}
				if h.promptN != 0 {
					t.Fatalf("prompts sent = %d, want 0", h.promptN)
				}
			})

			t.Run("ci-fix inbox", func(t *testing.T) {
				cfg, labels := newCfg(t)
				cfg.Policy.CIFix = config.PolicyAuto
				inboxDir := filepath.Join(t.TempDir(), "inbox")
				if err := os.MkdirAll(inboxDir, 0o700); err != nil {
					t.Fatal(err)
				}
				reqBytes, err := json.Marshal(InboxRequest{
					Repo:    "acme/widgets",
					PR:      123,
					HeadSHA: "sha1",
					Hint:    "ci failed",
				})
				if err != nil {
					t.Fatal(err)
				}
				inboxPath := filepath.Join(inboxDir, "req.json")
				if err := os.WriteFile(inboxPath, reqBytes, 0o600); err != nil {
					t.Fatal(err)
				}

				pr := makePR(true, labels...)
				h := &scriptHerdr{}
				store := FileStore{Path: cfg.StateFile}
				doc, err := ProcessCIFixInbox(context.Background(), h, store, cfg, InboxOptions{
					InboxDir: inboxDir,
					Doc:      scan.Document{PRs: []scan.PR{pr}},
				}, now)
				if err != nil {
					t.Fatalf("ProcessCIFixInbox() error = %v", err)
				}
				if len(doc.Results) != 1 || doc.Results[0].Action != ActionSkippedHeld || doc.Results[0].Kind != KindCIFix {
					t.Fatalf("inbox results = %+v, want single skipped_held ci-fix", doc.Results)
				}
				if h.promptN != 0 {
					t.Fatalf("prompts sent = %d, want 0", h.promptN)
				}
				if _, err := os.Stat(inboxPath); err != nil {
					t.Fatalf("held inbox file should remain pending, stat err = %v", err)
				}
			})

			t.Run("open-tab", func(t *testing.T) {
				cfg, labels := newCfg(t)
				cfg.OpenMissingTabs = true
				cfg.OpenTabsCwd = map[string]string{config.LocalMachine: t.TempDir()}
				pr := makePR(false, labels...)
				h := &scriptHerdr{}
				opener := &countingOpener{}
				store := FileStore{Path: cfg.StateFile}
				doc, err := Run(context.Background(), h, store, cfg, Request{
					Doc:    scan.Document{PRs: []scan.PR{pr}},
					Opener: func(string) TabOpener { return opener },
				}, now)
				if err != nil {
					t.Fatalf("Run() error = %v", err)
				}
				if len(doc.Results) != 1 || doc.Results[0].Action != ActionSkippedHeld {
					t.Fatalf("results = %+v, want single skipped_held", doc.Results)
				}
				if opener.created != 0 {
					t.Fatalf("TabCreate calls = %d, want 0 for held PR", opener.created)
				}
			})
		})
	}
}

type countingOpener struct {
	created int
}

func (o *countingOpener) TabList(context.Context) ([]herdr.Tab, error) { return nil, nil }

func (o *countingOpener) WorkspaceList(context.Context) ([]herdr.Workspace, error) { return nil, nil }

func (o *countingOpener) TabCreate(context.Context, string, string, string) (herdr.NewTab, error) {
	o.created++
	return herdr.NewTab{TabID: "t1", PaneID: "p1"}, nil
}

func (o *countingOpener) AgentStart(context.Context, string, string, string, []string, time.Duration) error {
	return nil
}

func (o *countingOpener) Wait(context.Context, string, []string, time.Duration) herdr.PromptOutcome {
	return herdr.PromptOutcome{Status: herdr.PromptMatched}
}
func (o *countingOpener) TabClose(context.Context, string) error { return nil }

func TestHeldPRsListsSource(t *testing.T) {
	t.Parallel()

	holdPath := filepath.Join(t.TempDir(), "holds.tsv")
	if err := os.WriteFile(holdPath, []byte("acme/widgets#2\talice\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	held := LoadHoldFile(context.Background(), holdPath)
	cfg := config.Defaults()
	cfg.DispatchHoldFile = holdPath
	cfg.Policy.HoldLabels = []string{"hold", "do-not-merge"}

	doc := scan.Document{
		PRs: []scan.PR{
			{Repo: "acme/widgets", Number: 3, State: "open", Labels: []string{"do-not-merge"}},
			{Repo: "acme/widgets", Number: 2, State: "open"},
			{Repo: "acme/widgets", Number: 1, State: "open"},
			{Repo: "acme/widgets", Number: 4, State: "open", OutOfScope: "tab on linux2", Labels: []string{"hold"}},
		},
	}
	got := HeldPRs(doc, cfg, held)
	if len(got) != 2 {
		t.Fatalf("HeldPRs() = %+v, want 2 entries", got)
	}
	if got[0].PR != "acme/widgets#2" || got[0].Source != HoldSourceFile || got[0].File != holdPath {
		t.Errorf("got[0] = %+v, want file hold for #2", got[0])
	}
	if got[1].PR != "acme/widgets#3" || got[1].Source != HoldSourceLabel || got[1].Label != "do-not-merge" {
		t.Errorf("got[1] = %+v, want label hold for #3", got[1])
	}
}
