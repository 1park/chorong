package config

import (
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestLoadMainReviewConfig(t *testing.T) {
	t.Parallel()

	defaults := Defaults()
	if defaults.DispatchMainReviews != DispatchMainReviewsOff {
		t.Fatalf("Defaults().DispatchMainReviews = %q, want %q", defaults.DispatchMainReviews, DispatchMainReviewsOff)
	}
	if !slices.Equal(defaults.MainReviewStates, []string{"COMMENTED", "CHANGES_REQUESTED"}) {
		t.Fatalf("Defaults().MainReviewStates = %v, want [COMMENTED CHANGES_REQUESTED]", defaults.MainReviewStates)
	}
	if defaults.MainReviewComments {
		t.Fatal("Defaults().MainReviewComments = true, want false")
	}
	if len(defaults.MainReviewTeams) != 0 || len(defaults.MainReviewLogins) != 0 || len(defaults.MainReviewLabels) != 0 || len(defaults.MainReviewIgnorePatterns) != 0 {
		t.Fatalf("Defaults() main_review lists should be empty: teams=%v logins=%v labels=%v ignore=%v",
			defaults.MainReviewTeams, defaults.MainReviewLogins, defaults.MainReviewLabels, defaults.MainReviewIgnorePatterns)
	}
	for _, want := range []string{"{url}", "{body_path}", "{author}", "{number}"} {
		if !strings.Contains(defaults.MainReviewPromptTemplate, want) {
			t.Errorf("default MainReviewPromptTemplate missing placeholder %s", want)
		}
	}
	if strings.Contains(defaults.MainReviewPromptTemplate, "--add-reviewer") || strings.Contains(strings.ToLower(defaults.MainReviewPromptTemplate), "re-request") {
		t.Errorf("default MainReviewPromptTemplate must not contain a reviewer re-request paragraph:\n%s", defaults.MainReviewPromptTemplate)
	}

	t.Run("full valid config", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		tmplPath := filepath.Join(dir, "main_review.tmpl")
		mustWrite(t, tmplPath, "Review {url} by {author} on #{number}: {body_path}")
		cfgPath := filepath.Join(dir, "prsync.config")
		mustWrite(t, cfgPath, strings.Join([]string{
			"dispatch_main_reviews=on",
			"main_review_states=changes_requested, COMMENTED",
			"main_review_comments=true",
			"main_review_teams=acme/core, acme/sec",
			"main_review_logins=alice, bob",
			"main_review_labels=needs-review, area: backend",
			"main_review_ignore_patterns=^/retest,^@coderabbitai\\s+review",
			"main_review_prompt_template=@" + tmplPath,
		}, "\n")+"\n")

		got, err := Load(cfgPath)
		if err != nil {
			t.Fatalf("Load() unexpected error: %v", err)
		}
		if got.DispatchMainReviews != DispatchMainReviewsOn {
			t.Errorf("DispatchMainReviews = %q, want %q", got.DispatchMainReviews, DispatchMainReviewsOn)
		}
		if !slices.Equal(got.MainReviewStates, []string{"CHANGES_REQUESTED", "COMMENTED"}) {
			t.Errorf("MainReviewStates = %v, want [CHANGES_REQUESTED COMMENTED]", got.MainReviewStates)
		}
		if !got.MainReviewComments {
			t.Error("MainReviewComments = false, want true")
		}
		if !slices.Equal(got.MainReviewTeams, []string{"acme/core", "acme/sec"}) {
			t.Errorf("MainReviewTeams = %v, want [acme/core acme/sec]", got.MainReviewTeams)
		}
		if !slices.Equal(got.MainReviewLogins, []string{"alice", "bob"}) {
			t.Errorf("MainReviewLogins = %v, want [alice bob]", got.MainReviewLogins)
		}
		if !slices.Equal(got.MainReviewLabels, []string{"needs-review", "area: backend"}) {
			t.Errorf("MainReviewLabels = %v, want [needs-review area: backend]", got.MainReviewLabels)
		}
		if len(got.MainReviewIgnorePatterns) != 2 {
			t.Fatalf("len(MainReviewIgnorePatterns) = %d, want 2", len(got.MainReviewIgnorePatterns))
		}
		if !got.MainReviewIgnorePatterns[0].MatchString("/retest") {
			t.Error("first ignore pattern should match /retest")
		}
		if !got.MainReviewIgnorePatterns[1].MatchString("@coderabbitai review") {
			t.Error("second ignore pattern should match @coderabbitai review")
		}
		if got.MainReviewPromptTemplate != "Review {url} by {author} on #{number}: {body_path}" {
			t.Errorf("MainReviewPromptTemplate = %q", got.MainReviewPromptTemplate)
		}
	})

	t.Run("ignore patterns from file", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		patPath := filepath.Join(dir, "ignore.txt")
		mustWrite(t, patPath, "# bot commands\n^/retest\n\n^/rerun\\s+[a-z]{1,3}$\n")
		cfgPath := filepath.Join(dir, "prsync.config")
		mustWrite(t, cfgPath, "main_review_ignore_patterns=@"+patPath+"\n")

		got, err := Load(cfgPath)
		if err != nil {
			t.Fatalf("Load() unexpected error: %v", err)
		}
		if len(got.MainReviewIgnorePatterns) != 2 {
			t.Fatalf("len(MainReviewIgnorePatterns) = %d, want 2", len(got.MainReviewIgnorePatterns))
		}
		if !got.MainReviewIgnorePatterns[1].MatchString("/rerun ci") {
			t.Error("file ignore pattern should match /rerun ci")
		}
	})

	t.Run("empty main_review_states allowed", func(t *testing.T) {
		t.Parallel()
		p := filepath.Join(t.TempDir(), "prsync.config")
		mustWrite(t, p, "dispatch_main_reviews=on\nmain_review_states=\nmain_review_comments=true\n")
		got, err := Load(p)
		if err != nil {
			t.Fatalf("Load() unexpected error: %v", err)
		}
		if len(got.MainReviewStates) != 0 {
			t.Errorf("MainReviewStates = %v, want empty", got.MainReviewStates)
		}
	})

	for _, tc := range []struct {
		name    string
		body    string
		wantKey string
	}{
		{name: "invalid dispatch_main_reviews", body: "dispatch_main_reviews=auto\n", wantKey: "dispatch_main_reviews"},
		{name: "empty dispatch_main_reviews", body: "dispatch_main_reviews=\n", wantKey: "dispatch_main_reviews"},
		{name: "invalid main_review_states", body: "main_review_states=COMMENTED,BOGUS\n", wantKey: "main_review_states"},
		{name: "invalid main_review_comments", body: "main_review_comments=yes\n", wantKey: "main_review_comments"},
		{name: "invalid main_review_teams", body: "main_review_teams=not-a-team\n", wantKey: "main_review_teams"},
		{name: "invalid main_review_ignore_patterns", body: "main_review_ignore_patterns=[unclosed\n", wantKey: "main_review_ignore_patterns"},
		{name: "missing main_review_prompt_template file", body: "main_review_prompt_template=@/nonexistent/main_review.tmpl\n", wantKey: "main_review_prompt_template"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := filepath.Join(t.TempDir(), "bad.config")
			mustWrite(t, p, tc.body)
			_, err := Load(p)
			var keyErr *KeyError
			if !errors.As(err, &keyErr) || keyErr.Key != tc.wantKey {
				t.Fatalf("Load(%q) error = %v, want KeyError(%s)", tc.body, err, tc.wantKey)
			}
		})
	}
}

func TestResolveBuiltinMainReviewPrompt(t *testing.T) {
	t.Parallel()

	cfg := Defaults()
	cfg.DispatchCatchup = "merge"
	resolved := ResolveBuiltinPrompt(cfg.MainReviewPromptTemplate, cfg)
	if !strings.Contains(resolved, "merge origin/{base} into {head}") {
		t.Errorf("ResolveBuiltinPrompt(merge) missing merge preamble:\n%s", resolved)
	}
	if strings.Contains(resolved, "--add-reviewer") || strings.Contains(strings.ToLower(resolved), "re-request") {
		t.Errorf("ResolveBuiltinPrompt(merge) must not include reviewer re-request:\n%s", resolved)
	}
}
