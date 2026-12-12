package codexrecover

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	failureFreshness = 10 * time.Minute
	recoveryGrace    = 30 * time.Minute
	observeInterval  = 3 * time.Second
)

// Request binds an observer to an explicitly enrolled managed Codex TUI.
// Check verifies the local socket/thread binding. At readiness it also
// applies the adapter's composer protection.
type Request struct {
	Socket, Account, Bucket, Thread, FailedTurn, StateDir string
	Watch                                                 bool
	Check                                                 func(ctx context.Context, readiness bool) error
	Report                                                func(string)
}

var errThreadBusy = errors.New("thread is active or not confirmed idle")

// ErrBindingChanged means the enrolled session cannot be continued safely.
var ErrBindingChanged = errors.New("managed enrollment changed")

type observed struct {
	id, status string
}

// advance reports transitions into a failed turn. The watch loop uses
// the first observation after attachment as a baseline.
func (o *observed) advance(t thread, sampledAt time.Time) string {
	next := observed{}
	if len(t.Turns) != 0 {
		last := t.Turns[len(t.Turns)-1]
		next = observed{id: last.ID, status: last.Status}
	}
	previous := *o
	*o = next
	direct := previous.id == next.id && previous.status == "inProgress"
	if next.status == "failed" && next != previous && t.failureObservedSince(sampledAt, direct) {
		return next.id
	}
	return ""
}

// Run inspects a known failure or watches an enrolled thread for new
// failures, then reports verified readiness for manual resume. The
// observer makes no RPC that can change session input or queue state.
func Run(ctx context.Context, req Request) error {
	if !req.Watch {
		client, t, err := req.observe(ctx)
		if err != nil {
			return fmt.Errorf("manual resume: %w", err)
		}
		defer client.conn.Close() //nolint:errcheck // only closes the local observer
		hold, err := req.capture(ctx, client, t, req.FailedTurn)
		if err != nil {
			return fmt.Errorf("manual resume: %w", err)
		}
		req.Report("holding until " + hold.reset.UTC().Format(time.RFC3339))
		return nil
	}
	return req.watch(ctx)
}

func (r Request) watch(ctx context.Context) error {
	var cursor observed
	var lastObservation time.Time
	var pending string
	verifyIdentity := true
	delay := observeInterval
	for {
		sampledAt := time.Now()
		client, t, err := r.observe(ctx)
		if err == nil && verifyIdentity {
			err = r.confirmAccount(ctx, client)
			if err != nil {
				_ = client.conn.Close()
			}
		}
		if errors.Is(err, ErrBindingChanged) {
			return err
		}
		if err != nil {
			// Keep the last confirmed observation and any captured
			// failure. A missing sample is not a new baseline.
			verifyIdentity = true
			r.Report("observation unavailable: " + err.Error())
			if err := wait(ctx, delay); err != nil {
				return err
			}
			delay = min(delay*2, time.Minute)
			continue
		}
		verifyIdentity = false
		delay = observeInterval
		if id := cursor.advance(t, lastObservation); id != "" {
			pending = id
		}
		lastObservation = sampledAt
		if pending == "" {
			_ = client.conn.Close()
		} else {
			hold, err := r.capture(ctx, client, t, pending)
			_ = client.conn.Close()
			if errors.Is(err, errThreadBusy) {
				// The status snapshot can predate the latest-turn page.
				// Keep observing the same failure until the thread is idle.
				if err := wait(ctx, delay); err != nil {
					return err
				}
				continue
			}
			if err == nil {
				r.Report("turn " + pending + " held until " + hold.reset.UTC().Format(time.RFC3339))
				err = r.waitForReadiness(ctx, hold, pending)
			}
			if errors.Is(err, ErrBindingChanged) {
				return err
			}
			if err != nil && ctx.Err() == nil {
				r.Report("manual resume for turn " + pending + ": " + err.Error())
			}
			pending = ""
			// Other turns may have been submitted during the wait.
			lastObservation = time.Time{}
			verifyIdentity = true
		}
		if err := wait(ctx, delay); err != nil {
			return err
		}
	}
}

func (t thread) failureObservedSince(previous time.Time, direct bool) bool {
	if previous.IsZero() || len(t.Turns) == 0 {
		return false
	}
	// App Server timestamps have second precision. A directly observed
	// in-progress turn can fail within that second. A newly discovered
	// turn needs a timestamp strictly beyond the prior sample.
	completed := time.Unix(t.Turns[len(t.Turns)-1].CompletedAt, 0)
	sample := previous.Truncate(time.Second)
	return completed.After(sample) || (direct && completed.Equal(sample))
}

func (r Request) confirmAccount(ctx context.Context, client *rpc) error {
	snapshot, err := client.quota(ctx)
	if err != nil {
		return err
	}
	return r.checkAccount(snapshot.AccountID)
}

func (r Request) checkAccount(id string) error {
	switch {
	case id == "":
		return errors.New("quota account is not confirmed")
	case id != r.Account:
		return fmt.Errorf("%w: quota account changed", ErrBindingChanged)
	default:
		return nil
	}
}

func (r Request) observe(ctx context.Context) (*rpc, thread, error) {
	if err := r.Check(ctx, false); err != nil {
		return nil, thread{}, err
	}
	client, err := openRPC(ctx, r.Socket)
	if err != nil {
		return nil, thread{}, err
	}
	if err := client.chatGPTAccount(ctx); err != nil {
		_ = client.conn.Close()
		return nil, thread{}, err
	}
	t, err := client.readThread(ctx, r.Thread)
	if err != nil {
		_ = client.conn.Close()
		return nil, thread{}, err
	}
	return client, t, nil
}

func (r Request) capture(ctx context.Context, client *rpc, t thread, id string) (fence, error) {
	if err := client.checkFailure(ctx, t, id); err != nil {
		return fence{}, err
	}
	now := time.Now()
	at := time.Unix(t.Turns[len(t.Turns)-1].CompletedAt, 0)
	if at.After(now) || now.Sub(at) > failureFreshness {
		return fence{}, errors.New("failed turn is missing a recent completion timestamp")
	}
	snapshot, err := client.quota(ctx)
	if err != nil {
		return fence{}, err
	}
	if err := r.checkAccount(snapshot.AccountID); err != nil {
		return fence{}, err
	}
	return capture(snapshot, r.Account, r.Bucket, now)
}

func (t thread) matchTerminalFailure(id string) error {
	if len(t.Turns) == 0 {
		return errors.New("no failed turn in thread history")
	}
	failed := t.Turns[len(t.Turns)-1]
	if failed.ID != id || failed.Status != "failed" || failed.Error == nil ||
		string(failed.Error.Code) != `"usageLimitExceeded"` {
		return errors.New("latest turn is not the named terminal usage-limit failure")
	}
	for _, flag := range t.Status.Flags {
		if flag == "waitingOnApproval" || flag == "waitingOnUserInput" {
			return fmt.Errorf("%w: waiting for approval or user input", errThreadBusy)
		}
	}
	if t.Status.Type != "idle" || len(t.Status.Flags) != 0 {
		return errThreadBusy
	}
	return nil
}

func checkUserInput(i item) error {
	if i.Type != "userMessage" {
		return errors.New("failed turn does not contain a single user message")
	}
	var content []input
	err := json.Unmarshal(i.Content, &content)
	if err != nil || len(content) != 1 || content[0].Type != "text" ||
		strings.TrimSpace(content[0].Text) == "" || len(content[0].Elements) != 0 {
		return errors.New("failed turn does not contain unannotated text")
	}
	return nil
}

func (r Request) waitForReadiness(ctx context.Context, hold fence, id string) error {
	if err := wait(ctx, time.Until(hold.reset)); err != nil {
		return err
	}
	delay := 5 * time.Second
	for {
		retry, err := r.checkReady(ctx, hold, id)
		if !retry || ctx.Err() != nil {
			return err
		}
		r.Report("held: " + err.Error())
		if time.Now().Add(delay).After(hold.reset.Add(recoveryGrace)) {
			return errors.New("readiness remained unconfirmed after the 5-hour reset")
		}
		if err := wait(ctx, delay); err != nil {
			return err
		}
		delay = min(delay*2, time.Minute)
	}
}

func (r Request) checkReady(ctx context.Context, hold fence, id string) (retry bool, err error) {
	client, t, err := r.observe(ctx)
	if err != nil {
		return !errors.Is(err, ErrBindingChanged), err
	}
	defer client.conn.Close() //nolint:errcheck // only closes the local observer
	if err := t.matchTerminalFailure(id); err != nil {
		return errors.Is(err, errThreadBusy), err
	}
	if err := client.checkFailure(ctx, t, id); err != nil {
		return true, err
	}
	snapshot, err := client.quota(ctx)
	if err != nil {
		return true, err
	}
	if err := r.checkAccount(snapshot.AccountID); err != nil {
		return !errors.Is(err, ErrBindingChanged), err
	}
	if err := hold.ready(snapshot, time.Now()); err != nil {
		return true, err
	}
	if err := client.emptyQueue(ctx, r.Thread); err != nil {
		return true, err
	}
	if err := r.Check(ctx, true); err != nil {
		return !errors.Is(err, ErrBindingChanged), err
	}
	key := r.Account + "\x00" + r.Thread + "\x00" + id
	if err := claim(r.StateDir, key); err != nil {
		return false, err
	}
	r.Report("turn " + id + " ready for manual resume; confirmed the 5-hour reset and current quota")
	return false, nil
}

func wait(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
