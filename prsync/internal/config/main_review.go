package config

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// DispatchMainReviews values controlling PR-level review and top-level comment dispatch.
const (
	DispatchMainReviewsOff = "off"
	DispatchMainReviewsOn  = "on"
)

var defaultMainReviewStates = []string{"COMMENTED", "CHANGES_REQUESTED"}

const defaultMainReviewPromptTemplate = branchSwitchPreamble + `

Address the PR-level review feedback from {author} on PR #{number} ({url}). State: {state}.

The full review/comment body has been saved to:
{body_path}

Read {body_path} carefully and triage the feedback before editing or pushing:
- Mechanical / unambiguous items: make the change without asking the user, and continue.
- Design decisions, tradeoffs, or disagreements: {ask}. Do not edit, reply, or push for those points until an answer arrives.

Push after the mechanical changes are done and any design questions have an answer, then post a concise top-level PR comment summarizing what changed or answering {author}'s questions.

Do not touch other PRs.`

func applyMainReviewKey(cfg *Config, key, val string) error {
	switch key {
	case "dispatch_main_reviews":
		cfg.DispatchMainReviews = strings.TrimSpace(val)
		return nil
	case "main_review_states":
		states, err := parseMainReviewStates(val)
		if err != nil {
			return err
		}
		cfg.MainReviewStates = states
		return nil
	case "main_review_comments":
		b, err := parseBool(key, val)
		if err != nil {
			return err
		}
		cfg.MainReviewComments = b
		return nil
	case "main_review_teams":
		teams, err := parseMainReviewTeams(val)
		if err != nil {
			return err
		}
		cfg.MainReviewTeams = teams
		return nil
	case "main_review_logins":
		logins, err := parseMainReviewLogins(val)
		if err != nil {
			return err
		}
		cfg.MainReviewLogins = logins
		return nil
	case "main_review_labels":
		cfg.MainReviewLabels = splitCSV(val)
		return nil
	case "main_review_ignore_patterns":
		pats, err := parseMainReviewIgnorePatterns(val)
		if err != nil {
			return err
		}
		cfg.MainReviewIgnorePatterns = pats
		return nil
	case "main_review_prompt_template":
		text, err := resolvePrompt(key, val)
		if err != nil {
			return err
		}
		cfg.MainReviewPromptTemplate = text
		return nil
	default:
		return nil
	}
}

func validateMainReview(c Config) error {
	if c.DispatchMainReviews != DispatchMainReviewsOff && c.DispatchMainReviews != DispatchMainReviewsOn {
		return &KeyError{Key: "dispatch_main_reviews", Reason: fmt.Sprintf("invalid value %q (want off or on)", c.DispatchMainReviews)}
	}
	for _, st := range c.MainReviewStates {
		if !validMainReviewState(st) {
			return &KeyError{Key: "main_review_states", Reason: fmt.Sprintf("invalid review state %q", st)}
		}
	}
	for _, team := range c.MainReviewTeams {
		if !repoPattern.MatchString(team) {
			return &KeyError{Key: "main_review_teams", Reason: fmt.Sprintf("invalid team %q (want org/team)", team)}
		}
	}
	return nil
}

func validMainReviewState(state string) bool {
	switch strings.ToUpper(strings.TrimSpace(state)) {
	case "COMMENTED", "CHANGES_REQUESTED", "APPROVED", "DISMISSED":
		return true
	default:
		return false
	}
}

func parseMainReviewStates(val string) ([]string, error) {
	if strings.TrimSpace(val) == "" {
		return nil, nil
	}
	var out []string
	for _, raw := range splitCSV(val) {
		st := strings.ToUpper(strings.TrimSpace(raw))
		if !validMainReviewState(st) {
			return nil, &KeyError{Key: "main_review_states", Reason: fmt.Sprintf("invalid review state %q", raw)}
		}
		if !slices.Contains(out, st) {
			out = append(out, st)
		}
	}
	return out, nil
}

func parseMainReviewTeams(val string) ([]string, error) {
	if strings.TrimSpace(val) == "" {
		return nil, nil
	}
	fields := strings.FieldsFunc(val, func(r rune) bool { return r == ',' || unicode.IsSpace(r) })
	var out []string
	for _, team := range fields {
		if !repoPattern.MatchString(team) {
			return nil, &KeyError{Key: "main_review_teams", Reason: fmt.Sprintf("invalid team %q (want org/team)", team)}
		}
		if !slices.Contains(out, team) {
			out = append(out, team)
		}
	}
	return out, nil
}

func parseMainReviewLogins(val string) ([]string, error) {
	trimmed := strings.TrimSpace(val)
	if trimmed == "" {
		return nil, nil
	}
	if strings.HasPrefix(trimmed, "@") {
		text, err := resolvePrompt("main_review_logins", trimmed)
		if err != nil {
			return nil, err
		}
		return loginLines(text), nil
	}
	fields := strings.FieldsFunc(trimmed, func(r rune) bool { return r == ',' || unicode.IsSpace(r) })
	var out []string
	for _, login := range fields {
		if login != "" && !slices.Contains(out, login) {
			out = append(out, login)
		}
	}
	return out, nil
}

func parseMainReviewIgnorePatterns(val string) ([]*regexp.Regexp, error) {
	trimmed := strings.TrimSpace(val)
	if trimmed == "" {
		return nil, nil
	}
	if strings.HasPrefix(trimmed, "@") {
		text, err := resolvePrompt("main_review_ignore_patterns", trimmed)
		if err != nil {
			return nil, err
		}
		var out []*regexp.Regexp
		for i, line := range strings.Split(text, "\n") {
			n := i + 1
			pat := strings.TrimSpace(line)
			if pat == "" || strings.HasPrefix(pat, "#") {
				continue
			}
			re, err := regexp.Compile(pat)
			if err != nil {
				return nil, &KeyError{
					Key:    "main_review_ignore_patterns",
					Line:   n,
					Reason: fmt.Sprintf("line %d: %s", n, err.Error()),
				}
			}
			out = append(out, re)
		}
		return out, nil
	}
	return compileCSVPatterns("main_review_ignore_patterns", trimmed)
}
