package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const testCodeowners = `
# Default owner for the entire repository.
* @jaeyeom

# decide web package.
/decide/web/ @jaeyeom @kimjhyun0627
`

func TestParseCodeownersAndMatch(t *testing.T) {
	rules := parseCodeowners(testCodeowners)
	if len(rules) != 2 {
		t.Fatalf("len(rules) = %d, want 2", len(rules))
	}

	tests := []struct {
		name       string
		file       string
		wantOwners []string
	}{
		{
			name:       "root file matches default",
			file:       "README.md",
			wantOwners: []string{"jaeyeom"},
		},
		{
			name:       "decide non-web file matches default",
			file:       "decide/keys.go",
			wantOwners: []string{"jaeyeom"},
		},
		{
			name:       "decide web direct file",
			file:       "decide/web/static_test.go",
			wantOwners: []string{"jaeyeom", "kimjhyun0627"},
		},
		{
			name:       "decide web nested static file",
			file:       "decide/web/static/styles.css",
			wantOwners: []string{"jaeyeom", "kimjhyun0627"},
		},
		{
			name:       "decide web prefix trap does not match",
			file:       "decide/webhook/main.go",
			wantOwners: []string{"jaeyeom"},
		},
		{
			name:       "workflow file matches default",
			file:       ".github/workflows/ownership-gate.yml",
			wantOwners: []string{"jaeyeom"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rule, ok := lastMatchingRule(rules, tc.file)
			if !ok {
				t.Fatalf("lastMatchingRule(%q) = not found, want match", tc.file)
			}
			if strings.Join(rule.owners, ",") != strings.Join(tc.wantOwners, ",") {
				t.Errorf("lastMatchingRule(%q) owners = %v, want %v", tc.file, rule.owners, tc.wantOwners)
			}
		})
	}
}

func TestEvaluate(t *testing.T) {
	rules := parseCodeowners(testCodeowners)

	tests := []struct {
		name      string
		pr        pullRequest
		files     []prFile
		reviews   []prReview
		wantState string
		wantSub   string
	}{
		{
			name: "kimjhyun0627 self-merges decide/web changes",
			pr: pullRequest{
				Number:       10,
				Head:         gitRef{SHA: "sha1"},
				User:         ghUser{Login: "kimjhyun0627"},
				ChangedFiles: 2,
			},
			files: []prFile{
				{Filename: "decide/web/static/app.js"},
				{Filename: "decide/web/static_test.go"},
			},
			wantState: "success",
			wantSub:   "All 2 file(s) covered",
		},
		{
			name: "kimjhyun0627 case-insensitive login",
			pr: pullRequest{
				Number:       11,
				Head:         gitRef{SHA: "sha1"},
				User:         ghUser{Login: "KimJhyun0627"},
				ChangedFiles: 1,
			},
			files: []prFile{
				{Filename: "decide/web/BUILD.bazel"},
			},
			wantState: "success",
			wantSub:   "All 1 file(s) covered",
		},
		{
			name: "kimjhyun0627 touches file outside decide/web without approval",
			pr: pullRequest{
				Number:       12,
				Head:         gitRef{SHA: "sha1"},
				User:         ghUser{Login: "kimjhyun0627"},
				ChangedFiles: 2,
			},
			files: []prFile{
				{Filename: "decide/web/static/app.js"},
				{Filename: "decide/keys.go"},
			},
			wantState: "failure",
			wantSub:   "Needs approval from @jaeyeom (decide/keys.go)",
		},
		{
			name: "kimjhyun0627 touches file outside decide/web with jaeyeom approval on head sha",
			pr: pullRequest{
				Number:       13,
				Head:         gitRef{SHA: "sha1"},
				User:         ghUser{Login: "kimjhyun0627"},
				ChangedFiles: 2,
			},
			files: []prFile{
				{Filename: "decide/web/static/app.js"},
				{Filename: "decide/keys.go"},
			},
			reviews: []prReview{
				{User: ghUser{Login: "jaeyeom"}, State: "APPROVED", CommitID: "sha1"},
			},
			wantState: "success",
			wantSub:   "All 2 file(s) covered",
		},
		{
			name: "stale approval on older commit does not satisfy gate",
			pr: pullRequest{
				Number:       14,
				Head:         gitRef{SHA: "sha2"},
				User:         ghUser{Login: "kimjhyun0627"},
				ChangedFiles: 1,
			},
			files: []prFile{
				{Filename: "decide/keys.go"},
			},
			reviews: []prReview{
				{User: ghUser{Login: "jaeyeom"}, State: "APPROVED", CommitID: "sha1"},
			},
			wantState: "failure",
			wantSub:   "Needs approval from @jaeyeom",
		},
		{
			name: "dismissed approval does not satisfy gate",
			pr: pullRequest{
				Number:       15,
				Head:         gitRef{SHA: "sha1"},
				User:         ghUser{Login: "kimjhyun0627"},
				ChangedFiles: 1,
			},
			files: []prFile{
				{Filename: "decide/keys.go"},
			},
			reviews: []prReview{
				{User: ghUser{Login: "jaeyeom"}, State: "APPROVED", CommitID: "sha1"},
				{User: ghUser{Login: "jaeyeom"}, State: "DISMISSED", CommitID: "sha1"},
			},
			wantState: "failure",
			wantSub:   "Needs approval from @jaeyeom",
		},
		{
			name: "follow-up comment preserves approval",
			pr: pullRequest{
				Number:       16,
				Head:         gitRef{SHA: "sha1"},
				User:         ghUser{Login: "kimjhyun0627"},
				ChangedFiles: 1,
			},
			files: []prFile{
				{Filename: "decide/keys.go"},
			},
			reviews: []prReview{
				{User: ghUser{Login: "jaeyeom"}, State: "APPROVED", CommitID: "sha1"},
				{User: ghUser{Login: "jaeyeom"}, State: "COMMENTED", CommitID: "sha1"},
			},
			wantState: "success",
			wantSub:   "All 1 file(s) covered",
		},
		{
			name: "changes requested by owner blocks self-merge",
			pr: pullRequest{
				Number:       17,
				Head:         gitRef{SHA: "sha1"},
				User:         ghUser{Login: "kimjhyun0627"},
				ChangedFiles: 1,
			},
			files: []prFile{
				{Filename: "decide/web/static/app.js"},
			},
			reviews: []prReview{
				{User: ghUser{Login: "jaeyeom"}, State: "CHANGES_REQUESTED", CommitID: "sha1"},
			},
			wantState: "failure",
			wantSub:   "Changes requested by @jaeyeom",
		},
		{
			name: "changes requested cleared by subsequent approval",
			pr: pullRequest{
				Number:       18,
				Head:         gitRef{SHA: "sha2"},
				User:         ghUser{Login: "kimjhyun0627"},
				ChangedFiles: 1,
			},
			files: []prFile{
				{Filename: "decide/web/static/app.js"},
			},
			reviews: []prReview{
				{User: ghUser{Login: "jaeyeom"}, State: "CHANGES_REQUESTED", CommitID: "sha1"},
				{User: ghUser{Login: "jaeyeom"}, State: "APPROVED", CommitID: "sha2"},
			},
			wantState: "success",
		},
		{
			name: "rename from outside decide/web into decide/web requires jaeyeom",
			pr: pullRequest{
				Number:       19,
				Head:         gitRef{SHA: "sha1"},
				User:         ghUser{Login: "kimjhyun0627"},
				ChangedFiles: 1,
			},
			files: []prFile{
				{Filename: "decide/web/moved.go", PreviousFilename: "decide/keys.go"},
			},
			wantState: "failure",
			wantSub:   "Needs approval from @jaeyeom (decide/keys.go)",
		},
		{
			name: "external contributor touching decide/web needs owner approval",
			pr: pullRequest{
				Number:       20,
				Head:         gitRef{SHA: "sha1"},
				User:         ghUser{Login: "external"},
				ChangedFiles: 1,
			},
			files: []prFile{
				{Filename: "decide/web/static/styles.css"},
			},
			wantState: "failure",
			wantSub:   "Needs approval from @jaeyeom/@kimjhyun0627",
		},
		{
			name: "external contributor touching decide/web approved by kimjhyun0627 passes",
			pr: pullRequest{
				Number:       21,
				Head:         gitRef{SHA: "sha1"},
				User:         ghUser{Login: "external"},
				ChangedFiles: 1,
			},
			files: []prFile{
				{Filename: "decide/web/static/styles.css"},
			},
			reviews: []prReview{
				{User: ghUser{Login: "kimjhyun0627"}, State: "APPROVED", CommitID: "sha1"},
			},
			wantState: "success",
		},
		{
			name: "jaeyeom PR touching anywhere passes",
			pr: pullRequest{
				Number:       22,
				Head:         gitRef{SHA: "sha1"},
				User:         ghUser{Login: "jaeyeom"},
				ChangedFiles: 2,
			},
			files: []prFile{
				{Filename: "Makefile"},
				{Filename: "decide/web/static/app.js"},
			},
			wantState: "success",
		},
		{
			name: "truncated file list fails closed for non-default owner",
			pr: pullRequest{
				Number:       23,
				Head:         gitRef{SHA: "sha1"},
				User:         ghUser{Login: "kimjhyun0627"},
				ChangedFiles: 3500,
			},
			files: []prFile{
				{Filename: "decide/web/static/app.js"},
			},
			wantState: "failure",
			wantSub:   "truncated",
		},
		{
			name: "truncated file list passes when default owner approves",
			pr: pullRequest{
				Number:       24,
				Head:         gitRef{SHA: "sha1"},
				User:         ghUser{Login: "kimjhyun0627"},
				ChangedFiles: 3500,
			},
			files: []prFile{
				{Filename: "decide/web/static/app.js"},
			},
			reviews: []prReview{
				{User: ghUser{Login: "jaeyeom"}, State: "APPROVED", CommitID: "sha1"},
			},
			wantState: "success",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := evaluate(rules, tc.pr, tc.files, tc.reviews)
			if got.state != tc.wantState {
				t.Errorf("state = %q, want %q (description: %q)", got.state, tc.wantState, got.description)
			}
			if tc.wantSub != "" && !strings.Contains(got.description, tc.wantSub) {
				t.Errorf("description = %q, want substring %q", got.description, tc.wantSub)
			}
			if len([]rune(got.description)) > 140 {
				t.Errorf("description length = %d runes, exceeds GitHub 140 char limit: %q", len([]rune(got.description)), got.description)
			}
		})
	}
}

type handlerRoundTripper struct {
	handler http.Handler
}

func (h handlerRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	h.handler.ServeHTTP(rec, req)
	return rec.Result(), nil
}

func TestRunEndToEndByPRAndByHeadSHA(t *testing.T) {
	const fakeAPI = "https://api.example.test"
	var posted []commitStatusRequest

	mux := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-token" {
			http.Error(w, "missing auth", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/chorong-sh/chorong/pulls":
			_ = json.NewEncoder(w).Encode([]pullRequest{
				{
					Number:         42,
					State:          "open",
					Base:           gitRef{Ref: "main"},
					Head:           gitRef{SHA: "fork-head-sha"},
					MergeCommitSHA: "merge-sha",
					User:           ghUser{Login: "kimjhyun0627"},
					ChangedFiles:   2,
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/chorong-sh/chorong/pulls/42":
			_ = json.NewEncoder(w).Encode(pullRequest{
				Number:         42,
				State:          "open",
				Base:           gitRef{Ref: "main"},
				Head:           gitRef{SHA: "fork-head-sha"},
				MergeCommitSHA: "merge-sha",
				User:           ghUser{Login: "kimjhyun0627"},
				ChangedFiles:   2,
			})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/chorong-sh/chorong/pulls/42/files":
			if r.URL.Query().Get("page") == "2" {
				_ = json.NewEncoder(w).Encode([]prFile{{Filename: "decide/web/static_test.go"}})
				return
			}
			w.Header().Set("Link", `<`+fakeAPI+`/repos/chorong-sh/chorong/pulls/42/files?page=2>; rel="next"`)
			_ = json.NewEncoder(w).Encode([]prFile{{Filename: "decide/web/static/app.js"}})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/chorong-sh/chorong/pulls/42/reviews":
			_ = json.NewEncoder(w).Encode([]prReview{})
		case r.Method == http.MethodPost && r.URL.Path == "/repos/chorong-sh/chorong/statuses/fork-head-sha":
			var req commitStatusRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			posted = append(posted, req)
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{}`))
		default:
			http.NotFound(w, r)
		}
	})

	coPath := filepath.Join(t.TempDir(), "CODEOWNERS")
	if err := os.WriteFile(coPath, []byte(testCodeowners), 0o600); err != nil {
		t.Fatalf("write CODEOWNERS: %v", err)
	}

	baseCfg := config{
		codeownersPath: coPath,
		repo:           "chorong-sh/chorong",
		baseBranch:     "main",
		statusContext:  "Ownership Gate",
		targetURL:      "https://github.com/chorong-sh/chorong/actions/runs/1",
		token:          "test-token",
		apiURL:         fakeAPI,
		transport:      handlerRoundTripper{handler: mux},
	}

	// 1. Lookup by head SHA (workflow_run path for fork reviews).
	bySHA := baseCfg
	bySHA.headSHA = "fork-head-sha"
	if err := run(context.Background(), bySHA); err != nil {
		t.Fatalf("run(bySHA) error = %v", err)
	}

	// 2. Lookup by PR number (pull_request_target path).
	byPR := baseCfg
	byPR.prNumber = 42
	if err := run(context.Background(), byPR); err != nil {
		t.Fatalf("run(byPR) error = %v", err)
	}

	// 3. Merge queue check pass-through (merge_group path).
	byMG := baseCfg
	byMG.mergeGroupSHA = "fork-head-sha"
	if err := run(context.Background(), byMG); err != nil {
		t.Fatalf("run(byMG) error = %v", err)
	}

	if len(posted) != 3 {
		t.Fatalf("posted %d statuses, want 3", len(posted))
	}
	for i, s := range posted {
		if s.State != "success" || s.Context != "Ownership Gate" {
			t.Errorf("posted[%d] = %+v, want success / Ownership Gate", i, s)
		}
	}
	if !strings.Contains(posted[2].Description, "merge queue") {
		t.Errorf("merge group status description = %q, want mention of merge queue", posted[2].Description)
	}
}

func TestRepoCodeownersMatchesExpectedPaths(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", ".github", "CODEOWNERS"))
	if err != nil {
		t.Fatalf("read repo .github/CODEOWNERS: %v", err)
	}
	rules := parseCodeowners(string(data))

	r1, ok := lastMatchingRule(rules, "decide/web/static/app.js")
	if !ok || strings.Join(r1.owners, ",") != "jaeyeom,kimjhyun0627" {
		t.Errorf("decide/web/static/app.js owners = %v (ok=%v), want [jaeyeom kimjhyun0627]", r1.owners, ok)
	}
	r2, ok := lastMatchingRule(rules, "decide/keys.go")
	if !ok || strings.Join(r2.owners, ",") != "jaeyeom" {
		t.Errorf("decide/keys.go owners = %v (ok=%v), want [jaeyeom]", r2.owners, ok)
	}
}
