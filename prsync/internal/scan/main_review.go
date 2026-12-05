package scan

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/chorong-sh/chorong/prsync/internal/config"
	"github.com/chorong-sh/chorong/prsync/internal/gh"
)

// MainReviewGH is the optional GitHub surface used to fetch PR-level reviews
// and top-level PR comments when dispatch_main_reviews=on.
type MainReviewGH interface {
	MainReviewTimeline(ctx context.Context, owner, repo string, number int) (gh.MainReviewTimeline, error)
}

// EvaluateMainReviews selects qualifying PR-level review bodies (and, when
// cfg.MainReviewComments is true, top-level PR comments) from timeline,
// filtering out bots, the PR author, non-matching review states, empty bodies,
// and (when restricted is true) authors not in allowedLogins. Each qualifying
// item is marked Addressed if the same reviewer later submitted an APPROVED
// review or if prAuthor later posted a top-level comment matching none of
// cfg.MainReviewIgnorePatterns.
func EvaluateMainReviews(timeline gh.MainReviewTimeline, prAuthor string, allowedLogins map[string]struct{}, restricted bool, cfg config.Config) []MainReview {
	var out []MainReview
	for _, r := range timeline.Reviews {
		if r.ID == "" || strings.TrimSpace(r.Body) == "" {
			continue
		}
		if !containsFold(cfg.MainReviewStates, r.State) {
			continue
		}
		if !mainReviewAuthorAllowed(r.Author, r.AuthorType, prAuthor, allowedLogins, restricted) {
			continue
		}
		addressed, reason := mainReviewAddressed(r.Author, r.SubmittedAt, prAuthor, timeline, cfg.MainReviewIgnorePatterns)
		out = append(out, MainReview{
			ID:              r.ID,
			Kind:            MainReviewKindReview,
			State:           strings.ToUpper(strings.TrimSpace(r.State)),
			Author:          r.Author,
			URL:             r.URL,
			Body:            r.Body,
			CreatedAt:       r.SubmittedAt,
			Addressed:       addressed,
			AddressedReason: reason,
		})
	}
	if cfg.MainReviewComments {
		for _, c := range timeline.Comments {
			if c.ID == "" || strings.TrimSpace(c.Body) == "" {
				continue
			}
			if !mainReviewAuthorAllowed(c.Author, c.AuthorType, prAuthor, allowedLogins, restricted) {
				continue
			}
			addressed, reason := mainReviewAddressed(c.Author, c.CreatedAt, prAuthor, timeline, cfg.MainReviewIgnorePatterns)
			out = append(out, MainReview{
				ID:              c.ID,
				Kind:            MainReviewKindComment,
				Author:          c.Author,
				URL:             c.URL,
				Body:            c.Body,
				CreatedAt:       c.CreatedAt,
				Addressed:       addressed,
				AddressedReason: reason,
			})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.Before(out[j].CreatedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out
}

func mainReviewAuthorAllowed(author, authorType, prAuthor string, allowed map[string]struct{}, restricted bool) bool {
	if strings.TrimSpace(author) == "" {
		return false
	}
	if isBotActor(author, authorType) {
		return false
	}
	if prAuthor != "" && strings.EqualFold(author, prAuthor) {
		return false
	}
	if !restricted {
		return true
	}
	_, ok := allowed[strings.ToLower(author)]
	return ok
}

func isBotActor(login, actorType string) bool {
	return strings.EqualFold(actorType, "Bot") || strings.HasSuffix(strings.ToLower(login), "[bot]")
}

func mainReviewAddressed(reviewer string, itemAt time.Time, prAuthor string, timeline gh.MainReviewTimeline, ignorePatterns []*regexp.Regexp) (bool, string) {
	for _, r := range timeline.Reviews {
		if !strings.EqualFold(r.State, "APPROVED") || !strings.EqualFold(r.Author, reviewer) {
			continue
		}
		if r.SubmittedAt.After(itemAt) {
			return true, "approved by " + r.Author
		}
	}
	if prAuthor != "" {
		for _, c := range timeline.Comments {
			if !strings.EqualFold(c.Author, prAuthor) || !c.CreatedAt.After(itemAt) {
				continue
			}
			if matchesAnyIgnorePattern(c.Body, ignorePatterns) {
				continue
			}
			return true, "replied by author"
		}
	}
	return false, ""
}

func matchesAnyIgnorePattern(body string, patterns []*regexp.Regexp) bool {
	trimmed := strings.TrimSpace(body)
	for _, re := range patterns {
		if re != nil && (re.MatchString(body) || re.MatchString(trimmed)) {
			return true
		}
	}
	return false
}

func collectMainReviews(ctx context.Context, deps Deps, cfg config.Config, doc *Document) error {
	if cfg.DispatchMainReviews != config.DispatchMainReviewsOn {
		return nil
	}
	mrGH, ok := deps.GH.(MainReviewGH)
	if !ok {
		return nil
	}
	qualifying := make([]int, 0, len(doc.PRs))
	for i := range doc.PRs {
		pr := &doc.PRs[i]
		if pr.State != "" && pr.State != "open" {
			continue
		}
		if len(cfg.MainReviewLabels) > 0 && !prHasAnyLabel(pr.Labels, cfg.MainReviewLabels) {
			continue
		}
		qualifying = append(qualifying, i)
	}
	if len(qualifying) == 0 {
		return nil
	}

	restricted := len(cfg.MainReviewTeams) > 0 || len(cfg.MainReviewLogins) > 0
	var allowed map[string]struct{}
	if restricted {
		var err error
		allowed, err = resolveMainReviewAllowedLogins(ctx, deps, cfg, doc)
		if err != nil {
			return err
		}
	}

	for _, idx := range qualifying {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("main_review: %w", err)
		}
		pr := &doc.PRs[idx]
		owner, name, err := splitRepo(pr.Repo)
		if err != nil {
			return err
		}
		tl, err := mrGH.MainReviewTimeline(ctx, owner, name, pr.Number)
		if err != nil {
			return fmt.Errorf("main_review %s#%d: %w", pr.Repo, pr.Number, err)
		}
		pr.MainReviews = EvaluateMainReviews(tl, cfg.Author, allowed, restricted, cfg)
	}
	return nil
}

func prHasAnyLabel(prLabels, wantLabels []string) bool {
	for _, label := range prLabels {
		if containsFold(wantLabels, label) {
			return true
		}
	}
	return false
}

func resolveMainReviewAllowedLogins(ctx context.Context, deps Deps, cfg config.Config, doc *Document) (map[string]struct{}, error) {
	allowed := make(map[string]struct{})
	for _, login := range cfg.MainReviewLogins {
		norm := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(login), "@"))
		if norm != "" && !strings.HasSuffix(norm, "[bot]") {
			allowed[norm] = struct{}{}
		}
	}
	seenTeams := make(map[string]struct{}, len(cfg.MainReviewTeams))
	for _, team := range cfg.MainReviewTeams {
		key := strings.ToLower(team)
		if _, dup := seenTeams[key]; dup {
			continue
		}
		seenTeams[key] = struct{}{}
		org, slug, ok := strings.Cut(team, "/")
		if !ok || org == "" || slug == "" {
			continue
		}
		var (
			members []gh.TeamMember
			hit     bool
		)
		if deps.History != nil && cfg.TeamCoverMembersTTL > 0 {
			members, hit = deps.History.TeamMembers(org, slug)
		}
		if !hit {
			var err error
			members, err = deps.GH.TeamMembers(ctx, org, slug)
			if err != nil {
				if ctx.Err() != nil || gh.IsRateLimited(err) {
					return nil, fmt.Errorf("main_review team %s: %w", team, err)
				}
				warn(doc, fmt.Sprintf("main_review: team %s members unavailable: %v", team, err))
				continue
			}
			if deps.History != nil && cfg.TeamCoverMembersTTL > 0 {
				deps.History.PutTeamMembers(org, slug, members)
			}
		}
		for _, m := range members {
			if m.Login == "" || isBotMember(m) {
				continue
			}
			allowed[strings.ToLower(m.Login)] = struct{}{}
		}
	}
	return allowed, nil
}
