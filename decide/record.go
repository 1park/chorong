package decide

import (
	"bufio"
	"fmt"
	"io"
	"slices"
	"sort"
	"strings"
	"time"
)

// DefaultDigestTime is the default local wall-clock time (morning, 09:00) when
// yesterday's decision-record digest note becomes due each day.
const DefaultDigestTime = "09:00"

// DigestConfig configures the daily manager decision record digest note.
type DigestConfig struct {
	// Time is a 24-hour local HH:MM time (e.g. "09:00"). Empty is DefaultDigestTime.
	Time string `json:"time,omitempty"`
}

// DigestTime returns the configured local hour and minute for the daily digest,
// falling back to DefaultDigestTime (09:00) when unset or invalid.
func (c Config) DigestTime() (hour, minute int) {
	h, m, err := parseDigestTime(c.Digest.Time)
	if err != nil {
		return 9, 0
	}
	return h, m
}

func parseDigestTime(raw string) (hour, minute int, err error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 9, 0, nil
	}
	t, perr := time.Parse("15:04", s)
	if perr != nil {
		return 0, 0, fmt.Errorf("decide config digest.time %q must be HH:MM (24-hour)", raw)
	}
	return t.Hour(), t.Minute(), nil
}

func checkDigestConfig(d DigestConfig) error {
	_, _, err := parseDigestTime(d.Time)
	return err
}

// DigestManager remembers one manager named in a daily digest note and where
// human replies in that digest thread should be delivered.
type DigestManager struct {
	Name          string `json:"name"`
	NotifyPane    string `json:"notifyPane,omitempty"`
	NotifyMachine string `json:"notifyMachine,omitempty"`
}

// RecordInput describes a manager decision record to store in the ledger.
type RecordInput struct {
	Time          time.Time
	Asker         string
	Manager       string
	Question      string
	Decision      string
	Cites         []string
	NotifyPane    string
	NotifyMachine string
	Topics        []string
}

// CreateRecord validates in, verifies every cite resolves to a real human UI
// answer or message (never another record), and stores a closed ClassRecord
// item (prefix M-) that stays out of the inbox and sends no notification.
func (l *Ledger) CreateRecord(in RecordInput) (Item, error) {
	asker := strings.TrimSpace(in.Asker)
	manager := strings.TrimSpace(in.Manager)
	question := strings.TrimSpace(in.Question)
	decision := strings.TrimSpace(in.Decision)
	switch {
	case asker == "":
		return Item{}, fmt.Errorf("decide record requires --asker")
	case manager == "":
		return Item{}, fmt.Errorf("decide record requires a manager")
	case question == "":
		return Item{}, fmt.Errorf("decide record requires --question")
	case decision == "":
		return Item{}, fmt.Errorf("decide record requires --decision")
	case len(in.Cites) == 0:
		return Item{}, fmt.Errorf("decide record requires at least one --cite")
	}
	var tags []string
	for _, topic := range in.Topics {
		next, err := AddTopicTag(tags, topic)
		if err != nil {
			return Item{}, err
		}
		tags = next
	}

	var stored Item
	err := l.locked(true, func(st *store) error {
		cites, err := resolveRecordCites(st, in.Cites, false)
		if err != nil {
			return err
		}
		when := in.Time.UTC()
		if when.IsZero() {
			when = l.clock().UTC()
		}
		stored = buildRecordItem(st, when, asker, manager, question, decision, cites, in.NotifyPane, in.NotifyMachine, tags)
		st.Items = append(st.Items, stored)
		return nil
	})
	if err != nil {
		return Item{}, err
	}
	return cloneItem(&stored), nil
}

func buildRecordItem(st *store, when time.Time, asker, manager, question, decision string, cites []string, notifyPane, notifyMachine string, tags []string) Item {
	it := Item{
		ID:            st.allocID(ClassRecord),
		Class:         ClassRecord,
		Kind:          KindRelay,
		State:         StateDone,
		Unread:        false,
		Owner:         manager,
		RawOwner:      manager,
		Manager:       manager,
		Asker:         asker,
		Question:      question,
		Decision:      decision,
		Outcome:       decision,
		Cites:         cites,
		Tags:          tags,
		CreatedAt:     when,
		DoneAt:        when,
		NotifyPane:    strings.TrimSpace(notifyPane),
		NotifyMachine: strings.TrimSpace(notifyMachine),
		Messages: []Message{{
			Author: manager,
			Time:   when,
			Text:   formatRecordMessage(asker, decision, cites),
		}},
	}
	ensureAskingAgent(&it)
	return it
}

func formatRecordMessage(asker, decision string, cites []string) string {
	return fmt.Sprintf("decided for %s: %s [cite: %s]", asker, decision, strings.Join(cites, ", "))
}

func parseRecordMessage(text string) (decision string, cites []string, ok bool) {
	s := strings.TrimSpace(text)
	rest, found := strings.CutPrefix(s, "decided for ")
	if !found {
		return "", nil, false
	}
	asker, rest, found := strings.Cut(rest, ": ")
	if !found || strings.TrimSpace(asker) == "" {
		return "", nil, false
	}
	if !strings.HasSuffix(rest, "]") {
		return "", nil, false
	}
	var rawCiteBody string
	if idx := strings.LastIndex(rest, " [cite: "); idx >= 0 {
		decision = strings.TrimSpace(rest[:idx])
		rawCiteBody = rest[idx+len(" [cite: ") : len(rest)-1]
	} else if body, onlyCite := strings.CutPrefix(rest, "[cite: "); onlyCite {
		rawCiteBody = body[:len(body)-1]
	} else {
		return "", nil, false
	}
	for _, part := range strings.Split(rawCiteBody, ",") {
		if c := strings.TrimSpace(part); c != "" {
			cites = append(cites, c)
		}
	}
	if decision == "" && len(cites) == 0 {
		return "", nil, false
	}
	return decision, cites, true
}

func recordDecisionAndCites(it *Item) (decision string, cites []string) {
	if it == nil {
		return "", nil
	}
	decision = strings.TrimSpace(it.Decision)
	cites = it.Cites
	if it.EffectiveClass() != ClassRecord || (decision != "" && len(cites) > 0) {
		return decision, cites
	}
	for _, msg := range it.Messages {
		parsedDecision, parsedCites, ok := parseRecordMessage(msg.Text)
		if !ok {
			continue
		}
		if decision == "" {
			decision = parsedDecision
		}
		if len(cites) == 0 {
			cites = parsedCites
		}
		break
	}
	return decision, cites
}

// RecordDecision returns it's decision text, falling back to parsing an older
// record message ("decided for <asker>: <decision> [cite: <cites>]") when
// Decision is empty.
func RecordDecision(it *Item) string {
	decision, _ := recordDecisionAndCites(it)
	return decision
}

// RecordCites returns it's cites, falling back to parsing an older record
// message ("decided for <asker>: <decision> [cite: <cites>]") when Cites is
// empty.
func RecordCites(it *Item) []string {
	_, cites := recordDecisionAndCites(it)
	return cites
}

func resolveRecordCites(st *store, rawCites []string, allowBareID bool) ([]string, error) {
	if len(rawCites) == 0 {
		return nil, fmt.Errorf("decide record requires at least one cite")
	}
	var out []string
	seen := make(map[string]bool, len(rawCites))
	for _, raw := range rawCites {
		canon, err := resolveOneRecordCite(st, raw, allowBareID)
		if err != nil {
			return nil, err
		}
		if !seen[canon] {
			seen[canon] = true
			out = append(out, canon)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("decide record requires at least one cite")
	}
	return out, nil
}

func resolveOneRecordCite(st *store, raw string, allowBareID bool) (string, error) {
	ref := strings.TrimSpace(raw)
	if ref == "" {
		return "", fmt.Errorf("decide cite is empty")
	}
	id, at, isCite, err := ParseCite(ref)
	if err != nil {
		return "", err
	}
	if isCite {
		it, ferr := findItem(st, id)
		if ferr != nil {
			return "", fmt.Errorf("decide cite %s: %w", ref, ferr)
		}
		cited, rerr := resolveCiteInItem(it, ref, at)
		if rerr != nil {
			return "", rerr
		}
		return cited.Cite, nil
	}
	if !allowBareID {
		return "", fmt.Errorf("decide cite %q must be <item>@<time>", ref)
	}
	it, ferr := findItem(st, id)
	if ferr != nil {
		return "", fmt.Errorf("decide cite %s: %w", ref, ferr)
	}
	if it.EffectiveClass() == ClassRecord {
		return "", fmt.Errorf("decide cite %s cannot cite another decision record", ref)
	}
	if !it.Answer.HumanUI() || answerTimestamp(it).IsZero() {
		return "", fmt.Errorf("decide cite %s has no human answer", ref)
	}
	return FormatCite(it.ID, answerTimestamp(it)), nil
}

// ImportSkipped describes one input line that ImportRecords reported and did
// not import.
type ImportSkipped struct {
	Line   int    `json:"line"`
	Raw    string `json:"raw"`
	Reason string `json:"reason"`
}

// ImportResult is the summary returned by Ledger.ImportRecords.
type ImportResult struct {
	Imported []Item          `json:"imported"`
	Skipped  []ImportSkipped `json:"skipped,omitempty"`
}

// ImportRecords reads tab-separated lines
// (<UTC time>\t<asker>\t<question>\t<decision>\t<cite>) for manager, resolving
// bare item IDs to that item's human UI answer and reporting (without importing)
// any line whose cite is missing, invalid, a record, or lacks a human UI answer.
func (l *Ledger) ImportRecords(r io.Reader, manager string, cfg Config) (ImportResult, error) {
	manager = strings.TrimSpace(manager)
	if manager == "" {
		return ImportResult{}, fmt.Errorf("decide record import requires --manager")
	}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 4<<20)
	type rawLine struct {
		num int
		raw string
	}
	var lines []rawLine
	lineNo := 0
	for sc.Scan() {
		lineNo++
		raw := strings.TrimRight(sc.Text(), "\r")
		if strings.TrimSpace(raw) == "" {
			continue
		}
		lines = append(lines, rawLine{num: lineNo, raw: raw})
	}
	if err := sc.Err(); err != nil {
		return ImportResult{}, fmt.Errorf("read record import: %w", err)
	}

	pane := managerDefaultPane(manager, cfg)
	res := ImportResult{Imported: []Item{}}
	err := l.locked(true, func(st *store) error {
		for _, entry := range lines {
			rec, skipReason := parseImportLine(st, entry.raw, manager, pane)
			if skipReason != "" {
				res.Skipped = append(res.Skipped, ImportSkipped{
					Line:   entry.num,
					Raw:    entry.raw,
					Reason: skipReason,
				})
				continue
			}
			st.Items = append(st.Items, rec)
			res.Imported = append(res.Imported, cloneItem(&rec))
		}
		return nil
	})
	if err != nil {
		return ImportResult{}, err
	}
	return res, nil
}

func parseImportLine(st *store, raw, manager, notifyPane string) (Item, string) {
	parts := strings.Split(raw, "\t")
	if len(parts) != 5 {
		return Item{}, fmt.Sprintf("expected 5 tab-separated fields, got %d", len(parts))
	}
	when, err := parseImportTime(parts[0])
	if err != nil {
		return Item{}, err.Error()
	}
	asker := strings.TrimSpace(parts[1])
	question := strings.TrimSpace(parts[2])
	decision := strings.TrimSpace(parts[3])
	citeField := strings.TrimSpace(parts[4])
	switch {
	case asker == "":
		return Item{}, "asker is empty"
	case question == "":
		return Item{}, "question is empty"
	case decision == "":
		return Item{}, "decision is empty"
	case citeField == "":
		return Item{}, "cite is empty"
	}
	rawCites := strings.Split(citeField, ",")
	cites, err := resolveRecordCites(st, rawCites, true)
	if err != nil {
		return Item{}, err.Error()
	}
	return buildRecordItem(st, when, asker, manager, question, decision, cites, notifyPane, "", nil), ""
}

func parseImportTime(raw string) (time.Time, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, fmt.Errorf("time is empty")
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t.UTC(), nil
	}
	for _, layout := range []string{
		"2006-01-02 15:04:05",
		"2006-01-02T15:04:05",
		"2006-01-02 15:04",
	} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC(), nil
		}
	}
	return time.Time{}, fmt.Errorf("invalid UTC time %q", raw)
}

func managerDefaultPane(manager string, cfg Config) string {
	if tg, ok := FindTarget(cfg.Targets, manager); ok {
		return tg.TargetPane()
	}
	if strings.TrimSpace(manager) != "" {
		return BusPanePrefix + strings.TrimSpace(manager)
	}
	return ""
}

// EnsureDailyDigest checks whether yesterday's decision-record digest note is
// due at now (in now's location, using config digest.time, default 09:00) and
// creates one inbox note if yesterday had at least one record and no digest for
// that date exists yet.
func (l *Ledger) EnsureDailyDigest(now time.Time) (Item, bool, error) {
	cfg, err := LoadConfig()
	if err != nil {
		return Item{}, false, err
	}
	loc := now.Location()
	hour, minute := cfg.DigestTime()
	dueAt := time.Date(now.Year(), now.Month(), now.Day(), hour, minute, 0, 0, loc)
	if now.Before(dueAt) {
		return Item{}, false, nil
	}
	yesterday := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc).AddDate(0, 0, -1)
	return l.CreateDailyDigestForDate(yesterday, now)
}

// CreateDailyDigestForDate creates one inbox note summarizing all decision
// records recorded on targetDate's calendar day (in targetDate's location).
// It returns created=false without writing when no records exist for that day
// or when a digest note for that date already exists.
func (l *Ledger) CreateDailyDigestForDate(targetDate, now time.Time) (Item, bool, error) {
	loc := targetDate.Location()
	dayStart := time.Date(targetDate.Year(), targetDate.Month(), targetDate.Day(), 0, 0, 0, 0, loc)
	dayEnd := dayStart.AddDate(0, 0, 1)
	digestDate := dayStart.Format(time.DateOnly)
	if now.IsZero() {
		now = l.clock()
	}
	createdAt := now.UTC()

	var note Item
	created := false
	err := l.locked(true, func(st *store) error {
		for i := range st.Items {
			if st.Items[i].DigestDate == digestDate {
				return nil
			}
		}
		var recs []Item
		for i := range st.Items {
			it := &st.Items[i]
			if it.EffectiveClass() != ClassRecord || it.State == StateWithdrawn || it.SupersededBy != "" {
				continue
			}
			t := it.CreatedAt.In(loc)
			if !t.Before(dayStart) && t.Before(dayEnd) {
				recs = append(recs, *it)
			}
		}
		if len(recs) == 0 {
			return nil
		}
		sort.SliceStable(recs, func(i, j int) bool {
			if !recs[i].CreatedAt.Equal(recs[j].CreatedAt) {
				return recs[i].CreatedAt.Before(recs[j].CreatedAt)
			}
			ni, _ := parseID(recs[i].ID)
			nj, _ := parseID(recs[j].ID)
			return ni < nj
		})

		managers, managerNames := collectDigestManagers(recs)
		msgs := make([]Message, len(recs))
		for i, r := range recs {
			author := r.Manager
			if author == "" {
				author = r.Owner
			}
			msgs[i] = Message{
				Author:   author,
				By:       author,
				Time:     createdAt.Add(time.Duration(i) * time.Nanosecond),
				Text:     formatDigestLine(&r),
				RecordID: r.ID,
			}
		}
		note = Item{
			ID:             st.allocID(ClassNote),
			Class:          ClassNote,
			Kind:           KindRelay,
			State:          StateOpen,
			Unread:         true,
			Owner:          strings.Join(managerNames, ", "),
			Question:       fmt.Sprintf("Decided for you yesterday: %d", len(recs)),
			CreatedAt:      createdAt,
			DigestDate:     digestDate,
			DigestManagers: managers,
			Messages:       msgs,
		}
		ensureAskingAgent(&note)
		st.Items = append(st.Items, note)
		created = true
		return nil
	})
	if err != nil {
		return Item{}, false, err
	}
	if !created {
		return Item{}, false, nil
	}
	return cloneItem(&note), true, nil
}

func collectDigestManagers(recs []Item) ([]DigestManager, []string) {
	var managers []DigestManager
	var names []string
	index := make(map[string]int, len(recs))
	for _, r := range recs {
		name := strings.TrimSpace(r.Manager)
		if name == "" {
			name = strings.TrimSpace(r.Owner)
		}
		if name == "" {
			continue
		}
		if idx, exists := index[name]; exists {
			if managers[idx].NotifyPane == "" && strings.TrimSpace(r.NotifyPane) != "" {
				managers[idx].NotifyPane = strings.TrimSpace(r.NotifyPane)
				managers[idx].NotifyMachine = strings.TrimSpace(r.NotifyMachine)
			}
			continue
		}
		index[name] = len(managers)
		managers = append(managers, DigestManager{
			Name:          name,
			NotifyPane:    strings.TrimSpace(r.NotifyPane),
			NotifyMachine: strings.TrimSpace(r.NotifyMachine),
		})
		names = append(names, name)
	}
	return managers, names
}

func formatDigestLine(r *Item) string {
	decision, cites := recordDecisionAndCites(r)
	citeText := strings.Join(cites, ", ")
	if r.Asker != "" {
		return fmt.Sprintf("%s (for %s): %s → %s [cite: %s]", r.ID, r.Asker, r.Question, decision, citeText)
	}
	return fmt.Sprintf("%s: %s → %s [cite: %s]", r.ID, r.Question, decision, citeText)
}

func targetRecordID(it *Item, msgIdx *int) string {
	if it == nil {
		return ""
	}
	if msgIdx != nil && *msgIdx >= 0 && *msgIdx < len(it.Messages) {
		if id := strings.TrimSpace(it.Messages[*msgIdx].RecordID); id != "" {
			return id
		}
	}
	if it.EffectiveClass() == ClassRecord {
		return it.ID
	}
	return ""
}

func reopenRecordItem(rec *Item, now time.Time, note, via string) {
	if rec == nil {
		return
	}
	decision := RecordDecision(rec)
	if decision == "" {
		decision = strings.TrimSpace(rec.Outcome)
	}
	if decision == "" {
		decision = "Keep manager decision"
	}
	manager := strings.TrimSpace(rec.Manager)
	if manager == "" {
		manager = rec.Owner
	}
	rec.State = StateOpen
	rec.Unread = true
	rec.DoneAt = time.Time{}
	rec.Kind = KindRelay
	rec.FreeText = true
	rec.Options = []Option{{Key: "keep", Label: decision, Recommended: true}}
	rec.Owner = manager
	rec.RawOwner = manager
	rec.AskingAgent = resolveAgentWithConfig(manager, rec)
	rec.NotifyClosed = false
	clearSnooze(rec)
	ensureMessages(rec)
	msgText := "reopened: flagged wrong call"
	if strings.TrimSpace(note) != "" {
		msgText += " — " + strings.TrimSpace(note)
	}
	rec.Messages = append(rec.Messages, Message{
		Author: "system",
		Time:   now.UTC(),
		Text:   msgText,
		Via:    via,
	})
}

// ManagerReplyTarget returns the notify pane and machine for a decision
// record's manager, preferring a stored non-pull pane, then a matching
// configured target, and finally agentbus:<manager>.
func ManagerReplyTarget(rec *Item, cfg Config) (pane, machine string) {
	if rec == nil {
		return "", ""
	}
	if p := strings.TrimSpace(rec.NotifyPane); p != "" && ParseTarget(p, rec.NotifyMachine).Scheme != SchemePull {
		return p, strings.TrimSpace(rec.NotifyMachine)
	}
	manager := strings.TrimSpace(rec.Manager)
	if manager == "" {
		manager = strings.TrimSpace(rec.Owner)
	}
	return managerDefaultPane(manager, cfg), ""
}

func digestReplyTargets(managers []DigestManager, cfg Config) []ReplyTarget {
	out := make([]ReplyTarget, 0, len(managers))
	for _, m := range managers {
		pane := strings.TrimSpace(m.NotifyPane)
		machine := strings.TrimSpace(m.NotifyMachine)
		if pane == "" || ParseTarget(pane, machine).Scheme == SchemePull {
			pane = managerDefaultPane(m.Name, cfg)
			machine = ""
		}
		if pane == "" {
			continue
		}
		dup := slices.ContainsFunc(out, func(existing ReplyTarget) bool {
			return existing.Pane == pane && existing.Machine == machine
		})
		if dup {
			continue
		}
		out = append(out, ReplyTarget{Name: m.Name, Pane: pane, Machine: machine})
	}
	return out
}

// RecordReopenNote formats the notification sent to the manager when a human
// flags their decision record as "wrong call".
func RecordReopenNote(rec *Item, note string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "[decide %s flagged wrong call by human]\n", rec.ID)
	if q := strings.TrimSpace(rec.Question); q != "" {
		fmt.Fprintf(&b, "Question: %s\n", q)
	}
	if d := RecordDecision(rec); d != "" {
		fmt.Fprintf(&b, "Your decision: %s\n", d)
	}
	if n := strings.TrimSpace(note); n != "" {
		fmt.Fprintf(&b, "Note: %s\n", n)
	}
	fmt.Fprintf(&b, "Reopened for human decision.\n%s", replyHint(rec.ID))
	return b.String()
}

// DeliverRecordReopen notifies the record's manager that their decision record
// was flagged "wrong call" and reopened for the human.
func DeliverRecordReopen(led *Ledger, cfg Config, rec *Item, note string, busRun AgentbusRunner, runSend func([]string) error) (Item, error) {
	if rec == nil {
		return Item{}, fmt.Errorf("decide record is nil")
	}
	item := cloneItem(rec)
	pane, machine := ManagerReplyTarget(&item, cfg)
	if strings.TrimSpace(pane) == "" {
		return item, nil
	}
	d, err := deliverNoteWith(&item, pane, machine, RecordReopenNote(&item, note), cfg, busRun, runSend)
	if led != nil {
		if d.Outcome != "" && len(item.Messages) > 0 {
			if updated, rerr := led.RecordCompose(item.ID, item.Messages[len(item.Messages)-1].Time, d); rerr == nil {
				item = updated
			}
		} else if err != nil {
			if updated, rerr := led.SetNotifyError(item.ID, err.Error()); rerr == nil {
				item = updated
			}
		}
	}
	return item, err
}
