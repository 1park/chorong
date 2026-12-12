// Package codexrecover implements opt-in recovery for one failed Codex turn.
package codexrecover

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

const (
	fiveHours = 300
	week      = 10080
)

var errClaimed = errors.New("readiness for this failed turn was already reported")

type limits struct {
	AccountID string            `json:"accountId"`
	Allowed   *bool             `json:"ordinaryUsageAllowed"`
	Buckets   map[string]bucket `json:"rateLimitsByLimitId"`
}

type bucket struct {
	ID           string  `json:"limitId"`
	Primary      *window `json:"primary"`
	Secondary    *window `json:"secondary"`
	Reached      string  `json:"rateLimitReachedType"`
	SpendBlocked *bool   `json:"spendControlReached"`
	Individual   *struct {
		Limit     string `json:"limit"`
		Remaining *int64 `json:"remainingPercent"`
		Reset     int64  `json:"resetsAt"`
	} `json:"individualLimit"`
}

type window struct {
	Used    *int64 `json:"usedPercent"`
	Minutes int64  `json:"windowDurationMins"`
	Reset   int64  `json:"resetsAt"`
}

type fence struct {
	account, bucket string
	reset           time.Time
	windows         map[windowKey]bool
}

type windowKey struct {
	bucket  string
	minutes int64
}

func capture(s limits, account, bucketID string, now time.Time) (fence, error) {
	f := fence{account: account, bucket: bucketID}
	if account == "" || s.AccountID != account || s.Allowed == nil || *s.Allowed {
		return fence{}, errors.New("unknown account or unconfirmed ordinary usage block")
	}
	exhausted, windows, err := f.inspect(s, true, now)
	if err != nil {
		return fence{}, err
	}
	f.reset, f.windows = exhausted, windows
	return f, nil
}

func (f fence) ready(s limits, now time.Time) error {
	if now.Before(f.reset) {
		return errors.New("waiting for the original 5-hour reset")
	}
	if s.AccountID != f.account || s.Allowed == nil || !*s.Allowed {
		return errors.New("account changed or ordinary usage is not confirmed available")
	}
	_, windows, err := f.inspect(s, false, now)
	if err != nil {
		return err
	}
	for key := range f.windows {
		if !windows[key] {
			return errors.New("a previously observed quota window is missing")
		}
	}
	return nil
}

func (f fence) inspect(s limits, blocked bool, now time.Time) (time.Time, map[windowKey]bool, error) {
	var reset time.Time
	windows := make(map[windowKey]bool)
	for id, b := range s.Buckets {
		expected := blocked && id == f.bucket
		if id == "" || b.ID != id || !spendClear(b, now) ||
			(expected && b.Reached != "rate_limit_reached") || (!expected && b.Reached != "") {
			return time.Time{}, nil, errors.New("ambiguous quota bucket or another usage block")
		}
		for _, w := range []*window{b.Primary, b.Secondary} {
			if w == nil {
				continue
			}
			key := windowKey{id, w.Minutes}
			when := time.Unix(w.Reset, 0)
			if w.Minutes <= 0 || windows[key] || !when.After(now) || w.Used == nil || *w.Used < 0 || *w.Used > 100 {
				return time.Time{}, nil, errors.New("invalid, duplicate or stale quota window")
			}
			windows[key] = true
			switch {
			case expected && w.Minutes == fiveHours && *w.Used == 100:
				reset = when
			case *w.Used == 100:
				return time.Time{}, nil, errors.New("another quota window is exhausted")
			case !blocked && id == f.bucket && w.Minutes == fiveHours && !when.After(f.reset):
				return time.Time{}, nil, errors.New("the 5-hour window did not advance")
			}
		}
	}
	if !windows[windowKey{f.bucket, fiveHours}] || !windows[windowKey{f.bucket, week}] ||
		(blocked && reset.IsZero()) {
		return time.Time{}, nil, errors.New("same bucket must show both 5-hour and weekly windows")
	}
	return reset, windows, nil
}

func spendClear(b bucket, now time.Time) bool {
	if b.SpendBlocked == nil || *b.SpendBlocked {
		return false
	}
	limit := b.Individual
	return limit == nil || limit.Limit == "unlimited" ||
		(limit.Limit != "" && limit.Remaining != nil && *limit.Remaining > 0 &&
			*limit.Remaining <= 100 && time.Unix(limit.Reset, 0).After(now))
}

// claim uses one durable, exclusive marker per readiness report. No
// submission is attempted, including after a watcher restart.
func claim(root, id string) error {
	if err := os.MkdirAll(root, 0o700); err != nil {
		return fmt.Errorf("create recovery state: %w", err)
	}
	path := filepath.Join(root, fmt.Sprintf("%x", sha256.Sum256([]byte(id))))
	//nolint:gosec // invariant: path is a hash beneath the local state dir
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, fs.ErrExist) {
		return errClaimed
	}
	if err != nil {
		return fmt.Errorf("claim recovery: %w", err)
	}
	if err := errors.Join(file.Sync(), file.Close()); err != nil {
		return fmt.Errorf("persist recovery claim: %w", err)
	}
	//nolint:gosec // root is the local state directory
	dir, err := os.Open(root)
	if err != nil {
		return fmt.Errorf("open recovery state: %w", err)
	}
	if err := errors.Join(dir.Sync(), dir.Close()); err != nil {
		return fmt.Errorf("persist recovery state: %w", err)
	}
	return nil
}
