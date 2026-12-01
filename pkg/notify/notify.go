package notify

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"
)

// EventVersion is the schema version emitted in serialized Event payloads.
const EventVersion = 1

// Severity classifies the importance of an Event.
type Severity string

const (
	// SeverityInfo marks routine informational events.
	SeverityInfo Severity = "info"
	// SeverityWarn marks degraded or attention-worthy events.
	SeverityWarn Severity = "warn"
	// SeverityError marks failures or urgent conditions.
	SeverityError Severity = "error"
)

// Valid reports whether s is one of the recognized Severity values.
func (s Severity) Valid() bool {
	switch s {
	case SeverityInfo, SeverityWarn, SeverityError:
		return true
	default:
		return false
	}
}

func severityRank(s Severity) int {
	switch s {
	case SeverityInfo:
		return 1
	case SeverityWarn:
		return 2
	case SeverityError:
		return 3
	default:
		return 0
	}
}

// Event is the v1 structured notification payload delivered to sinks.
type Event struct {
	Version   int            `json:"version"`
	Source    string         `json:"source"`
	Kind      string         `json:"kind"`
	Severity  Severity       `json:"severity"`
	Title     string         `json:"title"`
	Body      string         `json:"body,omitempty"`
	Subject   string         `json:"subject,omitempty"`
	Timestamp time.Time      `json:"timestamp"`
	Metadata  map[string]any `json:"metadata,omitempty"`
}

func normalizeEvent(ev Event, now func() time.Time) Event {
	if ev.Version == 0 {
		ev.Version = EventVersion
	}
	if ev.Severity == "" {
		ev.Severity = SeverityInfo
	}
	if ev.Timestamp.IsZero() {
		if now == nil {
			now = time.Now
		}
		ev.Timestamp = now().UTC()
	}
	return ev
}

// Notifier delivers a single notification Event.
type Notifier interface {
	Notify(ctx context.Context, ev Event) error
}

// Nop is a Notifier that discards every Event and always returns nil.
type Nop struct{}

// Notify implements Notifier as a no-op.
func (Nop) Notify(context.Context, Event) error {
	return nil
}

// Multi fans out an Event to every non-nil Notifier in the slice without
// short-circuiting on failure, returning errors.Join of any errors.
type Multi []Notifier

// Notify delivers ev to all configured sinks and joins any returned errors.
func (m Multi) Notify(ctx context.Context, ev Event) error {
	if ctx == nil {
		ctx = context.Background()
	}
	var errs []error
	for _, sink := range m {
		if sink == nil {
			continue
		}
		if err := sink.Notify(ctx, ev); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// Filter wraps a Notifier with optional event kind allowlist and minimum
// severity threshold checks.
type Filter struct {
	Notifier    Notifier
	Events      []string
	MinSeverity Severity
}

// Notify delivers ev to Filter.Notifier when ev matches Events (if non-empty)
// and meets MinSeverity (if non-empty).
func (f Filter) Notify(ctx context.Context, ev Event) error {
	if f.Notifier == nil {
		return nil
	}
	if len(f.Events) > 0 && !slices.Contains(f.Events, ev.Kind) {
		return nil
	}
	if f.MinSeverity != "" {
		if !f.MinSeverity.Valid() {
			return fmt.Errorf("notify filter: invalid min_severity %q (want info, warn, or error)", f.MinSeverity)
		}
		sev := ev.Severity
		if sev == "" {
			sev = SeverityInfo
		}
		if severityRank(sev) < severityRank(f.MinSeverity) {
			return nil
		}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return f.Notifier.Notify(ctx, ev)
}
