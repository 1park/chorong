package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chorong-sh/chorong/decide"
)

func setupDeriveLedgerFixture(t *testing.T, stateHome string, now time.Time) {
	t.Helper()
	led, err := decide.Open(filepath.Join(stateHome, "decide"))
	if err != nil {
		t.Fatal(err)
	}
	led.SetClock(func() time.Time { return now.Add(-2 * time.Hour) })
	if _, err := led.Create(&decide.Item{
		Owner: "alpha", Question: "Ship v2?", Kind: decide.KindRelay, FreeText: true,
	}); err != nil {
		t.Fatal(err)
	}
	led.SetClock(func() time.Time { return now.Add(-30 * time.Minute) })
	if _, err := led.Create(&decide.Item{
		Owner: "alpha", Question: "Pick color?", Kind: decide.KindRelay, FreeText: true,
	}); err != nil {
		t.Fatal(err)
	}
	led.SetClock(func() time.Time { return now.Add(-90 * time.Minute) })
	oldAns, err := led.Create(&decide.Item{
		Owner: "alpha", Question: "Old answered?", Kind: decide.KindRelay, FreeText: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	led.SetClock(func() time.Time { return now.Add(-40 * time.Minute) })
	if _, err := led.Answer(oldAns.ID, "yes", decide.ViaUI); err != nil {
		t.Fatal(err)
	}
	led.SetClock(func() time.Time { return now.Add(-60 * time.Minute) })
	newAns, err := led.Create(&decide.Item{
		Owner: "alpha", Question: "Deploy staging?", Kind: decide.KindRelay, FreeText: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	led.SetClock(func() time.Time { return now.Add(-10 * time.Minute) })
	if _, err := led.Answer(newAns.ID, "go ahead", decide.ViaUI); err != nil {
		t.Fatal(err)
	}
	led.SetClock(func() time.Time { return now.Add(-3 * time.Hour) })
	doneItem, err := led.Create(&decide.Item{
		Owner: "alpha", Question: "Closed task", Kind: decide.KindRelay, FreeText: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := led.Done(doneItem.ID, "finished"); err != nil {
		t.Fatal(err)
	}
}

func TestCLIStatusDeriveWithBusAndJSONMatchesText(t *testing.T) {
	stateHome := t.TempDir()
	configHome := t.TempDir()
	t.Setenv("XDG_STATE_HOME", stateHome)
	t.Setenv("XDG_CONFIG_HOME", configHome)
	t.Setenv("HERDR_PANE_ID", "")

	now := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
	prevNow := statusNow
	statusNow = func() time.Time { return now }
	t.Cleanup(func() { statusNow = prevNow })

	if err := os.MkdirAll(filepath.Join(configHome, "decide"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configHome, "decide", "config.json"), []byte(`{"recipients":{"agentbus":true}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	prevBus := agentbusRun
	agentbusRun = func(_ context.Context, args []string) ([]byte, error) {
		if strings.Join(args, " ") != "list --json" {
			t.Fatalf("unexpected agentbus args %v", args)
		}
		return []byte(`[
			{"name":"alpha","when":"fixes inbox","liveness":"alive","liveness_age":20,"handle":"mac/w1:p1"},
			{"name":"beta","when":"writes docs","liveness":"hibernated","liveness_age":600,"handle":"mac/w1:p2"}
		]`), nil
	}
	t.Cleanup(func() { agentbusRun = prevBus })

	setupDeriveLedgerFixture(t, stateHome, now)

	textOut, stderr, code := runCLI("status", "derive")
	if code != 0 {
		t.Fatalf("derive text code = %d\n%s", code, stderr)
	}
	jsonOut, stderr, code := runCLI("status", "derive", "--json")
	if code != 0 {
		t.Fatalf("derive json code = %d\n%s", code, stderr)
	}

	var rows []decide.AgentStatus
	if err := json.Unmarshal([]byte(jsonOut), &rows); err != nil {
		t.Fatalf("unmarshal derive json: %v\n%s", err, jsonOut)
	}
	if len(rows) != 2 {
		t.Fatalf("len(rows) = %d, want 2: %+v", len(rows), rows)
	}

	// Verify alpha (has open items)
	alpha := rows[0]
	if alpha.Name != "alpha" || alpha.State != "alive" || alpha.Text != "fixes inbox" || alpha.OpenCount != 4 {
		t.Fatalf("alpha = %+v", alpha)
	}
	if alpha.Blocker == nil || alpha.Blocker.ID != "D-001" || alpha.Blocker.Question != "Ship v2?" || alpha.Blocker.Age != "2h" {
		t.Fatalf("alpha.Blocker = %+v", alpha.Blocker)
	}
	if alpha.Next == nil || alpha.Next.ID != "D-004" || alpha.Next.Question != "Deploy staging?" {
		t.Fatalf("alpha.Next = %+v", alpha.Next)
	}

	// Verify beta (no items)
	beta := rows[1]
	if beta.Name != "beta" || beta.State != "hibernated" || beta.Text != "writes docs" || beta.OpenCount != 0 || beta.Blocker != nil || beta.Next != nil {
		t.Fatalf("beta = %+v", beta)
	}

	// Verify JSON matches text output row by row.
	lines := strings.Split(strings.TrimSpace(textOut), "\n")
	if len(lines) != 3 {
		t.Fatalf("expected header + 2 rows, got %d lines:\n%s", len(lines), textOut)
	}
	for i, row := range rows {
		line := lines[i+1]
		for _, want := range []string{row.Name, row.State, row.Text, decide.FormatStatusAge(now.Sub(row.UpdatedAt))} {
			if !strings.Contains(line, want) {
				t.Errorf("row %d text line missing %q:\n%s", i, want, line)
			}
		}
		if row.Blocker != nil {
			if want := decide.FormatDerivedItem(row.Blocker, true); !strings.Contains(line, want) {
				t.Errorf("row %d text line missing blocker %q:\n%s", i, want, line)
			}
		}
		if row.Next != nil {
			if want := decide.FormatDerivedItem(row.Next, false); !strings.Contains(line, want) {
				t.Errorf("row %d text line missing next %q:\n%s", i, want, line)
			}
		}
	}
	if !strings.Contains(lines[2], "0") || strings.Contains(lines[2], "D-") {
		t.Errorf("beta text line should show 0 open and empty blocker/next:\n%s", lines[2])
	}

	// Verify --agent filters the rows.
	filteredJSON, stderr, code := runCLI("status", "derive", "--agent", "beta", "--json")
	if code != 0 {
		t.Fatalf("derive --agent beta code = %d\n%s", code, stderr)
	}
	var filtered []decide.AgentStatus
	if err := json.Unmarshal([]byte(filteredJSON), &filtered); err != nil {
		t.Fatal(err)
	}
	if len(filtered) != 1 || filtered[0].Name != "beta" {
		t.Fatalf("filtered = %+v, want only beta", filtered)
	}

	// Verify --write creates and atomically replaces files.
	outDir := filepath.Join(t.TempDir(), "derived")
	_, stderr, code = runCLI("status", "derive", "--write", outDir)
	if code != 0 {
		t.Fatalf("derive --write code = %d\n%s", code, stderr)
	}
	alphaMD, err := os.ReadFile(filepath.Join(outDir, "alpha.md"))
	if err != nil {
		t.Fatalf("read alpha.md: %v", err)
	}
	if !strings.Contains(string(alphaMD), "- **Blocker:** D-001 (2h) Ship v2?") || !strings.Contains(string(alphaMD), "- **Next:** D-004 Deploy staging?") {
		t.Fatalf("alpha.md:\n%s", string(alphaMD))
	}
	betaMD, err := os.ReadFile(filepath.Join(outDir, "beta.md"))
	if err != nil {
		t.Fatalf("read beta.md: %v", err)
	}
	if !strings.Contains(string(betaMD), "- **Open items:** 0") || !strings.Contains(string(betaMD), "- **Blocker:**\n") {
		t.Fatalf("beta.md:\n%s", string(betaMD))
	}
}

func TestCLIStatusDeriveWithoutMessagingBackendUsesStoredAndFillsItems(t *testing.T) {
	stateHome := t.TempDir()
	configHome := t.TempDir()
	t.Setenv("XDG_STATE_HOME", stateHome)
	t.Setenv("XDG_CONFIG_HOME", configHome)
	t.Setenv("HERDR_PANE_ID", "")

	now := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
	prevNow := statusNow
	statusNow = func() time.Time { return now }
	t.Cleanup(func() { statusNow = prevNow })

	busCalled := false
	prevBus := agentbusRun
	agentbusRun = func(_ context.Context, _ []string) ([]byte, error) {
		busCalled = true
		return nil, os.ErrNotExist
	}
	t.Cleanup(func() { agentbusRun = prevBus })

	board, err := decide.OpenStatus(filepath.Join(stateHome, "decide"))
	if err != nil {
		t.Fatal(err)
	}
	board.SetClock(func() time.Time { return now.Add(-3 * time.Minute) })
	if _, err := board.SetAgent("alpha", decide.StatusWorking, "local task"); err != nil {
		t.Fatal(err)
	}
	setupDeriveLedgerFixture(t, stateHome, now)

	jsonOut, stderr, code := runCLI("status", "derive", "--json")
	if code != 0 {
		t.Fatalf("derive without bus code = %d\n%s", code, stderr)
	}
	if busCalled {
		t.Fatal("agentbus was invoked even though recipients.agentbus is not configured")
	}
	var rows []decide.AgentStatus
	if err := json.Unmarshal([]byte(jsonOut), &rows); err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Name != "alpha" || rows[0].State != decide.StatusWorking || rows[0].Text != "local task" {
		t.Fatalf("rows = %+v", rows)
	}
	if rows[0].OpenCount != 4 || rows[0].Blocker == nil || rows[0].Blocker.ID != "D-001" || rows[0].Next == nil || rows[0].Next.ID != "D-004" {
		t.Fatalf("item fields not filled without bus: %+v", rows[0])
	}
}
