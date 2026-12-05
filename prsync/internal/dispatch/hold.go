package dispatch

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/chorong-sh/chorong/prsync/internal/config"
	"github.com/chorong-sh/chorong/prsync/internal/runlog"
	"github.com/chorong-sh/chorong/prsync/internal/scan"
)

// HoldSource values describe what placed a PR on hold.
const (
	HoldSourceFile  = "file"
	HoldSourceLabel = "label"
)

var (
	holdPRKeyPattern = regexp.MustCompile(`^([^/\s#]+/[^/\s#]+)#([0-9]+)$`)
	holdPRURLPattern = regexp.MustCompile(`^https?://[^/\s]+/([^/\s]+)/([^/\s]+)/pull/([0-9]+)/?$`)
	holdPRNumPattern = regexp.MustCompile(`^([0-9]+)$`)
)

// HoldMatch describes why a PR is held.
type HoldMatch struct {
	Source string
	Label  string
	File   string
}

// Detail formats a human-readable skip detail for a hold match.
func (m HoldMatch) Detail() string {
	switch m.Source {
	case HoldSourceFile:
		if m.File != "" {
			return "held by file: " + m.File
		}
		return "held by file"
	case HoldSourceLabel:
		return "held by label: " + m.Label
	default:
		return "held"
	}
}

// HeldPR records one scanned pull request held during a round and what held it.
type HeldPR struct {
	PR     string `json:"pr"`
	Repo   string `json:"repo"`
	Number int    `json:"number"`
	Source string `json:"source"`
	Label  string `json:"label,omitempty"`
	File   string `json:"file,omitempty"`
}

// HoldSet holds the PR keys parsed from dispatch_hold_file for one round.
type HoldSet struct {
	Path    string
	prs     map[string]struct{}
	numbers map[int]struct{}
}

// LoadHoldFile reads a tab-separated per-PR hold file. Blank lines and lines
// starting with '#' are skipped. Field 1 is the PR key (owner/repo#N, a GitHub
// pull request URL, or a positive PR number); fields after the first tab are
// ignored free text. A missing file returns an empty HoldSet. Malformed lines
// are logged at WARN naming the line and skipped without aborting the round.
func LoadHoldFile(ctx context.Context, path string) *HoldSet {
	hs := &HoldSet{Path: path}
	if strings.TrimSpace(path) == "" {
		return hs
	}
	data, err := os.ReadFile(path) //nolint:gosec // operator-configured dispatch_hold_file
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return hs
		}
		runlog.FromContext(ctx).Warn("dispatch_hold_file_read", "path", path, "error", err.Error())
		writeStatus(ctx, fmt.Sprintf("dispatch_hold_file %s: read error: %v", path, err))
		return hs
	}

	raw := strings.TrimSuffix(string(data), "\n")
	if raw == "" {
		return hs
	}
	for i, rawLine := range strings.Split(raw, "\n") {
		lineNum := i + 1
		line := strings.TrimSuffix(rawLine, "\r")
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		field1, _, _ := strings.Cut(line, "\t")
		rawKey := strings.TrimSpace(field1)
		repo, num, ok := parseHoldKey(rawKey)
		if !ok {
			runlog.FromContext(ctx).Warn("dispatch_hold_file_malformed",
				"path", path,
				"line_number", lineNum,
				"line", line,
				"key", rawKey,
			)
			writeStatus(ctx, fmt.Sprintf("dispatch_hold_file %s:%d: malformed key in line %q", path, lineNum, line))
			continue
		}
		if repo != "" {
			if hs.prs == nil {
				hs.prs = make(map[string]struct{})
			}
			hs.prs[normalizedHoldPRKey(repo, num)] = struct{}{}
		} else {
			if hs.numbers == nil {
				hs.numbers = make(map[int]struct{})
			}
			hs.numbers[num] = struct{}{}
		}
	}
	return hs
}

func parseHoldKey(raw string) (repo string, num int, ok bool) {
	if raw == "" {
		return "", 0, false
	}
	if m := holdPRKeyPattern.FindStringSubmatch(raw); m != nil {
		n, err := strconv.Atoi(m[2])
		if err != nil || n <= 0 {
			return "", 0, false
		}
		return m[1], n, true
	}
	if m := holdPRURLPattern.FindStringSubmatch(raw); m != nil {
		n, err := strconv.Atoi(m[3])
		if err != nil || n <= 0 {
			return "", 0, false
		}
		return m[1] + "/" + m[2], n, true
	}
	if m := holdPRNumPattern.FindStringSubmatch(raw); m != nil {
		n, err := strconv.Atoi(m[1])
		if err != nil || n <= 0 {
			return "", 0, false
		}
		return "", n, true
	}
	return "", 0, false
}

func normalizedHoldPRKey(repo string, number int) string {
	return fmt.Sprintf("%s#%d", strings.ToLower(repo), number)
}

// Contains reports whether repo#number is listed in the hold file.
func (h *HoldSet) Contains(repo string, number int) bool {
	if h == nil || number <= 0 {
		return false
	}
	if _, ok := h.prs[normalizedHoldPRKey(repo, number)]; ok {
		return true
	}
	if _, ok := h.numbers[number]; ok {
		return true
	}
	return false
}

// MatchHoldLabel returns the first label on the PR that matches holdLabels
// case-insensitively, or empty string if none matches.
func MatchHoldLabel(labels, holdLabels []string) string {
	for _, label := range labels {
		for _, hold := range holdLabels {
			if strings.EqualFold(label, hold) {
				return label
			}
		}
	}
	return ""
}

// MatchHold reports whether pr is held by held (dispatch_hold_file) or by
// cfg.Policy.HoldLabels (guard_hold_labels).
func MatchHold(pr scan.PR, cfg config.Config, held *HoldSet) (HoldMatch, bool) {
	if held != nil && held.Contains(pr.Repo, pr.Number) {
		return HoldMatch{Source: HoldSourceFile, File: held.Path}, true
	}
	if label := MatchHoldLabel(pr.Labels, cfg.Policy.HoldLabels); label != "" {
		return HoldMatch{Source: HoldSourceLabel, Label: label}, true
	}
	return HoldMatch{}, false
}

// HeldPRs returns every open, in-scope PR in doc that is held by either held
// (dispatch_hold_file) or cfg.Policy.HoldLabels (guard_hold_labels), sorted by
// repo and PR number.
func HeldPRs(doc scan.Document, cfg config.Config, held *HoldSet) []HeldPR {
	var out []HeldPR
	seen := make(map[string]struct{})
	for _, pr := range doc.PRs {
		if pr.State != "" && pr.State != "open" {
			continue
		}
		if pr.OutOfScope != "" {
			continue
		}
		match, ok := MatchHold(pr, cfg, held)
		if !ok {
			continue
		}
		key := prKey(pr.Repo, pr.Number)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, HeldPR{
			PR:     key,
			Repo:   pr.Repo,
			Number: pr.Number,
			Source: match.Source,
			Label:  match.Label,
			File:   match.File,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Repo != out[j].Repo {
			return out[i].Repo < out[j].Repo
		}
		return out[i].Number < out[j].Number
	})
	return out
}
