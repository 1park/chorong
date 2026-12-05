package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/chorong-sh/chorong/prsync/internal/config"
	"github.com/chorong-sh/chorong/prsync/internal/runlog"
	"github.com/chorong-sh/chorong/prsync/internal/scan"
	"github.com/google/renameio/v2"
	"golang.org/x/sys/unix"
)

const (
	inFlightFileName = "in-flight.json"
	inFlightLockName = "in-flight.lock"
)

var inFlightTokenSeq atomic.Uint64

// InFlightEntry records an active PR/tab dispatch held by a prsync process.
type InFlightEntry struct {
	PR      string    `json:"pr"`
	Tab     string    `json:"tab,omitempty"`
	Pane    string    `json:"pane,omitempty"`
	PID     int       `json:"pid"`
	Process string    `json:"process,omitempty"`
	Since   time.Time `json:"since"`
	Token   string    `json:"token"`
}

// InFlightRegistry coordinates cross-process active dispatches so two prsync
// processes never dispatch to the same PR or tab simultaneously.
type InFlightRegistry interface {
	TryAcquire(ctx context.Context, pr, tab, pane string) (acquired bool, holder InFlightEntry, err error)
	UpdateTab(ctx context.Context, pr, tab, pane string) error
	Release(ctx context.Context, pr string) error
	ReleaseAll(ctx context.Context) error
	Check(ctx context.Context, pr, tab, pane string) (busy bool, holder InFlightEntry, err error)
}

type inFlightDoc struct {
	Entries []InFlightEntry `json:"entries"`
}

// FileInFlightRegistry persists active dispatches in <stateDir>/in-flight.json
// protected by an exclusive advisory flock on <stateDir>/in-flight.lock.
type FileInFlightRegistry struct {
	StateDir string
	Timeout  time.Duration
	Process  string
	Token    string
	Clock    Clock
	IsAlive  func(pid int) bool
}

// NewFileInFlightRegistry builds a FileInFlightRegistry for stateDir.
func NewFileInFlightRegistry(stateDir string, timeout time.Duration, process string, clock Clock, isAlive func(int) bool) *FileInFlightRegistry {
	if process == "" {
		process = "prsync"
	}
	if clock == nil {
		clock = realClock{}
	}
	if isAlive == nil {
		isAlive = processAlive
	}
	seq := inFlightTokenSeq.Add(1)
	return &FileInFlightRegistry{
		StateDir: stateDir,
		Timeout:  timeout,
		Process:  process,
		Token:    fmt.Sprintf("%d-%d-%d", os.Getpid(), time.Now().UnixNano(), seq),
		Clock:    clock,
		IsAlive:  isAlive,
	}
}

func (r *FileInFlightRegistry) filePath() string {
	return filepath.Join(r.StateDir, inFlightFileName)
}

func (r *FileInFlightRegistry) lockPath() string {
	return filepath.Join(r.StateDir, inFlightLockName)
}

// TryAcquire clears any stale entries (dead PID or older than Timeout), checks
// whether pr, tab, or pane is already held, and records a new entry if free.
func (r *FileInFlightRegistry) TryAcquire(ctx context.Context, pr, tab, pane string) (bool, InFlightEntry, error) {
	var (
		acquired bool
		holder   InFlightEntry
	)
	err := r.withLock(func() error {
		entries, loadErr := r.loadEntries(ctx)
		if loadErr != nil {
			return loadErr
		}
		now := r.Clock.Now().UTC()
		kept, changed := r.reapStale(ctx, entries, now)
		if conflict, ok := findInFlightConflict(kept, pr, tab, pane); ok {
			if changed {
				if saveErr := r.saveEntries(kept); saveErr != nil {
					return saveErr
				}
			}
			holder = conflict
			return nil
		}
		kept = append(kept, InFlightEntry{
			PR:      pr,
			Tab:     tab,
			Pane:    pane,
			PID:     os.Getpid(),
			Process: r.Process,
			Since:   now,
			Token:   r.Token,
		})
		if saveErr := r.saveEntries(kept); saveErr != nil {
			return saveErr
		}
		acquired = true
		return nil
	})
	return acquired, holder, err
}

// UpdateTab updates the tab and pane recorded for this run's PR entry after
// open_missing_tabs creates a new tab.
func (r *FileInFlightRegistry) UpdateTab(ctx context.Context, pr, tab, pane string) error {
	return r.withLock(func() error {
		entries, err := r.loadEntries(ctx)
		if err != nil {
			return err
		}
		updated := false
		for i := range entries {
			if entries[i].PR == pr && entries[i].Token == r.Token {
				entries[i].Tab = tab
				entries[i].Pane = pane
				updated = true
			}
		}
		if !updated {
			return nil
		}
		return r.saveEntries(entries)
	})
}

// Release removes this run's entry for pr.
func (r *FileInFlightRegistry) Release(ctx context.Context, pr string) error {
	return r.withLock(func() error {
		entries, err := r.loadEntries(ctx)
		if err != nil {
			return err
		}
		kept := make([]InFlightEntry, 0, len(entries))
		changed := false
		for _, e := range entries {
			if e.PR == pr && e.Token == r.Token {
				changed = true
				continue
			}
			kept = append(kept, e)
		}
		if !changed {
			return nil
		}
		return r.saveEntries(kept)
	})
}

// ReleaseAll removes any remaining entries owned by this run's Token.
func (r *FileInFlightRegistry) ReleaseAll(ctx context.Context) error {
	if _, err := os.Stat(r.filePath()); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return r.withLock(func() error {
		entries, err := r.loadEntries(ctx)
		if err != nil {
			return err
		}
		kept := make([]InFlightEntry, 0, len(entries))
		changed := false
		for _, e := range entries {
			if e.Token == r.Token {
				changed = true
				continue
			}
			kept = append(kept, e)
		}
		if !changed {
			return nil
		}
		return r.saveEntries(kept)
	})
}

// Check inspects the registry read-only (never creating or modifying files) for
// dry-run previews.
func (r *FileInFlightRegistry) Check(ctx context.Context, pr, tab, pane string) (bool, InFlightEntry, error) {
	if _, err := os.Stat(r.filePath()); errors.Is(err, fs.ErrNotExist) {
		return false, InFlightEntry{}, nil
	}
	entries, err := r.loadEntries(ctx)
	if err != nil {
		return false, InFlightEntry{}, err
	}
	now := r.Clock.Now().UTC()
	var live []InFlightEntry
	for _, e := range entries {
		if r.staleReason(e, now) != "" {
			continue
		}
		live = append(live, e)
	}
	if conflict, ok := findInFlightConflict(live, pr, tab, pane); ok {
		return true, conflict, nil
	}
	return false, InFlightEntry{}, nil
}

func (r *FileInFlightRegistry) withLock(fn func() error) error {
	if err := os.MkdirAll(r.StateDir, 0o700); err != nil {
		return fmt.Errorf("create in-flight state dir: %w", err)
	}
	f, err := os.OpenFile(r.lockPath(), os.O_CREATE|os.O_RDWR, 0o600) //nolint:gosec // lock path inside state dir
	if err != nil {
		return fmt.Errorf("open in-flight lock: %w", err)
	}
	defer func() { _ = f.Close() }()
	for {
		err := unix.Flock(int(f.Fd()), unix.LOCK_EX) //nolint:gosec // G115: file descriptor fits in int
		if err == nil {
			break
		}
		if errors.Is(err, unix.EINTR) {
			continue
		}
		return fmt.Errorf("lock in-flight registry: %w", err)
	}
	defer func() {
		_ = unix.Flock(int(f.Fd()), unix.LOCK_UN) //nolint:gosec // G115: file descriptor fits in int
	}()
	return fn()
}

func (r *FileInFlightRegistry) loadEntries(ctx context.Context) ([]InFlightEntry, error) {
	data, err := os.ReadFile(r.filePath()) //nolint:gosec // in-flight path inside state dir
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("read in-flight registry: %w", err)
	}
	if strings.TrimSpace(string(data)) == "" {
		return nil, nil
	}
	var doc inFlightDoc
	if err := json.Unmarshal(data, &doc); err != nil {
		runlog.FromContext(ctx).Warn("in_flight_corrupt_reset", "path", r.filePath(), "error", err.Error())
		return nil, nil
	}
	return doc.Entries, nil
}

func (r *FileInFlightRegistry) saveEntries(entries []InFlightEntry) error {
	if len(entries) == 0 {
		if err := os.Remove(r.filePath()); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("remove empty in-flight registry: %w", err)
		}
		return nil
	}
	data, err := json.MarshalIndent(inFlightDoc{Entries: entries}, "", "  ")
	if err != nil {
		return fmt.Errorf("encode in-flight registry: %w", err)
	}
	data = append(data, '\n')
	if err := renameio.WriteFile(r.filePath(), data, 0o600); err != nil {
		return fmt.Errorf("write in-flight registry: %w", err)
	}
	return nil
}

func (r *FileInFlightRegistry) reapStale(ctx context.Context, entries []InFlightEntry, now time.Time) ([]InFlightEntry, bool) {
	kept := make([]InFlightEntry, 0, len(entries))
	changed := false
	for _, e := range entries {
		if reason := r.staleReason(e, now); reason != "" {
			changed = true
			runlog.FromContext(ctx).Warn("in_flight_stale_cleared",
				"pr", e.PR,
				"tab", e.Tab,
				"pane", e.Pane,
				"pid", e.PID,
				"process", e.Process,
				"since", e.Since.UTC().Format(time.RFC3339),
				"reason", reason,
			)
			continue
		}
		kept = append(kept, e)
	}
	return kept, changed
}

func (r *FileInFlightRegistry) staleReason(e InFlightEntry, now time.Time) string {
	if e.PID <= 0 || !r.IsAlive(e.PID) {
		return "dead_pid"
	}
	if r.Timeout > 0 && !e.Since.IsZero() && now.Sub(e.Since) > r.Timeout {
		return "timeout"
	}
	return ""
}

func findInFlightConflict(entries []InFlightEntry, pr, tab, pane string) (InFlightEntry, bool) {
	for _, e := range entries {
		if e.PR == pr {
			return e, true
		}
		if tab != "" && e.Tab == tab {
			return e, true
		}
		if pane != "" && e.Pane == pane {
			return e, true
		}
	}
	return InFlightEntry{}, false
}

func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := unix.Kill(pid, 0)
	return err == nil || errors.Is(err, unix.EPERM)
}

func resolveInFlightRegistry(store StateStore, cfg config.Config, req Request, clock Clock) InFlightRegistry {
	if req.InFlight != nil {
		return req.InFlight
	}
	stateDir := registryStateDir(store, cfg)
	if stateDir == "" {
		return nil
	}
	return NewFileInFlightRegistry(stateDir, cfg.DispatchTimeout, req.ProcessName, clock, req.ProcessAlive)
}

func registryStateDir(store StateStore, cfg config.Config) string {
	if fs, ok := store.(FileStore); ok && fs.Path != "" {
		return filepath.Dir(fs.Path)
	}
	return resolvedStateDir(cfg)
}

func candidateTargetKeys(c Candidate) (tabKey, paneKey string) {
	if c.PR == nil || c.PR.Tab == nil {
		return "", ""
	}
	if c.PR.Tab.TabID != "" {
		tabKey = scan.TabKey(c.PR.Tab.Machine, c.PR.Tab.TabID)
	}
	paneKey = tabPaneKey(c.PR.Tab)
	return tabKey, paneKey
}

func tabPaneKey(tab *scan.Tab) string {
	if tab == nil || tab.PaneID == nil || *tab.PaneID == "" {
		return ""
	}
	return scan.TabKey(tab.Machine, *tab.PaneID)
}

func inFlightItem(c Candidate, pr, tab string, holder InFlightEntry) Item {
	proc := holder.Process
	if proc == "" {
		proc = "prsync"
	}
	since := holder.Since.UTC().Format(time.RFC3339)
	var detail string
	if holder.PR == pr || holder.PR == "" {
		detail = fmt.Sprintf("in flight by %s (pid %d) since %s", proc, holder.PID, since)
	} else {
		tabName := tab
		if tabName == "" {
			tabName = holder.Tab
		}
		if tabName == "" {
			tabName = holder.Pane
		}
		detail = fmt.Sprintf("tab %s in flight for %s by %s (pid %d) since %s", tabName, holder.PR, proc, holder.PID, since)
	}
	return Item{
		Repo:   c.Repo,
		Number: c.Number,
		Action: ActionSkippedInFlight,
		Detail: detail,
	}
}

func nonCompetingSkip(action string) bool {
	switch action {
	case ActionSkippedOutOfScope,
		ActionSkippedHeld,
		ActionSkippedNotFound,
		ActionSkippedAmbiguousTab,
		ActionSkippedAddressed,
		ActionSkippedDraft,
		ActionSkippedDeduped,
		ActionDispatchedUnresolved:
		return true
	default:
		return false
	}
}
