package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// NotifyEpisode tracks an active notification episode for anti-spam deduplication.
type NotifyEpisode struct {
	Key            string
	Kind           string
	FirstSeenAt    time.Time
	LastSeenAt     time.Time
	SeenCount      int
	LastNotifiedAt time.Time
	Detail         string
}

// NotifyEpisodeInput describes one currently active condition to reconcile
// against persisted notification episodes.
type NotifyEpisodeInput struct {
	Key    string
	Kind   string
	After  time.Duration
	Detail string
}

// ReconcileNotifyEpisodes updates active notification episodes, clears any
// persisted episode matching scopes (exact key, or prefix when ending with "*")
// that is no longer active, and returns the episodes that should emit a
// notification at now.
func (s *Store) ReconcileNotifyEpisodes(ctx context.Context, active []NotifyEpisodeInput, scopes []string, now time.Time, cooldown time.Duration) ([]NotifyEpisode, error) {
	if now.IsZero() {
		return nil, errors.New("reconcile notify episodes: expected a non-zero clock time")
	}
	if cooldown < 0 {
		return nil, fmt.Errorf("reconcile notify episodes: expected non-negative cooldown, found %s", cooldown)
	}
	seenKeys := make(map[string]struct{}, len(active))
	for i, item := range active {
		if item.Key == "" {
			return nil, fmt.Errorf("reconcile notify episodes: active[%d]: expected non-empty key", i)
		}
		if item.Kind == "" {
			return nil, fmt.Errorf("reconcile notify episodes: active[%d]: expected non-empty kind", i)
		}
		if item.After < 0 {
			return nil, fmt.Errorf("reconcile notify episodes: active[%d]: negative after %s", i, item.After)
		}
		if _, dup := seenKeys[item.Key]; dup {
			return nil, fmt.Errorf("reconcile notify episodes: duplicate active key %q", item.Key)
		}
		seenKeys[item.Key] = struct{}{}
	}

	var toNotify []NotifyEpisode
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		existing, err := loadNotifyEpisodesTx(ctx, tx)
		if err != nil {
			return err
		}
		for key := range existing {
			if _, ok := seenKeys[key]; ok {
				continue
			}
			if !matchesScope(key, scopes) {
				continue
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM notify_episodes WHERE episode_key = ?`, key); err != nil {
				return fmt.Errorf("delete cleared notify episode %q: %w", key, err)
			}
		}

		for _, item := range active {
			ep := NotifyEpisode{
				Key:         item.Key,
				Kind:        item.Kind,
				FirstSeenAt: now,
				LastSeenAt:  now,
				SeenCount:   1,
				Detail:      item.Detail,
			}
			if prev, ok := existing[item.Key]; ok {
				ep.FirstSeenAt = prev.FirstSeenAt
				ep.SeenCount = prev.SeenCount + 1
				ep.LastNotifiedAt = prev.LastNotifiedAt
			}
			shouldNotify := false
			if now.Sub(ep.FirstSeenAt) >= item.After {
				if ep.LastNotifiedAt.IsZero() {
					shouldNotify = true
				} else if cooldown > 0 && now.Sub(ep.LastNotifiedAt) >= cooldown {
					shouldNotify = true
				}
			}
			if shouldNotify {
				ep.LastNotifiedAt = now
				toNotify = append(toNotify, ep)
			}
			lastNotifiedText := ""
			if !ep.LastNotifiedAt.IsZero() {
				lastNotifiedText = formatTime(ep.LastNotifiedAt)
			}
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO notify_episodes(
					episode_key, kind, first_seen_at, last_seen_at, seen_count, last_notified_at, detail
				) VALUES (?, ?, ?, ?, ?, ?, ?)
				ON CONFLICT(episode_key) DO UPDATE SET
					kind = excluded.kind,
					first_seen_at = excluded.first_seen_at,
					last_seen_at = excluded.last_seen_at,
					seen_count = excluded.seen_count,
					last_notified_at = excluded.last_notified_at,
					detail = excluded.detail`,
				ep.Key, ep.Kind, formatTime(ep.FirstSeenAt), formatTime(ep.LastSeenAt),
				ep.SeenCount, lastNotifiedText, ep.Detail,
			); err != nil {
				return fmt.Errorf("upsert notify episode %q: %w", ep.Key, err)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return toNotify, nil
}

// NotifyEpisodes returns all persisted notification episodes ordered by key.
func (s *Store) NotifyEpisodes(ctx context.Context) ([]NotifyEpisode, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT episode_key, kind, first_seen_at, last_seen_at, seen_count, last_notified_at, detail
		FROM notify_episodes
		ORDER BY episode_key`)
	if err != nil {
		return nil, fmt.Errorf("list notify episodes: %w", err)
	}
	var out []NotifyEpisode
	for rows.Next() {
		ep, err := scanNotifyEpisode(rows)
		if err != nil {
			return nil, closeRows(rows, err)
		}
		out = append(out, ep)
	}
	if err := rows.Err(); err != nil {
		return nil, closeRows(rows, fmt.Errorf("list notify episodes: %w", err))
	}
	return out, closeRows(rows, nil)
}

func loadNotifyEpisodesTx(ctx context.Context, q queryer) (map[string]NotifyEpisode, error) {
	rows, err := q.QueryContext(ctx, `
		SELECT episode_key, kind, first_seen_at, last_seen_at, seen_count, last_notified_at, detail
		FROM notify_episodes`)
	if err != nil {
		return nil, fmt.Errorf("load notify episodes: %w", err)
	}
	out := make(map[string]NotifyEpisode)
	for rows.Next() {
		ep, err := scanNotifyEpisode(rows)
		if err != nil {
			return nil, closeRows(rows, err)
		}
		out[ep.Key] = ep
	}
	if err := rows.Err(); err != nil {
		return nil, closeRows(rows, fmt.Errorf("load notify episodes: %w", err))
	}
	if err := closeRows(rows, nil); err != nil {
		return nil, err
	}
	return out, nil
}

func scanNotifyEpisode(rows *sql.Rows) (NotifyEpisode, error) {
	var ep NotifyEpisode
	var firstRaw, lastRaw, notifiedRaw string
	if err := rows.Scan(&ep.Key, &ep.Kind, &firstRaw, &lastRaw, &ep.SeenCount, &notifiedRaw, &ep.Detail); err != nil {
		return NotifyEpisode{}, fmt.Errorf("scan notify episode: %w", err)
	}
	var err error
	if ep.FirstSeenAt, err = parseTime("notify_episodes.first_seen_at", firstRaw); err != nil {
		return NotifyEpisode{}, err
	}
	if ep.LastSeenAt, err = parseTime("notify_episodes.last_seen_at", lastRaw); err != nil {
		return NotifyEpisode{}, err
	}
	if ep.LastNotifiedAt, err = parseTime("notify_episodes.last_notified_at", notifiedRaw); err != nil {
		return NotifyEpisode{}, err
	}
	return ep, nil
}

func matchesScope(key string, scopes []string) bool {
	for _, scope := range scopes {
		if scope == "" {
			continue
		}
		if prefix, isPrefix := strings.CutSuffix(scope, "*"); isPrefix {
			if strings.HasPrefix(key, prefix) {
				return true
			}
			continue
		}
		if key == scope {
			return true
		}
	}
	return false
}
