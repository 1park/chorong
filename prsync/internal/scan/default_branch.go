package scan

import (
	"context"
	"fmt"
	"strings"

	"github.com/chorong-sh/chorong/prsync/internal/runlog"
)

// DefaultBranchCache stores each repository's default branch name between rounds.
type DefaultBranchCache interface {
	DefaultBranch(repo string) (string, bool)
	PutDefaultBranch(repo, branch string)
}

// defaultBranchLookup fetches each repository's default branch at most once
// per round, reusing entries from DefaultBranchCache when available.
type defaultBranchLookup struct {
	stored DefaultBranchCache
	seen   map[string]string
	count  lookupCount
}

func newDefaultBranchLookup(deps Deps) *defaultBranchLookup {
	return &defaultBranchLookup{
		stored: deps.DefaultBranches,
		seen:   make(map[string]string),
	}
}

// fetch returns repo's default branch name. It calls GitHub at most once per
// repository per round and degrades to an empty string when the lookup fails
// so guard_default_branches fallback still applies.
func (l *defaultBranchLookup) fetch(ctx context.Context, client GH, repo string) string {
	if branch, ok := l.seen[repo]; ok {
		return branch
	}
	if l.stored != nil {
		if branch, ok := l.stored.DefaultBranch(repo); ok {
			l.count.hits++
			l.seen[repo] = branch
			return branch
		}
	}
	l.count.calls++
	branch, err := client.DefaultBranch(ctx, repo)
	if err != nil {
		if ctx.Err() == nil {
			runlog.FromContext(ctx).Warn("scan: default branch unavailable", "repo", repo, "err", err.Error())
		}
		l.seen[repo] = ""
		return ""
	}
	branch = strings.TrimSpace(branch)
	l.seen[repo] = branch
	if l.stored != nil && branch != "" {
		l.stored.PutDefaultBranch(repo, branch)
	}
	return branch
}

// report logs the round's default-branch cache hits and calls.
func (l *defaultBranchLookup) report(ctx context.Context) {
	runlog.FromContext(ctx).Info(fmt.Sprintf("scan: default branch %d hits/%d calls", l.count.hits, l.count.calls))
}

// IsStacked reports whether pr targets a branch other than the repository's
// default branch (falling back to defaultBranches when DefaultBranch is empty).
func IsStacked(pr PR, defaultBranches []string) bool {
	if pr.Base == "" {
		return false
	}
	if pr.DefaultBranch != "" {
		return pr.Base != pr.DefaultBranch
	}
	if len(defaultBranches) == 0 {
		return false
	}
	for _, b := range defaultBranches {
		if pr.Base == b {
			return false
		}
	}
	return true
}
