package dispatch

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/chorong-sh/chorong/prsync/internal/config"
	"github.com/chorong-sh/chorong/prsync/internal/herdr"
	"github.com/chorong-sh/chorong/prsync/internal/runlog"
	"github.com/google/renameio/v2"
)

// BlockedLeaseHolder describes an agentbus workdir lease holder whose agent
// has remained in herdr status "blocked" longer than lease_blocked_holder_after.
type BlockedLeaseHolder struct {
	Checkout     string    `json:"checkout"`
	Handle       string    `json:"handle,omitempty"`
	Name         string    `json:"name,omitempty"`
	Machine      string    `json:"machine,omitempty"`
	PaneID       string    `json:"pane_id,omitempty"` //nolint:tagliatelle // outbound contract
	TabID        string    `json:"tab_id,omitempty"`  //nolint:tagliatelle // outbound contract
	BlockedSince time.Time `json:"blocked_since"`     //nolint:tagliatelle // outbound contract
	BlockedFor   string    `json:"blocked_for"`       //nolint:tagliatelle // outbound contract
	Minutes      int       `json:"minutes"`
}

// LeaseBlockedStatePath returns the per-config lease-blocked-holder timestamp
// state path in stateDir.
func LeaseBlockedStatePath(stateDir, configPath string) string {
	return filepath.Join(stateDir, "lease-blocked"+leaseBlockedConfigSuffix(configPath)+".json")
}

func leaseBlockedConfigSuffix(configPath string) string {
	trimmed := strings.TrimSpace(configPath)
	if trimmed == "" {
		return ""
	}
	if abs, err := filepath.Abs(trimmed); err == nil {
		trimmed = abs
	}
	sum := sha256.Sum256([]byte(trimmed))
	return "-" + hex.EncodeToString(sum[:6])
}

func resolvedStateDir(cfg config.Config) string {
	if cfg.StateFile == "" || strings.HasPrefix(cfg.StateFile, "~") {
		return ""
	}
	return filepath.Dir(cfg.StateFile)
}

type leaseBlockedTracker struct {
	path  string
	since map[string]time.Time
}

func loadLeaseBlockedTracker(path string) (*leaseBlockedTracker, error) {
	tr := &leaseBlockedTracker{
		path:  path,
		since: make(map[string]time.Time),
	}
	if path == "" {
		return tr, nil
	}
	data, err := os.ReadFile(path) //nolint:gosec // lease-blocked state path inside configured state dir
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return tr, nil
		}
		return tr, fmt.Errorf("read lease-blocked state: %w", err)
	}
	if len(data) == 0 {
		return tr, nil
	}
	var loaded map[string]time.Time
	if err := json.Unmarshal(data, &loaded); err != nil {
		return tr, fmt.Errorf("decode lease-blocked state: %w", err)
	}
	for k, v := range loaded {
		if !v.IsZero() {
			tr.since[k] = v.UTC()
		}
	}
	return tr, nil
}

func (t *leaseBlockedTracker) save() error {
	if t == nil || t.path == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(t.path), 0o700); err != nil {
		return fmt.Errorf("create lease-blocked state dir: %w", err)
	}
	data, err := json.MarshalIndent(t.since, "", "  ")
	if err != nil {
		return fmt.Errorf("encode lease-blocked state: %w", err)
	}
	data = append(data, '\n')
	if err := renameio.WriteFile(t.path, data, 0o600); err != nil {
		return fmt.Errorf("write lease-blocked state: %w", err)
	}
	return nil
}

func (t *leaseBlockedTracker) clearCheckout(checkout, keepHandle string) bool {
	if t == nil || len(t.since) == 0 {
		return false
	}
	prefix := checkout + "\x00"
	keepKey := prefix + keepHandle
	changed := false
	for k := range t.since {
		if strings.HasPrefix(k, prefix) && (keepHandle == "" || k != keepKey) {
			delete(t.since, k)
			changed = true
		}
	}
	return changed
}

func leaseBlockedKey(checkout, handle string) string {
	return checkout + "\x00" + handle
}

// holderTarget parses a LeaseHolder handle into its herdr machine (empty for
// local) and pane ID. User and job handles return ok=false.
func holderTarget(holder *LeaseHolder) (machine, paneID string, ok bool) {
	if holder == nil {
		return "", "", false
	}
	handle := strings.TrimSpace(holder.Handle)
	if handle == "" || handle == "user" || strings.HasPrefix(handle, "job:") {
		return "", "", false
	}
	if rest, hasHerdr := strings.CutPrefix(handle, "herdr:"); hasHerdr {
		m, rest2, ok1 := strings.Cut(rest, "/")
		session, pane, ok2 := strings.Cut(rest2, "/")
		if !ok1 || !ok2 || m == "" || session == "" || pane == "" {
			return "", "", false
		}
		if m == "local" {
			m = ""
		}
		return m, pane, true
	}
	return "", handle, true
}

func leaseCheckoutKey(policy gatePolicy, st LeaseStatus) string {
	if st.Checkout != "" {
		return st.Checkout
	}
	if policy.leaseKey != "" {
		return policy.leaseKey
	}
	return policy.checkout
}

func (s *snapshotProbes) agentsForMachine(ctx context.Context, h Herdr, machine string) ([]herdr.Agent, bool) {
	if machine == "" {
		if s.localAgentsOK {
			return s.localAgents, s.localAgentsErr == nil
		}
		s.localAgentsOK = true
		if h == nil {
			s.localAgentsErr = errors.New("nil herdr")
			return nil, false
		}
		s.localAgents, s.localAgentsErr = h.AgentList(ctx)
		return s.localAgents, s.localAgentsErr == nil
	}
	if res, ok := s.remoteAgentsCache[machine]; ok {
		return res.agents, res.err == nil
	}
	if s.remoteAgentsCache == nil {
		s.remoteAgentsCache = make(map[string]remoteAgentList)
	}
	var res remoteAgentList
	if s.Remote == nil {
		res.err = fmt.Errorf("no herdr client for machine %s", machine)
	} else {
		client := s.Remote(machine)
		if client == nil {
			res.err = fmt.Errorf("no herdr client for machine %s", machine)
		} else {
			res.agents, res.err = client.AgentList(ctx)
			for i := range res.agents {
				res.agents[i].Machine = machine
			}
		}
	}
	s.remoteAgentsCache[machine] = res
	return res.agents, res.err == nil
}

func findAgentForTarget(agents []herdr.Agent, machine, paneID string) (herdr.Agent, bool) {
	for _, a := range agents {
		if a.Machine == machine && a.PaneID == paneID {
			return a, true
		}
	}
	return herdr.Agent{}, false
}

func (s *snapshotProbes) evaluateBlockedLeaseHolder(
	ctx context.Context,
	h Herdr,
	policy gatePolicy,
	lease leaseVerdict,
	now time.Time,
) *BlockedLeaseHolder {
	if !lease.read || policy.blockedHolderAfter <= 0 {
		return nil
	}
	st := lease.status
	checkoutKey := leaseCheckoutKey(policy, st)
	if checkoutKey == "" {
		return nil
	}
	clearAll := func() {
		clearBlockedLeaseInRun(s.run, checkoutKey, "")
		clearBlockedLeaseOnDisk(ctx, policy, checkoutKey, "")
	}
	if (st.State != "held" && st.State != "releasing") || st.Holder == nil {
		clearAll()
		return nil
	}
	machine, paneID, ok := holderTarget(st.Holder)
	if !ok {
		clearAll()
		return nil
	}
	machineAgents, listed := s.agentsForMachine(ctx, h, machine)
	if !listed {
		return nil
	}
	agent, found := findAgentForTarget(machineAgents, machine, paneID)
	if !found || agent.AgentStatus != SignalBlocked {
		clearAll()
		return nil
	}

	now = now.UTC()
	handle := strings.TrimSpace(st.Holder.Handle)
	since := recordBlockedLeaseHolder(ctx, s.run, policy, checkoutKey, handle, now)
	elapsed := now.Sub(since)
	if elapsed <= policy.blockedHolderAfter {
		return nil
	}
	mins := int(elapsed / time.Minute)
	out := &BlockedLeaseHolder{
		Checkout:     checkoutKey,
		Handle:       handle,
		Name:         st.Holder.Name,
		Machine:      machine,
		PaneID:       agent.PaneID,
		TabID:        agent.TabID,
		BlockedSince: since,
		BlockedFor:   elapsed.Round(time.Second).String(),
		Minutes:      mins,
	}
	warnBlockedLeaseHolder(ctx, s.run, out)
	return out
}

func clearBlockedLeaseInRun(run *gateRun, checkoutKey, keepHandle string) {
	if run == nil || len(run.blockedLeaseSince) == 0 {
		return
	}
	prefix := checkoutKey + "\x00"
	keepKey := prefix + keepHandle
	for k := range run.blockedLeaseSince {
		if strings.HasPrefix(k, prefix) && (keepHandle == "" || k != keepKey) {
			delete(run.blockedLeaseSince, k)
		}
	}
}

func clearBlockedLeaseOnDisk(ctx context.Context, policy gatePolicy, checkoutKey, keepHandle string) {
	if policy.stateDir == "" {
		return
	}
	path := LeaseBlockedStatePath(policy.stateDir, policy.configPath)
	tr, err := loadLeaseBlockedTracker(path)
	if err != nil {
		runlog.FromContext(ctx).Warn("lease_blocked_state_load", "error", err.Error())
		return
	}
	if tr.clearCheckout(checkoutKey, keepHandle) {
		if err := tr.save(); err != nil {
			runlog.FromContext(ctx).Warn("lease_blocked_state_save", "error", err.Error())
		}
	}
}

func recordBlockedLeaseHolder(ctx context.Context, run *gateRun, policy gatePolicy, checkoutKey, handle string, now time.Time) time.Time {
	key := leaseBlockedKey(checkoutKey, handle)
	clearBlockedLeaseInRun(run, checkoutKey, handle)
	if run != nil {
		if since, ok := run.blockedLeaseSince[key]; ok {
			return since
		}
	}

	since := now
	var tr *leaseBlockedTracker
	diskChanged := false
	if policy.stateDir != "" {
		path := LeaseBlockedStatePath(policy.stateDir, policy.configPath)
		loaded, err := loadLeaseBlockedTracker(path)
		if err != nil {
			runlog.FromContext(ctx).Warn("lease_blocked_state_load", "error", err.Error())
		} else {
			tr = loaded
			if tr.clearCheckout(checkoutKey, handle) {
				diskChanged = true
			}
			if prev, ok := tr.since[key]; ok && !prev.IsZero() && !prev.After(now) {
				since = prev
			} else {
				tr.since[key] = now
				diskChanged = true
			}
		}
	}
	if tr != nil && diskChanged {
		if err := tr.save(); err != nil {
			runlog.FromContext(ctx).Warn("lease_blocked_state_save", "error", err.Error())
		}
	}
	if run != nil {
		if run.blockedLeaseSince == nil {
			run.blockedLeaseSince = make(map[string]time.Time)
		}
		run.blockedLeaseSince[key] = since
	}
	return since
}

func warnBlockedLeaseHolder(ctx context.Context, run *gateRun, b *BlockedLeaseHolder) {
	if b == nil {
		return
	}
	key := leaseBlockedKey(b.Checkout, b.Handle)
	if run != nil {
		if _, ok := run.warnedBlockedHolder[key]; ok {
			return
		}
		if run.warnedBlockedHolder == nil {
			run.warnedBlockedHolder = make(map[string]struct{})
		}
		run.warnedBlockedHolder[key] = struct{}{}
	}
	runlog.FromContext(ctx).Warn("gate_lease_holder_blocked",
		"checkout", b.Checkout,
		"handle", b.Handle,
		"name", b.Name,
		"pane_id", b.PaneID,
		"tab_id", b.TabID,
		"machine", b.Machine,
		"blocked_since", b.BlockedSince.Format(time.RFC3339),
		"blocked_for", b.BlockedFor,
	)
	writeStatus(ctx, blockedLeaseHolderSummary(b))
}

func blockedLeaseHolderSummary(b *BlockedLeaseHolder) string {
	who := b.Name
	if who == "" {
		who = b.Handle
	}
	pane := b.PaneID
	if b.Machine != "" && pane != "" {
		pane = b.PaneID + "@" + b.Machine
	}
	if pane != "" && pane != who {
		who = fmt.Sprintf("%s (pane %s)", who, pane)
	}
	return fmt.Sprintf("lease holder %s on %s has been blocked for %s (not taking over)", who, b.Checkout, b.BlockedFor)
}

// CheckBlockedLeaseHolder evaluates the configured checkout's workdir lease
// and reports whether its holder's agent has been blocked longer than
// cfg.LeaseBlockedHolderAfter. checked is true when the lease was read.
func CheckBlockedLeaseHolder(ctx context.Context, h Herdr, cfg config.Config, probes Probes, now time.Time) (holder *BlockedLeaseHolder, checked bool, err error) {
	if cfg.GateLease == "off" || cfg.LeaseBlockedHolderAfter <= 0 || probes.Lease == nil {
		return nil, false, nil
	}
	if probes.Clock != nil {
		now = probes.Clock.Now()
	} else if now.IsZero() {
		now = time.Now()
	}

	if cfg.Checkout == "" && cfg.GateMachine() == "" {
		cfg.Checkout = CheckoutOfRepos(cfg.Repos)
		if cfg.Checkout == "" {
			cfg.Checkout = cfg.OpenTabCwd(config.LocalMachine)
		}
	}
	policy := gatePolicyFrom(cfg, "", nil)
	if policy.checkout == "" {
		return nil, false, nil
	}

	run := &gateRun{roundStart: now}
	sp := &snapshotProbes{Probes: probes, run: run, jobs: make(map[string]struct{})}

	var st LeaseStatus
	if policy.machine != "" {
		all, err := probes.Lease.All(ctx)
		if err != nil {
			return nil, false, nil
		}
		var found bool
		for _, entry := range all {
			if entry.Checkout == policy.leaseKey {
				st = entry
				found = true
				break
			}
		}
		if !found {
			return nil, false, nil
		}
	} else {
		guarded, err := probes.Lease.Guarded(ctx, policy.checkout)
		if err != nil || !guarded {
			return nil, false, nil
		}
		st, err = probes.Lease.Status(ctx, policy.checkout)
		if err != nil {
			return nil, false, nil
		}
	}

	verdict := leaseVerdict{read: true, free: st.State == "free", status: st}
	return sp.evaluateBlockedLeaseHolder(ctx, h, policy, verdict, now), true, nil
}
