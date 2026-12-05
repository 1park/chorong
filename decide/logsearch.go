package decide

import (
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode"
)

// SearchOptions selects entries of the decision log.
type SearchOptions struct {
	// Words must all appear (case-insensitive) in the question, answer
	// or outcome of an entry. No words match every entry.
	Words []string
	// Classes limits the item classes searched. Empty means decision and fact.
	Classes []string
	// Since filters entries with LogTime at or after Since.
	Since *time.Time
	// Owner filters items to those owned by Owner.
	Owner string
	// Topics filters items to those carrying all listed topic tags.
	Topics []string
	// All also returns superseded items.
	All bool
}

// HumanSearchOptions selects human-authored answers and messages (via UI).
type HumanSearchOptions struct {
	// Words are terms or phrases that must all appear (case-insensitive)
	// within the same human answer or message.
	Words []string
	// Classes limits the item classes searched. Empty searches every class.
	Classes []string
	// Since filters hits at or after Since.
	Since *time.Time
	// Owner filters items to those owned by Owner.
	Owner string
	// Topics filters items to those carrying all listed topic tags.
	Topics []string
	// All also includes superseded items.
	All bool
}

// HumanSearchHit is one matching human answer or message returned by SearchHuman.
type HumanSearchHit struct {
	Cite        string    `json:"cite"`
	ID          string    `json:"id"`
	Class       string    `json:"class"`
	State       string    `json:"state"`
	Owner       string    `json:"owner"`
	Topics      []string  `json:"topics,omitempty"`
	Date        string    `json:"date"`
	Time        time.Time `json:"time"`
	Text        string    `json:"text"`
	Verbatim    string    `json:"verbatim,omitempty"`
	FirstLine   string    `json:"firstLine"`
	OptionKey   string    `json:"optionKey,omitempty"`
	OptionLabel string    `json:"optionLabel,omitempty"`
}

// CitedMessage is the single human answer or message resolved from a stable cite.
type CitedMessage struct {
	Cite        string    `json:"cite"`
	ItemID      string    `json:"itemId"`
	Class       string    `json:"class"`
	State       string    `json:"state"`
	Owner       string    `json:"owner"`
	Question    string    `json:"question"`
	Topics      []string  `json:"topics,omitempty"`
	Time        time.Time `json:"time"`
	Author      string    `json:"author"`
	Via         string    `json:"via,omitempty"`
	Text        string    `json:"text"`
	Verbatim    string    `json:"verbatim,omitempty"`
	OptionKey   string    `json:"optionKey,omitempty"`
	OptionLabel string    `json:"optionLabel,omitempty"`
}

// DefaultLogClasses are the classes the decision log searches by default.
var DefaultLogClasses = []string{ClassDecision, ClassFact, ClassRecord}

// LogTime is when an item became a log entry: its answer, else its
// completion, else its creation.
func LogTime(it *Item) time.Time {
	switch {
	case !it.AnsweredAt.IsZero():
		return it.AnsweredAt
	case !it.DoneAt.IsZero():
		return it.DoneAt
	}
	return it.CreatedAt
}

// isLogEntry reports whether it has a user answer, an owner outcome, or is a
// manager decision record. Open non-records and withdrawn items are not entries.
func isLogEntry(it *Item) bool {
	if it.State == StateWithdrawn {
		return false
	}
	if it.EffectiveClass() == ClassRecord {
		return true
	}
	return it.Answer != nil || (it.State == StateDone && it.Outcome != "")
}

func parseSearchClasses(names, defaults []string) (map[string]bool, error) {
	if len(names) == 0 {
		names = defaults
	}
	if len(names) == 0 {
		return nil, nil
	}
	classes := make(map[string]bool, len(names))
	for _, raw := range names {
		class, err := ParseClass(raw)
		if err != nil {
			return nil, err
		}
		classes[class] = true
	}
	return classes, nil
}

func normalizeTopics(raw []string) ([]string, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	out := make([]string, 0, len(raw))
	for _, t := range raw {
		norm, err := NormalizeTopic(t)
		if err != nil {
			return nil, err
		}
		out = append(out, norm)
	}
	return out, nil
}

func matchesOwner(it *Item, owner string) bool {
	if owner == "" {
		return true
	}
	return strings.EqualFold(it.Owner, owner) ||
		(it.RawOwner != "" && strings.EqualFold(it.RawOwner, owner)) ||
		(it.AskingAgent != "" && strings.EqualFold(it.AskingAgent, owner))
}

func matchesAllTopics(it *Item, topics []string) bool {
	for _, t := range topics {
		if !HasTopic(it, t) {
			return false
		}
	}
	return true
}

// SearchLog returns the log entries of items that match opts, newest first.
// It never changes items.
func SearchLog(items []Item, opts SearchOptions) ([]Item, error) {
	classes, err := parseSearchClasses(opts.Classes, DefaultLogClasses)
	if err != nil {
		return nil, err
	}
	topics, err := normalizeTopics(opts.Topics)
	if err != nil {
		return nil, err
	}
	owner := strings.TrimSpace(opts.Owner)
	var out []Item
	for i := range items {
		it := &items[i]
		if !classes[it.EffectiveClass()] || !isLogEntry(it) {
			continue
		}
		if it.SupersededBy != "" && !opts.All {
			continue
		}
		if !matchesOwner(it, owner) || !matchesAllTopics(it, topics) {
			continue
		}
		if opts.Since != nil && LogTime(it).Before(*opts.Since) {
			continue
		}
		if !matchesAll(it, opts.Words) {
			continue
		}
		out = append(out, cloneItem(it))
	}
	sort.SliceStable(out, func(i, j int) bool {
		ti, tj := LogTime(&out[i]), LogTime(&out[j])
		if !ti.Equal(tj) {
			return ti.After(tj)
		}
		ni, _ := parseID(out[i].ID)
		nj, _ := parseID(out[j].ID)
		return ni > nj
	})
	return out, nil
}

func matchesAll(it *Item, words []string) bool {
	decision, cites := recordDecisionAndCites(it)
	parts := []string{it.Question, AnswerText(it), it.Outcome, decision, it.Asker, it.Manager}
	parts = append(parts, cites...)
	return matchesAllText(strings.Join(parts, "\n"), words)
}

func matchesAllText(text string, words []string) bool {
	hay := strings.ToLower(text)
	for _, w := range words {
		if !strings.Contains(hay, strings.ToLower(w)) {
			return false
		}
	}
	return true
}

// ParseSearchTerms extracts words and quoted phrases from query arguments.
// An argument without embedded double quotes is preserved as a single term so
// shell-quoted phrases (such as `"use postgres"`) remain exact phrases.
func ParseSearchTerms(args []string) ([]string, error) {
	var terms []string
	for _, arg := range args {
		if !strings.ContainsRune(arg, '"') {
			if strings.TrimSpace(arg) != "" {
				terms = append(terms, arg)
			}
			continue
		}
		parsed, err := parseQuotedQuery(arg)
		if err != nil {
			return nil, err
		}
		terms = append(terms, parsed...)
	}
	return terms, nil
}

func parseQuotedQuery(s string) ([]string, error) {
	var terms []string
	var cur strings.Builder
	inQuotes := false
	for _, r := range s {
		switch {
		case r == '"':
			if inQuotes {
				if cur.Len() > 0 {
					terms = append(terms, cur.String())
					cur.Reset()
				}
				inQuotes = false
				continue
			}
			if cur.Len() > 0 {
				terms = append(terms, cur.String())
				cur.Reset()
			}
			inQuotes = true
		case unicode.IsSpace(r) && !inQuotes:
			if cur.Len() > 0 {
				terms = append(terms, cur.String())
				cur.Reset()
			}
		default:
			cur.WriteRune(r)
		}
	}
	if inQuotes {
		return nil, fmt.Errorf("decide search query has unclosed quote")
	}
	if cur.Len() > 0 {
		terms = append(terms, cur.String())
	}
	return terms, nil
}

// FormatCite formats a stable cite for a human answer or message on itemID at at.
func FormatCite(itemID string, at time.Time) string {
	return itemID + "@" + at.UTC().Format(time.RFC3339Nano)
}

// ParseCite parses ref as <item>@<time> if it contains '@'.
// When '@' is absent, isCite is false and id is ref.
func ParseCite(ref string) (id string, at time.Time, isCite bool, err error) {
	if !strings.Contains(ref, "@") {
		return ref, time.Time{}, false, nil
	}
	idPart, timePart, _ := strings.Cut(ref, "@")
	idPart = strings.TrimSpace(idPart)
	timePart = strings.TrimSpace(timePart)
	if idPart == "" || timePart == "" {
		return "", time.Time{}, true, fmt.Errorf("decide cite %q must be <item>@<time>", ref)
	}
	parsed, perr := time.Parse(time.RFC3339Nano, timePart)
	if perr != nil {
		return "", time.Time{}, true, fmt.Errorf("decide cite %q has invalid time: %w", ref, perr)
	}
	return idPart, parsed.UTC(), true, nil
}

// ItemFirstLine returns the first non-empty line of it's question or verbatim text.
func ItemFirstLine(it *Item) string {
	if it == nil {
		return ""
	}
	s := strings.TrimSpace(it.Question)
	if s == "" {
		s = strings.TrimSpace(it.Verbatim)
	}
	line, _, _ := strings.Cut(s, "\n")
	return strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(line, "\r", ""), "\t", " "))
}

type humanEntry struct {
	time        time.Time
	text        string
	verbatim    string
	fullText    string
	optionKey   string
	optionLabel string
	order       int
}

func answerTimestamp(it *Item) time.Time {
	if !it.AnsweredAt.IsZero() {
		return it.AnsweredAt.UTC()
	}
	if it.Answer != nil && it.Answer.AnsweredAt != nil && !it.Answer.AnsweredAt.IsZero() {
		return it.Answer.AnsweredAt.UTC()
	}
	return LogTime(it).UTC()
}

func combineHumanText(text, verbatim string) string {
	switch {
	case text == "":
		return verbatim
	case verbatim == "":
		return text
	default:
		return text + "\n" + verbatim
	}
}

func humanEntries(it *Item) []humanEntry {
	ansTime := answerTimestamp(it)
	var entries []humanEntry
	for i, msg := range it.Messages {
		if !msg.HumanUI() {
			continue
		}
		msgText := strings.TrimSpace(msg.Text)
		if msg.OptionLabel == "" && it.Answer.HumanUI() && msg.Time.Equal(ansTime) && msg.Text == it.Answer.Value {
			if label := AnswerLabel(it); label != "" {
				msgText = keyLabel(msg.Text, label)
			}
		}
		verb := strings.TrimSpace(msg.Verbatim)
		entries = append(entries, humanEntry{
			time:        msg.Time.UTC(),
			text:        msgText,
			verbatim:    verb,
			fullText:    combineHumanText(msgText, verb),
			optionKey:   msg.OptionKey,
			optionLabel: msg.OptionLabel,
			order:       i,
		})
	}
	if it.Answer.HumanUI() && !ansTime.IsZero() {
		covered := false
		for _, e := range entries {
			if e.time.Equal(ansTime) {
				covered = true
				break
			}
		}
		if !covered {
			ansText := strings.TrimSpace(AnswerText(it))
			entries = append(entries, humanEntry{
				time:        ansTime,
				text:        ansText,
				fullText:    ansText,
				optionKey:   it.Answer.Key,
				optionLabel: it.Answer.Label,
				order:       len(it.Messages),
			})
		}
	}
	return entries
}

// SearchHuman searches only human-written answers and messages (via UI) across
// all classes and states, returning matching hits newest first.
func SearchHuman(items []Item, opts HumanSearchOptions) ([]HumanSearchHit, error) {
	classes, err := parseSearchClasses(opts.Classes, nil)
	if err != nil {
		return nil, err
	}
	topics, err := normalizeTopics(opts.Topics)
	if err != nil {
		return nil, err
	}
	owner := strings.TrimSpace(opts.Owner)

	type rankedHit struct {
		hit   HumanSearchHit
		order int
	}
	var ranked []rankedHit
	for i := range items {
		it := &items[i]
		if it.EffectiveClass() == ClassRecord {
			continue
		}
		if len(classes) > 0 && !classes[it.EffectiveClass()] {
			continue
		}
		if it.SupersededBy != "" && !opts.All {
			continue
		}
		if !matchesOwner(it, owner) || !matchesAllTopics(it, topics) {
			continue
		}
		firstLine := ItemFirstLine(it)
		itemTopics := ItemTopics(it)
		for _, entry := range humanEntries(it) {
			if opts.Since != nil && entry.time.Before(*opts.Since) {
				continue
			}
			if !matchesAllText(entry.fullText, opts.Words) {
				continue
			}
			text := entry.text
			if text == "" {
				text = entry.verbatim
			}
			ranked = append(ranked, rankedHit{
				hit: HumanSearchHit{
					Cite:        FormatCite(it.ID, entry.time),
					ID:          it.ID,
					Class:       it.EffectiveClass(),
					State:       it.State,
					Owner:       it.Owner,
					Topics:      itemTopics,
					Date:        entry.time.Local().Format(time.DateOnly),
					Time:        entry.time,
					Text:        text,
					Verbatim:    entry.verbatim,
					FirstLine:   firstLine,
					OptionKey:   entry.optionKey,
					OptionLabel: entry.optionLabel,
				},
				order: entry.order,
			})
		}
	}

	sort.SliceStable(ranked, func(i, j int) bool {
		ti, tj := ranked[i].hit.Time, ranked[j].hit.Time
		if !ti.Equal(tj) {
			return ti.After(tj)
		}
		ni, _ := parseID(ranked[i].hit.ID)
		nj, _ := parseID(ranked[j].hit.ID)
		if ni != nj {
			return ni > nj
		}
		return ranked[i].order > ranked[j].order
	})

	out := make([]HumanSearchHit, len(ranked))
	for i := range ranked {
		out[i] = ranked[i].hit
	}
	return out, nil
}

// GetCite resolves a stable cite <item>@<time> to a single human answer or message.
func (l *Ledger) GetCite(ref string) (CitedMessage, error) {
	id, at, isCite, err := ParseCite(ref)
	if err != nil {
		return CitedMessage{}, err
	}
	if !isCite {
		return CitedMessage{}, fmt.Errorf("decide cite %q must be <item>@<time>", ref)
	}
	var cited CitedMessage
	err = l.locked(false, func(st *store) error {
		it, ferr := findItem(st, id)
		if ferr != nil {
			return ferr
		}
		var rerr error
		cited, rerr = resolveCiteInItem(it, ref, at)
		return rerr
	})
	if err != nil {
		return CitedMessage{}, err
	}
	return cited, nil
}

func resolveCiteInItem(it *Item, ref string, at time.Time) (CitedMessage, error) {
	if it.EffectiveClass() == ClassRecord {
		return CitedMessage{}, fmt.Errorf("decide cite %s cannot cite another decision record", ref)
	}
	var matches []humanEntry
	for _, entry := range humanEntries(it) {
		if entry.time.Equal(at) {
			matches = append(matches, entry)
		}
	}
	if len(matches) > 1 {
		return CitedMessage{}, fmt.Errorf("decide cite %s matches multiple human messages", ref)
	}
	if len(matches) == 1 {
		m := matches[0]
		text := m.text
		if text == "" {
			text = m.verbatim
		}
		return CitedMessage{
			Cite:        FormatCite(it.ID, m.time),
			ItemID:      it.ID,
			Class:       it.EffectiveClass(),
			State:       it.State,
			Owner:       it.Owner,
			Question:    it.Question,
			Topics:      ItemTopics(it),
			Time:        m.time,
			Author:      Human,
			Via:         ViaUI,
			Text:        text,
			Verbatim:    m.verbatim,
			OptionKey:   m.optionKey,
			OptionLabel: m.optionLabel,
		}, nil
	}
	for _, msg := range it.Messages {
		if msg.Time.Equal(at) {
			return CitedMessage{}, fmt.Errorf("decide cite %s does not refer to a human message", ref)
		}
	}
	if it.Answer != nil && !it.Answer.HumanUI() && answerTimestamp(it).Equal(at) {
		return CitedMessage{}, fmt.Errorf("decide cite %s does not refer to a human message", ref)
	}
	return CitedMessage{}, fmt.Errorf("decide cite %s not found", ref)
}

// Supersede records that item newID replaces item oldID, on both threads,
// and returns both items. It refuses an item superseding itself, an old
// item that is already superseded, and a link that would form a cycle.
func (l *Ledger) Supersede(oldID, newID, by string) (oldItem, newItem Item, err error) {
	err = l.locked(true, func(st *store) error {
		old, err := findItem(st, oldID)
		if err != nil {
			return err
		}
		newer, err := findItem(st, newID)
		if err != nil {
			return err
		}
		if old.ID == newer.ID {
			return fmt.Errorf("decide item %s cannot supersede itself", old.ID)
		}
		if old.SupersededBy != "" {
			return fmt.Errorf("decide item %s is already superseded by %s", old.ID, old.SupersededBy)
		}
		for cur := newer; cur.SupersededBy != ""; {
			if cur.SupersededBy == old.ID {
				return fmt.Errorf("decide item %s already supersedes %s", old.ID, newer.ID)
			}
			if cur, err = findItem(st, cur.SupersededBy); err != nil {
				return err
			}
		}
		if newer.Supersedes != "" {
			return fmt.Errorf("decide item %s already supersedes %s", newer.ID, newer.Supersedes)
		}
		old.SupersededBy = newer.ID
		newer.Supersedes = old.ID
		now := l.clock().UTC()
		suffix := ""
		if by != "" {
			suffix = " (by " + by + ")"
		}
		ensureMessages(old)
		old.Messages = append(old.Messages, Message{
			Author: "system", Time: now, By: by,
			Text: "superseded by " + newer.ID + suffix,
		})
		ensureMessages(newer)
		newer.Messages = append(newer.Messages, Message{
			Author: "system", Time: now, By: by,
			Text: "supersedes " + old.ID + suffix,
		})
		oldItem, newItem = *old, *newer
		return nil
	})
	return oldItem, newItem, err
}
