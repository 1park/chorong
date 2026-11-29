package decide

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// HandedOff reports whether it is currently handed off to a working agent
// under a manager.
func (it *Item) HandedOff() bool {
	return it != nil && it.EffectiveClass() != ClassRecord && it.Manager != "" && it.Owner != "" && it.Manager != it.Owner
}

// OwnerDisplay returns "with <owner> (manager <manager>)" while handed off,
// or it.Owner otherwise.
func (it *Item) OwnerDisplay() string {
	if it == nil {
		return ""
	}
	if it.HandedOff() {
		return fmt.Sprintf("with %s (manager %s)", it.Owner, it.Manager)
	}
	return it.Owner
}

func handedOffDoneError(it *Item) error {
	return fmt.Errorf(
		"decide item %s is handed off to %s (manager %s); use `decide return %s \"<summary>\"` to hand it back instead of closing it",
		it.ID, it.Owner, it.Manager, it.ID,
	)
}

// Handoff describes handing a thread off to a working agent.
// Pane overrides the working agent's notify target; empty means agentbus:<To>.
// Machine is the herdr machine of Pane when Pane is a herdr pane id.
// By is who initiated the hand-off and Via is ViaCLI or ViaUI.
type Handoff struct {
	To      string
	Pane    string
	Machine string
	By      string
	Via     string
}

// HandoffResult is the persisted item and prior routing needed to notify the
// working agent and the previous owner (manager).
type HandoffResult struct {
	Item              Item
	PrevOwner         string
	PrevNotifyPane    string
	PrevNotifyMachine string
	PrevNotifyClosed  bool
	By                string
	Event             Event
}

// Handoff transfers ownership and notifications for id to change.To, stores
// the previous owner as the item's manager, appends a thread system message,
// and logs an EventHandoff event.
func (l *Ledger) Handoff(id string, change Handoff) (HandoffResult, error) {
	to := strings.TrimSpace(change.To)
	if to == "" {
		return HandoffResult{}, fmt.Errorf("decide handoff target is empty")
	}
	via := change.Via
	if via == "" {
		via = ViaCLI
	}
	if err := CheckVia(via); err != nil {
		return HandoffResult{}, err
	}
	var res HandoffResult
	err := l.lockedWithEvents(true, func(st *store) (bool, []Event, error) {
		it, err := findItem(st, id)
		if err != nil {
			return false, nil, err
		}
		if it.State == StateDone || it.State == StateDoneUnread || it.State == StateWithdrawn {
			return false, nil, fmt.Errorf("decide item %s is %s", id, it.State)
		}
		if to == it.Owner {
			return false, nil, fmt.Errorf("decide item %s is already owned by %s", it.ID, to)
		}
		if it.HandedOff() && to == it.Manager {
			return false, nil, fmt.Errorf("decide item %s is managed by %s; use `decide return %s \"<summary>\"` to hand it back", it.ID, it.Manager, it.ID)
		}
		ensureMessages(it)

		prevOwner := it.Owner
		prevPane := it.NotifyPane
		prevMachine := it.NotifyMachine
		prevClosed := it.NotifyClosed

		if !it.HandedOff() {
			it.Manager = prevOwner
			it.ManagerNotifyPane = prevPane
			it.ManagerNotifyMachine = prevMachine
			it.ManagerNotifyClosed = prevClosed
		}
		it.Owner = to
		it.RawOwner = to
		it.AskingAgent = resolveAgentWithConfig(to, it)
		pane := strings.TrimSpace(change.Pane)
		if pane == "" {
			pane = BusPanePrefix + to
		}
		applyNotifyPane(it, pane, change.Machine)
		// Clear any prior assign worker now that ownership has moved to the working agent.
		it.Worker, it.WorkerNotifyPane, it.WorkerNotifyMachine = "", "", ""

		now := l.clock().UTC()
		by := strings.TrimSpace(change.By)
		it.Messages = append(it.Messages, Message{
			Author: "system",
			Time:   now,
			Text:   handoffSystemNote(prevOwner, to, it.Manager, by),
			By:     by,
		})

		existing, err := readEvents(l.dir)
		if err != nil {
			return false, nil, err
		}
		nextEv, _ := nextEventSequences(existing)
		who := by
		if who == "" {
			if via == ViaUI {
				who = Human
			} else {
				who = prevOwner
			}
		}
		ev := Event{
			ID:           formatEventID(nextEv),
			Kind:         EventHandoff,
			Time:         now,
			ItemID:       it.ID,
			Who:          who,
			Via:          via,
			SendingAgent: to,
			FromAgent:    prevOwner,
			ToAgent:      to,
			Manager:      it.Manager,
		}
		res = HandoffResult{
			Item:              cloneItem(it),
			PrevOwner:         prevOwner,
			PrevNotifyPane:    prevPane,
			PrevNotifyMachine: prevMachine,
			PrevNotifyClosed:  prevClosed,
			By:                who,
			Event:             ev,
		}
		return true, []Event{ev}, nil
	})
	if err != nil {
		return HandoffResult{}, err
	}
	return res, nil
}

func handoffSystemNote(from, to, manager, by string) string {
	note := fmt.Sprintf("handed off: %s → %s (manager %s)", from, to, manager)
	if by != "" {
		note += " (by " + by + ")"
	}
	return note
}

// Return describes handing a thread back from a working agent to its manager.
type Return struct {
	Summary string
	By      string
	Via     string
}

// ReturnResult is the persisted item and metadata needed to notify the manager.
type ReturnResult struct {
	Item      Item
	FromAgent string
	Manager   string
	Summary   string
	Event     Event
}

// Return restores the manager as owner and notify target, posts summary in the
// thread, clears manager state, and logs an EventReturn event.
func (l *Ledger) Return(id string, change Return) (ReturnResult, error) {
	summary := strings.TrimSpace(change.Summary)
	if summary == "" {
		return ReturnResult{}, fmt.Errorf("decide return summary is empty")
	}
	via := change.Via
	if via == "" {
		via = ViaCLI
	}
	if err := CheckVia(via); err != nil {
		return ReturnResult{}, err
	}
	if err := checkAuthorShape(summary, via); err != nil {
		return ReturnResult{}, err
	}
	var res ReturnResult
	err := l.lockedWithEvents(true, func(st *store) (bool, []Event, error) {
		it, err := findItem(st, id)
		if err != nil {
			return false, nil, err
		}
		if it.State == StateDone || it.State == StateDoneUnread || it.State == StateWithdrawn {
			return false, nil, fmt.Errorf("decide item %s is %s", id, it.State)
		}
		if !it.HandedOff() {
			return false, nil, fmt.Errorf("decide item %s is not handed off", it.ID)
		}
		ensureMessages(it)

		fromAgent := it.Owner
		manager := it.Manager
		it.Owner = manager
		it.RawOwner = manager
		it.AskingAgent = resolveAgentWithConfig(manager, it)
		it.NotifyPane = it.ManagerNotifyPane
		it.NotifyMachine = it.ManagerNotifyMachine
		it.NotifyClosed = it.ManagerNotifyClosed
		it.Manager = ""
		it.ManagerNotifyPane = ""
		it.ManagerNotifyMachine = ""
		it.ManagerNotifyClosed = false

		now := l.clock().UTC()
		by := strings.TrimSpace(change.By)
		author := fromAgent
		msgBy := by
		if via == ViaUI {
			author = "system"
			if msgBy == "" {
				msgBy = Human
			}
		} else if msgBy == "" {
			msgBy = fromAgent
		}
		it.Messages = append(it.Messages, Message{
			Author: author,
			Time:   now,
			Text:   fmt.Sprintf("returned to %s: %s", manager, summary),
			Via:    via,
			By:     msgBy,
		})
		wakeOnMessage(it)

		existing, err := readEvents(l.dir)
		if err != nil {
			return false, nil, err
		}
		nextEv, _ := nextEventSequences(existing)
		who := msgBy
		ev := Event{
			ID:           formatEventID(nextEv),
			Kind:         EventReturn,
			Time:         now,
			ItemID:       it.ID,
			Who:          who,
			Via:          via,
			SendingAgent: fromAgent,
			FromAgent:    fromAgent,
			ToAgent:      manager,
			Manager:      manager,
			Note:         summary,
		}
		res = ReturnResult{
			Item:      cloneItem(it),
			FromAgent: fromAgent,
			Manager:   manager,
			Summary:   summary,
			Event:     ev,
		}
		return true, []Event{ev}, nil
	})
	if err != nil {
		return ReturnResult{}, err
	}
	return res, nil
}

// HandoffThreadNote formats the full thread transcript delivered to the
// working agent upon hand-off.
func HandoffThreadNote(it *Item, from string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "[decide %s handoff from %s]\n", it.ID, from)
	fmt.Fprintf(&b, "Owner: %s\n", it.OwnerDisplay())
	if q := strings.TrimSpace(it.Question); q != "" {
		fmt.Fprintf(&b, "Question: %s\n", q)
	}
	if len(it.Options) > 0 {
		parts := make([]string, len(it.Options))
		for i, o := range it.Options {
			parts[i] = o.Key + ": " + o.Label
		}
		fmt.Fprintf(&b, "Options: %s\n", strings.Join(parts, " | "))
	}
	msgs := it.Messages
	if len(msgs) == 0 {
		msgs = []Message{{Author: from, Time: it.CreatedAt, Text: it.Question, Verbatim: it.Verbatim}}
	}
	b.WriteString("\nThread:\n")
	for _, m := range msgs {
		ts := ""
		if !m.Time.IsZero() {
			ts = " " + m.Time.UTC().Format(time.RFC3339)
		}
		fmt.Fprintf(&b, "- %s%s:", m.Sender(), ts)
		if m.OptionKey != "" {
			fmt.Fprintf(&b, " [answered %s]", keyLabel(m.OptionKey, m.OptionLabel))
		}
		body := ComposeNoteText(m.Text, m.Verbatim)
		if body != "" {
			b.WriteByte(' ')
			b.WriteString(body)
		}
		b.WriteByte('\n')
	}
	fmt.Fprintf(&b, "\nReply in this thread: decide reply %s \"...\" (when finished, hand back with `decide return %s \"<summary>\"`; do not use `decide done`). Do not answer only in your terminal.", it.ID, it.ID)
	return b.String()
}

// HandoffManagerNote formats the one-line note sent to the previous owner
// (manager) when a thread is handed off.
func HandoffManagerNote(id, to, by string) string {
	if strings.TrimSpace(by) != "" {
		return fmt.Sprintf("[decide %s] Handed off to %s (by %s); you are recorded as manager.", id, to, by)
	}
	return fmt.Sprintf("[decide %s] Handed off to %s; you are recorded as manager.", id, to)
}

// ReturnManagerNote formats the notification sent to the manager when the
// working agent returns the thread.
func ReturnManagerNote(id, from, summary string) string {
	return fmt.Sprintf("[decide %s returned from %s]\n%s\n%s", id, from, summary, replyHint(id))
}

// DeliverHandoff delivers the whole thread to the working agent and sends the
// one-line note to the previous owner (manager). Both deliveries are attempted
// and the first delivery error, if any, is returned alongside the latest item.
func DeliverHandoff(led *Ledger, cfg Config, res HandoffResult, busRun AgentbusRunner, runSend func([]string) error) (Item, error) {
	item := res.Item
	var firstErr error

	workerPane, workerMachine := NotifyTarget(&item, cfg)
	if strings.TrimSpace(workerPane) != "" {
		note := HandoffThreadNote(&item, res.PrevOwner)
		d, err := deliverNoteWith(&item, workerPane, workerMachine, note, cfg, busRun, runSend)
		if led != nil {
			if d.Outcome != "" && len(item.Messages) > 0 {
				if updated, rerr := led.RecordCompose(item.ID, item.Messages[len(item.Messages)-1].Time, d); rerr == nil {
					item = updated
				}
			} else if err != nil {
				if updated, rerr := led.SetNotifyError(item.ID, err.Error()); rerr == nil {
					item = updated
				}
			}
		}
		if err != nil {
			firstErr = err
		}
	}

	prevSnapshot := &Item{
		ID:            item.ID,
		Owner:         res.PrevOwner,
		NotifyPane:    res.PrevNotifyPane,
		NotifyMachine: res.PrevNotifyMachine,
		NotifyClosed:  res.PrevNotifyClosed,
	}
	mgrPane, mgrMachine := NotifyTarget(prevSnapshot, cfg)
	if strings.TrimSpace(mgrPane) != "" && (mgrPane != workerPane || mgrMachine != workerMachine) {
		mgrNote := HandoffManagerNote(item.ID, item.Owner, res.By)
		if _, err := deliverNoteWith(&item, mgrPane, mgrMachine, mgrNote, cfg, busRun, runSend); err != nil && firstErr == nil {
			firstErr = err
		}
	}

	return item, firstErr
}

// DeliverReturn notifies the manager that the thread has been handed back with
// its summary.
func DeliverReturn(led *Ledger, cfg Config, res ReturnResult, busRun AgentbusRunner, runSend func([]string) error) (Item, error) {
	item := res.Item
	pane, machine := NotifyTarget(&item, cfg)
	if strings.TrimSpace(pane) == "" {
		return item, nil
	}
	note := ReturnManagerNote(item.ID, res.FromAgent, res.Summary)
	d, err := deliverNoteWith(&item, pane, machine, note, cfg, busRun, runSend)
	if led != nil {
		if d.Outcome != "" && len(item.Messages) > 0 {
			if updated, rerr := led.RecordCompose(item.ID, item.Messages[len(item.Messages)-1].Time, d); rerr == nil {
				item = updated
			}
		} else if err != nil {
			if updated, rerr := led.SetNotifyError(item.ID, err.Error()); rerr == nil {
				item = updated
			}
		}
	}
	return item, err
}

func deliverNoteWith(item *Item, pane, machine, note string, cfg Config, busRun AgentbusRunner, runSendFn func([]string) error) (Delivery, error) {
	target := ParseTarget(pane, machine)
	switch target.Scheme {
	case "", SchemeHerdr:
		if strings.TrimSpace(target.Address) == "" {
			return Delivery{}, nil
		}
		wire := target.Address
		if target.Machine != "" {
			wire = target.Address + "@" + target.Machine
		}
		argv := MachineArgv(SendArgv(cfg.SendTemplate, target.Address, note), target.Machine)
		execFn := runSendFn
		if execFn == nil {
			execFn = RunSend
		}
		return SentDelivery(item.ID, wire, execFn(argv))
	case SchemeAgentbus:
		return SendBus(context.Background(), busRun, target.Address, note)
	case SchemePull:
		return Delivery{}, nil
	default:
		return transportFor(target).DeliverNote(item, item.ID, target, note, cfg) //nolint:wrapcheck // transport implementations already wrap delivery errors
	}
}
