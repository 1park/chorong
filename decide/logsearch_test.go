package decide

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// logLedger files and answers items at increasing times and returns the ledger.
func logLedger(t *testing.T) *Ledger {
	t.Helper()
	led, err := Open(filepath.Join(t.TempDir(), "decide"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 1, 1, 9, 0, 0, 0, time.UTC)
	led.SetClock(func() time.Time { now = now.Add(time.Hour); return now })
	opts := []Option{{Key: "a", Label: "Alpha", Recommended: true}, {Key: "b", Label: "Beta"}}
	mk := func(class, q string, answer string) {
		t.Helper()
		it, err := led.Create(&Item{Question: q, Owner: "ada", Kind: KindRelay, Class: class, Options: opts, FreeText: true})
		if err != nil {
			t.Fatal(err)
		}
		if answer != "" {
			if _, err := led.Answer(it.ID, answer, ViaCLI); err != nil {
				t.Fatal(err)
			}
		}
	}
	mk(ClassDecision, "Which database for billing?", "a")           // D-001
	mk(ClassFact, "What is the staging hostname?", "stage.example") // Q-002
	mk(ClassDecision, "Pick a queue", "b")                          // D-003
	mk(ClassDecision, "Unanswered database question", "")           // D-004 open
	mk(ClassTask, "Rotate database password", "a")                  // T-005
	return led
}

func ids(items []Item) []string {
	var out []string
	for _, it := range items {
		out = append(out, it.ID)
	}
	return out
}

func equalIDs(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func search(t *testing.T, led *Ledger, opts SearchOptions) []string {
	t.Helper()
	items, err := led.List()
	if err != nil {
		t.Fatal(err)
	}
	got, err := SearchLog(items, opts)
	if err != nil {
		t.Fatal(err)
	}
	return ids(got)
}

func TestSearchLogMatchesQuestionAnswerOutcomeNewestFirst(t *testing.T) {
	led := logLedger(t)
	if _, err := led.Done("D-003", "queue is NATS, deployed"); err != nil {
		t.Fatal(err)
	}
	if got := search(t, led, SearchOptions{Words: []string{"database"}}); !equalIDs(got, []string{"D-001"}) {
		t.Fatalf("question match = %v, want only answered D-001 (open and task excluded)", got)
	}
	if got := search(t, led, SearchOptions{Words: []string{"STAGE.example"}}); !equalIDs(got, []string{"Q-002"}) {
		t.Fatalf("answer match = %v", got)
	}
	if got := search(t, led, SearchOptions{Words: []string{"nats"}}); !equalIDs(got, []string{"D-003"}) {
		t.Fatalf("outcome match = %v", got)
	}
	// Every word must match; newest first.
	if got := search(t, led, SearchOptions{}); !equalIDs(got, []string{"D-003", "Q-002", "D-001"}) {
		t.Fatalf("all = %v, want newest first", got)
	}
	if got := search(t, led, SearchOptions{Words: []string{"queue", "database"}}); len(got) != 0 {
		t.Fatalf("both words = %v, want none", got)
	}
}

func TestSearchLogClasses(t *testing.T) {
	led := logLedger(t)
	if got := search(t, led, SearchOptions{Classes: []string{ClassFact}}); !equalIDs(got, []string{"Q-002"}) {
		t.Fatalf("fact only = %v", got)
	}
	if got := search(t, led, SearchOptions{Classes: []string{ClassTask}, Words: []string{"password"}}); !equalIDs(got, []string{"T-005"}) {
		t.Fatalf("task = %v", got)
	}
	if _, err := SearchLog(nil, SearchOptions{Classes: []string{"bogus"}}); err == nil {
		t.Fatal("bogus class accepted")
	}
}

func TestSupersedeHidesOldUnlessAll(t *testing.T) {
	led := logLedger(t)
	old, newer, err := led.Supersede("D-001", "D-003", "ada")
	if err != nil {
		t.Fatal(err)
	}
	if old.SupersededBy != "D-003" || newer.Supersedes != "D-001" {
		t.Fatalf("links = %q, %q", old.SupersededBy, newer.Supersedes)
	}
	for _, id := range []string{"D-001", "D-003"} {
		got, err := led.Get(id)
		if err != nil {
			t.Fatal(err)
		}
		if last := got.Messages[len(got.Messages)-1]; last.Author != "system" {
			t.Fatalf("%s last message = %+v, want system note", id, last)
		}
	}
	if got := search(t, led, SearchOptions{}); !equalIDs(got, []string{"D-003", "Q-002"}) {
		t.Fatalf("default = %v", got)
	}
	if got := search(t, led, SearchOptions{All: true}); !equalIDs(got, []string{"D-003", "Q-002", "D-001"}) {
		t.Fatalf("all = %v", got)
	}
	// Refusals: self, missing, already superseded, cycle.
	for _, c := range [][2]string{{"D-003", "D-003"}, {"D-003", "D-999"}, {"D-001", "Q-002"}, {"D-003", "D-001"}} {
		if _, _, err := led.Supersede(c[0], c[1], ""); err == nil {
			t.Fatalf("Supersede(%v) succeeded, want error", c)
		}
	}
}

func TestSearchHumanExcludesAgentAndCoversAllClassesAndStates(t *testing.T) {
	led, err := Open(filepath.Join(t.TempDir(), "decide"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 2, 1, 10, 0, 0, 0, time.UTC)
	led.SetClock(func() time.Time { now = now.Add(time.Minute); return now })

	opts := []Option{{Key: "a", Label: "Postgres", Recommended: true}, {Key: "b", Label: "SQLite"}}

	// 1. Answered decision via UI.
	dec, err := led.Create(&Item{
		Question: "Agent asks sentinelagent about DB",
		Owner:    "ada",
		Kind:     KindRelay,
		Class:    ClassDecision,
		Options:  opts,
		FreeText: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := led.Answer(dec.ID, "a", ViaUI); err != nil {
		t.Fatal(err)
	}

	// 2. Open task with a human UI follow-up message (remains open).
	task, err := led.Create(&Item{
		Question: "Rotate key sentinelagent",
		Owner:    "bea",
		Kind:     KindRelay,
		Class:    ClassTask,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := led.Compose(task.ID, "Use vault for key rotation", ViaUI, ""); err != nil {
		t.Fatal(err)
	}

	// 3. Done fact answered via UI.
	fact, err := led.Create(&Item{
		Question: "What is staging URL? sentinelagent",
		Owner:    "ada",
		Kind:     KindRelay,
		Class:    ClassFact,
		FreeText: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := led.Answer(fact.ID, "staging.internal is ready", ViaUI); err != nil {
		t.Fatal(err)
	}
	if _, err := led.Done(fact.ID, "noted sentinelagent"); err != nil {
		t.Fatal(err)
	}

	// 4. Note with agent reply + human UI comment + agent CLI message (impersonated).
	note, err := led.Create(&Item{
		Question: "Deploy report sentinelagent",
		Owner:    "ada",
		Kind:     KindRelay,
		Class:    ClassNote,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := led.Reply(note.ID, "ada", "Agent follow-up sentinelagent", nil, false); err != nil {
		t.Fatal(err)
	}
	if _, err := led.Compose(note.ID, "Looks good, ship canary", ViaUI, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := led.Compose(note.ID, "clisentinel agent-sent note", ViaCLI, "ada"); err != nil {
		t.Fatal(err)
	}

	// 5. CLI answer (not ViaUI) must not match --human.
	cliDec, err := led.Create(&Item{
		Question: "CLI answered item",
		Owner:    "ada",
		Kind:     KindRelay,
		Class:    ClassDecision,
		Options:  opts,
		FreeText: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := led.Answer(cliDec.ID, "clisentinel", ViaCLI); err != nil {
		t.Fatal(err)
	}

	items, err := led.List()
	if err != nil {
		t.Fatal(err)
	}

	// Agent-written and CLI-written text must never match.
	for _, forbidden := range []string{"sentinelagent", "clisentinel"} {
		hits, err := SearchHuman(items, HumanSearchOptions{Words: []string{forbidden}})
		if err != nil {
			t.Fatal(err)
		}
		if len(hits) != 0 {
			t.Fatalf("SearchHuman(%q) = %+v, want 0 hits", forbidden, hits)
		}
	}

	// All UI-authored human answers and messages match across classes and states.
	hits, err := SearchHuman(items, HumanSearchOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var gotIDs []string
	for _, h := range hits {
		gotIDs = append(gotIDs, h.ID)
	}
	wantIDs := []string{note.ID, fact.ID, task.ID, dec.ID}
	if !equalIDs(gotIDs, wantIDs) {
		t.Fatalf("SearchHuman all = %v, want %v (newest first)", gotIDs, wantIDs)
	}
}

func TestSearchHumanMatchingOrderAndFilters(t *testing.T) {
	led, err := Open(filepath.Join(t.TempDir(), "decide"))
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)
	cur := t0
	led.SetClock(func() time.Time { cur = cur.Add(time.Hour); return cur })

	d1, err := led.Create(&Item{
		Question: "First question\n\nSecond detail line",
		Owner:    "ada",
		Kind:     KindRelay,
		Class:    ClassDecision,
		FreeText: true,
		Tags:     []string{TagOffLine},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := led.AddTopic(d1.ID, "billing"); err != nil {
		t.Fatal(err)
	}
	if _, err := led.Answer(d1.ID, "Use postgres for billing", ViaUI); err != nil {
		t.Fatal(err)
	}
	if _, err := led.Compose(d1.ID, "Also enable WAL backups", ViaUI, ""); err != nil {
		t.Fatal(err)
	}

	d2, err := led.Create(&Item{
		Question: "Second question",
		Owner:    "bea",
		Kind:     KindRelay,
		Class:    ClassFact,
		FreeText: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := led.AddTopic(d2.ID, "auth"); err != nil {
		t.Fatal(err)
	}
	d2Ans, err := led.Answer(d2.ID, "Postgres we should use for auth", ViaUI)
	if err != nil {
		t.Fatal(err)
	}

	items, err := led.List()
	if err != nil {
		t.Fatal(err)
	}

	// All-words: "postgres" and "wal" appear in different messages on d1, so 0 hits.
	if hits, err := SearchHuman(items, HumanSearchOptions{Words: []string{"postgres", "wal"}}); err != nil || len(hits) != 0 {
		t.Fatalf("cross-message all-words = %+v, err=%v, want 0", hits, err)
	}
	// All-words in same message.
	if hits, err := SearchHuman(items, HumanSearchOptions{Words: []string{"billing", "postgres"}}); err != nil || len(hits) != 1 || hits[0].ID != d1.ID {
		t.Fatalf("same-message all-words = %+v, err=%v", hits, err)
	}
	// Quoted phrase matches exact contiguous phrase, not reordered words.
	terms, err := ParseSearchTerms([]string{`"use postgres"`})
	if err != nil {
		t.Fatal(err)
	}
	hits, err := SearchHuman(items, HumanSearchOptions{Words: terms})
	if err != nil || len(hits) != 1 || hits[0].ID != d1.ID {
		t.Fatalf("phrase hits = %+v, err=%v", hits, err)
	}

	// Owner filter.
	hits, err = SearchHuman(items, HumanSearchOptions{Owner: "BEA"})
	if err != nil || len(hits) != 1 || hits[0].ID != d2.ID {
		t.Fatalf("owner filter = %+v, err=%v", hits, err)
	}

	// Topic filter: "billing" matches d1, internal tag "off-line" must not match --topic off-line.
	hits, err = SearchHuman(items, HumanSearchOptions{Topics: []string{"Billing"}})
	if err != nil || len(hits) != 2 || hits[0].ID != d1.ID {
		t.Fatalf("topic filter = %+v, err=%v", hits, err)
	}
	hits, err = SearchHuman(items, HumanSearchOptions{Topics: []string{TagOffLine}})
	if err != nil || len(hits) != 0 {
		t.Fatalf("internal tag matched topic filter: %+v, err=%v", hits, err)
	}

	// Since filter: only hits at or after the latest message on d2.
	since := d2Ans.AnsweredAt
	hits, err = SearchHuman(items, HumanSearchOptions{Since: &since})
	if err != nil || len(hits) != 1 || hits[0].ID != d2.ID {
		t.Fatalf("since filter = %+v, err=%v", hits, err)
	}

	// FirstLine uses only first line of Question.
	hits, err = SearchHuman(items, HumanSearchOptions{Topics: []string{"billing"}})
	if err != nil || hits[0].FirstLine != "First question" {
		t.Fatalf("FirstLine = %q, want %q", hits[0].FirstLine, "First question")
	}

	// Unclosed quote is an error.
	if _, err := ParseSearchTerms([]string{`"unclosed`}); err == nil {
		t.Fatal("expected error for unclosed quote")
	}
}

func TestTopicTagsAndInternalSeparation(t *testing.T) {
	led, err := Open(filepath.Join(t.TempDir(), "decide"))
	if err != nil {
		t.Fatal(err)
	}
	it, err := led.Create(&Item{
		Question: "Topic check",
		Owner:    "ada",
		Kind:     KindRelay,
		Class:    ClassFact,
		Tags:     []string{TagOffLine, TagUndelivered},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := led.AddTopic(it.ID, "off-line"); err != nil {
		t.Fatal(err)
	}
	got, err := led.AddTopic(it.ID, "OFF-LINE")
	if err != nil {
		t.Fatal(err)
	}
	if topics := ItemTopics(&got); !slices.Equal(topics, []string{"off-line"}) {
		t.Fatalf("ItemTopics = %v, want [off-line]", topics)
	}
	if !slices.Contains(got.Tags, TagOffLine) || !slices.Contains(got.Tags, TopicTagPrefix+"off-line") {
		t.Fatalf("Tags = %v, want both internal and prefixed topic tag", got.Tags)
	}
	if _, err := led.AddTopic(it.ID, "  "); err == nil {
		t.Fatal("expected error for empty topic")
	}
}

func TestCiteResolution(t *testing.T) {
	led, err := Open(filepath.Join(t.TempDir(), "decide"))
	if err != nil {
		t.Fatal(err)
	}
	cur := time.Date(2026, 4, 1, 12, 0, 0, 0, time.UTC)
	led.SetClock(func() time.Time { cur = cur.Add(time.Minute); return cur })

	it, err := led.Create(&Item{
		Question: "Which region?",
		Owner:    "ada",
		Kind:     KindRelay,
		Class:    ClassFact,
		FreeText: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	agentTime := it.Messages[0].Time

	ans, err := led.Answer(it.ID, "us-west-2", ViaUI)
	if err != nil {
		t.Fatal(err)
	}
	humanTime1 := ans.AnsweredAt

	comp, err := led.Compose(it.ID, "Also enable failover", ViaUI, "")
	if err != nil {
		t.Fatal(err)
	}
	humanTime2 := comp.Messages[len(comp.Messages)-1].Time

	cliComp, err := led.Compose(it.ID, "cli note", ViaCLI, "ada")
	if err != nil {
		t.Fatal(err)
	}
	cliTime := cliComp.Messages[len(cliComp.Messages)-1].Time

	items, err := led.List()
	if err != nil {
		t.Fatal(err)
	}
	hits, err := SearchHuman(items, HumanSearchOptions{})
	if err != nil || len(hits) != 2 {
		t.Fatalf("hits = %+v, err=%v", hits, err)
	}

	// Cite from search resolves in GetCite.
	cited1, err := led.GetCite(hits[1].Cite)
	if err != nil || cited1.Text != "us-west-2" || !cited1.Time.Equal(humanTime1) {
		t.Fatalf("cited1 = %+v, err=%v", cited1, err)
	}
	cited2, err := led.GetCite(hits[0].Cite)
	if err != nil || cited2.Text != "Also enable failover" || !cited2.Time.Equal(humanTime2) {
		t.Fatalf("cited2 = %+v, err=%v", cited2, err)
	}

	// Non-human, CLI, non-existent timestamp, non-existent item, and malformed cites fail.
	for _, bad := range []string{
		FormatCite(it.ID, agentTime),
		FormatCite(it.ID, cliTime),
		FormatCite(it.ID, agentTime.Add(99*time.Hour)),
		FormatCite("Q-999", humanTime1),
		it.ID + "@not-a-time",
		it.ID + "@",
		"@2026-04-01T12:00:00Z",
	} {
		if _, err := led.GetCite(bad); err == nil {
			t.Fatalf("GetCite(%q) succeeded, want error", bad)
		}
	}
	if !strings.Contains(hits[0].Cite, "@") {
		t.Fatalf("cite %q missing @", hits[0].Cite)
	}
}
