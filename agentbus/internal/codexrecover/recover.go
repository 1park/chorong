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

type observed struct {
	id, status string
}

// advance reports transitions into a failed turn. The watch loop uses
// the first observation after attachment or lost connectivity as a baseline.
func (o *observed) advance(t thread) string {
	next := observed{}
	if len(t.Turns) != 0 {
		last := t.Turns[len(t.Turns)-1]
		next = observed{id: last.ID, status: last.Status}
	}
	previous := *o
	*o = next
	if next.status == "failed" && next != previous {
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
	var initialized bool
	var pending string
	delay := observeInterval
	for {
		client, t, err := r.observe(ctx)
		if err != nil {
			initialized = false
			pending = ""
			r.Report("observation unavailable: " + err.Error())
			if err := wait(ctx, delay); err != nil {
				return err
			}
			delay = min(delay*2, time.Minute)
			continue
		}
		delay = observeInterval
		if id := cursor.advance(t); initialized && id != "" {
			pending = id
		}
		initialized = true
		if pending == "" {
			_ = client.conn.Close()
		} else {
			hold, err := r.capture(ctx, client, t, pending)
			_ = client.conn.Close()
			if errors.Is(err, errThreadBusy) {
				// The status snapshot can predate the latest-turn page.
				// Keep observing this exact failure until it becomes idle
				// or a new turn supersedes it.
				if err := wait(ctx, delay); err != nil {
					return err
				}
				continue
			}
			if err == nil {
				r.Report("turn " + pending + " held until " + hold.reset.UTC().Format(time.RFC3339))
				err = r.waitForReadiness(ctx, hold, pending)
			}
			if err != nil && ctx.Err() == nil {
				r.Report("manual resume for turn " + pending + ": " + err.Error())
			}
			pending = ""
			// Another turn might have been submitted while the watcher
			// was waiting. Prime from current state before observing again.
			initialized = false
		}
		if err := wait(ctx, delay); err != nil {
			return err
		}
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
		return true, err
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
	if snapshot.AccountID != hold.account {
		return false, errors.New("quota account changed")
	}
	if err := hold.ready(snapshot, time.Now()); err != nil {
		return true, err
	}
	if err := client.emptyQueue(ctx, r.Thread); err != nil {
		return true, err
	}
	if err := r.Check(ctx, true); err != nil {
		return true, err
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
