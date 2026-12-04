// Package checkout runs the lease's git work on the checkout's machine:
// which guarded checkout a path belongs to, whether its working tree is
// clean, and release's switch to the default branch and pull.
package checkout

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// gitTimeout bounds each local git call. pullTimeout bounds the pull,
// which talks to the remote.
const (
	gitTimeout  = 10 * time.Second
	pullTimeout = 2 * time.Minute
)

// Resolve returns the guarded checkout that path belongs to, or "" when
// path is outside every guarded checkout. A path outside every guarded
// directory is decided without running git. A path inside one belongs
// to it only when its git top-level is that checkout, so a separate
// repository or worktree nested inside it is not guarded. path need not
// exist yet. env is the environment git runs with.
func Resolve(path string, guarded []string, env []string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("resolve %s: %w", path, err)
	}
	resolved, existing := realPath(abs)
	root := ""
	for _, g := range guarded {
		gr, _ := realPath(filepath.Clean(g))
		if within(resolved, gr) && len(gr) > len(root) {
			root = gr
		}
	}
	if root == "" {
		return "", nil
	}
	if rel, _ := filepath.Rel(root, resolved); rel == ".git" || strings.HasPrefix(rel, ".git"+string(filepath.Separator)) {
		return root, nil
	}
	dir := existing
	if info, err := os.Stat(dir); err == nil && !info.IsDir() {
		dir = filepath.Dir(dir)
	}
	out, err := git(env, dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", err
	}
	top, _ := realPath(strings.TrimSpace(out))
	if top != root {
		return "", nil
	}
	return root, nil
}

// Tree is the state of a working tree.
type Tree struct {
	// Changed are git status --porcelain lines: modified, staged, and
	// untracked files that are not ignored.
	Changed []string
	// Operation is rebase, merge, cherry-pick, or revert when one is in
	// progress.
	Operation string
}

// Reason says why the tree is not clean, or "" when it is.
func (t Tree) Reason() string {
	var parts []string
	if t.Operation != "" {
		parts = append(parts, t.Operation+" in progress")
	}
	switch n := len(t.Changed); n {
	case 0:
	case 1:
		parts = append(parts, "1 changed file")
	default:
		parts = append(parts, strconv.Itoa(n)+" changed files")
	}
	return strings.Join(parts, ", ")
}

// operations maps a file in the git dir to the operation it marks.
var operations = []struct{ file, name string }{
	{"rebase-merge", "rebase"},
	{"rebase-apply", "rebase"},
	{"MERGE_HEAD", "merge"},
	{"CHERRY_PICK_HEAD", "cherry-pick"},
	{"REVERT_HEAD", "revert"},
}

// Inspect reports whether root's working tree is clean.
func Inspect(root string, env []string) (Tree, error) {
	out, err := git(env, root, "status", "--porcelain", "--untracked-files=all")
	if err != nil {
		return Tree{}, err
	}
	var tree Tree
	for _, line := range strings.Split(out, "\n") {
		if line != "" {
			tree.Changed = append(tree.Changed, line)
		}
	}
	gitDir, err := git(env, root, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return Tree{}, err
	}
	for _, op := range operations {
		if _, err := os.Stat(filepath.Join(strings.TrimSpace(gitDir), op.file)); err == nil {
			tree.Operation = op.name
			break
		}
	}
	return tree, nil
}

// SwitchDefault switches root to the default branch, the one
// origin/HEAD points at, and returns its name.
func SwitchDefault(root string, env []string) (string, error) {
	branch, err := defaultBranch(root, env)
	if err != nil {
		return "", err
	}
	if _, err := git(env, root, "switch", "--quiet", branch); err != nil {
		return detachAtOrigin(root, branch, env, err)
	}
	return branch, nil
}

// defaultBranch is the branch origin/HEAD points at. It reads the full
// ref: --short prints remotes/origin/<branch> when a tag named
// origin/<branch> exists.
func defaultBranch(root string, env []string) (string, error) {
	out, err := git(env, root, "symbolic-ref", "--quiet", "refs/remotes/origin/HEAD")
	if err != nil {
		return "", fmt.Errorf("find the default branch from origin/HEAD (set it with git remote set-head origin --auto): %w", err)
	}
	return strings.TrimPrefix(strings.TrimSpace(out), "refs/remotes/origin/"), nil
}

// detachAtOrigin is the fallback when switching to branch failed because
// another worktree has it checked out, as the main checkout usually has
// the default branch. root sits detached on the last known origin/<branch>;
// Pull fetches and moves it, so a failed fetch is the pull's failure.
// Any other switch failure, switchErr, is returned as it was.
func detachAtOrigin(root, branch string, env []string, switchErr error) (string, error) {
	if !heldElsewhere(root, branch, env) {
		return "", switchErr
	}
	if err := detachAt(root, remoteRef(branch), env); err != nil {
		return "", err
	}
	return "origin/" + branch + " (detached)", nil
}

// detachAt detaches root at ref. It fails rather than overwrite an
// ignored file: the cached origin/<branch> and the fetched one can differ,
// and the second detach of a release would delete what the first wrote.
func detachAt(root, ref string, env []string) error {
	_, err := git(env, root, "switch", "--quiet", "--detach", "--no-overwrite-ignore", ref)
	return err
}

// remoteRef is origin's branch by its full name: a bare origin/<branch>
// names a tag of that name first.
func remoteRef(branch string) string { return "refs/remotes/origin/" + branch }

// heldElsewhere reports whether another worktree has branch checked out
// or is stopped in a rebase of it. git refuses to switch to either. The
// rebase is read from head-name: for-each-ref's worktreepath misses it,
// because that worktree's HEAD is detached while the rebase is stopped.
func heldElsewhere(root, branch string, env []string) bool {
	out, err := git(env, root, "worktree", "list", "--porcelain")
	if err != nil {
		return false
	}
	ref := "refs/heads/" + branch
	for _, entry := range strings.Split(out, "\n\n") {
		var path string
		for _, line := range strings.Split(entry, "\n") {
			switch {
			case strings.HasPrefix(line, "worktree "):
				path = strings.TrimPrefix(line, "worktree ")
			case line == "branch "+ref:
				return true
			}
		}
		if path != "" && rebasing(path, ref, env) {
			return true
		}
	}
	return false
}

// rebasing reports whether the worktree at path is stopped in a rebase of ref.
func rebasing(path, ref string, env []string) bool {
	gitDir, err := git(env, path, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return false
	}
	for _, dir := range []string{"rebase-merge", "rebase-apply"} {
		name, err := os.ReadFile(filepath.Join(strings.TrimSpace(gitDir), dir, "head-name"))
		if err == nil && strings.TrimSpace(string(name)) == ref {
			return true
		}
	}
	return false
}

// Branch is the branch root has checked out, or "(detached at <sha>)".
func Branch(root string, env []string) (string, error) {
	out, err := git(env, root, "branch", "--show-current")
	if err != nil {
		return "", err
	}
	if branch := strings.TrimSpace(out); branch != "" {
		return branch, nil
	}
	head, err := Head(root, env)
	if err != nil {
		return "", err
	}
	return "(detached at " + head + ")", nil
}

// Head is root's HEAD commit as a short SHA.
func Head(root string, env []string) (string, error) {
	out, err := git(env, root, "rev-parse", "--short", "HEAD")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

// IsAncestor reports whether commit a is an ancestor of commit b in
// root. Any git failure counts as no.
func IsAncestor(root, a, b string, env []string) bool {
	_, err := git(env, root, "merge-base", "--is-ancestor", a, b)
	return err == nil
}

// Pull runs git pull --rebase --prune on the current branch. When the
// pull stops in a rebase, the rebase is aborted so the tree stays clean.
// A detached HEAD has no branch to pull. It is the one SwitchDefault
// leaves at origin/<default branch>, so Pull fetches and detaches at the
// fetched tip in one step: a failed fetch leaves HEAD where it was.
func Pull(root string, env []string) error {
	if _, err := git(env, root, "symbolic-ref", "--quiet", "HEAD"); err != nil {
		return fetchAndDetach(root, env)
	}
	_, err := gitWithin(pullTimeout, env, root, "pull", "--quiet", "--rebase", "--prune")
	if err == nil {
		return nil
	}
	if tree, inspectErr := Inspect(root, env); inspectErr == nil && tree.Operation == "rebase" {
		if _, abortErr := git(env, root, "rebase", "--abort"); abortErr != nil {
			return errors.Join(err, abortErr)
		}
	}
	return err
}

// fetchAndDetach fetches origin and detaches root at the fetched
// origin/<default branch>.
func fetchAndDetach(root string, env []string) error {
	branch, err := defaultBranch(root, env)
	if err != nil {
		return err
	}
	if _, err := gitWithin(pullTimeout, env, root, "fetch", "--quiet", "--prune", "origin"); err != nil {
		return err
	}
	return detachAt(root, remoteRef(branch), env)
}

func git(env []string, dir string, args ...string) (string, error) {
	return gitWithin(gitTimeout, env, dir, args...)
}

func gitWithin(timeout time.Duration, env []string, dir string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...) //nolint:gosec // G204: fixed git binary, no shell
	// Status must not take the index lock another process may hold, and
	// a pull must not wait on a credential prompt.
	cmd.Env = append(append([]string{}, env...), "GIT_OPTIONAL_LOCKS=0", "GIT_TERMINAL_PROMPT=0")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return "", fmt.Errorf("git %s in %s: %s", args[0], dir, msg)
	}
	return string(out), nil
}

// realPath resolves symlinks in the longest existing prefix of abs and
// keeps the rest. It also returns that existing prefix, resolved.
func realPath(abs string) (string, string) {
	existing := abs
	var rest []string
	for {
		if resolved, err := filepath.EvalSymlinks(existing); err == nil {
			return filepath.Join(append([]string{resolved}, rest...)...), resolved
		} else if !errors.Is(err, os.ErrNotExist) {
			return abs, abs
		}
		parent := filepath.Dir(existing)
		if parent == existing {
			return abs, abs
		}
		rest = append([]string{filepath.Base(existing)}, rest...)
		existing = parent
	}
}

func within(path, root string) bool {
	return path == root || strings.HasPrefix(path, root+string(filepath.Separator))
}
