package mailbox

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/chorong-sh/chorong/agentbus/internal/adapter"
	"github.com/chorong-sh/chorong/agentbus/internal/eventlog"
	"github.com/chorong-sh/chorong/agentbus/internal/hibernate"
	"github.com/chorong-sh/chorong/agentbus/internal/lastturn"
)

// DeliveredMessage is a snapshot of a message delivered to an agent handle
// before restart parked it.
type DeliveredMessage struct {
	ID                string
	From              string
	To                string
	Handle            string
	SentAt            time.Time
	DeliveredAt       time.Time
	State             string
	UnprocessedReason string
}

// RestartMessage is one row in the restart message accounting summary.
type RestartMessage struct {
	ID         string `json:"id"`
	OriginalID string `json:"original_id,omitempty"` //nolint:tagliatelle // restart report JSON shape
	From       string `json:"from"`
	To         string `json:"to"`
	State      string `json:"state,omitempty"`
}

// PostHandoff queues a daemon-initiated replyable message (such as a
// restart handoff request). Replies to it are accepted and recorded in the
// mailbox without needing a caller pane to paste back into.
func (m *Mailbox) PostHandoff(ctx context.Context, from, target, body string) (Result, error) {
	if body == "" {
		return Result{}, errors.New("message body is required")
	}
	handle, err := m.reg.Resolve(target)
	if err != nil {
		return Result{}, fmt.Errorf("resolve target: %w", unknownTarget{err})
	}
	msg, err := m.newMessage(from, target, "", body, true, handle)
	if err != nil {
		return Result{}, err
	}
	msg.DaemonSink = true
	return m.enqueue(ctx, msg, Options{})
}

func (m *Mailbox) replyToDaemonSink(from, sender string, names []string, replyable, anonHerdr bool, orig message, body string, opt Options) (Result, error) {
	msg, err := m.newMessage(from, orig.From, orig.ID, body, replyable, "")
	if err != nil {
		return Result{}, err
	}
	msg.ClientID = opt.ClientID
	msg.SenderHandle = sender
	msg.FromNames = names
	msg.ExpectReply = opt.ExpectReply
	now := m.now().UTC()
	msg.State = stateDelivered
	msg.DeliveredAt = &now
	msg.ClosedAt = &now

	m.mu.Lock()
	if msg.ClientID != "" {
		if existingID, ok := m.byClient[dedupeKey{sender: msg.SenderHandle, clientID: msg.ClientID}]; ok {
			existing := m.msgs[existingID]
			m.mu.Unlock()
			return Result{ID: existing.ID, State: existing.State, Duplicate: true, AnonHerdr: anonHerdr}, nil
		}
		m.byClient[dedupeKey{sender: msg.SenderHandle, clientID: msg.ClientID}] = msg.ID
	}
	m.msgs[msg.ID] = msg
	if err := m.save(); err != nil {
		m.mu.Unlock()
		return Result{}, err
	}
	m.mu.Unlock()

	if err := m.logEvent(eventlog.Event{
		Event:  eventlog.EventSend,
		Actor:  msg.From,
		Name:   msg.To,
		MsgID:  msg.ID,
		Detail: fmt.Sprintf("re %s", msg.Re),
	}); err != nil {
		return Result{}, err
	}
	if err := m.logEvent(eventlog.Event{
		Event:  eventlog.EventDelivered,
		Actor:  "agentbus",
		Name:   msg.To,
		MsgID:  msg.ID,
		Detail: "accepted",
	}); err != nil {
		return Result{}, err
	}
	return Result{ID: msg.ID, State: stateDelivered, AnonHerdr: anonHerdr}, nil
}

// FlushHandle attempts immediate delivery of queued messages for handle.
func (m *Mailbox) FlushHandle(ctx context.Context, handle string) error {
	return m.flushHandle(ctx, handle)
}

// HasWaker reports whether the mailbox has a waker configured.
func (m *Mailbox) HasWaker() bool {
	return m.waker != nil
}

// ResolveWakeModel resolves the wake model for rec with an optional
// per-call override, using the mailbox's configured wake_model_by_name and
// wake_model.
func (m *Mailbox) ResolveWakeModel(rec hibernate.Record, override string) string {
	return m.resolveWakeModel(rec, override)
}

// ReadTranscript reads an agent's session transcript when a transcript
// reader is configured.
func (m *Mailbox) ReadTranscript(ag adapter.Agent) ([]lastturn.Turn, bool) {
	m.mu.Lock()
	fn := m.transcript
	m.mu.Unlock()
	if fn == nil {
		return nil, false
	}
	return fn(ag)
}

// DeliveredSince returns messages delivered to handle at or after since
// (excluding excludeID), in send order.
func (m *Mailbox) DeliveredSince(handle string, since time.Time, excludeID string) []DeliveredMessage {
	m.mu.Lock()
	var matched []message
	for _, msg := range m.msgs {
		if msg.Handle != handle || msg.ID == excludeID || msg.DeliveredAt == nil {
			continue
		}
		if msg.DeliveredAt.Before(since) {
			continue
		}
		matched = append(matched, msg)
	}
	m.mu.Unlock()
	sortMessages(matched)
	out := make([]DeliveredMessage, 0, len(matched))
	for _, msg := range matched {
		out = append(out, DeliveredMessage{
			ID:                msg.ID,
			From:              msg.From,
			To:                msg.To,
			Handle:            msg.Handle,
			SentAt:            msg.SentAt,
			DeliveredAt:       *msg.DeliveredAt,
			State:             msg.State,
			UnprocessedReason: msg.UnprocessedReason,
		})
	}
	return out
}

// UnreadAfterHandoff filters delivered messages to those with no assistant
// turn after them in the old session's transcript. When no transcript is
// readable (for example on a remote machine), messages marked unprocessed
// or delivered at/after handoffRepliedAt (or all of delivered when
// handoffRepliedAt is zero) are kept.
func UnreadAfterHandoff(delivered []DeliveredMessage, turns []lastturn.Turn, hasTranscript bool, handoffRepliedAt time.Time) []DeliveredMessage {
	var out []DeliveredMessage
	for _, d := range delivered {
		if hasTranscript {
			userIdx := lastUserTurnWithID(turns, d.ID)
			if userIdx >= 0 {
				if reply, _, hasAssistant := firstAssistantAfter(turns, userIdx); hasAssistant &&
					(turns[userIdx].TurnID == "" || !reply.IsAPIErrorMessage) {
					continue
				}
			}
			out = append(out, d)
			continue
		}
		if d.State == stateDeliveredUnprocessed || handoffRepliedAt.IsZero() || !d.DeliveredAt.Before(handoffRepliedAt) {
			out = append(out, d)
		}
	}
	return out
}

// ResendToHolder re-queues a previously delivered message origID to
// newHandle, marked with ResendOf = origID, preserving its original sender,
// body, and replyability.
func (m *Mailbox) ResendToHolder(ctx context.Context, origID, targetName, newHandle string) (RestartMessage, error) {
	m.mu.Lock()
	orig, ok := m.msgs[origID]
	if !ok {
		m.mu.Unlock()
		return RestartMessage{}, fmt.Errorf("%w %s", errUnknownMessage, origID)
	}
	now := m.now().UTC()
	orig.ReplayedAt = &now
	m.msgs[orig.ID] = orig
	if err := m.save(); err != nil {
		m.mu.Unlock()
		return RestartMessage{}, err
	}
	m.mu.Unlock()

	id, err := newID()
	if err != nil {
		return RestartMessage{}, err
	}
	to := cmp.Or(targetName, orig.To, newHandle)
	msg := message{
		ID:           id,
		From:         orig.From,
		FromNames:    orig.FromNames,
		To:           to,
		Re:           orig.Re,
		ResendOf:     orig.ID,
		SentAt:       m.now().UTC(),
		Body:         orig.Body,
		Replyable:    orig.Replyable,
		Handle:       newHandle,
		SenderHandle: orig.SenderHandle,
	}
	res, err := m.enqueue(ctx, msg, Options{})
	if err != nil {
		return RestartMessage{}, err
	}
	return RestartMessage{
		ID:         res.ID,
		OriginalID: orig.ID,
		From:       orig.From,
		To:         to,
		State:      res.State,
	}, nil
}

// QueuedIDs returns the IDs of currently non-terminal messages addressed
// to name or queued on handle.
func (m *Mailbox) QueuedIDs(name, handle string) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var pending []message
	for _, msg := range m.msgs {
		if terminal(msg.State) {
			continue
		}
		if msg.Handle == handle || (name != "" && msg.To == name) {
			pending = append(pending, msg)
		}
	}
	sortMessages(pending)
	ids := make([]string, 0, len(pending))
	for _, msg := range pending {
		ids = append(ids, msg.ID)
	}
	return ids
}

// AccountRestartMessages groups messages for the final restart report into:
//   - delivered: parked/queued messages delivered to newHandle at or after parkedAt
//     (excluding handoffID, replies to handoffID, and resentNewIDs);
//   - stillHeld: any non-terminal messages currently queued or held for
//     name, newHandle, or oldHandle.
func (m *Mailbox) AccountRestartMessages(name, oldHandle, newHandle string, parkedAt time.Time, parkedBefore []string, handoffID string, resentNewIDs map[string]bool) (delivered, stillHeld []RestartMessage) {
	parkedSet := make(map[string]bool, len(parkedBefore))
	for _, id := range parkedBefore {
		parkedSet[id] = true
	}
	m.mu.Lock()
	var all []message
	for _, msg := range m.msgs {
		all = append(all, msg)
	}
	m.mu.Unlock()
	sortMessages(all)
	for _, msg := range all {
		if handoffID != "" && (msg.ID == handoffID || msg.Re == handoffID) {
			continue
		}
		forTarget := msg.Handle == newHandle || msg.Handle == oldHandle || (name != "" && msg.To == name)
		if !forTarget && !parkedSet[msg.ID] {
			continue
		}
		if !terminal(msg.State) {
			stillHeld = append(stillHeld, RestartMessage{
				ID:         msg.ID,
				OriginalID: msg.ResendOf,
				From:       msg.From,
				To:         msg.To,
				State:      msg.State,
			})
			continue
		}
		if resentNewIDs[msg.ID] {
			continue
		}
		if msg.State == stateDelivered && msg.Handle == newHandle && msg.DeliveredAt != nil {
			if parkedSet[msg.ID] || !msg.DeliveredAt.Before(parkedAt) {
				delivered = append(delivered, RestartMessage{
					ID:    msg.ID,
					From:  msg.From,
					To:    msg.To,
					State: msg.State,
				})
			}
		}
	}
	return delivered, stillHeld
}
