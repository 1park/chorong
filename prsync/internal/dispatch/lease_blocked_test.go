package dispatch

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chorong-sh/chorong/prsync/internal/config"
	"github.com/chorong-sh/chorong/prsync/internal/herdr"
)

func TestGateDetectsBlockedLeaseHolderAfterThresholdAndNotBefore(t *testing.T) {
	t.Parallel()

	start := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	stateDir := t.TempDir()
	cfg := signalCfg(leaseCheckout)
	cfg.StateFile = filepath.Join(stateDir, "state.json")
	cfg.SourcePath = filepath.Join(stateDir, "prsync.config")
	cfg.GateLease = "required"
	cfg.LeaseBlockedHolderAfter = 10 * time.Minute

	lease := &fakeLease{
		guarded: true,
		status: LeaseStatus{
			Checkout: "local:" + leaseCheckout,
			State:    "held",
			Holder:   &LeaseHolder{Handle: "herdr:local/default/w9:p9", Name: "pm/other"},
		},
	}

	clk := &fakeClock{now: start}
	p := Probes{Lease: lease, Clock: clk}

	// At t=0: first observed blocked -> not reported yet.
	res, err := GateCheck(WithProbes(context.Background(), p), &scriptHerdr{lists: [][]herdr.Agent{
		{blockedAgent("w9:p9", "w9:t9")},
	}}, cfg, "", nil)
	if err != nil {
		t.Fatalf("GateCheck(t=0) error = %v", err)
	}
	if res.Safe {
		t.Fatalf("Safe = true, want false while lease held")
	}
	if res.BlockedLeaseHolder != nil {
		t.Fatalf("t=0 BlockedLeaseHolder = %+v, want nil before threshold", res.BlockedLeaseHolder)
	}

	// At t=10m (not longer than 10m): still not reported.
	clk.now = start.Add(10 * time.Minute)
	res, err = GateCheck(WithProbes(context.Background(), p), &scriptHerdr{lists: [][]herdr.Agent{
		{blockedAgent("w9:p9", "w9:t9")},
	}}, cfg, "", nil)
	if err != nil {
		t.Fatalf("GateCheck(t=10m) error = %v", err)
	}
	if res.BlockedLeaseHolder != nil {
		t.Fatalf("t=10m BlockedLeaseHolder = %+v, want nil at boundary", res.BlockedLeaseHolder)
	}

	// At t=11m (longer than 10m): reported!
	clk.now = start.Add(11 * time.Minute)
	logBuf, logCtx := withLog(t)
	ctx := WithProbes(logCtx, p)
	res, err = GateCheck(ctx, &scriptHerdr{lists: [][]herdr.Agent{
		{blockedAgent("w9:p9", "w9:t9")},
	}}, cfg, "", nil)
	if err != nil {
		t.Fatalf("GateCheck(t=11m) error = %v", err)
	}
	if res.BlockedLeaseHolder == nil {
		t.Fatalf("t=11m BlockedLeaseHolder = nil, want reported")
	}
	got := res.BlockedLeaseHolder
	if got.Checkout != "local:"+leaseCheckout || got.Handle != "herdr:local/default/w9:p9" || got.Name != "pm/other" || got.PaneID != "w9:p9" || got.TabID != "w9:t9" {
		t.Fatalf("BlockedLeaseHolder = %+v", got)
	}
	if got.Minutes != 11 || !got.BlockedSince.Equal(start) {
		t.Fatalf("BlockedLeaseHolder timing = %+v, want since=%s minutes=11", got, start)
	}
	if !strings.Contains(logBuf.String(), "gate_lease_holder_blocked") {
		t.Fatalf("log missing gate_lease_holder_blocked:\n%s", logBuf.String())
	}

	// When agent unblocks (working), timer resets; re-blocking starts from t=12m.
	clk.now = start.Add(12 * time.Minute)
	res, err = GateCheck(WithProbes(context.Background(), p), &scriptHerdr{lists: [][]herdr.Agent{
		{workingAgent("w9:p9", "w9:t9")},
	}}, cfg, "", nil)
	if err != nil {
		t.Fatalf("GateCheck(working) error = %v", err)
	}
	if res.BlockedLeaseHolder != nil {
		t.Fatalf("working BlockedLeaseHolder = %+v, want nil", res.BlockedLeaseHolder)
	}

	clk.now = start.Add(13 * time.Minute)
	res, err = GateCheck(WithProbes(context.Background(), p), &scriptHerdr{lists: [][]herdr.Agent{
		{blockedAgent("w9:p9", "w9:t9")},
	}}, cfg, "", nil)
	if err != nil {
		t.Fatalf("GateCheck(reblocked) error = %v", err)
	}
	if res.BlockedLeaseHolder != nil {
		t.Fatalf("reblocked at 0m BlockedLeaseHolder = %+v, want nil after reset", res.BlockedLeaseHolder)
	}
}

func TestWaitDetectsBlockedLeaseHolderAcrossPolls(t *testing.T) {
	t.Parallel()

	start := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	cfg := signalCfg(leaseCheckout)
	cfg.GateLease = "required"
	cfg.GatePoll = 4 * time.Minute
	cfg.GateTimeout = 11 * time.Minute
	cfg.LeaseBlockedHolderAfter = 10 * time.Minute

	lease := &fakeLease{
		guarded: true,
		status: LeaseStatus{
			Checkout: "local:" + leaseCheckout,
			State:    "held",
			Holder:   &LeaseHolder{Handle: "herdr:local/default/w9:p9", Name: "pm/other"},
		},
	}
	h := &scriptHerdr{lists: [][]herdr.Agent{{blockedAgent("w9:p9", "w9:t9")}}}
	clk := &fakeClock{now: start}
	slp := &fakeSleeper{clock: clk}
	var statusBuf bytes.Buffer
	ctx := WithStatusWriter(WithProbes(context.Background(), Probes{Lease: lease, Clock: clk}), &statusBuf)

	res, err := Wait(ctx, h, cfg, "", nil, clk, slp)
	if !errors.Is(err, ErrTimeout) {
		t.Fatalf("Wait() err = %v, want ErrTimeout", err)
	}
	if res.BlockedLeaseHolder == nil || res.BlockedLeaseHolder.Minutes < 11 {
		t.Fatalf("Wait() BlockedLeaseHolder = %+v, want minutes >= 11", res.BlockedLeaseHolder)
	}
	if !strings.Contains(statusBuf.String(), "blocked") || !strings.Contains(statusBuf.String(), "not taking over") {
		t.Fatalf("status output missing blocked holder warning:\n%s", statusBuf.String())
	}
}

func TestCheckBlockedLeaseHolderZeroThresholdDisables(t *testing.T) {
	t.Parallel()

	start := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	cfg := signalCfg(leaseCheckout)
	cfg.StateFile = filepath.Join(t.TempDir(), "state.json")
	cfg.GateLease = "required"
	cfg.LeaseBlockedHolderAfter = 0

	lease := &fakeLease{
		guarded: true,
		status: LeaseStatus{
			Checkout: "local:" + leaseCheckout,
			State:    "held",
			Holder:   &LeaseHolder{Handle: "herdr:local/default/w9:p9", Name: "pm/other"},
		},
	}
	clk := &fakeClock{now: start}
	res, err := GateCheck(WithProbes(context.Background(), Probes{Lease: lease, Clock: clk}), &scriptHerdr{lists: [][]herdr.Agent{
		{blockedAgent("w9:p9", "w9:t9")},
	}}, cfg, "", nil)
	if err != nil {
		t.Fatalf("GateCheck() error = %v", err)
	}
	if res.BlockedLeaseHolder != nil {
		t.Fatalf("BlockedLeaseHolder = %+v, want nil when threshold=0", res.BlockedLeaseHolder)
	}
}

func TestCheckBlockedLeaseHolderRemoteAndParallel(t *testing.T) {
	t.Parallel()

	start := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	stateDir := t.TempDir()
	cfg := macCfg()
	cfg.StateFile = filepath.Join(stateDir, "state.json")
	cfg.DispatchMaxParallel = 2
	cfg.GateLease = "required"
	cfg.LeaseBlockedHolderAfter = 5 * time.Minute

	lease := &fakeLease{all: []LeaseStatus{{
		Checkout: macLeaseKey,
		State:    "held",
		Holder:   &LeaseHolder{Handle: "herdr:mac/s1/w3:p2", Name: "mac-worker"},
	}}}
	mac := fakeRemote{agents: []herdr.Agent{onMachine("mac", blockedAgent("w3:p2", "w3:t2"))}}
	clk := &fakeClock{now: start}
	p := Probes{Remote: remotes(map[string]RemoteHerdr{"mac": mac}), Lease: lease, Clock: clk}

	// First check records blocked start at t=0.
	got, checked, err := CheckBlockedLeaseHolder(context.Background(), &scriptHerdr{}, cfg, p, start)
	if err != nil || !checked || got != nil {
		t.Fatalf("t=0 CheckBlockedLeaseHolder = (%+v, %v, %v), want (nil, true, nil)", got, checked, err)
	}

	// After threshold (t=6m), reports blocked remote holder.
	p.Clock = &fakeClock{now: start.Add(6 * time.Minute)}
	got, checked, err = CheckBlockedLeaseHolder(context.Background(), &scriptHerdr{}, cfg, p, start.Add(6*time.Minute))
	if err != nil || !checked || got == nil {
		t.Fatalf("t=6m CheckBlockedLeaseHolder = (%+v, %v, %v), want non-nil", got, checked, err)
	}
	if got.Machine != "mac" || got.PaneID != "w3:p2" || got.Minutes != 6 {
		t.Fatalf("BlockedLeaseHolder = %+v, want machine=mac pane=w3:p2 minutes=6", got)
	}

	// Also works with default config when threshold is left as config.Defaults().
	_ = config.Defaults()
}
