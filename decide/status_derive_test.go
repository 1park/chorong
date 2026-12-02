package decide

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDeriveAgentStatusOpenBlockerAndNext(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
	stored := []AgentStatus{
		{Name: "beta", State: StatusIdle, Text: "waiting for work", UpdatedAt: now.Add(-10 * time.Minute)},
	}
	bus := []BusAgent{
		{
			Name:        "alpha",
			Description: "fixes inbox bugs",
			Liveness:    "alive",
			Handle:      "mac/w1:p1",
			LastSeen:    now.Add(-30 * time.Second),
		},
	}
	items := []Item{
		// Newer open item for alpha (30m old)
		{
			ID: "D-002", Owner: "alpha", State: StateOpen,
			Question:  "Newer question?\nSecond line ignored",
			CreatedAt: now.Add(-30 * time.Minute),
		},
		// Oldest open item for alpha (2h old) -> blocker
		{
			ID: "D-001", Owner: "alpha", State: StateOpen,
			Question:  "Ship release?\nMore details here",
			CreatedAt: now.Add(-2 * time.Hour),
		},
		// Older answered-not-done item for alpha
		{
			ID: "D-003", Owner: "alpha", State: StateAnswered,
			Question:   "Older answered",
			CreatedAt:  now.Add(-3 * time.Hour),
			AnsweredAt: now.Add(-45 * time.Minute),
		},
		// Newest answered-not-done item for alpha -> next
		{
			ID: "D-004", Owner: "alpha", State: StateAnswered,
			Question:   "Deploy staging?\nWith notes",
			CreatedAt:  now.Add(-2 * time.Hour),
			AnsweredAt: now.Add(-15 * time.Minute),
		},
		// Closed items should not count
		{
			ID: "D-005", Owner: "alpha", State: StateDone,
			Question: "Already done", CreatedAt: now.Add(-4 * time.Hour),
		},
		{
			ID: "D-006", Owner: "alpha", State: StateDoneUnread,
			Question: "Done unread", CreatedAt: now.Add(-5 * time.Hour),
		},
		{
			ID: "D-007", Owner: "alpha", State: StateWithdrawn,
			Question: "Withdrawn", CreatedAt: now.Add(-6 * time.Hour),
		},
	}

	got := DeriveAgentStatus(stored, items, DeriveAgentOptions{
		Bus: bus,
		Now: now,
	})
	if len(got) != 2 {
		t.Fatalf("len(got) = %d, want 2: %+v", len(got), got)
	}

	alpha := got[0]
	if alpha.Name != "alpha" || alpha.State != "alive" || alpha.Text != "fixes inbox bugs" || alpha.Source != SourceBus {
		t.Fatalf("alpha header = %+v", alpha)
	}
	if !alpha.UpdatedAt.Equal(now.Add(-30 * time.Second)) {
		t.Fatalf("alpha.UpdatedAt = %v, want %v", alpha.UpdatedAt, now.Add(-30*time.Second))
	}
	if alpha.OpenCount != 4 {
		t.Fatalf("alpha.OpenCount = %d, want 4", alpha.OpenCount)
	}
	if alpha.Blocker == nil || alpha.Blocker.ID != "D-001" || alpha.Blocker.Question != "Ship release?" || alpha.Blocker.Age != "2h" {
		t.Fatalf("alpha.Blocker = %+v, want D-001 (2h) Ship release?", alpha.Blocker)
	}
	if alpha.Next == nil || alpha.Next.ID != "D-004" || alpha.Next.Question != "Deploy staging?" || alpha.Next.Age != "15m" {
		t.Fatalf("alpha.Next = %+v, want D-004 (15m) Deploy staging?", alpha.Next)
	}

	beta := got[1]
	if beta.Name != "beta" || beta.State != StatusIdle || beta.Text != "waiting for work" || beta.Source != SourceStored {
		t.Fatalf("beta header = %+v", beta)
	}
	if beta.OpenCount != 0 || beta.Blocker != nil || beta.Next != nil {
		t.Fatalf("beta items = count %d blocker %+v next %+v, want 0/nil/nil", beta.OpenCount, beta.Blocker, beta.Next)
	}
}

func TestDeriveAgentStatusNoBusUsesStoredAndFillsItems(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
	stored := []AgentStatus{
		{Name: "alpha", State: StatusWorking, Text: "building", UpdatedAt: now.Add(-2 * time.Minute)},
	}
	items := []Item{
		{ID: "D-010", Owner: "alpha", State: StateOpen, Question: "Need API key?", CreatedAt: now.Add(-25 * time.Minute)},
		{ID: "D-011", Owner: "other", State: StateOpen, Question: "Unlisted owner", CreatedAt: now.Add(-5 * time.Minute)},
	}

	got := DeriveAgentStatus(stored, items, DeriveAgentOptions{Now: now})
	if len(got) != 1 {
		t.Fatalf("len(got) = %d, want 1: %+v", len(got), got)
	}
	if got[0].Name != "alpha" || got[0].State != StatusWorking || got[0].Source != SourceStored {
		t.Fatalf("got[0] = %+v", got[0])
	}
	if got[0].OpenCount != 1 || got[0].Blocker == nil || got[0].Blocker.ID != "D-010" || got[0].Blocker.Age != "25m" || got[0].Next != nil {
		t.Fatalf("got[0] items = %+v", got[0])
	}
}

func TestDeriveAgentStatusBusPrecedenceAndFilter(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
	stored := []AgentStatus{
		{Name: "alpha", State: StatusPaused, Text: "stored note", UpdatedAt: now.Add(-1 * time.Hour)},
		{Name: "beta", State: StatusWorking, Text: "beta task", UpdatedAt: now.Add(-1 * time.Minute)},
	}
	bus := []BusAgent{
		{Name: "alpha", Description: "bus doing", Liveness: "alive", LastSeen: now.Add(-5 * time.Second)},
		{Name: "gamma", Description: "", Liveness: "hibernated"},
	}

	all := DeriveAgentStatus(stored, nil, DeriveAgentOptions{Bus: bus, Now: now})
	if len(all) != 3 {
		t.Fatalf("len(all) = %d, want 3: %+v", len(all), all)
	}
	if all[0].Name != "alpha" || all[0].State != "alive" || all[0].Text != "bus doing" || all[0].Source != SourceBus {
		t.Fatalf("bus should override stored for alpha: %+v", all[0])
	}
	if all[1].Name != "beta" || all[1].Source != SourceStored {
		t.Fatalf("stored-only beta should remain: %+v", all[1])
	}
	if all[2].Name != "gamma" || all[2].State != "hibernated" || !all[2].UpdatedAt.IsZero() {
		t.Fatalf("gamma = %+v", all[2])
	}

	filtered := DeriveAgentStatus(stored, nil, DeriveAgentOptions{Bus: bus, FilterAgent: "beta", Now: now})
	if len(filtered) != 1 || filtered[0].Name != "beta" {
		t.Fatalf("filtered = %+v, want only beta", filtered)
	}

	missing := DeriveAgentStatus(stored, nil, DeriveAgentOptions{Bus: bus, FilterAgent: "nobody", Now: now})
	if len(missing) != 0 || missing == nil {
		t.Fatalf("missing filter = %#v, want empty non-nil slice", missing)
	}
}

func TestDeriveAgentStatusResolvesAliasesAndBusHandles(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
	bus := []BusAgent{
		{Name: "coord/primary", Description: "coordinates", Liveness: "alive", Handle: "mac/w1:p2", LastSeen: now},
	}
	cfg := Config{ContactAliases: map[string]string{"old-coord": "coord/primary"}}
	res := NewNameResolver(cfg, BusRecipientsFromAgents(bus))
	items := []Item{
		{ID: "D-001", Owner: "old-coord", State: StateOpen, Question: "Alias item", CreatedAt: now.Add(-10 * time.Minute)},
		{ID: "D-002", Owner: "primary", State: StateAnswered, Question: "Suffix item", CreatedAt: now.Add(-5 * time.Minute), AnsweredAt: now.Add(-1 * time.Minute)},
	}

	got := DeriveAgentStatus(nil, items, DeriveAgentOptions{Bus: bus, Resolver: &res, Now: now})
	if len(got) != 1 {
		t.Fatalf("len(got) = %d, want 1", len(got))
	}
	if got[0].OpenCount != 2 || got[0].Blocker == nil || got[0].Blocker.ID != "D-001" || got[0].Next == nil || got[0].Next.ID != "D-002" {
		t.Fatalf("resolved items = %+v", got[0])
	}
}

func TestListBusAgentsParsesJSON(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
	run := func(_ context.Context, args []string) ([]byte, error) {
		if strings.Join(args, " ") != "list --json" {
			t.Fatalf("unexpected args %v", args)
		}
		return []byte(`[
			{"name":"alpha","when":"ships code","liveness":"alive","liveness_age":45,"handle":"mac/w1:p1"},
			{"name":"beta","when":"docs","liveness":"hibernated","liveness_age":null,"handle":""}
		]`), nil
	}

	agents, err := ListBusAgents(context.Background(), run, now)
	if err != nil {
		t.Fatalf("ListBusAgents error: %v", err)
	}
	if len(agents) != 2 {
		t.Fatalf("len(agents) = %d, want 2", len(agents))
	}
	if agents[0].Name != "alpha" || agents[0].Description != "ships code" || agents[0].Liveness != "alive" || !agents[0].LastSeen.Equal(now.Add(-45*time.Second)) {
		t.Fatalf("agents[0] = %+v", agents[0])
	}
	if agents[1].Name != "beta" || agents[1].Liveness != "hibernated" || !agents[1].LastSeen.IsZero() {
		t.Fatalf("agents[1] = %+v", agents[1])
	}
}

func TestWriteDerivedStatusFilesCreatesAndReplacesAtomically(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
	dir := filepath.Join(t.TempDir(), "status-files")
	rows := []AgentStatus{
		{
			Name:      "coord/primary",
			State:     "alive",
			Text:      "coordinates",
			UpdatedAt: now.Add(-30 * time.Second),
			OpenCount: 2,
			Blocker:   &DerivedItem{ID: "D-001", Question: "Ship?", At: now.Add(-2 * time.Hour), Age: "2h"},
			Next:      &DerivedItem{ID: "D-002", Question: "Deploy?", At: now.Add(-5 * time.Minute), Age: "5m"},
		},
		{
			Name:      "beta",
			State:     StatusIdle,
			Text:      "waiting",
			UpdatedAt: now.Add(-10 * time.Minute),
			OpenCount: 0,
		},
	}

	written, err := WriteDerivedStatusFiles(dir, rows, now)
	if err != nil {
		t.Fatalf("first WriteDerivedStatusFiles: %v", err)
	}
	if len(written) != 2 {
		t.Fatalf("len(written) = %d, want 2", len(written))
	}

	coordPath := filepath.Join(dir, "coord--primary.md")
	betaPath := filepath.Join(dir, "beta.md")
	rawCoord, err := os.ReadFile(coordPath)
	if err != nil {
		t.Fatalf("read coord file: %v", err)
	}
	textCoord := string(rawCoord)
	for _, want := range []string{
		"# coord/primary",
		"- **State:** alive",
		"- **Doing:** coordinates",
		"- **Open items:** 2",
		"- **Blocker:** D-001 (2h) Ship?",
		"- **Next:** D-002 Deploy?",
	} {
		if !strings.Contains(textCoord, want) {
			t.Errorf("coord file missing %q:\n%s", want, textCoord)
		}
	}

	rawBeta, err := os.ReadFile(betaPath)
	if err != nil {
		t.Fatalf("read beta file: %v", err)
	}
	textBeta := string(rawBeta)
	for _, want := range []string{
		"# beta",
		"- **Open items:** 0",
		"- **Blocker:**\n",
		"- **Next:**\n",
	} {
		if !strings.Contains(textBeta, want) {
			t.Errorf("beta file missing %q:\n%s", want, textBeta)
		}
	}

	// Replace existing file atomically and confirm no stray temp files remain.
	rows[1].State = StatusWorking
	rows[1].Text = "new task"
	if _, err := WriteDerivedStatusFiles(dir, rows[1:], now); err != nil {
		t.Fatalf("second WriteDerivedStatusFiles: %v", err)
	}
	rawBeta2, err := os.ReadFile(betaPath)
	if err != nil {
		t.Fatalf("reread beta file: %v", err)
	}
	if !strings.Contains(string(rawBeta2), "- **State:** working") || !strings.Contains(string(rawBeta2), "- **Doing:** new task") {
		t.Fatalf("replaced beta file:\n%s", string(rawBeta2))
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("readdir: %v", err)
	}
	if len(entries) != 2 {
		t.Fatalf("expected 2 files with no temp leftovers, got %d", len(entries))
	}
}

func TestDerivedStatusJSONIncludesZeroOpenCount(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
	got := DeriveAgentStatus([]AgentStatus{
		{Name: "beta", State: StatusIdle, Text: "docs", UpdatedAt: now},
	}, nil, DeriveAgentOptions{Now: now})
	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	s := string(raw)
	if !strings.Contains(s, `"openCount":0`) {
		t.Fatalf("expected explicit openCount:0 in JSON, got %s", s)
	}
	if strings.Contains(s, `"blocker"`) || strings.Contains(s, `"next"`) {
		t.Fatalf("expected empty blocker and next to be omitted, got %s", s)
	}
}
