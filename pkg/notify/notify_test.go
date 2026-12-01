package notify_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/chorong-sh/chorong/pkg/notify"
)

type spyNotifier struct {
	events []notify.Event
	err    error
}

func (s *spyNotifier) Notify(_ context.Context, ev notify.Event) error {
	s.events = append(s.events, ev)
	return s.err
}

func TestNop(t *testing.T) {
	var n notify.Nop
	if err := n.Notify(context.Background(), notify.Event{
		Source: "factory",
		Kind:   "started",
		Title:  "started work",
	}); err != nil {
		t.Fatalf("Nop.Notify() = %v, want nil", err)
	}
}

func TestMultiFansOutAndIsolatesFailures(t *testing.T) {
	errA := errors.New("sink a failed")
	errC := errors.New("sink c failed")

	a := &spyNotifier{err: errA}
	b := &spyNotifier{}
	c := &spyNotifier{err: errC}

	m := notify.Multi{a, nil, b, c}
	ev := notify.Event{
		Version:   notify.EventVersion,
		Source:    "prsync",
		Kind:      "stuck",
		Severity:  notify.SeverityWarn,
		Title:     "PR checks stalled",
		Timestamp: time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC),
	}

	err := m.Notify(context.Background(), ev)
	if !errors.Is(err, errA) || !errors.Is(err, errC) {
		t.Fatalf("Multi.Notify() err = %v, want both errA and errC", err)
	}
	for name, spy := range map[string]*spyNotifier{"a": a, "b": b, "c": c} {
		if len(spy.events) != 1 || spy.events[0].Title != ev.Title {
			t.Errorf("sink %s received %+v, want 1 event %q", name, spy.events, ev.Title)
		}
	}
}

func TestMultiEmptyOrAllSuccess(t *testing.T) {
	if err := notify.Multi(nil).Notify(context.Background(), notify.Event{}); err != nil {
		t.Fatalf("nil Multi.Notify() = %v, want nil", err)
	}
	a := &spyNotifier{}
	b := &spyNotifier{}
	if err := (notify.Multi{a, b}).Notify(context.Background(), notify.Event{Title: "ok"}); err != nil {
		t.Fatalf("Multi.Notify() = %v, want nil", err)
	}
	if len(a.events) != 1 || len(b.events) != 1 {
		t.Fatalf("expected both sinks to receive event, got a=%d b=%d", len(a.events), len(b.events))
	}
}

func TestFilter(t *testing.T) {
	tests := []struct {
		name        string
		events      []string
		minSeverity notify.Severity
		ev          notify.Event
		wantDeliver bool
		wantErr     bool
	}{
		{
			name:        "unfiltered passes",
			ev:          notify.Event{Kind: "started", Severity: notify.SeverityInfo},
			wantDeliver: true,
		},
		{
			name:        "events allowlist matches",
			events:      []string{"stuck", "error"},
			ev:          notify.Event{Kind: "stuck", Severity: notify.SeverityWarn},
			wantDeliver: true,
		},
		{
			name:        "events allowlist drops unmatched kind",
			events:      []string{"stuck", "error"},
			ev:          notify.Event{Kind: "settled", Severity: notify.SeverityInfo},
			wantDeliver: false,
		},
		{
			name:        "min_severity info allows empty severity",
			minSeverity: notify.SeverityInfo,
			ev:          notify.Event{Kind: "started"},
			wantDeliver: true,
		},
		{
			name:        "min_severity warn drops info",
			minSeverity: notify.SeverityWarn,
			ev:          notify.Event{Kind: "started", Severity: notify.SeverityInfo},
			wantDeliver: false,
		},
		{
			name:        "min_severity warn passes warn",
			minSeverity: notify.SeverityWarn,
			ev:          notify.Event{Kind: "stuck", Severity: notify.SeverityWarn},
			wantDeliver: true,
		},
		{
			name:        "min_severity warn passes error",
			minSeverity: notify.SeverityWarn,
			ev:          notify.Event{Kind: "crashed", Severity: notify.SeverityError},
			wantDeliver: true,
		},
		{
			name:        "min_severity error drops warn",
			minSeverity: notify.SeverityError,
			ev:          notify.Event{Kind: "stuck", Severity: notify.SeverityWarn},
			wantDeliver: false,
		},
		{
			name:        "both events and min_severity must match",
			events:      []string{"stuck"},
			minSeverity: notify.SeverityError,
			ev:          notify.Event{Kind: "stuck", Severity: notify.SeverityWarn},
			wantDeliver: false,
		},
		{
			name:        "invalid min_severity returns error",
			minSeverity: notify.Severity("fatal"),
			ev:          notify.Event{Kind: "stuck", Severity: notify.SeverityError},
			wantErr:     true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			spy := &spyNotifier{}
			f := notify.Filter{
				Notifier:    spy,
				Events:      tc.events,
				MinSeverity: tc.minSeverity,
			}
			err := f.Notify(context.Background(), tc.ev)
			if (err != nil) != tc.wantErr {
				t.Fatalf("Filter.Notify() error = %v, wantErr %v", err, tc.wantErr)
			}
			got := len(spy.events) > 0
			if got != tc.wantDeliver {
				t.Errorf("delivered = %v, want %v", got, tc.wantDeliver)
			}
		})
	}
}

func TestFilterNilNotifier(t *testing.T) {
	f := notify.Filter{Events: []string{"stuck"}, MinSeverity: notify.SeverityWarn}
	if err := f.Notify(context.Background(), notify.Event{Kind: "stuck", Severity: notify.SeverityError}); err != nil {
		t.Fatalf("Filter with nil Notifier returned error: %v", err)
	}
}

func TestSeverityValid(t *testing.T) {
	for _, sev := range []notify.Severity{notify.SeverityInfo, notify.SeverityWarn, notify.SeverityError} {
		if !sev.Valid() {
			t.Errorf("%q.Valid() = false, want true", sev)
		}
	}
	for _, sev := range []notify.Severity{"", "debug", "fatal", "INFO"} {
		if sev.Valid() {
			t.Errorf("%q.Valid() = true, want false", sev)
		}
	}
	_ = slices.Contains([]string{}, "")
}
