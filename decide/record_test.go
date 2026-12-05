package decide

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func seedHumanUIItem(t *testing.T, led *Ledger, question, optKey, optLabel, answerVal string) (Item, string) {
	t.Helper()
	it, err := led.Create(&Item{
		Class:    ClassDecision,
		Kind:     KindRelay,
		Owner:    "worker-a",
		Question: question,
		Options: []Option{
			{Key: optKey, Label: optLabel, Recommended: true},
			{Key: "other", Label: "Other"},
		},
		FreeText: true,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	answered, err := led.Answer(it.ID, answerVal, ViaUI)
	if err != nil {
		t.Fatalf("Answer: %v", err)
	}
	cite := FormatCite(answered.ID, answered.AnsweredAt)
	return answered, cite
}

func TestRecordCreateValidAndRefusesInvalidCites(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	led, err := Open(filepath.Join(t.TempDir(), "decide"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)
	led.SetClock(func() time.Time { now = now.Add(time.Minute); return now })

	ans1, cite1 := seedHumanUIItem(t, led, "Use postgres or sqlite?", "pg", "Postgres", "pg")
	// Add a human UI follow-up message on ans1 too.
	composed, err := led.Compose(ans1.ID, "Postgres with WAL enabled", ViaUI, "")
	if err != nil {
		t.Fatal(err)
	}
	msgCite := FormatCite(composed.ID, composed.Messages[len(composed.Messages)-1].Time)

	// An item answered via CLI (not UI) must not be accepted as a cite.
	cliItem, err := led.Create(&Item{
		Class:    ClassDecision,
		Kind:     KindRelay,
		Owner:    "worker-b",
		Question: "CLI answered?",
		Options:  []Option{{Key: "y", Label: "Yes", Recommended: true}, {Key: "n", Label: "No"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	cliAns, err := led.Answer(cliItem.ID, "y", ViaCLI)
	if err != nil {
		t.Fatal(err)
	}
	cliCite := FormatCite(cliAns.ID, cliAns.AnsweredAt)

	// Valid record with two cites (UI answer + UI message).
	rec, err := led.CreateRecord(RecordInput{
		Asker:    "worker-1",
		Manager:  "mgr-a",
		Question: "Which DB for billing?",
		Decision: "Use Postgres with WAL",
		Cites:    []string{cite1, msgCite, cite1}, // duplicate deduplicated
	})
	if err != nil {
		t.Fatalf("CreateRecord valid: %v", err)
	}
	if !strings.HasPrefix(rec.ID, "M-") {
		t.Fatalf("record ID = %q, want M- prefix", rec.ID)
	}
	if rec.EffectiveClass() != ClassRecord {
		t.Fatalf("class = %q, want %q", rec.EffectiveClass(), ClassRecord)
	}
	if rec.State != StateDone || rec.Unread {
		t.Fatalf("state=%q unread=%v, want done/false", rec.State, rec.Unread)
	}
	if rec.Asker != "worker-1" || rec.Manager != "mgr-a" || rec.Owner != "mgr-a" {
		t.Fatalf("parties = asker:%q manager:%q owner:%q", rec.Asker, rec.Manager, rec.Owner)
	}
	if rec.Question != "Which DB for billing?" || rec.Decision != "Use Postgres with WAL" {
		t.Fatalf("question=%q decision=%q", rec.Question, rec.Decision)
	}
	if !slices.Equal(rec.Cites, []string{cite1, msgCite}) {
		t.Fatalf("cites = %v, want [%s %s]", rec.Cites, cite1, msgCite)
	}
	if rec.HandedOff() {
		t.Fatal("record should not be treated as handed off")
	}

	// Refusal cases: missing cite, bad cite, bare ID, CLI cite, agent message cite, cite to another record.
	agentMsgCite := FormatCite(ans1.ID, ans1.Messages[0].Time)
	recordCite := FormatCite(rec.ID, rec.Messages[0].Time)
	cases := []struct {
		name  string
		cites []string
	}{
		{"missing cite", nil},
		{"empty cite", []string{""}},
		{"bare id", []string{ans1.ID}},
		{"malformed time", []string{ans1.ID + "@not-a-time"}},
		{"unknown item", []string{"D-999@2026-11-28T10:00:00Z"}},
		{"missing timestamp", []string{ans1.ID + "@2026-01-01T00:00:00Z"}},
		{"cli answer", []string{cliCite}},
		{"agent message", []string{agentMsgCite}},
		{"another record", []string{recordCite}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := led.CreateRecord(RecordInput{
				Asker:    "worker-2",
				Manager:  "mgr-a",
				Question: "Q",
				Decision: "D",
				Cites:    tc.cites,
			}); err == nil {
				t.Fatalf("CreateRecord(%s) succeeded, want error", tc.name)
			}
		})
	}
}

func TestRecordExcludedFromInboxButSearchable(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	led, err := Open(filepath.Join(t.TempDir(), "decide"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	led.SetClock(func() time.Time { now = now.Add(time.Minute); return now })

	_, cite := seedHumanUIItem(t, led, "Use tabs or spaces?", "tabs", "Tabs", "tabs")
	rec, err := led.CreateRecord(RecordInput{
		Asker:    "worker-fmt",
		Manager:  "mgr-style",
		Question: "Formatting for Go templates?",
		Decision: "Use tabs everywhere",
		Cites:    []string{cite},
	})
	if err != nil {
		t.Fatalf("CreateRecord: %v", err)
	}

	items, err := led.List()
	if err != nil {
		t.Fatal(err)
	}
	open, err := Select(items, StateOpen)
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range open {
		if it.ID == rec.ID {
			t.Fatalf("record %s appeared in Select(StateOpen)", rec.ID)
		}
	}
	if entries := InboxEntries(open, nil); len(entries) != 0 {
		t.Fatalf("InboxEntries = %+v, want empty", entries)
	}
	if n := UnreadCount(open); n != 0 {
		t.Fatalf("UnreadCount = %d, want 0", n)
	}

	// Default decision log search finds the record.
	found, err := SearchLog(items, SearchOptions{Words: []string{"templates", "tabs"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(found) != 1 || found[0].ID != rec.ID {
		t.Fatalf("SearchLog default = %+v, want [%s]", found, rec.ID)
	}
	// Class filter for record finds it too.
	byClass, err := SearchLog(items, SearchOptions{Classes: []string{ClassRecord}})
	if err != nil {
		t.Fatal(err)
	}
	if len(byClass) != 1 || byClass[0].ID != rec.ID {
		t.Fatalf("SearchLog class=record = %+v, want [%s]", byClass, rec.ID)
	}
	// Human search must NOT return records (they are manager decisions, not human messages).
	hits, err := SearchHuman(items, HumanSearchOptions{Words: []string{"everywhere"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range hits {
		if h.ID == rec.ID {
			t.Fatalf("SearchHuman returned record %s", rec.ID)
		}
	}
}

func TestDailyDigestOncePerDayAndSkippedWhenEmpty(t *testing.T) {
	xdg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", xdg)
	led, err := Open(filepath.Join(t.TempDir(), "decide"))
	if err != nil {
		t.Fatal(err)
	}
	loc := time.FixedZone("PST", -8*3600)

	// Day 0: seed human decision.
	day0 := time.Date(2026, 11, 26, 10, 0, 0, 0, loc)
	led.SetClock(func() time.Time { day0 = day0.Add(time.Minute); return day0 })
	_, cite := seedHumanUIItem(t, led, "Release window?", "tue", "Tuesday mornings", "tue")

	// Day 1 morning (2026-11-27 09:30): yesterday (Nov 26) had 0 records -> no digest note.
	if note, created, err := led.EnsureDailyDigest(time.Date(2026, 11, 27, 9, 30, 0, 0, loc)); err != nil || created {
		t.Fatalf("EnsureDailyDigest empty = (%+v, %v, %v), want created=false", note, created, err)
	}

	// Day 1 (2026-11-27): two manager records.
	day1 := time.Date(2026, 11, 27, 14, 0, 0, 0, loc)
	led.SetClock(func() time.Time { day1 = day1.Add(time.Hour); return day1 })
	rec1, err := led.CreateRecord(RecordInput{
		Asker:    "w1",
		Manager:  "mgr-a",
		Question: "Ship service A?",
		Decision: "Wait for Tuesday",
		Cites:    []string{cite},
	})
	if err != nil {
		t.Fatal(err)
	}
	rec2, err := led.CreateRecord(RecordInput{
		Asker:    "w2",
		Manager:  "mgr-b",
		Question: "Ship service B?",
		Decision: "Wait for Tuesday too",
		Cites:    []string{cite},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Day 2 (2026-11-28) at 08:30 (before default 09:00): not due yet.
	if _, created, err := led.EnsureDailyDigest(time.Date(2026, 11, 28, 8, 30, 0, 0, loc)); err != nil || created {
		t.Fatalf("before 09:00: created=%v err=%v, want false/nil", created, err)
	}

	// Configure custom digest time 10:15 -> 09:30 is before 10:15, 10:15 creates it.
	cfgPath := filepath.Join(xdg, "decide", "config.json")
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfgPath, []byte(`{"digest":{"time":"10:15"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, created, err := led.EnsureDailyDigest(time.Date(2026, 11, 28, 9, 30, 0, 0, loc)); err != nil || created {
		t.Fatalf("before custom 10:15: created=%v err=%v, want false/nil", created, err)
	}

	// Also add a record on Day 2 (today) to confirm today's records are not in yesterday's digest.
	led.SetClock(func() time.Time { return time.Date(2026, 11, 28, 10, 0, 0, 0, loc) })
	if _, err := led.CreateRecord(RecordInput{
		Asker:    "w3",
		Manager:  "mgr-c",
		Question: "Today's question",
		Decision: "Today's decision",
		Cites:    []string{cite},
	}); err != nil {
		t.Fatal(err)
	}

	// At 10:15 on Day 2: digest is created once for yesterday (2026-11-27) with N=2.
	digestAt := time.Date(2026, 11, 28, 10, 15, 0, 0, loc)
	note, created, err := led.EnsureDailyDigest(digestAt)
	if err != nil || !created {
		t.Fatalf("EnsureDailyDigest at 10:15 = (%+v, %v, %v), want created=true", note, created, err)
	}
	if note.EffectiveClass() != ClassNote || note.State != StateOpen {
		t.Fatalf("digest class=%q state=%q, want note/open", note.EffectiveClass(), note.State)
	}
	if note.Question != "Decided for you yesterday: 2" {
		t.Fatalf("digest question = %q", note.Question)
	}
	if note.DigestDate != "2026-11-27" {
		t.Fatalf("digestDate = %q, want 2026-11-27", note.DigestDate)
	}
	if len(note.Messages) != 2 {
		t.Fatalf("digest messages = %d, want 2", len(note.Messages))
	}
	if note.Messages[0].RecordID != rec1.ID || !strings.Contains(note.Messages[0].Text, cite) || note.Messages[0].Author != "mgr-a" {
		t.Fatalf("digest msg[0] = %+v", note.Messages[0])
	}
	if note.Messages[1].RecordID != rec2.ID || !strings.Contains(note.Messages[1].Text, cite) || note.Messages[1].Author != "mgr-b" {
		t.Fatalf("digest msg[1] = %+v", note.Messages[1])
	}

	// Calling again later the same day creates no second digest, even after archiving.
	if _, err := led.Archive(note.ID, digestAt.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, created2, err := led.EnsureDailyDigest(digestAt.Add(2 * time.Hour)); err != nil || created2 {
		t.Fatalf("second EnsureDailyDigest = (%v, %v), want false/nil", created2, err)
	}
}

func TestWrongCallFlagReopensRecordNotifiesManagerAndLogsEvents(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	led, err := Open(filepath.Join(t.TempDir(), "decide"))
	if err != nil {
		t.Fatal(err)
	}
	loc := time.UTC
	now := time.Date(2026, 11, 27, 10, 0, 0, 0, loc)
	led.SetClock(func() time.Time { now = now.Add(time.Minute); return now })

	_, cite := seedHumanUIItem(t, led, "Allow Friday deploys?", "no", "No Friday deploys", "no")
	rec1, err := led.CreateRecord(RecordInput{
		Asker:    "w1",
		Manager:  "mgr-a",
		Question: "Deploy hotfix Friday?",
		Decision: "Block until Monday",
		Cites:    []string{cite},
	})
	if err != nil {
		t.Fatal(err)
	}
	rec2, err := led.CreateRecord(RecordInput{
		Asker:      "w2",
		Manager:    "mgr-b",
		Question:   "Deploy docs Friday?",
		Decision:   "Hold docs until Monday",
		Cites:      []string{cite},
		NotifyPane: "w1:p9",
	})
	if err != nil {
		t.Fatal(err)
	}

	digestAt := time.Date(2026, 11, 28, 9, 0, 0, 0, loc)
	led.SetClock(func() time.Time { return digestAt })
	digest, created, err := led.EnsureDailyDigest(digestAt)
	if err != nil || !created {
		t.Fatalf("EnsureDailyDigest: created=%v err=%v", created, err)
	}

	// Thumbs-up on line 0 (rec1).
	idx0 := 0
	goodEv, err := led.GoodItem(digest.ID, &idx0, "good call", ViaUI)
	if err != nil {
		t.Fatalf("GoodItem: %v", err)
	}
	if goodEv.Kind != EventGood || goodEv.RecordID != rec1.ID || goodEv.SendingAgent != "mgr-a" {
		t.Fatalf("goodEv = %+v", goodEv)
	}

	// Flag line 1 (rec2) with "wrong call".
	idx1 := 1
	flagEv, err := led.FlagItemWith(digest.ID, &idx1, []string{ReasonWrongCall}, "docs are fine on Friday", "", ViaUI)
	if err != nil {
		t.Fatalf("FlagItemWith: %v", err)
	}
	if flagEv.Kind != EventFlag || flagEv.RecordID != rec2.ID || flagEv.ReopenedItemID != rec2.ID || flagEv.SendingAgent != "mgr-b" {
		t.Fatalf("flagEv = %+v", flagEv)
	}

	// rec2 is now reopened as an open item in the inbox with manager's decision as default choice.
	reopened, err := led.Get(rec2.ID)
	if err != nil {
		t.Fatal(err)
	}
	if reopened.State != StateOpen || !reopened.Unread || !reopened.FreeText {
		t.Fatalf("reopened = state:%q unread:%v freeText:%v", reopened.State, reopened.Unread, reopened.FreeText)
	}
	if len(reopened.Options) == 0 || !reopened.Options[0].Recommended || reopened.Options[0].Label != "Hold docs until Monday" {
		t.Fatalf("reopened options = %+v", reopened.Options)
	}
	items, err := led.List()
	if err != nil {
		t.Fatal(err)
	}
	open, err := Select(items, StateOpen)
	if err != nil {
		t.Fatal(err)
	}
	foundOpen := false
	for _, it := range open {
		if it.ID == rec2.ID {
			foundOpen = true
		}
	}
	if !foundOpen {
		t.Fatalf("reopened record %s not found in open inbox", rec2.ID)
	}

	// DeliverRecordReopen notifies the manager (rec2 had herdr pane w1:p9).
	var sentArgv []string
	if _, err := DeliverRecordReopen(led, Config{}, &reopened, "docs are fine on Friday", nil, func(argv []string) error {
		sentArgv = append([]string(nil), argv...)
		return nil
	}); err != nil {
		t.Fatalf("DeliverRecordReopen: %v", err)
	}
	if len(sentArgv) == 0 || !strings.Contains(strings.Join(sentArgv, " "), "w1:p9") || !strings.Contains(sentArgv[len(sentArgv)-1], rec2.ID) {
		t.Fatalf("sentArgv = %q", sentArgv)
	}

	// DeliverRecordReopen falls back to agentbus:<manager> when no pane is set (rec1).
	var busArgs []string
	busRun := func(_ context.Context, args []string) ([]byte, error) {
		busArgs = append([]string(nil), args...)
		return []byte("msg-1 delivered\n"), nil
	}
	if _, err := DeliverRecordReopen(led, Config{}, &rec1, "", busRun, nil); err != nil {
		t.Fatalf("DeliverRecordReopen bus: %v", err)
	}
	if len(busArgs) < 3 || busArgs[0] != "send" || busArgs[1] != "mgr-a" {
		t.Fatalf("busArgs = %v, want send mgr-a ...", busArgs)
	}

	// Answering the reopened record logs a choice event in events.jsonl.
	if _, err := led.Compose(rec2.ID, "Go ahead and deploy docs today", ViaUI, ""); err != nil {
		t.Fatalf("Compose on reopened record: %v", err)
	}

	events, err := led.ListRawEvents()
	if err != nil {
		t.Fatal(err)
	}
	var hasGood, hasFlag, hasChoice bool
	for _, ev := range events {
		switch {
		case ev.Kind == EventGood && ev.RecordID == rec1.ID:
			hasGood = true
		case ev.Kind == EventFlag && ev.RecordID == rec2.ID && slices.Contains(ev.Reasons, ReasonWrongCall):
			hasFlag = true
		case ev.Kind == EventChoice && ev.ItemID == rec2.ID && ev.Misfit:
			hasChoice = true
		}
	}
	if !hasGood || !hasFlag || !hasChoice {
		t.Fatalf("events missing expected entries: good=%v flag=%v choice=%v events=%+v", hasGood, hasFlag, hasChoice, events)
	}
}

func TestDigestReplyTargetsNamedManagers(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	led, err := Open(filepath.Join(t.TempDir(), "decide"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 27, 10, 0, 0, 0, time.UTC)
	led.SetClock(func() time.Time { now = now.Add(time.Minute); return now })

	_, cite := seedHumanUIItem(t, led, "Style?", "a", "A", "a")
	for _, in := range []RecordInput{
		{Asker: "w1", Manager: "mgr-a", Question: "Q1", Decision: "D1", Cites: []string{cite}},
		{Asker: "w2", Manager: "mgr-b", Question: "Q2", Decision: "D2", Cites: []string{cite}, NotifyPane: "w2:p3"},
		{Asker: "w3", Manager: "mgr-a", Question: "Q3", Decision: "D3", Cites: []string{cite}}, // duplicate manager
	} {
		if _, err := led.CreateRecord(in); err != nil {
			t.Fatal(err)
		}
	}
	digestAt := time.Date(2026, 11, 28, 9, 0, 0, 0, time.UTC)
	digest, created, err := led.EnsureDailyDigest(digestAt)
	if err != nil || !created {
		t.Fatalf("EnsureDailyDigest: created=%v err=%v", created, err)
	}

	targets := ReplyTargets(&digest, Config{}, "")
	if len(targets) != 2 {
		t.Fatalf("ReplyTargets = %+v, want 2 unique managers", targets)
	}
	if targets[0].Name != "mgr-a" || targets[0].Pane != "agentbus:mgr-a" {
		t.Fatalf("targets[0] = %+v", targets[0])
	}
	if targets[1].Name != "mgr-b" || targets[1].Pane != "w2:p3" {
		t.Fatalf("targets[1] = %+v", targets[1])
	}
}

func TestImportRecordsFromTabFile(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	led, err := Open(filepath.Join(t.TempDir(), "decide"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)
	led.SetClock(func() time.Time { now = now.Add(time.Minute); return now })

	ansUI, citeUI := seedHumanUIItem(t, led, "Default branch?", "main", "Use main", "main")
	// Unanswered item -> bare ID has no human answer.
	unanswered, err := led.Create(&Item{
		Class:    ClassDecision,
		Kind:     KindRelay,
		Owner:    "w1",
		Question: "Pending?",
		Options:  []Option{{Key: "a", Label: "A", Recommended: true}, {Key: "b", Label: "B"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	// CLI-answered item -> not a UI human answer.
	cliOnly, err := led.Create(&Item{
		Class:    ClassDecision,
		Kind:     KindRelay,
		Owner:    "w1",
		Question: "CLI only?",
		Options:  []Option{{Key: "a", Label: "A", Recommended: true}, {Key: "b", Label: "B"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := led.Answer(cliOnly.ID, "a", ViaCLI); err != nil {
		t.Fatal(err)
	}
	// Existing record -> citing another record must be rejected.
	existingRec, err := led.CreateRecord(RecordInput{
		Asker:    "w0",
		Manager:  "mgr-old",
		Question: "Earlier?",
		Decision: "Use main",
		Cites:    []string{citeUI},
	})
	if err != nil {
		t.Fatal(err)
	}

	input := strings.Join([]string{
		"2026-11-25T14:00:00Z\tw-alpha\tBranch name?\tUse main\t" + ansUI.ID,
		"2026-11-25T15:00:00Z\tw-beta\tBranch again?\tStill main\t" + citeUI,
		"2026-11-25T16:00:00Z\tw-gamma\tPending q?\tGuess A\t" + unanswered.ID,
		"2026-11-25T17:00:00Z\tw-delta\tCLI q?\tGuess A\t" + cliOnly.ID,
		"2026-11-25T18:00:00Z\tw-eps\tRec cite?\tCopy\t" + existingRec.ID,
		"bad-line-missing-tabs",
		"",
	}, "\n")

	res, err := led.ImportRecords(strings.NewReader(input), "mgr-import", Config{})
	if err != nil {
		t.Fatalf("ImportRecords: %v", err)
	}
	if len(res.Imported) != 2 {
		t.Fatalf("imported = %d (%+v), want 2", len(res.Imported), res.Imported)
	}
	if len(res.Skipped) != 4 {
		t.Fatalf("skipped = %d (%+v), want 4", len(res.Skipped), res.Skipped)
	}
	if res.Imported[0].Manager != "mgr-import" || res.Imported[0].Asker != "w-alpha" ||
		!slices.Equal(res.Imported[0].Cites, []string{citeUI}) ||
		!res.Imported[0].CreatedAt.Equal(time.Date(2026, 11, 25, 14, 0, 0, 0, time.UTC)) {
		t.Fatalf("imported[0] = %+v", res.Imported[0])
	}
	if res.Imported[1].Manager != "mgr-import" || res.Imported[1].Asker != "w-beta" {
		t.Fatalf("imported[1] = %+v", res.Imported[1])
	}
	if res.Skipped[0].Line != 3 || !strings.Contains(res.Skipped[0].Reason, "no human answer") {
		t.Fatalf("skipped[0] = %+v", res.Skipped[0])
	}
	if res.Skipped[1].Line != 4 || !strings.Contains(res.Skipped[1].Reason, "no human answer") {
		t.Fatalf("skipped[1] = %+v", res.Skipped[1])
	}
	if res.Skipped[2].Line != 5 || !strings.Contains(res.Skipped[2].Reason, "record") {
		t.Fatalf("skipped[2] = %+v", res.Skipped[2])
	}
}

func TestDigestConfigValidation(t *testing.T) {
	writeConfig(t, `{}`)
	cfg, err := LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig empty: %v", err)
	}
	if h, m := cfg.DigestTime(); h != 9 || m != 0 {
		t.Fatalf("default DigestTime = %02d:%02d, want 09:00", h, m)
	}

	writeConfig(t, `{"digest":{"time":"07:45"}}`)
	cfg, err = LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig valid digest: %v", err)
	}
	if h, m := cfg.DigestTime(); h != 7 || m != 45 {
		t.Fatalf("custom DigestTime = %02d:%02d, want 07:45", h, m)
	}

	for _, bad := range []string{`{"digest":{"time":"25:00"}}`, `{"digest":{"time":"morning"}}`} {
		writeConfig(t, bad)
		if _, err := LoadConfig(); err == nil {
			t.Fatalf("LoadConfig(%s) succeeded, want error", bad)
		}
	}
}

func TestRecordDigestAndSearchLegacyMessageFallback(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	led, err := Open(filepath.Join(t.TempDir(), "decide"))
	if err != nil {
		t.Fatal(err)
	}
	loc := time.UTC
	t0 := time.Date(2026, 11, 26, 10, 0, 0, 0, loc)
	led.SetClock(func() time.Time { t0 = t0.Add(time.Minute); return t0 })

	ans, cite1 := seedHumanUIItem(t, led, "Use postgres or sqlite?", "pg", "Postgres", "pg")
	composed, err := led.Compose(ans.ID, "Use WAL mode", ViaUI, "")
	if err != nil {
		t.Fatal(err)
	}
	cite2 := FormatCite(composed.ID, composed.Messages[len(composed.Messages)-1].Time)

	recTime := time.Date(2026, 11, 27, 14, 0, 0, 0, loc)
	// Seed legacy records directly in the ledger store with empty Decision/Cites,
	// mimicking records saved before those fields existed.
	var id1, id2, id3 string
	err = led.locked(true, func(st *store) error {
		id1 = st.allocID(ClassRecord)
		id2 = st.allocID(ClassRecord)
		id3 = st.allocID(ClassRecord)
		st.Items = append(st.Items,
			Item{
				ID:        id1,
				Class:     ClassRecord,
				Kind:      KindRelay,
				State:     StateDone,
				Owner:     "mgr-a",
				Manager:   "mgr-a",
				Asker:     "worker-1",
				Question:  "Which DB for billing?",
				CreatedAt: recTime,
				DoneAt:    recTime,
				Messages: []Message{{
					Author: "mgr-a",
					Time:   recTime,
					Text:   "decided for worker-1: Use Postgres: WAL enabled [cite: " + cite1 + ", " + cite2 + "]",
				}},
			},
			Item{
				ID:        id2,
				Class:     ClassRecord,
				Kind:      KindRelay,
				State:     StateDone,
				Owner:     "mgr-a",
				Manager:   "mgr-a",
				Asker:     "worker-2",
				Question:  "Partial decision only?",
				Decision:  "Explicit decision",
				CreatedAt: recTime.Add(time.Minute),
				DoneAt:    recTime.Add(time.Minute),
				Messages: []Message{{
					Author: "mgr-a",
					Time:   recTime.Add(time.Minute),
					Text:   "decided for worker-2: Ignored fallback decision [cite: " + cite1 + "]",
				}},
			},
			Item{
				ID:        id3,
				Class:     ClassRecord,
				Kind:      KindRelay,
				State:     StateDone,
				Owner:     "mgr-a",
				Manager:   "mgr-a",
				Asker:     "worker-3",
				Question:  "Unstructured legacy record?",
				CreatedAt: recTime.Add(2 * time.Minute),
				DoneAt:    recTime.Add(2 * time.Minute),
				Messages: []Message{{
					Author: "mgr-a",
					Time:   recTime.Add(2 * time.Minute),
					Text:   "freeform note without the old format",
				}},
			},
		)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// Digest renders decision and cites parsed from message text for legacy records,
	// preserves explicit fields, and leaves non-matching records as-is.
	targetDate := time.Date(2026, 11, 27, 0, 0, 0, 0, loc)
	digest, created, err := led.CreateDailyDigestForDate(targetDate, time.Date(2026, 11, 28, 9, 0, 0, 0, loc))
	if err != nil || !created {
		t.Fatalf("CreateDailyDigestForDate = (%+v, %v, %v), want created=true", digest, created, err)
	}
	if len(digest.Messages) != 3 {
		t.Fatalf("digest messages = %d, want 3", len(digest.Messages))
	}
	wantLine0 := id1 + " (for worker-1): Which DB for billing? → Use Postgres: WAL enabled [cite: " + cite1 + ", " + cite2 + "]"
	if digest.Messages[0].Text != wantLine0 {
		t.Errorf("digest msg[0] =\n  %q\nwant:\n  %q", digest.Messages[0].Text, wantLine0)
	}
	wantLine1 := id2 + " (for worker-2): Partial decision only? → Explicit decision [cite: " + cite1 + "]"
	if digest.Messages[1].Text != wantLine1 {
		t.Errorf("digest msg[1] =\n  %q\nwant:\n  %q", digest.Messages[1].Text, wantLine1)
	}
	wantLine2 := id3 + " (for worker-3): Unstructured legacy record? →  [cite: ]"
	if digest.Messages[2].Text != wantLine2 {
		t.Errorf("digest msg[2] =\n  %q\nwant:\n  %q", digest.Messages[2].Text, wantLine2)
	}

	// Search by cite and by decision text finds the legacy records, and does not
	// invent matches on the unstructured record.
	items, err := led.List()
	if err != nil {
		t.Fatal(err)
	}
	byCite2, err := SearchLog(items, SearchOptions{Classes: []string{ClassRecord}, Words: []string{cite2}})
	if err != nil {
		t.Fatal(err)
	}
	if len(byCite2) != 1 || byCite2[0].ID != id1 {
		t.Fatalf("SearchLog by cite2 = %+v, want [%s]", byCite2, id1)
	}
	byCite1, err := SearchLog(items, SearchOptions{Classes: []string{ClassRecord}, Words: []string{cite1}})
	if err != nil {
		t.Fatal(err)
	}
	if len(byCite1) != 2 {
		t.Fatalf("SearchLog by cite1 returned %d items (%+v), want 2 (%s and %s)", len(byCite1), byCite1, id1, id2)
	}
	byDecision, err := SearchLog(items, SearchOptions{Classes: []string{ClassRecord}, Words: []string{"WAL enabled"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(byDecision) != 1 || byDecision[0].ID != id1 {
		t.Fatalf("SearchLog by decision = %+v, want [%s]", byDecision, id1)
	}
	byUnstructured, err := SearchLog(items, SearchOptions{Classes: []string{ClassRecord}, Words: []string{"freeform"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(byUnstructured) != 0 {
		t.Fatalf("SearchLog matched unstructured message text as decision/cite: %+v", byUnstructured)
	}
}

func TestDailyDigestSkipsSupersededRecords(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	led, err := Open(filepath.Join(t.TempDir(), "decide"))
	if err != nil {
		t.Fatal(err)
	}
	loc := time.UTC
	now := time.Date(2026, 11, 27, 10, 0, 0, 0, loc)
	led.SetClock(func() time.Time { now = now.Add(time.Minute); return now })

	_, cite := seedHumanUIItem(t, led, "Allow Friday deploys?", "no", "No Friday deploys", "no")
	oldRec, err := led.CreateRecord(RecordInput{
		Asker:    "w1",
		Manager:  "mgr-a",
		Question: "Deploy service Friday?",
		Decision: "Allow Friday deploys",
		Cites:    []string{cite},
	})
	if err != nil {
		t.Fatal(err)
	}
	newRec, err := led.CreateRecord(RecordInput{
		Asker:    "w1",
		Manager:  "mgr-a",
		Question: "Deploy service Friday?",
		Decision: "Block until Monday",
		Cites:    []string{cite},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := led.Supersede(oldRec.ID, newRec.ID, "mgr-a"); err != nil {
		t.Fatalf("Supersede: %v", err)
	}

	digest, created, err := led.CreateDailyDigestForDate(
		time.Date(2026, 11, 27, 0, 0, 0, 0, loc),
		time.Date(2026, 11, 28, 9, 0, 0, 0, loc),
	)
	if err != nil || !created {
		t.Fatalf("CreateDailyDigestForDate = (%+v, %v, %v), want created=true", digest, created, err)
	}
	if digest.Question != "Decided for you yesterday: 1" {
		t.Errorf("digest question = %q, want %q", digest.Question, "Decided for you yesterday: 1")
	}
	if len(digest.Messages) != 1 || digest.Messages[0].RecordID != newRec.ID {
		t.Fatalf("digest messages = %+v, want only replacement record %s", digest.Messages, newRec.ID)
	}

	// A day whose only record was superseded creates no digest note.
	day2 := time.Date(2026, 11, 29, 10, 0, 0, 0, loc)
	led.SetClock(func() time.Time { day2 = day2.Add(time.Minute); return day2 })
	onlyOld, err := led.CreateRecord(RecordInput{
		Asker:    "w2",
		Manager:  "mgr-b",
		Question: "Old call on day 2?",
		Decision: "Initial call",
		Cites:    []string{cite},
	})
	if err != nil {
		t.Fatal(err)
	}
	day3 := time.Date(2026, 11, 30, 10, 0, 0, 0, loc)
	led.SetClock(func() time.Time { day3 = day3.Add(time.Minute); return day3 })
	day3New, err := led.CreateRecord(RecordInput{
		Asker:    "w2",
		Manager:  "mgr-b",
		Question: "New call on day 3?",
		Decision: "Updated call",
		Cites:    []string{cite},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := led.Supersede(onlyOld.ID, day3New.ID, "mgr-b"); err != nil {
		t.Fatalf("Supersede day2->day3: %v", err)
	}
	if note, created2, err := led.CreateDailyDigestForDate(
		time.Date(2026, 11, 29, 0, 0, 0, 0, loc),
		time.Date(2026, 11, 30, 9, 0, 0, 0, loc),
	); err != nil || created2 {
		t.Fatalf("all-superseded day digest = (%+v, %v, %v), want created=false", note, created2, err)
	}
}

func TestParseRecordMessage(t *testing.T) {
	tests := []struct {
		name         string
		text         string
		wantDecision string
		wantCites    []string
		wantOK       bool
	}{
		{
			name:         "single cite",
			text:         "decided for worker-1: Use Postgres [cite: D-001@2026-11-27T10:00:00Z]",
			wantDecision: "Use Postgres",
			wantCites:    []string{"D-001@2026-11-27T10:00:00Z"},
			wantOK:       true,
		},
		{
			name:         "multiple cites",
			text:         "decided for worker-1: Use Postgres [cite: D-001@2026-11-27T10:00:00Z, D-002@2026-11-27T11:00:00Z]",
			wantDecision: "Use Postgres",
			wantCites:    []string{"D-001@2026-11-27T10:00:00Z", "D-002@2026-11-27T11:00:00Z"},
			wantOK:       true,
		},
		{
			name:         "asker with colon and decision with colon and brackets",
			text:         "decided for w1:p5: Use foo: bar [baz] [cite: D-001@2026-11-27T10:00:00Z]",
			wantDecision: "Use foo: bar [baz]",
			wantCites:    []string{"D-001@2026-11-27T10:00:00Z"},
			wantOK:       true,
		},
		{
			name:         "multiline decision",
			text:         "decided for w1: Line one\nLine two [cite: D-001@2026-11-27T10:00:00Z]",
			wantDecision: "Line one\nLine two",
			wantCites:    []string{"D-001@2026-11-27T10:00:00Z"},
			wantOK:       true,
		},
		{
			name:         "cite only without decision",
			text:         "decided for w1: [cite: D-001@2026-11-27T10:00:00Z]",
			wantDecision: "",
			wantCites:    []string{"D-001@2026-11-27T10:00:00Z"},
			wantOK:       true,
		},
		{
			name:   "unrelated prose",
			text:   "just a regular message",
			wantOK: false,
		},
		{
			name:   "missing cite bracket",
			text:   "decided for w1: Use Postgres",
			wantOK: false,
		},
		{
			name:   "trailing text after cite",
			text:   "decided for w1: Use Postgres [cite: D-001@2026-11-27T10:00:00Z] trailing",
			wantOK: false,
		},
		{
			name:   "empty asker",
			text:   "decided for : Use Postgres [cite: D-001@2026-11-27T10:00:00Z]",
			wantOK: false,
		},
		{
			name:   "empty decision and empty cites",
			text:   "decided for w1:  [cite: ]",
			wantOK: false,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			gotDecision, gotCites, gotOK := parseRecordMessage(tc.text)
			if gotOK != tc.wantOK {
				t.Fatalf("parseRecordMessage(%q) ok = %v, want %v", tc.text, gotOK, tc.wantOK)
			}
			if gotDecision != tc.wantDecision {
				t.Errorf("parseRecordMessage(%q) decision = %q, want %q", tc.text, gotDecision, tc.wantDecision)
			}
			if !slices.Equal(gotCites, tc.wantCites) {
				t.Errorf("parseRecordMessage(%q) cites = %v, want %v", tc.text, gotCites, tc.wantCites)
			}
		})
	}

	// Non-record items never parse record message text as Decision/Cites.
	nonRec := &Item{
		ID:    "D-001",
		Class: ClassDecision,
		Messages: []Message{{
			Text: "decided for w1: Should not parse [cite: D-001@2026-11-27T10:00:00Z]",
		}},
	}
	if d := RecordDecision(nonRec); d != "" {
		t.Errorf("RecordDecision(non-record) = %q, want empty", d)
	}
	if c := RecordCites(nonRec); len(c) != 0 {
		t.Errorf("RecordCites(non-record) = %v, want empty", c)
	}

	// Partial record with explicit Cites keeps Cites and fills Decision.
	partial := &Item{
		ID:    "M-010",
		Class: ClassRecord,
		Cites: []string{"D-009@2026-11-27T10:00:00Z"},
		Messages: []Message{{
			Text: "decided for w1: Parsed decision [cite: D-001@2026-11-27T10:00:00Z]",
		}},
	}
	if d := RecordDecision(partial); d != "Parsed decision" {
		t.Errorf("RecordDecision(partial) = %q, want %q", d, "Parsed decision")
	}
	if c := RecordCites(partial); !slices.Equal(c, []string{"D-009@2026-11-27T10:00:00Z"}) {
		t.Errorf("RecordCites(partial) = %v, want [D-009@2026-11-27T10:00:00Z]", c)
	}
}
