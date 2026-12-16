package loop

import (
	"fmt"
	"sort"
	"strings"
	"sync"

	"github.com/chorong-sh/chorong/prsync/internal/dispatch"
	"github.com/chorong-sh/chorong/prsync/internal/scan"
)

// Normalized job kinds tracked by RoundDeduper.
const (
	JobKindThreads = "threads"
	JobKindMerge   = "merge"
	JobKindCIFix   = "ci-fix"
)

type dedupeSlot struct {
	pr   string
	kind string
}

type threadCommentKey struct {
	threadID  string
	commentID string
}

type dedupeEntry struct {
	headSHA string
	threads map[threadCommentKey]struct{}
	key     string
}

// RoundDeduper prevents identical re-sends across back-to-back loop rounds.
// It keys each (PR, job kind) by thread id + last comment id + head SHA,
// sitting on top of the existing state_file dedupe_ttl / dedupe_scans checks.
// It is safe for concurrent use.
type RoundDeduper struct {
	mu   sync.Mutex
	sent map[dedupeSlot]dedupeEntry
}

// NewRoundDeduper returns an empty across-rounds deduper.
func NewRoundDeduper() *RoundDeduper {
	return &RoundDeduper{
		sent: make(map[dedupeSlot]dedupeEntry),
	}
}

// NormalizeJobKind maps a dispatch kind to the loop dedupe job kind.
func NormalizeJobKind(kind string) string {
	switch kind {
	case "", dispatch.KindComment, JobKindThreads:
		return JobKindThreads
	case dispatch.KindMerge:
		return JobKindMerge
	case dispatch.KindCIFix:
		return JobKindCIFix
	default:
		return kind
	}
}

// RoundDedupeKey builds the canonical state key for (pr, kind) from thread id,
// last comment id, and head SHA. It returns "" when no identifying state is present.
func RoundDedupeKey(pr scan.PR, kind string) string {
	jobKind := NormalizeJobKind(kind)
	if jobKind == dispatch.KindMainReview || jobKind == dispatch.KindTeamRequest {
		return ""
	}
	prID := fmt.Sprintf("%s#%d", pr.Repo, pr.Number)
	if jobKind == JobKindThreads {
		pairs := sortedThreadComments(pr.BlockingComments)
		if len(pairs) == 0 && pr.HeadSHA == "" {
			return ""
		}
		parts := make([]string, len(pairs))
		for i, p := range pairs {
			parts[i] = p.threadID + ":" + p.commentID
		}
		return fmt.Sprintf("pr=%s kind=%s head=%s threads=%s", prID, jobKind, pr.HeadSHA, strings.Join(parts, ","))
	}
	if pr.HeadSHA == "" {
		return ""
	}
	return fmt.Sprintf("pr=%s kind=%s head=%s", prID, jobKind, pr.HeadSHA)
}

// Deduped reports whether (pr, kind) matches the state already dispatched in
// an earlier round of this loop. A new comment or a new head SHA returns false.
func (d *RoundDeduper) Deduped(pr scan.PR, kind string) (bool, string) {
	if d == nil {
		return false, ""
	}
	jobKind := NormalizeJobKind(kind)
	if jobKind == dispatch.KindMainReview || jobKind == dispatch.KindTeamRequest {
		return false, ""
	}
	slot := dedupeSlot{pr: fmt.Sprintf("%s#%d", pr.Repo, pr.Number), kind: jobKind}

	d.mu.Lock()
	entry, ok := d.sent[slot]
	d.mu.Unlock()
	if !ok {
		return false, ""
	}

	if jobKind == JobKindThreads {
		if entry.headSHA != pr.HeadSHA || len(pr.BlockingComments) == 0 {
			return false, ""
		}
		for _, c := range pr.BlockingComments {
			if _, seen := entry.threads[threadCommentKey{threadID: c.ThreadID, commentID: c.CommentID}]; !seen {
				return false, ""
			}
		}
		return true, fmt.Sprintf("already dispatched in previous round (%s)", entry.key)
	}

	if pr.HeadSHA == "" || entry.headSHA != pr.HeadSHA {
		return false, ""
	}
	return true, fmt.Sprintf("already dispatched in previous round (%s)", entry.key)
}

// Record stores the dispatched state for (pr, kind) so back-to-back rounds
// with the same state do not re-send.
func (d *RoundDeduper) Record(pr scan.PR, kind string) {
	if d == nil {
		return
	}
	key := RoundDedupeKey(pr, kind)
	if key == "" {
		return
	}
	jobKind := NormalizeJobKind(kind)
	slot := dedupeSlot{pr: fmt.Sprintf("%s#%d", pr.Repo, pr.Number), kind: jobKind}
	entry := dedupeEntry{
		headSHA: pr.HeadSHA,
		key:     key,
	}
	if jobKind == JobKindThreads {
		entry.threads = make(map[threadCommentKey]struct{}, len(pr.BlockingComments))
		for _, c := range pr.BlockingComments {
			entry.threads[threadCommentKey{threadID: c.ThreadID, commentID: c.CommentID}] = struct{}{}
		}
	}
	d.mu.Lock()
	if d.sent == nil {
		d.sent = make(map[dedupeSlot]dedupeEntry)
	}
	d.sent[slot] = entry
	d.mu.Unlock()
}

// Prune drops entries for pull requests no longer present in openPRs.
func (d *RoundDeduper) Prune(openPRs map[string]struct{}) {
	if d == nil {
		return
	}
	d.mu.Lock()
	for slot := range d.sent {
		if _, ok := openPRs[slot.pr]; !ok {
			delete(d.sent, slot)
		}
	}
	d.mu.Unlock()
}

func sortedThreadComments(comments []scan.Comment) []threadCommentKey {
	if len(comments) == 0 {
		return nil
	}
	seen := make(map[threadCommentKey]struct{}, len(comments))
	out := make([]threadCommentKey, 0, len(comments))
	for _, c := range comments {
		k := threadCommentKey{threadID: c.ThreadID, commentID: c.CommentID}
		if _, ok := seen[k]; ok {
			continue
		}
		seen[k] = struct{}{}
		out = append(out, k)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].threadID != out[j].threadID {
			return out[i].threadID < out[j].threadID
		}
		return out[i].commentID < out[j].commentID
	})
	return out
}
