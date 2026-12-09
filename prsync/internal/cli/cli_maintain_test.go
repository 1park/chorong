package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chorong-sh/chorong/prsync/internal/ledger"
	"github.com/chorong-sh/chorong/prsync/internal/policy"
	"github.com/chorong-sh/chorong/prsync/internal/scan"
	executor "github.com/jaeyeom/go-cmdexec"
)

func TestMaintainAndLedgerCLI(t *testing.T) {
	dir := t.TempDir()
	ledgerPath := filepath.Join(dir, "ledger.jsonl")
	cfgPath := filepath.Join(dir, "prsync.config")
	backendScript := filepath.Join(dir, "fake-backend.sh")

	script := `#!/bin/sh
case "$1" in
  list-sessions)
    printf '[{"id":"s1","label":"PROJ-10","status":"idle"}]\n'
    ;;
  read-idle)
    printf '{"idle":true,"has_dialog":false,"status":"idle"}\n'
    ;;
  send-prompt)
    cat >/dev/null
    printf '{"status":"done"}\n'
    ;;
esac
`
	if err := os.WriteFile(backendScript, []byte(script), 0o700); err != nil {
		t.Fatalf("write backend script: %v", err)
	}
	cfgBody := "policy_rebase=auto\nagent_backend=command\nagent_backend_cmd=" + backendScript + "\ndispatch_ledger_file=" + ledgerPath + "\n"
	if err := os.WriteFile(cfgPath, []byte(cfgBody), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	id := "PROJ-10"
	scanDoc := scan.Document{
		PRs: []scan.PR{{
			Repo:             "acme/widgets",
			Number:           10,
			Title:            "[PROJ-10] Rebase me",
			URL:              "https://github.com/acme/widgets/pull/10",
			State:            "open",
			Identifier:       &id,
			Base:             "main",
			Head:             "feat/rebase",
			HeadSHA:          "abc1234567",
			MergeStateStatus: "BEHIND",
			Mergeable:        "MERGEABLE",
		}},
	}
	scanBytes, err := json.Marshal(scanDoc)
	if err != nil {
		t.Fatalf("marshal scan: %v", err)
	}
	stdinFile := filepath.Join(dir, "scan.json")
	if err := os.WriteFile(stdinFile, scanBytes, 0o600); err != nil {
		t.Fatalf("write scan file: %v", err)
	}

	// Run maintain in default line-output mode.
	runWithStdin := func(args []string) (int, string, string) {
		f, err := os.Open(stdinFile)
		if err != nil {
			t.Fatalf("open stdin file: %v", err)
		}
		defer f.Close()
		oldStdin := os.Stdin
		os.Stdin = f
		defer func() { os.Stdin = oldStdin }()

		var stdout, stderr bytes.Buffer
		code := Execute(context.Background(), args, &stdout, &stderr, executor.NewBasicExecutor())
		return code, stdout.String(), stderr.String()
	}

	code, out, errOut := runWithStdin([]string{"maintain", "--config", cfgPath, "--stdin"})
	if code != ExitOK {
		t.Fatalf("maintain exited %d, stderr=%q, stdout=%q", code, errOut, out)
	}
	if !strings.Contains(out, "DISPATCH") || !strings.Contains(out, "acme/widgets#10") || !strings.Contains(out, "rebase") {
		t.Fatalf("maintain stdout = %q", out)
	}

	// Second run in JSON mode must skip as already_dispatched.
	code, out, errOut = runWithStdin([]string{"maintain", "--config", cfgPath, "--stdin", "--json"})
	if code != ExitOK {
		t.Fatalf("second maintain exited %d, stderr=%q", code, errOut)
	}
	var doc policy.Document
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("unmarshal maintain JSON: %v\n%s", err, out)
	}
	if len(doc.Decisions) != 1 || doc.Decisions[0].Decision != policy.DecisionSkip || doc.Decisions[0].Reason != "already_dispatched" {
		t.Fatalf("second run decisions = %+v", doc.Decisions)
	}

	// Query ledger CLI in both text and JSON modes.
	var stdout, stderr bytes.Buffer
	code = Execute(context.Background(), []string{"ledger", "--config", cfgPath, "--pr", "acme/widgets#10"}, &stdout, &stderr, executor.NewBasicExecutor())
	if code != ExitOK {
		t.Fatalf("ledger exited %d, stderr=%q", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "acme/widgets#10") || !strings.Contains(stdout.String(), "dispatched") {
		t.Fatalf("ledger stdout = %q", stdout.String())
	}

	stdout.Reset()
	stderr.Reset()
	code = Execute(context.Background(), []string{"ledger", "--config", cfgPath, "--json"}, &stdout, &stderr, executor.NewBasicExecutor())
	if code != ExitOK {
		t.Fatalf("ledger --json exited %d, stderr=%q", code, stderr.String())
	}
	var entries []ledger.Entry
	if err := json.Unmarshal(stdout.Bytes(), &entries); err != nil {
		t.Fatalf("unmarshal ledger JSON: %v", err)
	}
	if len(entries) != 1 || entries[0].HeadSHA != "abc1234567" || entries[0].Time.IsZero() || time.Since(entries[0].Time) > time.Hour {
		t.Fatalf("ledger entries = %+v", entries)
	}
}

func TestMaintainNonZeroExitOnAPIError(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "prsync.config")
	// Point gh_bin at a nonexistent binary so the scan fails with an API/tool error.
	cfgBody := "gh_bin=/nonexistent/gh-binary\npolicy_rebase=auto\n"
	if err := os.WriteFile(cfgPath, []byte(cfgBody), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	var stdout, stderr bytes.Buffer
	code := Execute(context.Background(), []string{"maintain", "--config", cfgPath}, &stdout, &stderr, executor.NewBasicExecutor())
	if code == ExitOK {
		t.Fatalf("expected non-zero exit code on API error, got 0")
	}
}

func TestMaintainBotRereviewCLI(t *testing.T) {
	ghBin, herdrBin := fixtureBins(t)
	dir := t.TempDir()
	ledgerPath := filepath.Join(dir, "ledger.jsonl")
	cfgPath := filepath.Join(dir, "prsync.config")
	snapPath := filepath.Join(dir, "bot-snap.json")
	commentSentinel := filepath.Join(dir, "comment.txt")
	t.Setenv("GH_FAKE_BOT_REREVIEW_FILE", snapPath)
	t.Setenv("GH_FAKE_COMMENT_SENTINEL", commentSentinel)
	t.Setenv("GH_FAKE_COMMENT_URL", "https://github.com/acme/widgets/pull/123#issuecomment-555")

	snapJSON := `{
		"data":{"repository":{"pullRequest":{
			"commits":{"nodes":[{"commit":{"oid":"abc123def456","committedDate":"2026-06-01T10:00:00Z","pushedDate":"2026-06-01T10:05:00Z"}}]},
			"reviews":{"pageInfo":{"hasNextPage":false,"endCursor":""},"nodes":[{"author":{"login":"coderabbitai"},"state":"CHANGES_REQUESTED","submittedAt":"2026-06-01T09:50:00Z"}]},
			"reviewThreads":{"pageInfo":{"hasNextPage":false,"endCursor":""},"nodes":[{"id":"t1","isResolved":true,"comments":{"nodes":[{"author":{"login":"coderabbitai"}}]}}]},
			"comments":{"pageInfo":{"hasNextPage":false,"endCursor":""},"nodes":[]}
		}}}
	}`
	if err := os.WriteFile(snapPath, []byte(snapJSON), 0o600); err != nil {
		t.Fatalf("write snap: %v", err)
	}
	cfgBody := strings.Join([]string{
		"gh_bin=" + ghBin,
		"herdr_bin=" + herdrBin,
		"author=alice",
		"repos=acme/widgets",
		"state_file=" + filepath.Join(dir, "state.json"),
		"dispatch_ledger_file=" + ledgerPath,
		"bot_rereview=auto",
		"bot_rereview_login=coderabbitai[bot]",
		"bot_rereview_body=@coderabbitai review",
	}, "\n") + "\n"
	if err := os.WriteFile(cfgPath, []byte(cfgBody), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	var stdout, stderr bytes.Buffer
	code := Execute(context.Background(), []string{"maintain", "--config", cfgPath, "--pr", "acme/widgets#123", "--json"}, &stdout, &stderr, executor.NewBasicExecutor())
	if code != ExitOK {
		t.Fatalf("maintain exited %d, stderr=%q stdout=%q", code, stderr.String(), stdout.String())
	}
	var doc policy.Document
	if err := json.Unmarshal(stdout.Bytes(), &doc); err != nil {
		t.Fatalf("unmarshal maintain JSON: %v\n%s", err, stdout.String())
	}
	if len(doc.Decisions) != 1 || doc.Decisions[0].Decision != policy.DecisionDispatch || doc.Decisions[0].Kind != policy.KindBotRereview {
		t.Fatalf("decisions = %+v", doc.Decisions)
	}
	rawComment, err := os.ReadFile(commentSentinel)
	if err != nil {
		t.Fatalf("read comment sentinel: %v", err)
	}
	if !strings.Contains(string(rawComment), "@coderabbitai review") {
		t.Fatalf("comment args = %q", string(rawComment))
	}

	// Second run on same head skips as already_dispatched.
	stdout.Reset()
	stderr.Reset()
	code = Execute(context.Background(), []string{"maintain", "--config", cfgPath, "--pr", "acme/widgets#123", "--json"}, &stdout, &stderr, executor.NewBasicExecutor())
	if code != ExitOK {
		t.Fatalf("second maintain exited %d, stderr=%q", code, stderr.String())
	}
	if err := json.Unmarshal(stdout.Bytes(), &doc); err != nil {
		t.Fatalf("unmarshal second maintain JSON: %v", err)
	}
	if len(doc.Decisions) != 1 || doc.Decisions[0].Decision != policy.DecisionSkip || doc.Decisions[0].Reason != "already_dispatched" {
		t.Fatalf("second run decisions = %+v", doc.Decisions)
	}
}

func TestMaintainNonMainDefaultBranchAndFallbackCLI(t *testing.T) {
	ghBin, herdrBin := fixtureBins(t)
	snapJSON := `{
		"data":{"repository":{"pullRequest":{
			"commits":{"nodes":[{"commit":{"oid":"abc123def456","committedDate":"2026-06-01T10:00:00Z","pushedDate":"2026-06-01T10:05:00Z"}}]},
			"reviews":{"pageInfo":{"hasNextPage":false,"endCursor":""},"nodes":[{"author":{"login":"coderabbitai"},"state":"CHANGES_REQUESTED","submittedAt":"2026-06-01T09:50:00Z"}]},
			"reviewThreads":{"pageInfo":{"hasNextPage":false,"endCursor":""},"nodes":[{"id":"t1","isResolved":true,"comments":{"nodes":[{"author":{"login":"coderabbitai"}}]}}]},
			"comments":{"pageInfo":{"hasNextPage":false,"endCursor":""},"nodes":[]}
		}}}
	}`

	makeSearchJSON := func(baseRef string) string {
		return `{
			"data":{"search":{"nodes":[{
				"number":123,
				"title":"[PROJ-123] Fix the widget",
				"url":"https://github.com/acme/widgets/pull/123",
				"state":"OPEN",
				"baseRefName":"` + baseRef + `",
				"headRefName":"fix-widget",
				"headRefOid":"abc123def456",
				"updatedAt":"2026-01-01T10:00:00Z",
				"mergeable":"MERGEABLE",
				"mergeStateStatus":"CLEAN",
				"isDraft":false,
				"reviewDecision":"APPROVED",
				"reviewRequests":{"nodes":[]}
			}]}}
		}`
	}

	runCase := func(t *testing.T, baseRef, defaultBranch string, failFetch bool, extraCfg string) (policy.Document, int) {
		t.Helper()
		dir := t.TempDir()
		searchPath := filepath.Join(dir, "search.json")
		snapPath := filepath.Join(dir, "snap.json")
		dbLog := filepath.Join(dir, "db.log")
		cfgPath := filepath.Join(dir, "prsync.config")
		if err := os.WriteFile(searchPath, []byte(makeSearchJSON(baseRef)), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(snapPath, []byte(snapJSON), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("GH_FAKE_OPEN_PR_SEARCH_FILE", searchPath)
		t.Setenv("GH_FAKE_BOT_REREVIEW_FILE", snapPath)
		t.Setenv("GH_FAKE_DEFAULT_BRANCH_LOG", dbLog)
		if failFetch {
			t.Setenv("GH_FAKE_DEFAULT_BRANCH_FAIL", "1")
			t.Setenv("GH_FAKE_DEFAULT_BRANCH", "")
		} else {
			t.Setenv("GH_FAKE_DEFAULT_BRANCH_FAIL", "")
			t.Setenv("GH_FAKE_DEFAULT_BRANCH", defaultBranch)
		}
		cfgBody := strings.Join([]string{
			"gh_bin=" + ghBin,
			"herdr_bin=" + herdrBin,
			"author=alice",
			"repos=acme/widgets",
			"state_file=" + filepath.Join(dir, "state.json"),
			"dispatch_ledger_file=" + filepath.Join(dir, "ledger.jsonl"),
			"bot_rereview=dry-run",
			"bot_rereview_login=coderabbitai[bot]",
			"bot_rereview_body=@coderabbitai review",
			extraCfg,
		}, "\n") + "\n"
		if err := os.WriteFile(cfgPath, []byte(cfgBody), 0o600); err != nil {
			t.Fatal(err)
		}

		runOnce := func() policy.Document {
			var stdout, stderr bytes.Buffer
			code := Execute(context.Background(), []string{"maintain", "--config", cfgPath, "--json"}, &stdout, &stderr, executor.NewBasicExecutor())
			if code != ExitOK {
				t.Fatalf("maintain exited %d, stderr=%q stdout=%q", code, stderr.String(), stdout.String())
			}
			var doc policy.Document
			if err := json.Unmarshal(stdout.Bytes(), &doc); err != nil {
				t.Fatalf("unmarshal maintain JSON: %v\n%s", err, stdout.String())
			}
			return doc
		}

		doc := runOnce()
		// Run a second time against the same cache to verify caching across rounds.
		_ = runOnce()
		rawLog, _ := os.ReadFile(dbLog)
		calls := strings.Count(string(rawLog), "defaultBranchRef")
		return doc, calls
	}

	t.Run("default branch trunk with base trunk runs policy and caches across rounds", func(t *testing.T) {
		doc, calls := runCase(t, "trunk", "trunk", false, "")
		if len(doc.Decisions) != 1 || doc.Decisions[0].Decision != policy.DecisionDryRun {
			t.Fatalf("decisions = %+v, want dry-run (not stacked_pr)", doc.Decisions)
		}
		if calls != 1 {
			t.Fatalf("defaultBranchRef calls across two rounds = %d, want 1", calls)
		}
	})

	t.Run("default branch trunk with base feature-x skips as stacked_pr", func(t *testing.T) {
		doc, _ := runCase(t, "feature-x", "trunk", false, "")
		if len(doc.Decisions) != 1 || doc.Decisions[0].Decision != policy.DecisionSkip || doc.Decisions[0].Reason != "stacked_pr" {
			t.Fatalf("decisions = %+v, want skip stacked_pr", doc.Decisions)
		}
	})

	t.Run("default branch fetch error falls back to guard_default_branches", func(t *testing.T) {
		docSkipped, calls := runCase(t, "trunk", "", true, "")
		if len(docSkipped.Decisions) != 1 || docSkipped.Decisions[0].Decision != policy.DecisionSkip || docSkipped.Decisions[0].Reason != "stacked_pr" {
			t.Fatalf("default fallback decisions = %+v, want skip stacked_pr", docSkipped.Decisions)
		}
		if calls != 2 {
			t.Fatalf("failed defaultBranchRef calls across two rounds = %d, want 2 (failure not cached)", calls)
		}

		docAllowed, _ := runCase(t, "trunk", "", true, "guard_default_branches=trunk")
		if len(docAllowed.Decisions) != 1 || docAllowed.Decisions[0].Decision != policy.DecisionDryRun {
			t.Fatalf("custom fallback decisions = %+v, want dry-run", docAllowed.Decisions)
		}
	})
}
