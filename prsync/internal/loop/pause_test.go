package loop

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chorong-sh/chorong/prsync/internal/config"
	"github.com/chorong-sh/chorong/prsync/internal/dispatch"
)

func TestLoopQuietPauseHeartbeatAndDoctor(t *testing.T) {
	t.Parallel()

	cfg := testCfg(t, "quiet.config")
	cfg.LoopQuietPause = 5 * time.Minute
	clk := &fakeClock{now: time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)}
	slp := &fakeSleeper{clock: clk}
	stateDir := filepath.Dir(cfg.StateFile)
	hbPath := HeartbeatPath(stateDir, cfg.SourcePath)

	var (
		pauseHB     Heartbeat
		pauseReport StatusReport
		round2HB    Heartbeat
	)
	slp.after = func(time.Duration) {
		hb, ok, err := ReadHeartbeat(hbPath)
		if err != nil || !ok {
			t.Fatalf("ReadHeartbeat during quiet pause = %+v, %v, %v", hb, ok, err)
		}
		pauseHB = hb
		// Inspect at pause start (before fakeSleeper advanced clock) using hb.UpdatedAt.
		pauseReport = Inspect(stateDir, cfg.SourcePath, true, hb.UpdatedAt, DefaultStaleAfter, func(pid int) bool { return pid == hb.PID })
	}

	runner := RoundFunc(func(_ context.Context, _ config.Config, round int) RoundResult {
		switch round {
		case 1:
			// Nothing dispatched -> triggers quiet pause.
			return RoundResult{
				Scanned: 2,
				Dispatch: dispatch.Document{
					Results: []dispatch.Item{
						{Repo: "acme/widgets", Number: 123, Action: dispatch.ActionSkippedDeduped},
					},
				},
			}
		case 2:
			hb, _, _ := ReadHeartbeat(hbPath)
			round2HB = hb
			// Dispatched work -> no quiet pause before round 3.
			return RoundResult{
				Scanned: 2,
				Dispatch: dispatch.Document{
					Results: []dispatch.Item{
						{Repo: "acme/widgets", Number: 123, Action: dispatch.ActionDispatched},
					},
				},
			}
		default:
			return RoundResult{Scanned: 2}
		}
	})

	err := Run(context.Background(), cfg, runner, Options{
		MaxRounds:         3,
		Pause:             0,
		HeartbeatInterval: time.Hour,
		Clock:             clk,
		Sleeper:           slp,
	})
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if len(slp.sleeps) != 1 || slp.sleeps[0] != 5*time.Minute {
		t.Fatalf("sleeps = %v, want [5m] (quiet after round 1, none after dispatched round 2)", slp.sleeps)
	}
	if pauseHB.State != StatePaused || pauseHB.PauseKind != PauseKindQuiet || pauseHB.PauseReason != "quiet (no dispatches)" || pauseHB.PausedUntil.IsZero() {
		t.Fatalf("quiet pause heartbeat = %+v", pauseHB)
	}
	if pauseReport.State != StateRunning || pauseReport.PauseKind != PauseKindQuiet || pauseReport.PauseReason != "quiet (no dispatches)" {
		t.Fatalf("doctor Inspect during quiet pause = %+v", pauseReport)
	}
	for _, want := range []string{"paused", "pause=quiet", `pause_reason="quiet (no dispatches)"`, "paused_until="} {
		if !strings.Contains(pauseReport.Detail, want) {
			t.Fatalf("doctor detail = %q, missing %q", pauseReport.Detail, want)
		}
	}
	if round2HB.State != "running" || round2HB.PauseKind != "" || round2HB.PauseReason != "" || !round2HB.PausedUntil.IsZero() {
		t.Fatalf("round 2 heartbeat did not clear pause fields: %+v", round2HB)
	}
}

func TestLoopRateLimitPauseHeartbeatAndDoctor(t *testing.T) {
	t.Parallel()

	t.Run("pauses until reset when reset exceeds floor", func(t *testing.T) {
		t.Parallel()
		cfg := testCfg(t, "rl-reset.config")
		cfg.LoopRateLimitPause = 5 * time.Minute
		start := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
		resetAt := start.Add(18 * time.Minute)
		clk := &fakeClock{now: start}
		slp := &fakeSleeper{clock: clk}
		stateDir := filepath.Dir(cfg.StateFile)
		hbPath := HeartbeatPath(stateDir, cfg.SourcePath)

		var (
			pauseHB     Heartbeat
			pauseReport StatusReport
		)
		slp.after = func(time.Duration) {
			hb, ok, err := ReadHeartbeat(hbPath)
			if err != nil || !ok {
				t.Fatalf("ReadHeartbeat = %+v, %v, %v", hb, ok, err)
			}
			pauseHB = hb
			pauseReport = Inspect(stateDir, cfg.SourcePath, true, hb.UpdatedAt, DefaultStaleAfter, func(pid int) bool { return pid == hb.PID })
		}

		runner := RoundFunc(func(_ context.Context, _ config.Config, round int) RoundResult {
			if round == 1 {
				return RoundResult{
					RateLimited:    true,
					RateLimitReset: resetAt,
					Err:            "GitHub rate limit; retry later",
				}
			}
			return RoundResult{
				Dispatch: dispatch.Document{
					Results: []dispatch.Item{{Repo: "acme/widgets", Number: 1, Action: dispatch.ActionDispatched}},
				},
			}
		})

		if err := Run(context.Background(), cfg, runner, Options{
			MaxRounds:         2,
			HeartbeatInterval: time.Hour,
			Clock:             clk,
			Sleeper:           slp,
		}); err != nil {
			t.Fatalf("Run() error = %v", err)
		}
		if len(slp.sleeps) != 1 || slp.sleeps[0] != 18*time.Minute {
			t.Fatalf("sleeps = %v, want [18m]", slp.sleeps)
		}
		if pauseHB.State != StatePaused || pauseHB.PauseKind != PauseKindRateLimit || !pauseHB.PausedUntil.Equal(resetAt) {
			t.Fatalf("rate-limit heartbeat = %+v, want paused_until=%s", pauseHB, resetAt.Format(time.RFC3339))
		}
		if pauseReport.State != StateRunning || pauseReport.PauseKind != PauseKindRateLimit {
			t.Fatalf("doctor Inspect = %+v", pauseReport)
		}
		for _, want := range []string{"paused", "pause=ratelimit", "github rate limit", "paused_until=" + resetAt.Format(time.RFC3339)} {
			if !strings.Contains(pauseReport.Detail, want) {
				t.Fatalf("doctor detail = %q, missing %q", pauseReport.Detail, want)
			}
		}
	})

	t.Run("uses loop_ratelimit_pause floor when reset is sooner than floor", func(t *testing.T) {
		t.Parallel()
		cfg := testCfg(t, "rl-floor-sooner.config")
		cfg.LoopRateLimitPause = 5 * time.Minute
		start := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
		clk := &fakeClock{now: start}
		slp := &fakeSleeper{clock: clk}

		runner := RoundFunc(func(_ context.Context, _ config.Config, round int) RoundResult {
			if round == 1 {
				return RoundResult{
					RateLimited:    true,
					RateLimitReset: start.Add(2 * time.Minute),
					Err:            "GitHub rate limit; retry later",
				}
			}
			return RoundResult{}
		})

		if err := Run(context.Background(), cfg, runner, Options{
			MaxRounds:         2,
			HeartbeatInterval: time.Hour,
			Clock:             clk,
			Sleeper:           slp,
		}); err != nil {
			t.Fatalf("Run() error = %v", err)
		}
		if len(slp.sleeps) != 1 || slp.sleeps[0] != 5*time.Minute {
			t.Fatalf("sleeps = %v, want [5m] floor", slp.sleeps)
		}
	})

	t.Run("uses loop_ratelimit_pause floor when reset time is unknown", func(t *testing.T) {
		t.Parallel()
		cfg := testCfg(t, "rl-floor-unknown.config")
		cfg.LoopRateLimitPause = 7 * time.Minute
		start := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
		clk := &fakeClock{now: start}
		slp := &fakeSleeper{clock: clk}
		stateDir := filepath.Dir(cfg.StateFile)
		hbPath := HeartbeatPath(stateDir, cfg.SourcePath)

		var pauseHB Heartbeat
		slp.after = func(time.Duration) {
			hb, _, _ := ReadHeartbeat(hbPath)
			pauseHB = hb
		}

		runner := RoundFunc(func(_ context.Context, _ config.Config, round int) RoundResult {
			if round == 1 {
				return RoundResult{
					RateLimited: true,
					Err:         "GitHub rate limit; retry later",
				}
			}
			return RoundResult{}
		})

		if err := Run(context.Background(), cfg, runner, Options{
			MaxRounds:         2,
			HeartbeatInterval: time.Hour,
			Clock:             clk,
			Sleeper:           slp,
		}); err != nil {
			t.Fatalf("Run() error = %v", err)
		}
		if len(slp.sleeps) != 1 || slp.sleeps[0] != 7*time.Minute {
			t.Fatalf("sleeps = %v, want [7m] floor", slp.sleeps)
		}
		if pauseHB.State != StatePaused || pauseHB.PauseKind != PauseKindRateLimit || pauseHB.PauseReason != "github rate limit" || !pauseHB.PausedUntil.Equal(start.Add(7*time.Minute)) {
			t.Fatalf("unknown-reset heartbeat = %+v", pauseHB)
		}
	})
}

func TestLoopBlockedLeaseHolderHeartbeatAndDoctor(t *testing.T) {
	t.Parallel()

	cfg := testCfg(t, "blocked-holder.config")
	cfg.LoopQuietPause = time.Minute
	start := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	clk := &fakeClock{now: start}
	slp := &fakeSleeper{clock: clk}
	stateDir := filepath.Dir(cfg.StateFile)
	hbPath := HeartbeatPath(stateDir, cfg.SourcePath)

	var round1Report, round2Report StatusReport
	sleepCount := 0
	slp.after = func(time.Duration) {
		sleepCount++
		hb, ok, err := ReadHeartbeat(hbPath)
		if err != nil || !ok {
			t.Fatalf("ReadHeartbeat = %+v, %v, %v", hb, ok, err)
		}
		rep := Inspect(stateDir, cfg.SourcePath, true, hb.UpdatedAt, DefaultStaleAfter, func(pid int) bool { return pid == hb.PID })
		switch sleepCount {
		case 1:
			round1Report = rep
		case 2:
			round2Report = rep
		}
	}

	runner := RoundFunc(func(_ context.Context, _ config.Config, round int) RoundResult {
		if round == 1 {
			return RoundResult{
				BlockedLeaseHolder: &dispatch.BlockedLeaseHolder{
					Checkout:     "local:/src/repo",
					Handle:       "herdr:local/default/w9:p9",
					Name:         "pm/other",
					PaneID:       "w9:p9",
					BlockedSince: start.Add(-12 * time.Minute),
					BlockedFor:   "12m0s",
					Minutes:      12,
				},
			}
		}
		return RoundResult{}
	})

	if err := Run(context.Background(), cfg, runner, Options{
		MaxRounds:         3,
		HeartbeatInterval: time.Hour,
		Clock:             clk,
		Sleeper:           slp,
	}); err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if round1Report.BlockedLeaseHolder == nil || !strings.Contains(round1Report.Detail, `blocked_lease_holder="pm/other" (12m0s)`) {
		t.Fatalf("round 1 doctor report = %+v", round1Report)
	}
	if round2Report.BlockedLeaseHolder != nil {
		t.Fatalf("round 2 doctor report still has cleared BlockedLeaseHolder = %+v", round2Report.BlockedLeaseHolder)
	}
}
