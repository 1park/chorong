package dispatch

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/chorong-sh/chorong/prsync/internal/config"
	"github.com/chorong-sh/chorong/prsync/internal/gh"
	"github.com/chorong-sh/chorong/prsync/internal/scan"
	"github.com/google/renameio/v2"
)

const mainReviewBodiesDirName = "main_reviews"

// expandMainReviewCandidates adds main_review candidates when
// dispatch_main_reviews=on and no explicit single-mode flag (--rebase,
// --merge, --ci-fix, or --job) is active.
func expandMainReviewCandidates(cands []Candidate, cfg config.Config, req Request) []Candidate {
	if cfg.DispatchMainReviews != config.DispatchMainReviewsOn || req.Rebase || req.Merge || req.CIFix || req.Job != nil {
		return cands
	}
	out := make([]Candidate, 0, len(cands))
	for _, c := range cands {
		if c.PR == nil || len(c.PR.MainReviews) == 0 {
			out = append(out, c)
			continue
		}
		mrCands := mainReviewCandidatesForPR(c)
		baseKind := promptKind(*c.PR, cfg, req)
		if baseKind != KindComment || c.PR.Unaddressed {
			out = append(out, c)
		}
		out = append(out, mrCands...)
	}
	return out
}

func mainReviewCandidatesForPR(c Candidate) []Candidate {
	var unaddressed []Candidate
	for i := range c.PR.MainReviews {
		mr := c.PR.MainReviews[i]
		if !mr.Addressed {
			item := mr
			unaddressed = append(unaddressed, Candidate{
				Repo:       c.Repo,
				Number:     c.Number,
				PR:         c.PR,
				MainReview: &item,
			})
		}
	}
	if len(unaddressed) > 0 {
		return unaddressed
	}
	latest := c.PR.MainReviews[len(c.PR.MainReviews)-1]
	return []Candidate{{
		Repo:       c.Repo,
		Number:     c.Number,
		PR:         c.PR,
		MainReview: &latest,
	}}
}

func mainReviewAddressedDetail(mr scan.MainReview) string {
	if mr.AddressedReason != "" {
		return mr.AddressedReason
	}
	return "addressed"
}

// RenderMainReview renders a main_review_prompt_template with {url} set to the
// review or comment URL, {body_path} set to the saved body file path, {author},
// {number}, and standard PR placeholders. Substitution is single-pass so
// untrusted review metadata cannot re-expand other placeholders.
func RenderMainReview(tmpl string, pr scan.PR, mr scan.MainReview, bodyPath string, cfg config.Config) string {
	id := ""
	if pr.Identifier != nil {
		id = *pr.Identifier
	}
	itemURL := mr.URL
	if itemURL == "" {
		itemURL = pr.URL
	}
	ask := strings.ReplaceAll(cfg.DispatchAskInstruction, "{ask_to}", cfg.DispatchAskTo)
	out := config.ResolveBuiltinPrompt(tmpl, cfg)
	replacer := strings.NewReplacer(
		"{identifier}", id,
		"{body_path}", bodyPath,
		"{pr_url}", pr.URL,
		"{number}", strconv.Itoa(pr.Number),
		"{author}", mr.Author,
		"{ask_to}", cfg.DispatchAskTo,
		"{title}", pr.Title,
		"{state}", gh.NormalizePRState(pr.State),
		"{repo}", pr.Repo,
		"{head}", pr.Head,
		"{base}", pr.Base,
		"{url}", itemURL,
		"{ask}", ask,
	)
	return replacer.Replace(out)
}

func mainReviewBodyDir(cfg config.Config) string {
	if stateDir := resolvedStateDir(cfg); stateDir != "" {
		return filepath.Join(stateDir, mainReviewBodiesDirName)
	}
	return filepath.Join(os.TempDir(), "prsync-"+mainReviewBodiesDirName)
}

func mainReviewBodyPath(cfg config.Config, pr scan.PR, mr scan.MainReview) string {
	repoPart := sanitizeFilenameToken(pr.Repo)
	idPart := sanitizeFilenameToken(mr.ID)
	sum := sha256.Sum256([]byte(pr.Repo + "#" + strconv.Itoa(pr.Number) + ":" + mr.ID))
	shortHash := hex.EncodeToString(sum[:4])
	name := fmt.Sprintf("%s-%d-%s-%s.md", repoPart, pr.Number, idPart, shortHash)
	return filepath.Join(mainReviewBodyDir(cfg), name)
}

func writeMainReviewBodyFile(cfg config.Config, pr scan.PR, mr scan.MainReview) (string, error) {
	path := mainReviewBodyPath(cfg, pr, mr)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", fmt.Errorf("create main_reviews dir: %w", err)
	}
	if err := renameio.WriteFile(path, []byte(mr.Body), 0o600); err != nil {
		return "", fmt.Errorf("write main review body %s: %w", path, err)
	}
	return path, nil
}

func sanitizeFilenameToken(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	out := strings.Trim(b.String(), "_")
	if out == "" {
		return "item"
	}
	if len(out) > 48 {
		out = out[:48]
	}
	return out
}

func candidateReviewID(c Candidate) string {
	if c.MainReview != nil {
		return c.MainReview.ID
	}
	return ""
}
