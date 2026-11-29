package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/chorong-sh/chorong/decide"
)

func TestLogSearchAndSupersedeCLI(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("HERDR_PANE_ID", "")
	for _, q := range []string{"Use postgres for billing?", "Use redis for cache?"} {
		_, stderr, code := runCLI("ask", "--class", "decision", "--owner", "ada", "--kind", "relay",
			"--option", "yes:Yes", "--option", "no:No", "--rec", "yes", q)
		if code != 0 {
			t.Fatalf("ask = %d\n%s", code, stderr)
		}
	}
	for _, id := range []string{"1", "2"} {
		if _, stderr, code := runCLI("answer", id, "yes"); code != 0 {
			t.Fatalf("answer = %d\n%s", code, stderr)
		}
	}
	out, stderr, code := runCLI("log", "search", "postgres")
	if code != 0 || !strings.Contains(out, "D-001") || strings.Contains(out, "D-002") || !strings.Contains(out, "yes") {
		t.Fatalf("search = %d\n%s\n%s", code, out, stderr)
	}
	if _, stderr, code := runCLI("supersede", "1", "--by", "2"); code != 0 {
		t.Fatalf("supersede = %d\n%s", code, stderr)
	}
	out, _, _ = runCLI("log", "search", "use")
	if strings.Contains(out, "D-001\t") || !strings.Contains(out, "D-002") || !strings.Contains(out, "supersedes D-001") {
		t.Fatalf("default search:\n%s", out)
	}
	out, _, _ = runCLI("log", "search", "--all", "--json", "use")
	var items []struct {
		ID           string `json:"id"`
		Supersedes   string `json:"supersedes"`
		SupersededBy string `json:"supersededBy"`
	}
	if err := json.Unmarshal([]byte(out), &items); err != nil {
		t.Fatalf("json: %v\n%s", err, out)
	}
	if len(items) != 2 || items[0].ID != "D-002" || items[0].Supersedes != "D-001" || items[1].SupersededBy != "D-002" {
		t.Fatalf("items = %+v", items)
	}
	if _, _, code := runCLI("log", "search", "--class", "bogus"); code != 2 {
		t.Fatalf("bogus class code = %d", code)
	}
	if _, _, code := runCLI("supersede", "1"); code != 2 {
		t.Fatalf("supersede without --by code = %d", code)
	}
}

func TestLogEventsMisfitCauseAndFlagsCLI(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("HERDR_PANE_ID", "")

	// Choice answer -> recorded as non-misfit choice event.
	out, stderr, code := runCLI("ask", "--class", "decision", "--owner", "ada", "--kind", "relay",
		"--option", "a:Postgres", "--option", "b:SQLite", "--rec", "a", "Which DB?")
	if code != 0 {
		t.Fatalf("ask 1 = %d %s", code, stderr)
	}
	id1 := strings.TrimSpace(out)
	if _, stderr, code := runCLI("answer", id1, "a"); code != 0 {
		t.Fatalf("answer 1 = %d %s", code, stderr)
	}

	// Free-text Reply (0) via send --id on open choice item -> recorded as misfit.
	out, stderr, code = runCLI("ask", "--class", "decision", "--owner", "bea", "--kind", "relay",
		"--option", "a:I push it", "--option", "b:You push it", "--rec", "a", "Who pushes?")
	if code != 0 {
		t.Fatalf("ask 2 = %d %s", code, stderr)
	}
	id2 := strings.TrimSpace(out)
	if _, stderr, code := runCLI("send", "--id", id2, "--via", "ui", "Hold off until review"); code != 0 {
		t.Fatalf("send --id = %d %s", code, stderr)
	}

	// List misfits.
	out, stderr, code = runCLI("log", "--misfit")
	if code != 0 || !strings.Contains(out, id2) || !strings.Contains(out, "options did not fit") || strings.Contains(out, id1) {
		t.Fatalf("log --misfit = %d\nout=%s\nerr=%s", code, out, stderr)
	}
	out, stderr, code = runCLI("log", "--misfit", "--group-by-agent")
	if code != 0 || !strings.Contains(out, "agent: bea (1)") || !strings.Contains(out, "I push it") {
		t.Fatalf("log --misfit --group-by-agent = %d\nout=%s\nerr=%s", code, out, stderr)
	}

	// Annotate cause onto EV-002.
	out, stderr, code = runCLI("log", "--misfit", "--json")
	if code != 0 {
		t.Fatalf("log --misfit --json = %d %s", code, stderr)
	}
	var misfits []struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(out), &misfits); err != nil || len(misfits) != 1 {
		t.Fatalf("misfits json = %v %s", err, out)
	}
	if _, stderr, code := runCLI("log", "cause", misfits[0].ID, "actor-unclear", "--note", "Pronoun I/you ambiguous"); code != 0 {
		t.Fatalf("log cause = %d %s", code, stderr)
	}
	out, stderr, code = runCLI("log", "--misfit", "--cause", "actor-unclear")
	if code != 0 || !strings.Contains(out, "actor-unclear") || !strings.Contains(out, "Pronoun I/you ambiguous") {
		t.Fatalf("log --misfit --cause = %d\nout=%s\nerr=%s", code, out, stderr)
	}

	// Reject other without --note.
	if _, _, code := runCLI("log", "cause", misfits[0].ID, "other"); code != 2 {
		t.Fatalf("log cause other without note code = %d, want 2", code)
	}

	// Flag from ledger then list via decide log --flags.
	led, err := openLedger()
	if err != nil {
		t.Fatal(err)
	}
	msgIdx := 0
	if _, err := led.FlagItem(id1, &msgIdx, []string{"vague-pronoun"}, "Uses unclear it", "ui"); err != nil {
		t.Fatalf("FlagItem: %v", err)
	}
	out, stderr, code = runCLI("log", "--flags")
	if code != 0 || !strings.Contains(out, "agent: ada (1)") || !strings.Contains(out, "vague-pronoun") {
		t.Fatalf("log --flags = %d\nout=%s\nerr=%s", code, out, stderr)
	}

	// Escalation reason appears in decide log --reasons and works in decide log cause --earlier-item.
	out, stderr, code = runCLI("log", "--reasons")
	if code != 0 || !strings.Contains(out, "already-decided") || !strings.Contains(out, "escalation") || !strings.Contains(out, "should not have been asked: an earlier human decision covers it") {
		t.Fatalf("log --reasons = %d\nout=%s\nerr=%s", code, out, stderr)
	}
	if _, stderr, code := runCLI("log", "cause", misfits[0].ID, "already-decided", "--earlier-item", id1); code != 0 {
		t.Fatalf("log cause escalation = %d %s", code, stderr)
	}
	out, stderr, code = runCLI("log", "--misfit", "--cause", "already-decided")
	if code != 0 || !strings.Contains(out, "already-decided") || !strings.Contains(out, id1) {
		t.Fatalf("log --misfit --cause already-decided = %d\nout=%s\nerr=%s", code, out, stderr)
	}

	// GoodItem events listed by decide log --good and grouped by --group-by-agent.
	if _, err := led.GoodItem(id1, &msgIdx, "crisp question", "ui"); err != nil {
		t.Fatalf("GoodItem: %v", err)
	}
	if _, err := led.GoodItem(id2, nil, "", "ui"); err != nil {
		t.Fatalf("GoodItem 2: %v", err)
	}
	out, stderr, code = runCLI("log", "--good")
	if code != 0 || !strings.Contains(out, id1) || !strings.Contains(out, "crisp question") || !strings.Contains(out, id2) {
		t.Fatalf("log --good = %d\nout=%s\nerr=%s", code, out, stderr)
	}
	out, stderr, code = runCLI("log", "--good", "--group-by-agent")
	if code != 0 || !strings.Contains(out, "agent: ada (1)") || !strings.Contains(out, "agent: bea (1)") {
		t.Fatalf("log --good --group-by-agent = %d\nout=%s\nerr=%s", code, out, stderr)
	}
}

func TestSearchHumanTopicsAndCiteCLI(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("HERDR_PANE_ID", "")

	// File items across classes with --topic at filing.
	out, stderr, code := runCLI("ask", "--class", "decision", "--owner", "ada", "--kind", "relay",
		"--option", "pg:Postgres", "--option", "sq:SQLite", "--rec", "pg",
		"--topic", "database", "--topic", "billing",
		"Which database for billing?\n\nDetails agentonly.")
	if code != 0 {
		t.Fatalf("ask 1 = %d\n%s", code, stderr)
	}
	id1 := strings.TrimSpace(out)

	out, stderr, code = runCLI("ask", "--class", "note", "--owner", "bea", "Deploy finished agentonly")
	if code != 0 {
		t.Fatalf("ask 2 = %d\n%s", code, stderr)
	}
	id2 := strings.TrimSpace(out)

	// Answer id1 via UI and id2 stays open with a human UI message.
	if _, stderr, code := runCLI("answer", "--via", "ui", id1, "pg"); code != 0 {
		t.Fatalf("answer 1 = %d\n%s", code, stderr)
	}
	if _, stderr, code := runCLI("send", "--id", id1, "--via", "ui", "  Use postgres\nwith WAL backups  "); code != 0 {
		t.Fatalf("send 1 = %d\n%s", code, stderr)
	}
	if _, stderr, code := runCLI("send", "--id", id2, "--via", "ui", "Postgres we should use for analytics"); code != 0 {
		t.Fatalf("send 2 = %d\n%s", code, stderr)
	}
	// Agent CLI answer on another item must not appear in --human search.
	out, stderr, code = runCLI("ask", "--class", "fact", "--owner", "ada", "Agent cli question")
	if code != 0 {
		t.Fatalf("ask 3 = %d\n%s", code, stderr)
	}
	id3 := strings.TrimSpace(out)
	if _, stderr, code := runCLI("answer", id3, "cli-only postgres answer"); code != 0 {
		t.Fatalf("answer 3 = %d\n%s", code, stderr)
	}

	// Add a topic later with `decide tag` (even on answered item).
	if _, stderr, code := runCLI("tag", id1, "infra"); code != 0 {
		t.Fatalf("tag id1 = %d\n%s", code, stderr)
	}
	if _, stderr, code := runCLI("tag", id2, "--json", "analytics"); code != 0 {
		t.Fatalf("tag id2 = %d\n%s", code, stderr)
	}

	// Verify topics show up in `decide show`.
	showOut, stderr, code := runCLI("show", id1)
	if code != 0 || !strings.Contains(showOut, "topic: database\n") || !strings.Contains(showOut, "topic: infra\n") {
		t.Fatalf("show id1 = %d\n%s\n%s", code, showOut, stderr)
	}

	// Agent-written text never matches --human.
	out, stderr, code = runCLI("log", "search", "--human", "agentonly")
	if code != 0 || strings.TrimSpace(out) != "" {
		t.Fatalf("search agentonly = %d\nout=%q\nerr=%s", code, out, stderr)
	}
	out, stderr, code = runCLI("log", "search", "--human", "cli-only")
	if code != 0 || strings.TrimSpace(out) != "" {
		t.Fatalf("search cli-only = %d\nout=%q\nerr=%s", code, out, stderr)
	}

	// Quoted phrase matches exact phrase (shell-split phrase and inline-quoted).
	out, stderr, code = runCLI("log", "search", "--human", "use postgres")
	if code != 0 {
		t.Fatalf("search phrase = %d\n%s", code, stderr)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 1 || !strings.HasPrefix(lines[0], id1+"@") || !strings.Contains(lines[0], "Use postgres with WAL backups") || !strings.Contains(lines[0], "Which database for billing?") {
		t.Fatalf("search phrase lines = %q", lines)
	}

	// JSON output + filters (--topic, --owner, --since).
	out, stderr, code = runCLI("log", "search", "--human", "--topic", "infra", "--owner", "ada", "--since", "1d", "--json", "postgres")
	if code != 0 {
		t.Fatalf("search json = %d\n%s", code, stderr)
	}
	var hits []decide.HumanSearchHit
	if err := json.Unmarshal([]byte(out), &hits); err != nil {
		t.Fatalf("json unmarshal: %v\n%s", err, out)
	}
	if len(hits) != 2 || hits[0].ID != id1 || hits[1].ID != id1 || !hits[0].Time.After(hits[1].Time) && !hits[0].Time.Equal(hits[1].Time) {
		t.Fatalf("hits = %+v, want 2 hits for %s newest first", hits, id1)
	}

	// Topic added later via `decide tag` makes id2 findable by topic.
	out, stderr, code = runCLI("log", "search", "--human", "--topic", "analytics")
	if code != 0 || !strings.Contains(out, id2+"@") {
		t.Fatalf("search topic analytics = %d\nout=%s\nerr=%s", code, out, stderr)
	}

	// Future --since filters out past hits.
	tomorrow := time.Now().UTC().Add(24 * time.Hour).Format(time.RFC3339)
	out, stderr, code = runCLI("log", "search", "--human", "--since", tomorrow, "--json")
	if code != 0 || strings.TrimSpace(out) != "[]" {
		t.Fatalf("search future since = %d\nout=%s\nerr=%s", code, out, stderr)
	}

	// Cite from search resolves in `decide show`.
	cite := strings.SplitN(lines[0], "\t", 2)[0]
	citeOut, stderr, code := runCLI("show", cite)
	if code != 0 || !strings.Contains(citeOut, "cite: "+cite) || !strings.Contains(citeOut, "Use postgres\nwith WAL backups") {
		t.Fatalf("show cite = %d\n%s\n%s", code, citeOut, stderr)
	}
	citeJSONOut, stderr, code := runCLI("show", "--json", cite)
	if code != 0 {
		t.Fatalf("show --json cite = %d\n%s", code, stderr)
	}
	var cited decide.CitedMessage
	if err := json.Unmarshal([]byte(citeJSONOut), &cited); err != nil || cited.Cite != cite {
		t.Fatalf("cited json = %+v, err=%v\n%s", cited, err, citeJSONOut)
	}

	// Cite to non-human (agent) message or non-existent message is an error.
	item1 := showJSON(t, id1)
	agentCite := decide.FormatCite(id1, item1.Messages[0].Time)
	if _, _, code := runCLI("show", agentCite); code == 0 {
		t.Fatalf("show agent cite %q succeeded, want error", agentCite)
	}
	missingCite := decide.FormatCite(id1, item1.Messages[0].Time.Add(48*time.Hour))
	if _, _, code := runCLI("show", missingCite); code == 0 {
		t.Fatalf("show missing cite %q succeeded, want error", missingCite)
	}
	if _, _, code := runCLI("show", id1+"@not-a-time"); code != 2 {
		t.Fatalf("show bad cite code = %d, want 2", code)
	}

	// Validation errors for --topic and `decide tag`.
	if _, _, code := runCLI("ask", "--class", "fact", "--owner", "ada", "--topic", " ", "Empty topic?"); code != 2 {
		t.Fatalf("ask empty topic code = %d, want 2", code)
	}
	if _, _, code := runCLI("tag", id1, " "); code != 2 {
		t.Fatalf("tag empty topic code = %d, want 2", code)
	}
	if _, _, code := runCLI("tag", "D-999", "auth"); code != 1 {
		t.Fatalf("tag missing id code = %d, want 1", code)
	}
}
