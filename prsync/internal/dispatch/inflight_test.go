package dispatch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chorong-sh/chorong/prsync/internal/config"
	"github.com/chorong-sh/chorong/prsync/internal/herdr"
	"github.com/chorong-sh/chorong/prsync/internal/runlog"
	"github.com/chorong-sh/chorong/prsync/internal/scan"
)

type blockingPromptHerdr struct {
	pane      string
	tab       string
	entered   chan struct{}
	release   chan struct{}
	promptCnt atomic.Int32
}

func (h *blockingPromptHerdr) RequireMin(context.Context, string) error { return nil }

func (h *blockingPromptHerdr) AgentList(context.Context) ([]herdr.Agent, error) {
	return []herdr.Agent{idleAgent(h.pane, h.tab)}, nil
}

func (h *blockingPromptHerdr) Prompt(context.Context, string, string, []string, time.Duration) herdr.PromptOutcome {
	h.promptCnt.Add(1)
	if h.entered != nil {
		select {
		case <-h.entered:
		default:
			close(h.entered)
		}
	}
	if h.release != nil {
		<-h.release
	}
	return herdr.PromptOutcome{Status: herdr.PromptMatched, Agent: idleAgent(h.pane, h.tab)}
}

func (h *blockingPromptHerdr) Wait(context.Context, string, []string, time.Duration) herdr.PromptOutcome {
	return herdr.PromptOutcome{Status: herdr.PromptMatched, Agent: idleAgent(h.pane, h.tab)}
}

func TestInFlightTwoDispatchesSamePROneSends(t *testing.T) {
	t.Parallel()

	cfg, store := liveCfg(t)
	h := &blockingPromptHerdr{
		pane:    "w2:pC",
		tab:     "w2:tC",
		entered: make(chan struct{}),
		release: make(chan struct{}),
	}
	pr := fixtureEligiblePR()

	type runOutcome struct {
		doc Document
		err error
	}
	firstDone := make(chan runOutcome, 1)
	go func() {
		doc, err := Run(context.Background(), h, store, cfg, Request{
			Doc: scan.Document{PRs: []scan.PR{pr}},
		}, fixtureNow)
		firstDone <- runOutcome{doc: doc, err: err}
	}()

	select {
	case <-h.entered:
	case <-time.After(3 * time.Second):
		t.Fatal("first dispatch never reached Prompt")
	}

	secondDoc, secondErr := Run(context.Background(), h, store, cfg, Request{
		Doc: scan.Document{PRs: []scan.PR{pr}},
	}, fixtureNow)
	close(h.release)

	first := <-firstDone
	if first.err != nil {
		t.Fatalf("first Run() error = %v", first.err)
	}
	if len(first.doc.Results) != 1 || first.doc.Results[0].Action != ActionDispatched {
		t.Fatalf("first results = %+v, want dispatched", first.doc.Results)
	}
	if secondErr != nil {
		t.Fatalf("second Run() error = %v", secondErr)
	}
	if len(secondDoc.Results) != 1 || secondDoc.Results[0].Action != "skipped_in_flight" {
		t.Fatalf("second results = %+v, want skipped_in_flight", secondDoc.Results)
	}
	if !strings.Contains(secondDoc.Results[0].Detail, "pid ") || !strings.Contains(secondDoc.Results[0].Detail, "since ") {
		t.Fatalf("second detail = %q, want holder process pid and since timestamp", secondDoc.Results[0].Detail)
	}
	if h.promptCnt.Load() != 1 {
		t.Fatalf("Prompt calls = %d, want 1", h.promptCnt.Load())
	}
}

func TestInFlightSameTabDifferentPROneSends(t *testing.T) {
	t.Parallel()

	cfg, store := liveCfg(t)
	h := &blockingPromptHerdr{
		pane:    "w2:pC",
		tab:     "w2:tC",
		entered: make(chan struct{}),
		release: make(chan struct{}),
	}
	pr1 := fixtureEligiblePR()
	pr2 := fixtureEligiblePR()
	pr2.Number = 456

	type runOutcome struct {
		doc Document
		err error
	}
	firstDone := make(chan runOutcome, 1)
	go func() {
		doc, err := Run(context.Background(), h, store, cfg, Request{
			Doc: scan.Document{PRs: []scan.PR{pr1}},
		}, fixtureNow)
		firstDone <- runOutcome{doc: doc, err: err}
	}()

	select {
	case <-h.entered:
	case <-time.After(3 * time.Second):
		t.Fatal("first dispatch never reached Prompt")
	}

	secondDoc, secondErr := Run(context.Background(), h, store, cfg, Request{
		Doc: scan.Document{PRs: []scan.PR{pr2}},
	}, fixtureNow)
	close(h.release)

	<-firstDone
	if secondErr != nil {
		t.Fatalf("second Run() error = %v", secondErr)
	}
	if len(secondDoc.Results) != 1 || secondDoc.Results[0].Action != "skipped_in_flight" {
		t.Fatalf("second results = %+v, want skipped_in_flight", secondDoc.Results)
	}
	if !strings.Contains(secondDoc.Results[0].Detail, "since ") {
		t.Fatalf("second detail = %q, want since timestamp", secondDoc.Results[0].Detail)
	}
	if h.promptCnt.Load() != 1 {
		t.Fatalf("Prompt calls = %d, want 1", h.promptCnt.Load())
	}
}

func TestInFlightDeadPIDClearedAndLogged(t *testing.T) {
	t.Parallel()

	cfg, store := liveCfg(t)
	stateDir := filepath.Dir(store.Path)
	seedInFlightFile(t, stateDir, []map[string]any{{
		"pr":      "acme/widgets#123",
		"tab":     "w2:tC",
		"pane":    "w2:pC",
		"pid":     999999,
		"process": "prsync loop",
		"since":   time.Now().UTC().Add(-2 * time.Minute).Format(time.RFC3339),
		"token":   "dead-tok",
	}})

	var logBuf bytes.Buffer
	ctx := runlog.WithLogger(context.Background(), slog.New(slog.NewJSONHandler(&logBuf, nil)))
	h := &scriptHerdr{lists: [][]herdr.Agent{{idleAgent("w2:pC", "w2:tC")}}}
	got, err := Run(ctx, h, store, cfg, Request{
		Doc: scan.Document{PRs: []scan.PR{fixtureEligiblePR()}},
	}, fixtureNow)
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if len(got.Results) != 1 || got.Results[0].Action != ActionDispatched {
		t.Fatalf("results = %+v, want dispatched after dead-pid entry cleared", got.Results)
	}
	if !strings.Contains(logBuf.String(), "in_flight_stale_cleared") || !strings.Contains(logBuf.String(), "dead_pid") {
		t.Fatalf("log = %q, want in_flight_stale_cleared with dead_pid", logBuf.String())
	}
}

func TestInFlightExpiredTimeoutClearedAndLogged(t *testing.T) {
	t.Parallel()

	cfg, store := liveCfg(t)
	cfg.DispatchTimeout = 30 * time.Minute
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	stateDir := filepath.Dir(store.Path)
	seedInFlightFile(t, stateDir, []map[string]any{{
		"pr":      "acme/widgets#123",
		"tab":     "w2:tC",
		"pane":    "w2:pC",
		"pid":     os.Getpid(),
		"process": "prsync loop",
		"since":   now.Add(-45 * time.Minute).Format(time.RFC3339),
		"token":   "expired-tok",
	}})

	var logBuf bytes.Buffer
	ctx := runlog.WithLogger(context.Background(), slog.New(slog.NewJSONHandler(&logBuf, nil)))
	h := &scriptHerdr{lists: [][]herdr.Agent{{idleAgent("w2:pC", "w2:tC")}}}
	got, err := Run(ctx, h, store, cfg, Request{
		Doc:   scan.Document{PRs: []scan.PR{fixtureEligiblePR()}},
		Clock: &fakeClock{now: now},
	}, now)
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if len(got.Results) != 1 || got.Results[0].Action != ActionDispatched {
		t.Fatalf("results = %+v, want dispatched after expired entry cleared", got.Results)
	}
	if !strings.Contains(logBuf.String(), "in_flight_stale_cleared") || !strings.Contains(logBuf.String(), "timeout") {
		t.Fatalf("log = %q, want in_flight_stale_cleared with timeout", logBuf.String())
	}
}

func seedInFlightFile(t *testing.T, stateDir string, entries []map[string]any) {
	t.Helper()
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(map[string]any{"entries": entries})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stateDir, "in-flight.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestInFlightParallelSkipsHeldPRAndDispatchesFreePR(t *testing.T) {
	t.Parallel()

	checkout := gitRepo(t)
	cfg, store := parallelCfg(t, 2, checkout)
	lease := &fakeLease{guarded: true, status: LeaseStatus{State: "free"}}

	stateDir := filepath.Dir(store.Path)
	seedInFlightFile(t, stateDir, []map[string]any{{
		"pr":      "acme/widgets#1",
		"tab":     "w2:t1",
		"pane":    "w2:p1",
		"pid":     os.Getpid(),
		"process": "prsync dispatch",
		"since":   time.Now().UTC().Format(time.RFC3339),
		"token":   "other-run-tok",
	}})

	h := newConcurrentHerdr()
	h.setStatus("w2:p1", "idle")
	h.setStatus("w2:p2", "idle")

	ctx := WithProbes(context.Background(), Probes{Lease: lease})
	got, err := Run(ctx, h, store, cfg, Request{
		Doc: scan.Document{PRs: []scan.PR{numberedEligiblePR(1), numberedEligiblePR(2)}},
	}, fixtureNow)
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if len(got.Results) != 2 {
		t.Fatalf("results = %+v, want 2", got.Results)
	}
	if got.Results[0].Action != ActionSkippedInFlight || !strings.Contains(got.Results[0].Detail, "prsync dispatch") {
		t.Fatalf("first = %+v, want skipped_in_flight naming prsync dispatch", got.Results[0])
	}
	if got.Results[1].Action != ActionDispatched {
		t.Fatalf("second = %+v, want dispatched", got.Results[1])
	}
}

func TestInFlightDryRunPreviewsWithoutCreatingFiles(t *testing.T) {
	t.Parallel()

	cfg := config.Defaults()
	stateDir := t.TempDir()
	store := FileStore{Path: filepath.Join(stateDir, "state.json")}
	cfg.StateFile = store.Path
	h := &scriptHerdr{lists: [][]herdr.Agent{{idleAgent("w2:pC", "w2:tC")}}}

	got, err := Run(context.Background(), h, store, cfg, Request{
		Doc: scan.Document{PRs: []scan.PR{fixtureEligiblePR()}},
	}, fixtureNow)
	if err != nil {
		t.Fatalf("dry-run Run() error = %v", err)
	}
	if len(got.Results) != 1 || got.Results[0].Action != ActionWouldDispatch {
		t.Fatalf("results = %+v, want would_dispatch", got.Results)
	}
	if _, err := os.Stat(filepath.Join(stateDir, "in-flight.json")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("dry-run created in-flight.json: %v", err)
	}
	if _, err := os.Stat(filepath.Join(stateDir, "in-flight.lock")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("dry-run created in-flight.lock: %v", err)
	}

	seedInFlightFile(t, stateDir, []map[string]any{{
		"pr":      "acme/widgets#123",
		"tab":     "w2:tC",
		"pane":    "w2:pC",
		"pid":     os.Getpid(),
		"process": "prsync loop",
		"since":   time.Now().UTC().Format(time.RFC3339),
		"token":   "live-tok",
	}})
	got2, err := Run(context.Background(), h, store, cfg, Request{
		Doc: scan.Document{PRs: []scan.PR{fixtureEligiblePR()}},
	}, fixtureNow)
	if err != nil {
		t.Fatalf("dry-run preview Run() error = %v", err)
	}
	if len(got2.Results) != 1 || got2.Results[0].Action != ActionSkippedInFlight {
		t.Fatalf("results = %+v, want skipped_in_flight", got2.Results)
	}
}
