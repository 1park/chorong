package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chorong-sh/chorong/decide"
)

func seedCLIRecordEnv(t *testing.T) (dir string, uiItem decide.Item, uiCite string) {
	t.Helper()
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("HERDR_PANE_ID", "")
	t.Setenv("DECIDE_HUB", "")
	t.Setenv("DECIDE_MACHINE", "")
	t.Setenv("DECIDE_AS_HANDLE", "")

	d, err := decide.DefaultDir()
	if err != nil {
		t.Fatal(err)
	}
	led, err := decide.Open(d)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 27, 10, 0, 0, 0, time.UTC)
	led.SetClock(func() time.Time { now = now.Add(time.Minute); return now })
	it, err := led.Create(&decide.Item{
		Class:    decide.ClassDecision,
		Kind:     decide.KindRelay,
		Owner:    "worker-a",
		Question: "Which DB engine?",
		Options: []decide.Option{
			{Key: "pg", Label: "Postgres", Recommended: true},
			{Key: "sq", Label: "SQLite"},
		},
		FreeText: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	ans, err := led.Answer(it.ID, "pg", decide.ViaUI)
	if err != nil {
		t.Fatal(err)
	}
	return d, ans, decide.FormatCite(ans.ID, ans.AnsweredAt)
}

func TestCLIRecordCreateShowSearchAndRefusal(t *testing.T) {
	_, uiItem, uiCite := seedCLIRecordEnv(t)

	// Simulate caller identity via HERDR_PANE_ID + agentbusWhoami.
	t.Setenv("HERDR_PANE_ID", "w1:p5")
	prevWhoami := agentbusWhoami
	agentbusWhoami = func(context.Context) (string, error) {
		return "mgr-caller\nwhen: manage worker questions\n", nil
	}
	t.Cleanup(func() { agentbusWhoami = prevWhoami })

	var out, errBuf bytes.Buffer
	code := run([]string{
		"record",
		"--asker", "worker-1",
		"--question", "Which DB for billing?",
		"--decision", "Use Postgres",
		"--cite", uiCite,
		"--json",
	}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("record exit %d: stderr=%s", code, errBuf.String())
	}
	var rec decide.Item
	if err := json.Unmarshal(out.Bytes(), &rec); err != nil {
		t.Fatalf("unmarshal record: %v\n%s", err, out.String())
	}
	if !strings.HasPrefix(rec.ID, "M-") || rec.Manager != "mgr-caller" || rec.Asker != "worker-1" {
		t.Fatalf("record = %+v", rec)
	}

	// decide list (open inbox) must not include the record.
	out.Reset()
	errBuf.Reset()
	if code := run([]string{"list"}, &out, &errBuf); code != 0 {
		t.Fatalf("list exit %d: %s", code, errBuf.String())
	}
	if strings.Contains(out.String(), rec.ID) {
		t.Fatalf("decide list included record %s:\n%s", rec.ID, out.String())
	}

	// decide show displays record fields.
	out.Reset()
	errBuf.Reset()
	if code := run([]string{"show", rec.ID}, &out, &errBuf); code != 0 {
		t.Fatalf("show exit %d: %s", code, errBuf.String())
	}
	for _, want := range []string{"class: record", "asker: worker-1", "manager: mgr-caller", "decision: Use Postgres", "cite: " + uiCite} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("show missing %q:\n%s", want, out.String())
		}
	}

	// decide log search finds the record.
	out.Reset()
	errBuf.Reset()
	if code := run([]string{"log", "search", "billing"}, &out, &errBuf); code != 0 {
		t.Fatalf("log search exit %d: %s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), rec.ID) || !strings.Contains(out.String(), "Use Postgres") {
		t.Fatalf("log search output:\n%s", out.String())
	}

	// Missing cite, bare item ID, or citing another record must be refused.
	for _, args := range [][]string{
		{"record", "--asker", "w", "--question", "Q", "--decision", "D"},
		{"record", "--asker", "w", "--question", "Q", "--decision", "D", "--cite", uiItem.ID},
		{"record", "--asker", "w", "--question", "Q", "--decision", "D", "--cite", decide.FormatCite(rec.ID, rec.Messages[0].Time)},
	} {
		out.Reset()
		errBuf.Reset()
		if code := run(args, &out, &errBuf); code == 0 {
			t.Fatalf("expected failure for %v, got stdout=%s", args, out.String())
		}
	}

	// decide ask --class record must be refused.
	out.Reset()
	errBuf.Reset()
	if code := run([]string{"ask", "--class", "record", "not allowed"}, &out, &errBuf); code != 2 {
		t.Fatalf("ask --class record exit %d, want 2: %s", code, errBuf.String())
	}
}

func TestCLIRecordImportAndDigestAndReply(t *testing.T) {
	dir, uiItem, uiCite := seedCLIRecordEnv(t)
	led, err := decide.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	unanswered, err := led.Create(&decide.Item{
		Class:    decide.ClassDecision,
		Kind:     decide.KindRelay,
		Owner:    "w1",
		Question: "Unanswered?",
		Options:  []decide.Option{{Key: "a", Label: "A", Recommended: true}, {Key: "b", Label: "B"}},
	})
	if err != nil {
		t.Fatal(err)
	}

	importFile := filepath.Join(t.TempDir(), "mgr-alpha.tsv")
	content := strings.Join([]string{
		"2026-11-27T14:00:00Z\tw-1\tUse pg for analytics?\tUse Postgres\t" + uiItem.ID,
		"2026-11-27T15:00:00Z\tw-2\tBad cite?\tGuess\t" + unanswered.ID,
	}, "\n") + "\n"
	if err := os.WriteFile(importFile, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	var out, errBuf bytes.Buffer
	code := run([]string{"record", "import", "--manager", "mgr-alpha", importFile}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("record import exit %d: stderr=%s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "M-") {
		t.Fatalf("record import stdout missing M- id:\n%s", out.String())
	}
	if !strings.Contains(errBuf.String(), "line 2") || !strings.Contains(errBuf.String(), "no human answer") {
		t.Fatalf("record import stderr missing skipped report:\n%s", errBuf.String())
	}

	// Verify the imported record got canonical uiCite.
	items, err := led.List()
	if err != nil {
		t.Fatal(err)
	}
	var imported decide.Item
	for _, it := range items {
		if it.EffectiveClass() == decide.ClassRecord {
			imported = it
		}
	}
	if imported.ID == "" || imported.Manager != "mgr-alpha" || len(imported.Cites) != 1 || imported.Cites[0] != uiCite {
		t.Fatalf("imported record = %+v, want manager=mgr-alpha cite=%s", imported, uiCite)
	}

	// Generate daily digest for 2026-11-27 via CLI.
	out.Reset()
	errBuf.Reset()
	code = run([]string{"record", "digest", "--now", "2026-11-28T09:05:00Z", "--json"}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("record digest exit %d: stderr=%s", code, errBuf.String())
	}
	var digest decide.Item
	if err := json.Unmarshal(out.Bytes(), &digest); err != nil {
		t.Fatalf("unmarshal digest: %v\n%s", err, out.String())
	}
	if digest.Question != "Decided for you yesterday: 1" || len(digest.Messages) != 1 {
		t.Fatalf("digest = %+v", digest)
	}
}

func TestCLIRecordLegacyShowSearchAndDigest(t *testing.T) {
	dir, _, uiCite := seedCLIRecordEnv(t)
	led, err := decide.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	day := time.Date(2026, 11, 27, 14, 0, 0, 0, time.UTC)
	led.SetClock(func() time.Time { day = day.Add(time.Minute); return day })

	legacyRec, err := led.CreateRecord(decide.RecordInput{
		Asker:    "w-legacy",
		Manager:  "mgr-alpha",
		Question: "Legacy DB choice?",
		Decision: "Use Postgres",
		Cites:    []string{uiCite},
	})
	if err != nil {
		t.Fatal(err)
	}
	supersededRec, err := led.CreateRecord(decide.RecordInput{
		Asker:    "w-old",
		Manager:  "mgr-alpha",
		Question: "Old DB choice?",
		Decision: "Use MySQL",
		Cites:    []string{uiCite},
	})
	if err != nil {
		t.Fatal(err)
	}
	replacementRec, err := led.CreateRecord(decide.RecordInput{
		Asker:    "w-old",
		Manager:  "mgr-alpha",
		Question: "Old DB choice?",
		Decision: "Use Postgres instead",
		Cites:    []string{uiCite},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := led.Supersede(supersededRec.ID, replacementRec.ID, "mgr-alpha"); err != nil {
		t.Fatal(err)
	}

	// Strip Decision, Outcome, and Cites from legacyRec on disk to simulate an
	// older ledger saved before those fields existed.
	ledgerPath := filepath.Join(dir, "ledger.json")
	raw, err := os.ReadFile(ledgerPath)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	rawItems, ok := doc["items"].([]any)
	if !ok {
		t.Fatalf("ledger.json missing items array")
	}
	stripped := false
	for _, entry := range rawItems {
		m, ok := entry.(map[string]any)
		if !ok || m["id"] != legacyRec.ID {
			continue
		}
		delete(m, "decision")
		delete(m, "outcome")
		delete(m, "cites")
		stripped = true
	}
	if !stripped {
		t.Fatalf("did not find %s in ledger.json", legacyRec.ID)
	}
	updated, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ledgerPath, updated, 0o600); err != nil {
		t.Fatal(err)
	}

	// decide log search by cite finds legacyRec and prints decision & cite.
	var out, errBuf bytes.Buffer
	if code := run([]string{"log", "search", "--class", "record", uiCite}, &out, &errBuf); code != 0 {
		t.Fatalf("log search exit %d: %s", code, errBuf.String())
	}
	for _, want := range []string{legacyRec.ID, "decision: Use Postgres", "cite: " + uiCite} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("log search output missing %q:\n%s", want, out.String())
		}
	}

	// decide show displays fallback decision and cite.
	out.Reset()
	errBuf.Reset()
	if code := run([]string{"show", legacyRec.ID}, &out, &errBuf); code != 0 {
		t.Fatalf("show exit %d: %s", code, errBuf.String())
	}
	for _, want := range []string{"decision: Use Postgres", "cite: " + uiCite} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("show output missing %q:\n%s", want, out.String())
		}
	}

	// decide record digest renders legacyRec's decision & cite and skips supersededRec.
	out.Reset()
	errBuf.Reset()
	if code := run([]string{"record", "digest", "--date", "2026-11-27", "--now", "2026-11-28T09:05:00Z", "--json"}, &out, &errBuf); code != 0 {
		t.Fatalf("record digest exit %d: %s", code, errBuf.String())
	}
	var digest decide.Item
	if err := json.Unmarshal(out.Bytes(), &digest); err != nil {
		t.Fatalf("unmarshal digest: %v\n%s", err, out.String())
	}
	if digest.Question != "Decided for you yesterday: 2" || len(digest.Messages) != 2 {
		t.Fatalf("digest = %+v, want 2 messages (legacy + replacement)", digest)
	}
	if digest.Messages[0].RecordID != legacyRec.ID || !strings.Contains(digest.Messages[0].Text, "→ Use Postgres [cite: "+uiCite+"]") {
		t.Errorf("digest msg[0] = %+v", digest.Messages[0])
	}
	if digest.Messages[1].RecordID != replacementRec.ID {
		t.Errorf("digest msg[1] = %+v, want replacement %s", digest.Messages[1], replacementRec.ID)
	}
}
