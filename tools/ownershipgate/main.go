// Command ownershipgate evaluates a GitHub pull request's changed files against
// the base branch's CODEOWNERS file and posts a commit status to the PR's head
// commit.
//
// Unlike GitHub's native "Require review from Code Owners" check, a PR author
// who is a code owner for every file they changed satisfies the gate without
// needing an external approval, while any file outside their owned paths still
// requires an up-to-date approval on the PR's head commit from a code owner.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"
)

const (
	defaultAPIURL        = "https://api.github.com"
	defaultStatusContext = "Ownership Gate"
	maxDescriptionRunes  = 140
	maxPages             = 50
)

type config struct {
	codeownersPath string
	repo           string
	baseBranch     string
	prNumber       int
	headSHA        string
	mergeGroupSHA  string
	statusContext  string
	targetURL      string
	token          string
	apiURL         string
	transport      http.RoundTripper
}

type codeRule struct {
	pattern string
	owners  []string
}

type ghUser struct {
	Login string `json:"login"`
}

type gitRef struct {
	Ref string `json:"ref"`
	SHA string `json:"sha"`
}

type pullRequest struct {
	Number         int    `json:"number"`
	State          string `json:"state"`
	Base           gitRef `json:"base"`
	Head           gitRef `json:"head"`
	MergeCommitSHA string `json:"merge_commit_sha"`
	User           ghUser `json:"user"`
	ChangedFiles   int    `json:"changed_files"`
}

type prFile struct {
	Filename         string `json:"filename"`
	PreviousFilename string `json:"previous_filename"`
}

type prReview struct {
	User     ghUser `json:"user"`
	State    string `json:"state"`
	CommitID string `json:"commit_id"`
}

type commitStatusRequest struct {
	State       string `json:"state"`
	Context     string `json:"context"`
	Description string `json:"description"`
	TargetURL   string `json:"target_url,omitempty"`
}

type decision struct {
	state       string
	description string
}

func main() {
	var cfg config
	flag.StringVar(&cfg.codeownersPath, "codeowners", ".github/CODEOWNERS", "Path to base-branch CODEOWNERS file")
	flag.StringVar(&cfg.repo, "repo", os.Getenv("GITHUB_REPOSITORY"), "GitHub repository (owner/name)")
	flag.StringVar(&cfg.baseBranch, "base", "main", "Target base branch to gate")
	flag.IntVar(&cfg.prNumber, "pr", 0, "Pull request number")
	flag.StringVar(&cfg.headSHA, "head-sha", "", "Commit SHA to resolve an open PR when -pr is not set")
	flag.StringVar(&cfg.mergeGroupSHA, "merge-group-sha", "", "Merge group head SHA to mark passing (PRs are gated before enqueuing)")
	flag.StringVar(&cfg.statusContext, "context", defaultStatusContext, "Commit status context name")
	flag.StringVar(&cfg.targetURL, "target-url", "", "URL attached to the commit status")
	flag.StringVar(&cfg.token, "token", os.Getenv("GITHUB_TOKEN"), "GitHub API bearer token")
	flag.StringVar(&cfg.apiURL, "api-url", os.Getenv("GITHUB_API_URL"), "GitHub REST API base URL")
	flag.Parse()

	if cfg.apiURL == "" {
		cfg.apiURL = defaultAPIURL
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	if err := run(ctx, cfg); err != nil {
		slog.Error("ownership gate failed", "err", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, cfg config) error {
	if cfg.repo == "" || !strings.Contains(cfg.repo, "/") {
		return fmt.Errorf("invalid -repo %q: want owner/name", cfg.repo)
	}
	if cfg.token == "" {
		return errors.New("missing GitHub token (-token or GITHUB_TOKEN)")
	}
	if cfg.prNumber == 0 && cfg.headSHA == "" && cfg.mergeGroupSHA == "" {
		return errors.New("must specify -pr, -head-sha, or -merge-group-sha")
	}

	client, err := newGHClient(cfg.apiURL, cfg.token, cfg.transport)
	if err != nil {
		return err
	}

	if cfg.mergeGroupSHA != "" {
		req := commitStatusRequest{
			State:       "success",
			Context:     cfg.statusContext,
			Description: "Verified before entering merge queue",
			TargetURL:   cfg.targetURL,
		}
		slog.Info("posting merge queue ownership gate status", "sha", cfg.mergeGroupSHA)
		if err := client.createCommitStatus(ctx, cfg.repo, cfg.mergeGroupSHA, req); err != nil {
			return fmt.Errorf("post merge group status for %s: %w", cfg.mergeGroupSHA, err)
		}
		return nil
	}

	raw, err := os.ReadFile(cfg.codeownersPath)
	if err != nil {
		return fmt.Errorf("read CODEOWNERS %s: %w", cfg.codeownersPath, err)
	}
	rules := parseCodeowners(string(raw))
	if len(rules) == 0 {
		return fmt.Errorf("CODEOWNERS %s contains no rules", cfg.codeownersPath)
	}

	var pr pullRequest
	if cfg.prNumber > 0 {
		pr, err = client.getPullRequest(ctx, cfg.repo, cfg.prNumber)
		if err != nil {
			return fmt.Errorf("get PR #%d: %w", cfg.prNumber, err)
		}
	} else {
		var found bool
		pr, found, err = client.findOpenPRBySHA(ctx, cfg.repo, cfg.baseBranch, cfg.headSHA)
		if err != nil {
			return fmt.Errorf("find open PR for %s: %w", cfg.headSHA, err)
		}
		if !found {
			slog.Info("no open pull request matched commit; skipping", "sha", cfg.headSHA, "base", cfg.baseBranch)
			return nil
		}
	}

	if pr.State != "open" {
		slog.Info("pull request is not open; skipping", "pr", pr.Number, "state", pr.State)
		return nil
	}
	if cfg.baseBranch != "" && pr.Base.Ref != cfg.baseBranch {
		slog.Info("pull request targets different base branch; skipping", "pr", pr.Number, "base", pr.Base.Ref, "want", cfg.baseBranch)
		return nil
	}

	files, err := client.listPRFiles(ctx, cfg.repo, pr.Number)
	if err != nil {
		return fmt.Errorf("list files for PR #%d: %w", pr.Number, err)
	}
	reviews, err := client.listPRReviews(ctx, cfg.repo, pr.Number)
	if err != nil {
		return fmt.Errorf("list reviews for PR #%d: %w", pr.Number, err)
	}

	dec := evaluate(rules, pr, files, reviews)
	slog.Info("evaluated ownership gate",
		"pr", pr.Number,
		"sha", pr.Head.SHA,
		"author", pr.User.Login,
		"state", dec.state,
		"description", dec.description,
	)

	req := commitStatusRequest{
		State:       dec.state,
		Context:     cfg.statusContext,
		Description: truncateRunes(dec.description, maxDescriptionRunes),
		TargetURL:   cfg.targetURL,
	}
	if err := client.createCommitStatus(ctx, cfg.repo, pr.Head.SHA, req); err != nil {
		return fmt.Errorf("post commit status for %s: %w", pr.Head.SHA, err)
	}
	return nil
}

func evaluate(rules []codeRule, pr pullRequest, files []prFile, reviews []prReview) decision {
	approved, changesRequested := resolveReviews(reviews, pr.Head.SHA)

	signers := make(map[string]bool, len(approved)+1)
	if author := normalizeLogin(pr.User.Login); author != "" {
		signers[author] = true
	}
	for login, ok := range approved {
		if ok {
			signers[login] = true
		}
	}

	if pr.ChangedFiles > len(files) {
		defaultRule, ok := lastMatchingRule(rules, "")
		if !ok || len(defaultRule.owners) == 0 {
			return decision{
				state:       "failure",
				description: "PR file list truncated; no default code owner configured",
			}
		}
		if blocker := firstBlocker(defaultRule.owners, changesRequested); blocker != "" {
			return decision{
				state:       "failure",
				description: fmt.Sprintf("Changes requested by @%s", blocker),
			}
		}
		if !anyInSet(defaultRule.owners, signers) {
			return decision{
				state:       "failure",
				description: fmt.Sprintf("PR file list truncated; needs approval from %s", formatOwnerGroup(defaultRule.owners)),
			}
		}
	}

	var affected []string
	seen := make(map[string]bool, len(files))
	for _, f := range files {
		for _, p := range []string{f.Filename, f.PreviousFilename} {
			p = strings.TrimPrefix(strings.TrimSpace(p), "/")
			if p == "" || seen[p] {
				continue
			}
			seen[p] = true
			affected = append(affected, p)
		}
	}

	if len(affected) == 0 {
		return decision{
			state:       "success",
			description: "No changed files",
		}
	}

	var uncoveredFiles []string
	var missingGroups []string
	seenGroups := make(map[string]bool)

	for _, file := range affected {
		rule, ok := lastMatchingRule(rules, file)
		if !ok || len(rule.owners) == 0 {
			return decision{
				state:       "failure",
				description: truncateRunes("No code owner configured for "+file, maxDescriptionRunes),
			}
		}
		if blocker := firstBlocker(rule.owners, changesRequested); blocker != "" {
			return decision{
				state:       "failure",
				description: truncateRunes(fmt.Sprintf("Changes requested by @%s (%s)", blocker, file), maxDescriptionRunes),
			}
		}
		if !anyInSet(rule.owners, signers) {
			uncoveredFiles = append(uncoveredFiles, file)
			group := formatOwnerGroup(rule.owners)
			if !seenGroups[group] {
				seenGroups[group] = true
				missingGroups = append(missingGroups, group)
			}
		}
	}

	if len(uncoveredFiles) > 0 {
		sample := uncoveredFiles[0]
		if len(uncoveredFiles) > 1 {
			sample = fmt.Sprintf("%s +%d more", sample, len(uncoveredFiles)-1)
		}
		desc := fmt.Sprintf("Needs approval from %s (%s)", strings.Join(missingGroups, ", "), sample)
		return decision{
			state:       "failure",
			description: truncateRunes(desc, maxDescriptionRunes),
		}
	}

	return decision{
		state:       "success",
		description: fmt.Sprintf("All %d file(s) covered by code owners", len(affected)),
	}
}

func resolveReviews(reviews []prReview, headSHA string) (approved map[string]bool, changesRequested map[string]bool) {
	approved = make(map[string]bool)
	changesRequested = make(map[string]bool)
	for _, r := range reviews {
		login := normalizeLogin(r.User.Login)
		if login == "" {
			continue
		}
		switch strings.ToUpper(r.State) {
		case "APPROVED":
			changesRequested[login] = false
			approved[login] = r.CommitID == headSHA
		case "CHANGES_REQUESTED":
			approved[login] = false
			changesRequested[login] = true
		case "DISMISSED":
			approved[login] = false
			changesRequested[login] = false
		}
	}
	return approved, changesRequested
}

func firstBlocker(owners []string, changesRequested map[string]bool) string {
	for _, owner := range owners {
		if changesRequested[owner] {
			return owner
		}
	}
	return ""
}

func anyInSet(owners []string, set map[string]bool) bool {
	for _, owner := range owners {
		if set[owner] {
			return true
		}
	}
	return false
}

func formatOwnerGroup(owners []string) string {
	parts := make([]string, len(owners))
	for i, o := range owners {
		parts[i] = "@" + o
	}
	return strings.Join(parts, "/")
}

func normalizeLogin(login string) string {
	return strings.ToLower(strings.TrimSpace(login))
}

func truncateRunes(s string, maxLen int) string {
	runes := []rune(s)
	if len(runes) <= maxLen {
		return s
	}
	if maxLen <= 3 {
		return string(runes[:maxLen])
	}
	return string(runes[:maxLen-3]) + "..."
}

// parseCodeowners parses GitHub CODEOWNERS rules. Blank lines, comments, and
// section headers are ignored.
func parseCodeowners(text string) []codeRule {
	var rules []codeRule
	for _, line := range strings.Split(text, "\n") {
		line = stripComment(line)
		pattern, tokens := splitLine(line)
		if pattern == "" || strings.HasPrefix(pattern, "[") || strings.HasPrefix(pattern, "^[") {
			continue
		}
		var owners []string
		for _, tok := range tokens {
			if !strings.HasPrefix(tok, "@") || len(tok) < 2 {
				continue
			}
			body := tok[1:]
			if strings.Contains(body, "/") {
				// Team slugs cannot be resolved without org team membership lookups.
				continue
			}
			login := normalizeLogin(body)
			if login != "" && !slices.Contains(owners, login) {
				owners = append(owners, login)
			}
		}
		rules = append(rules, codeRule{pattern: pattern, owners: owners})
	}
	return rules
}

func stripComment(line string) string {
	escaped := false
	for i, r := range line {
		if escaped {
			escaped = false
			continue
		}
		if r == '\\' {
			escaped = true
			continue
		}
		if r == '#' {
			return line[:i]
		}
	}
	return line
}

func splitLine(line string) (string, []string) {
	var tokens []string
	var b strings.Builder
	escaped := false
	flush := func() {
		if b.Len() == 0 {
			return
		}
		tokens = append(tokens, b.String())
		b.Reset()
	}
	for _, r := range line {
		switch {
		case escaped:
			b.WriteRune(r)
			escaped = false
		case r == '\\':
			escaped = true
		case r == ' ' || r == '\t' || r == '\r':
			flush()
		default:
			b.WriteRune(r)
		}
	}
	flush()
	if len(tokens) == 0 {
		return "", nil
	}
	return tokens[0], tokens[1:]
}

func lastMatchingRule(rules []codeRule, file string) (codeRule, bool) {
	file = strings.TrimPrefix(strings.TrimSpace(file), "/")
	var matched codeRule
	found := false
	for _, rule := range rules {
		if file == "" {
			if rule.pattern == "*" || rule.pattern == "/*" || rule.pattern == "**" {
				matched = rule
				found = true
			}
			continue
		}
		if codeownersMatch(rule.pattern, file) {
			matched = rule
			found = true
		}
	}
	return matched, found
}

func codeownersMatch(pattern, file string) bool {
	file = strings.TrimPrefix(strings.TrimSpace(file), "/")
	pattern = strings.TrimSpace(pattern)
	if pattern == "" || file == "" {
		return false
	}
	anchored := strings.HasPrefix(pattern, "/")
	directory := strings.HasSuffix(pattern, "/")
	pattern = strings.Trim(pattern, "/")
	if pattern == "" {
		return true
	}
	if !anchored && !strings.Contains(pattern, "/") {
		if directory {
			segs := strings.Split(file, "/")
			if len(segs) < 2 {
				return false
			}
			for _, seg := range segs[:len(segs)-1] {
				if globSegment(pattern, seg) {
					return true
				}
			}
			return false
		}
		last := file
		if idx := strings.LastIndex(file, "/"); idx >= 0 {
			last = file[idx+1:]
		}
		return globSegment(pattern, last)
	}
	if directory {
		if strings.ContainsAny(pattern, "*?") {
			return globPath(pattern, file) || globPath(pattern+"/**", file)
		}
		return file == pattern || strings.HasPrefix(file, pattern+"/")
	}
	return globPath(pattern, file)
}

func globPath(pattern, file string) bool {
	return matchPathParts(strings.Split(pattern, "/"), strings.Split(file, "/"))
}

func matchPathParts(pat, segs []string) bool {
	for len(pat) > 0 {
		if pat[0] == "**" {
			if len(pat) == 1 {
				return true
			}
			for i := 0; i <= len(segs); i++ {
				if matchPathParts(pat[1:], segs[i:]) {
					return true
				}
			}
			return false
		}
		if len(segs) == 0 || !globSegment(pat[0], segs[0]) {
			return false
		}
		pat = pat[1:]
		segs = segs[1:]
	}
	return len(segs) == 0
}

func globSegment(pattern, segment string) bool {
	if pattern == "**" {
		return true
	}
	return matchSegment(pattern, segment)
}

func matchSegment(pattern, segment string) bool {
	for len(pattern) > 0 {
		switch pattern[0] {
		case '*':
			for i := 0; i <= len(segment); i++ {
				if matchSegment(pattern[1:], segment[i:]) {
					return true
				}
			}
			return false
		case '?':
			if segment == "" {
				return false
			}
			pattern = pattern[1:]
			segment = segment[1:]
		default:
			if segment == "" || segment[0] != pattern[0] {
				return false
			}
			pattern = pattern[1:]
			segment = segment[1:]
		}
	}
	return segment == ""
}

type ghClient struct {
	baseURL *url.URL
	token   string
	http    *http.Client
}

func newGHClient(apiURL, token string, transport http.RoundTripper) (*ghClient, error) {
	u, err := url.Parse(strings.TrimRight(apiURL, "/"))
	if err != nil {
		return nil, fmt.Errorf("parse api url: %w", err)
	}
	if (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return nil, fmt.Errorf("invalid api url %q", apiURL)
	}
	return &ghClient{
		baseURL: u,
		token:   token,
		http:    &http.Client{Timeout: 30 * time.Second, Transport: transport},
	}, nil
}

func (c *ghClient) doJSON(ctx context.Context, method, rawURL string, body any, out any) (http.Header, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, fmt.Errorf("parse request url: %w", err)
	}
	if u.Scheme != c.baseURL.Scheme || u.Host != c.baseURL.Host {
		return nil, fmt.Errorf("refusing request to unexpected host %q", u.Host)
	}

	var reqBody io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("marshal request body: %w", err)
		}
		reqBody = bytes.NewReader(encoded)
	}

	req, err := http.NewRequestWithContext(ctx, method, u.String(), reqBody)
	if err != nil {
		return nil, fmt.Errorf("new request: %w", err)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("User-Agent", "chorong-ownership-gate")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 10<<20))
	if err != nil {
		return resp.Header, fmt.Errorf("read response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return resp.Header, fmt.Errorf("github api %s %s returned %d: %s", method, u.Path, resp.StatusCode, strings.TrimSpace(string(respBytes)))
	}
	if out != nil {
		if err := json.Unmarshal(respBytes, out); err != nil {
			return resp.Header, fmt.Errorf("decode response: %w", err)
		}
	}
	return resp.Header, nil
}

func (c *ghClient) getPullRequest(ctx context.Context, repo string, number int) (pullRequest, error) {
	var pr pullRequest
	endpoint := fmt.Sprintf("%s/repos/%s/pulls/%d", c.baseURL.String(), repo, number)
	_, err := c.doJSON(ctx, http.MethodGet, endpoint, nil, &pr)
	return pr, err
}

func (c *ghClient) findOpenPRBySHA(ctx context.Context, repo, baseBranch, sha string) (pullRequest, bool, error) {
	q := url.Values{"state": {"open"}, "per_page": {"100"}}
	if baseBranch != "" {
		q.Set("base", baseBranch)
	}
	nextURL := fmt.Sprintf("%s/repos/%s/pulls?%s", c.baseURL.String(), repo, q.Encode())
	for page := 0; nextURL != "" && page < maxPages; page++ {
		var prs []pullRequest
		hdr, err := c.doJSON(ctx, http.MethodGet, nextURL, nil, &prs)
		if err != nil {
			return pullRequest{}, false, err
		}
		for _, pr := range prs {
			if pr.Head.SHA == sha || pr.MergeCommitSHA == sha {
				return pr, true, nil
			}
		}
		nextURL = nextLinkURL(hdr.Get("Link"))
	}
	return pullRequest{}, false, nil
}

func (c *ghClient) listPRFiles(ctx context.Context, repo string, number int) ([]prFile, error) {
	return paginate[prFile](ctx, c, fmt.Sprintf("%s/repos/%s/pulls/%d/files?per_page=100", c.baseURL.String(), repo, number))
}

func (c *ghClient) listPRReviews(ctx context.Context, repo string, number int) ([]prReview, error) {
	return paginate[prReview](ctx, c, fmt.Sprintf("%s/repos/%s/pulls/%d/reviews?per_page=100", c.baseURL.String(), repo, number))
}

func (c *ghClient) createCommitStatus(ctx context.Context, repo, sha string, status commitStatusRequest) error {
	endpoint := fmt.Sprintf("%s/repos/%s/statuses/%s", c.baseURL.String(), repo, sha)
	_, err := c.doJSON(ctx, http.MethodPost, endpoint, status, nil)
	return err
}

func paginate[T any](ctx context.Context, c *ghClient, startURL string) ([]T, error) {
	var all []T
	nextURL := startURL
	for page := 0; nextURL != "" && page < maxPages; page++ {
		var batch []T
		hdr, err := c.doJSON(ctx, http.MethodGet, nextURL, nil, &batch)
		if err != nil {
			return nil, err
		}
		all = append(all, batch...)
		nextURL = nextLinkURL(hdr.Get("Link"))
	}
	return all, nil
}

func nextLinkURL(linkHeader string) string {
	for _, part := range strings.Split(linkHeader, ",") {
		part = strings.TrimSpace(part)
		if !strings.Contains(part, `rel="next"`) {
			continue
		}
		start := strings.IndexByte(part, '<')
		end := strings.IndexByte(part, '>')
		if start >= 0 && end > start+1 {
			return part[start+1 : end]
		}
	}
	return ""
}
