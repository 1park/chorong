package checkout

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// newClone makes a bare origin with one commit on main, sets its HEAD,
// and clones it. It returns the clone and the origin.
func newClone(t *testing.T, env []string) (string, string) {
	t.Helper()
	seed := newRepo(t, env)
	origin := filepath.Join(t.TempDir(), "origin.git")
	gitIn(t, env, seed, "clone", "-q", "--bare", seed, origin)
	parent, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	clone := filepath.Join(parent, "clone")
	gitIn(t, env, parent, "clone", "-q", origin, clone)
	return clone, origin
}

func gitOut(t *testing.T, env []string, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...) //nolint:gosec // G204: test git in a temp repo
	cmd.Env = env
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %v: %v", args, err)
	}
	return strings.TrimSpace(string(out))
}

// pushUpstream adds a commit to origin's main from another clone.
func pushUpstream(t *testing.T, env []string, origin, file string) {
	t.Helper()
	parent := t.TempDir()
	other := filepath.Join(parent, "other")
	gitIn(t, env, parent, "clone", "-q", origin, other)
	if err := os.WriteFile(filepath.Join(other, file), []byte("upstream\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitIn(t, env, other, "add", file)
	gitIn(t, env, other, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "-m", "upstream")
	gitIn(t, env, other, "push", "-q", "origin", "main")
}

func TestSwitchDefaultAndPull(t *testing.T) {
	env := gitEnv(t)
	clone, origin := newClone(t, env)
	gitIn(t, env, clone, "switch", "-q", "-c", "feature")
	pushUpstream(t, env, origin, "b.txt")

	branch, err := SwitchDefault(clone, env)
	if err != nil {
		t.Fatal(err)
	}
	if branch != "main" {
		t.Fatalf("default branch = %q", branch)
	}
	if got := gitOut(t, env, clone, "branch", "--show-current"); got != "main" {
		t.Fatalf("current branch = %q", got)
	}
	if err := Pull(clone, env); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(clone, "b.txt")); err != nil {
		t.Fatalf("pull did not bring the upstream commit: %v", err)
	}
}

// A linked worktree cannot check out a branch another worktree holds. The
// default branch is usually held by the main checkout, so release sits on
// origin's tip instead.
func TestSwitchDefaultInALinkedWorktreeDetachesAtOrigin(t *testing.T) {
	env := gitEnv(t)
	clone, origin := newClone(t, env)
	wt := filepath.Join(filepath.Dir(clone), "wt")
	gitIn(t, env, clone, "worktree", "add", "-q", "-b", "feature", wt)
	pushUpstream(t, env, origin, "b.txt")

	name, err := SwitchDefault(wt, env)
	if err != nil {
		t.Fatal(err)
	}
	if name != "origin/main (detached)" {
		t.Fatalf("switched to %q", name)
	}
	if got := gitOut(t, env, wt, "branch", "--show-current"); got != "" {
		t.Fatalf("still on branch %q", got)
	}
	if err := Pull(wt, env); err != nil {
		t.Fatalf("pull on the detached worktree: %v", err)
	}
	if _, err := os.Stat(filepath.Join(wt, "b.txt")); err != nil {
		t.Fatalf("the worktree is not at origin's tip: %v", err)
	}
}

// linkedWorktree adds a worktree on a new branch next to clone.
func linkedWorktree(t *testing.T, env []string, clone string) string {
	t.Helper()
	wt := filepath.Join(filepath.Dir(clone), "wt")
	gitIn(t, env, clone, "worktree", "add", "-q", "-b", "feature", wt)
	return wt
}

// The release can fetch nothing new, or origin can move after the switch.
// Pull fetches and must move the detached worktree to what it fetched, or
// the next holder starts on an old commit and release says "up to date".
func TestPullMovesADetachedWorktreeToTheFetchedTip(t *testing.T) {
	env := gitEnv(t)
	clone, origin := newClone(t, env)
	wt := linkedWorktree(t, env, clone)
	if name, err := SwitchDefault(wt, env); err != nil || name != "origin/main (detached)" {
		t.Fatalf("SwitchDefault = %q, %v", name, err)
	}
	pushUpstream(t, env, origin, "b.txt")

	if err := Pull(wt, env); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(wt, "b.txt")); err != nil {
		t.Fatalf("the worktree is not at origin's tip: %v", err)
	}
	if got := gitOut(t, env, wt, "branch", "--show-current"); got != "" {
		t.Fatalf("still on branch %q", got)
	}
}

// A fetch that fails is the pull's failure: the switch stands, HEAD stays
// on the last known origin/main, and Pull returns the error.
func TestPullOnADetachedWorktreeReportsAFailedFetch(t *testing.T) {
	env := gitEnv(t)
	clone, _ := newClone(t, env)
	wt := linkedWorktree(t, env, clone)
	gitIn(t, env, clone, "remote", "set-url", "origin", filepath.Join(t.TempDir(), "gone.git"))
	if name, err := SwitchDefault(wt, env); err != nil || name != "origin/main (detached)" {
		t.Fatalf("SwitchDefault = %q, %v", name, err)
	}
	before := gitOut(t, env, wt, "rev-parse", "HEAD")

	err := Pull(wt, env)
	if err == nil || !strings.Contains(err.Error(), "git fetch") {
		t.Fatalf("Pull = %v, want the fetch error", err)
	}
	if got := gitOut(t, env, wt, "rev-parse", "HEAD"); got != before {
		t.Fatalf("HEAD moved to %s, was %s", got, before)
	}
}

// A tag named origin/main is not origin's main branch. git switch picks
// the tag for the bare name, so the full ref is what must be used.
func TestSwitchDefaultDetachesAtTheRemoteBranchNotATag(t *testing.T) {
	env := gitEnv(t)
	clone, origin := newClone(t, env)
	wt := linkedWorktree(t, env, clone)
	pushUpstream(t, env, origin, "b.txt")
	gitIn(t, env, clone, "fetch", "-q", "origin")
	gitIn(t, env, clone, "tag", "origin/main", "HEAD")
	want := gitOut(t, env, clone, "rev-parse", "refs/remotes/origin/main")
	if tag := gitOut(t, env, clone, "rev-parse", "refs/tags/origin/main"); tag == want {
		t.Fatal("the tag and origin/main are the same commit; the test cannot tell them apart")
	}

	if _, err := SwitchDefault(wt, env); err != nil {
		t.Fatal(err)
	}
	if got := gitOut(t, env, wt, "rev-parse", "HEAD"); got != want {
		t.Fatalf("detached at %s, want origin/main %s", got, want)
	}
}

// git refuses to switch to a branch another worktree is rebasing, but
// for-each-ref's worktreepath is empty then: that worktree's HEAD is
// detached while the rebase is stopped.
func TestSwitchDefaultDetachesWhileAnotherWorktreeRebasesTheDefaultBranch(t *testing.T) {
	env := gitEnv(t)
	clone, origin := newClone(t, env)
	wt := linkedWorktree(t, env, clone)
	if err := os.WriteFile(filepath.Join(clone, "b.txt"), []byte("local\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitIn(t, env, clone, "add", "b.txt")
	gitIn(t, env, clone, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "-m", "local")
	pushUpstream(t, env, origin, "b.txt")
	pull := exec.Command("git", "-C", clone, "-c", "user.name=t", "-c", "user.email=t@example.com", "pull", "--rebase", "--quiet") //nolint:gosec // G204: test git in a temp repo
	pull.Env = env
	if out, err := pull.CombinedOutput(); err == nil {
		t.Fatalf("the pull should stop on a conflict:\n%s", out)
	}
	if tree, err := Inspect(clone, env); err != nil || tree.Operation != "rebase" {
		t.Fatalf("clone is not stopped in a rebase: %+v, %v", tree, err)
	}
	switchMain := exec.Command("git", "-C", wt, "switch", "--quiet", "main") //nolint:gosec // G204: test git in a temp repo
	switchMain.Env = env
	if out, err := switchMain.CombinedOutput(); err == nil {
		t.Fatalf("git should refuse to switch to a branch being rebased:\n%s", out)
	}

	name, err := SwitchDefault(wt, env)
	if err != nil || name != "origin/main (detached)" {
		t.Fatalf("SwitchDefault = %q, %v", name, err)
	}
	if got := gitOut(t, env, wt, "branch", "--show-current"); got != "" {
		t.Fatalf("still on branch %q", got)
	}
}

// ignoreInClone makes name an ignored path in every worktree of clone.
func ignoreInClone(t *testing.T, clone, name string) {
	t.Helper()
	exclude := filepath.Join(clone, ".git", "info", "exclude")
	if err := os.WriteFile(exclude, []byte(name+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func readFileString(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path) //nolint:gosec // G304: a path in a test's temp dir
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// git overwrites an ignored file when a switch brings in a tracked one of
// the same name. Here the cached origin/main tracks it, and the fetched tip
// does not: the first detach would overwrite the local copy and the second
// would delete it. The release fails instead, and the file stays.
func TestSwitchDefaultKeepsAnIgnoredFileTheCachedTipTracks(t *testing.T) {
	env := gitEnv(t)
	clone, origin := newClone(t, env)
	wt := linkedWorktree(t, env, clone)
	if err := os.WriteFile(filepath.Join(clone, "local.txt"), []byte("tracked\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitIn(t, env, clone, "add", "local.txt")
	gitIn(t, env, clone, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "-m", "track local.txt")
	gitIn(t, env, clone, "push", "-q", "origin", "main")
	other := filepath.Join(t.TempDir(), "other")
	gitIn(t, env, filepath.Dir(other), "clone", "-q", origin, other)
	gitIn(t, env, other, "rm", "-q", "local.txt")
	gitIn(t, env, other, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "-m", "untrack local.txt")
	gitIn(t, env, other, "push", "-q", "origin", "main")
	ignoreInClone(t, clone, "local.txt")
	mine := filepath.Join(wt, "local.txt")
	if err := os.WriteFile(mine, []byte("mine\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	name, err := SwitchDefault(wt, env)
	if got := readFileString(t, mine); got != "mine\n" {
		t.Fatalf("the ignored file now holds %q (SwitchDefault = %q, %v)", got, name, err)
	}
	if err == nil {
		t.Fatalf("SwitchDefault = %q, want an error: the detach would overwrite an ignored file", name)
	}
	if got := gitOut(t, env, wt, "branch", "--show-current"); got != "feature" {
		t.Fatalf("moved to %q", got)
	}
}

// The fetched tip tracks a file the worktree has as an ignored one. Pull
// would overwrite it, so it fails and leaves the file and HEAD alone.
func TestPullOnADetachedWorktreeKeepsAnIgnoredFileTheTipTracks(t *testing.T) {
	env := gitEnv(t)
	clone, origin := newClone(t, env)
	wt := linkedWorktree(t, env, clone)
	ignoreInClone(t, clone, "local.txt")
	if name, err := SwitchDefault(wt, env); err != nil || name != "origin/main (detached)" {
		t.Fatalf("SwitchDefault = %q, %v", name, err)
	}
	pushUpstream(t, env, origin, "local.txt")
	mine := filepath.Join(wt, "local.txt")
	if err := os.WriteFile(mine, []byte("mine\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	before := gitOut(t, env, wt, "rev-parse", "HEAD")

	err := Pull(wt, env)
	if got := readFileString(t, mine); got != "mine\n" {
		t.Fatalf("the ignored file now holds %q (Pull = %v)", got, err)
	}
	if err == nil {
		t.Fatal("Pull = nil, want an error: the detach would overwrite an ignored file")
	}
	if got := gitOut(t, env, wt, "rev-parse", "HEAD"); got != before {
		t.Fatalf("HEAD moved to %s, was %s", got, before)
	}
}

// Only a branch another worktree holds sends release to origin's tip. Any
// other switch failure is returned as it was.
func TestSwitchDefaultFailsWhenNoWorktreeHoldsTheBranch(t *testing.T) {
	env := gitEnv(t)
	clone, _ := newClone(t, env)
	wt := linkedWorktree(t, env, clone)
	gitIn(t, env, wt, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/ghost")

	name, err := SwitchDefault(wt, env)
	if err == nil || name != "" {
		t.Fatalf("SwitchDefault = %q, %v, want an error", name, err)
	}
	if got := gitOut(t, env, wt, "branch", "--show-current"); got != "feature" {
		t.Fatalf("moved to %q", got)
	}
}

func TestSwitchDefaultNeedsOriginHead(t *testing.T) {
	env := gitEnv(t)
	repo := newRepo(t, env)
	if _, err := SwitchDefault(repo, env); err == nil || !strings.Contains(err.Error(), "origin/HEAD") {
		t.Fatalf("no origin: err = %v", err)
	}
}

func TestPullFailsWhenOriginIsUnreachable(t *testing.T) {
	env := gitEnv(t)
	clone, origin := newClone(t, env)
	if err := os.Rename(origin, origin+".moved"); err != nil {
		t.Fatal(err)
	}
	if err := Pull(clone, env); err == nil {
		t.Fatal("pull from a missing origin succeeded")
	}
}

func TestPullAbortsAConflictedRebase(t *testing.T) {
	env := gitEnv(t)
	clone, origin := newClone(t, env)
	pushUpstream(t, env, origin, "a.txt")
	if err := os.WriteFile(filepath.Join(clone, "a.txt"), []byte("local\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitIn(t, env, clone, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "-am", "local")

	if err := Pull(clone, env); err == nil {
		t.Fatal("conflicting pull succeeded")
	}
	tree, err := Inspect(clone, env)
	if err != nil {
		t.Fatal(err)
	}
	if tree.Reason() != "" {
		t.Fatalf("tree after a failed pull = %q", tree.Reason())
	}
}

func TestIsAncestor(t *testing.T) {
	env := gitEnv(t)
	clone, origin := newClone(t, env)
	before, err := Head(clone, env)
	if err != nil {
		t.Fatal(err)
	}
	pushUpstream(t, env, origin, "b.txt")
	if err := Pull(clone, env); err != nil {
		t.Fatal(err)
	}
	after, err := Head(clone, env)
	if err != nil {
		t.Fatal(err)
	}
	if before == after {
		t.Fatalf("pull did not move HEAD from %s", before)
	}
	if !IsAncestor(clone, before, after, env) {
		t.Errorf("%s is not an ancestor of %s", before, after)
	}
	if IsAncestor(clone, after, before, env) {
		t.Errorf("%s is an ancestor of %s", after, before)
	}
}
