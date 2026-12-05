package decide

import (
	"fmt"
	"strings"
	"time"
)

// Human is the author and answeredBy of what the user wrote.
const Human = "human"

const (
	// VerifiedHumanUI is the provenance mark attached when an item's current
	// answer or cited message came from the human via the UI.
	VerifiedHumanUI = "human/ui"

	// ReasonNotAnswered is the verification failure reason when an item has no
	// active or completed answer.
	ReasonNotAnswered = "not answered"
	// ReasonAnsweredByAgent is the verification failure reason when an answer
	// was recorded by an agent rather than the human.
	ReasonAnsweredByAgent = "answered by an agent"
	// ReasonAnsweredViaCLI is the verification failure reason when an answer
	// came from the command line rather than the UI.
	ReasonAnsweredViaCLI = "answered via the CLI"
	// ReasonMessageNotFound is the verification failure reason when no message
	// matches the cited timestamp.
	ReasonMessageNotFound = "message not found"
	// ReasonSentByAgent is the verification failure reason when a cited message
	// was written or sent by an agent rather than the human.
	ReasonSentByAgent = "message sent by an agent"
	// ReasonSentViaCLI is the verification failure reason when a cited message
	// was sent from the command line rather than the UI.
	ReasonSentViaCLI = "message sent via the CLI"
	// ReasonSystemMessage is the verification failure reason when a cited
	// message is a system note.
	ReasonSystemMessage = "system message"
	// ReasonNoHumanMessage is the verification failure reason when an item has
	// no human UI message in its thread.
	ReasonNoHumanMessage = "no human UI message"
	// ReasonDecisionRecord is the verification failure reason when targeting a
	// manager decision record rather than a human item.
	ReasonDecisionRecord = "cannot verify a decision record"
)

// FromHuman reports whether the user wrote m: its author is human and no
// agent sent it from the command line. Via is not checked.
func (m Message) FromHuman() bool { return m.Author == Human && m.By == "" }

// HumanUI reports whether the user wrote m in the inbox TUI or Emacs.
// Use it, with Answer.HumanUI, before acting on an approval: an agent
// can write as the user from the command line.
func (m Message) HumanUI() bool { return m.FromHuman() && m.Via == ViaUI }

// HumanUI reports whether a is an answer the user gave in the inbox TUI
// or Emacs. A nil answer is not.
func (a *Answer) HumanUI() bool { return a != nil && a.AnsweredBy == Human && a.Via == ViaUI }

// VerifyResult is the outcome of checking whether an item's answer or a thread
// message came from the human via the UI.
type VerifyResult struct {
	ID          string     `json:"id"`
	State       string     `json:"state,omitempty"`
	Verified    bool       `json:"verified"`
	Reason      string     `json:"reason,omitempty"`
	Cite        string     `json:"cite,omitempty"`
	Answer      string     `json:"answer,omitempty"`
	Text        string     `json:"text,omitempty"`
	Verbatim    string     `json:"verbatim,omitempty"`
	OptionKey   string     `json:"optionKey,omitempty"`
	OptionLabel string     `json:"optionLabel,omitempty"`
	Author      string     `json:"author,omitempty"`
	By          string     `json:"by,omitempty"`
	AnsweredBy  string     `json:"answeredBy,omitempty"`
	Via         string     `json:"via,omitempty"`
	Time        *time.Time `json:"time,omitempty"`
	AnsweredAt  *time.Time `json:"answeredAt,omitempty"`
}

// Body returns the verified answer or message text, combining text and
// verbatim when both are present.
func (v VerifyResult) Body() string {
	if v.Text != "" || v.Verbatim != "" {
		if v.Text == v.Verbatim {
			return v.Text
		}
		return ComposeNoteText(v.Text, v.Verbatim)
	}
	return v.Answer
}

// VerifyAnswer checks whether it has an answer (in StateAnswered, StateDone,
// or StateDoneUnread) that came from the human via the UI. When Verified is
// true, Cite carries the <item>@<time> cite key and Reason is empty; otherwise
// Reason explains why verification failed.
func VerifyAnswer(it *Item) VerifyResult {
	if it == nil {
		return VerifyResult{Reason: ReasonNotAnswered}
	}
	res := VerifyResult{ID: it.ID, State: it.State}
	if (it.State != StateAnswered && it.State != StateDone && it.State != StateDoneUnread) || it.Answer == nil {
		res.Reason = ReasonNotAnswered
		return res
	}
	ansTime := answerTimestamp(it)
	res.Answer = AnswerText(it)
	label := AnswerLabel(it)
	switch {
	case it.Answer.Key != "":
		res.OptionKey = it.Answer.Key
		res.OptionLabel = label
	case label != "":
		res.OptionKey = it.Answer.Value
		res.OptionLabel = label
	}
	res.AnsweredBy = it.Answer.AnsweredBy
	res.Via = it.Answer.Via
	if !ansTime.IsZero() {
		t := ansTime.UTC()
		res.AnsweredAt = &t
	}
	if it.Answer.AnsweredBy != Human || answerSentByAgent(it, ansTime) {
		res.Reason = ReasonAnsweredByAgent
		return res
	}
	if it.Answer.Via != ViaUI {
		switch it.Answer.Via {
		case ViaCLI:
			res.Reason = ReasonAnsweredViaCLI
		case "":
			res.Reason = "answered without ui provenance"
		default:
			res.Reason = "answered via " + it.Answer.Via
		}
		return res
	}
	res.Verified = true
	if !ansTime.IsZero() {
		res.Cite = FormatCite(it.ID, ansTime)
	}
	return res
}

// VerifyMessage checks whether the message in it at timestamp at came from the
// human via the UI.
func VerifyMessage(it *Item, at time.Time) VerifyResult {
	if it == nil {
		return VerifyResult{Reason: ReasonMessageNotFound}
	}
	res := VerifyResult{ID: it.ID, State: it.State}
	if it.EffectiveClass() == ClassRecord {
		res.Reason = ReasonDecisionRecord
		return res
	}
	var matches []Message
	for _, msg := range it.Messages {
		if msg.Time.Equal(at) {
			matches = append(matches, msg)
		}
	}
	if len(matches) > 1 {
		res.Reason = "multiple messages at that time"
		return res
	}
	if len(matches) == 1 {
		return verifyOneMessage(it, matches[0])
	}
	ansTime := answerTimestamp(it)
	if it.Answer != nil && !ansTime.IsZero() && ansTime.Equal(at) {
		t := ansTime.UTC()
		ansText := AnswerText(it)
		label := AnswerLabel(it)
		res.Text = ansText
		res.Answer = ansText
		switch {
		case it.Answer.Key != "":
			res.OptionKey = it.Answer.Key
			res.OptionLabel = label
		case label != "":
			res.OptionKey = it.Answer.Value
			res.OptionLabel = label
		}
		res.Author = it.Answer.AnsweredBy
		res.AnsweredBy = it.Answer.AnsweredBy
		res.Via = it.Answer.Via
		res.Time = &t
		res.AnsweredAt = &t
		if it.Answer.AnsweredBy != Human {
			res.Reason = ReasonSentByAgent
			return res
		}
		if it.Answer.Via != ViaUI {
			switch it.Answer.Via {
			case ViaCLI:
				res.Reason = ReasonSentViaCLI
			case "":
				res.Reason = "message sent without ui provenance"
			default:
				res.Reason = "message sent via " + it.Answer.Via
			}
			return res
		}
		res.Verified = true
		res.Cite = FormatCite(it.ID, t)
		return res
	}
	res.Reason = ReasonMessageNotFound
	return res
}

// VerifyLastHuman verifies the newest human message sent via the UI in it's
// thread, ignoring agent, system, and CLI messages.
func VerifyLastHuman(it *Item) VerifyResult {
	if it == nil {
		return VerifyResult{Reason: ReasonNoHumanMessage}
	}
	res := VerifyResult{ID: it.ID, State: it.State}
	if it.EffectiveClass() == ClassRecord {
		res.Reason = ReasonDecisionRecord
		return res
	}
	var (
		found    bool
		bestMsg  Message
		bestTime time.Time
	)
	for _, msg := range it.Messages {
		if !msg.HumanUI() {
			continue
		}
		t := msg.Time.UTC()
		if !found || !t.Before(bestTime) {
			found = true
			bestMsg = msg
			bestTime = t
		}
	}
	ansTime := answerTimestamp(it)
	if it.Answer.HumanUI() && !ansTime.IsZero() && !answerSentByAgent(it, ansTime) {
		if !found || ansTime.After(bestTime) {
			return VerifyMessage(it, ansTime)
		}
	}
	if !found {
		res.Reason = ReasonNoHumanMessage
		return res
	}
	return verifyOneMessage(it, bestMsg)
}

func verifyOneMessage(it *Item, msg Message) VerifyResult {
	t := msg.Time.UTC()
	text, verb, optKey, optLabel := messageVerifyFields(it, msg)
	res := VerifyResult{
		ID:          it.ID,
		State:       it.State,
		Text:        text,
		Verbatim:    verb,
		OptionKey:   optKey,
		OptionLabel: optLabel,
		Author:      msg.Author,
		By:          msg.By,
		Via:         msg.Via,
		Time:        &t,
	}
	if !msg.FromHuman() {
		if msg.Author == "system" && msg.By == "" {
			res.Reason = ReasonSystemMessage
		} else {
			res.Reason = ReasonSentByAgent
		}
		return res
	}
	if msg.Via != ViaUI {
		switch msg.Via {
		case ViaCLI:
			res.Reason = ReasonSentViaCLI
		case "":
			res.Reason = "message sent without ui provenance"
		default:
			res.Reason = "message sent via " + msg.Via
		}
		return res
	}
	res.Verified = true
	if !t.IsZero() {
		res.Cite = FormatCite(it.ID, t)
	}
	return res
}

func messageVerifyFields(it *Item, msg Message) (text, verbatim, optKey, optLabel string) {
	text = strings.TrimSpace(msg.Text)
	verbatim = strings.TrimSpace(msg.Verbatim)
	optKey = msg.OptionKey
	optLabel = msg.OptionLabel
	ansTime := answerTimestamp(it)
	if optLabel == "" && it.Answer != nil && !ansTime.IsZero() && msg.Time.Equal(ansTime) && msg.Text == it.Answer.Value {
		if label := AnswerLabel(it); label != "" {
			text = keyLabel(msg.Text, label)
			if optKey == "" {
				optKey = it.Answer.Value
			}
			optLabel = label
		}
	}
	if text == "" {
		text = verbatim
	}
	return text, verbatim, optKey, optLabel
}

// answerSentByAgent reports whether the thread message corresponding to the
// current answer recorded a non-empty agent sender in By.
func answerSentByAgent(it *Item, ansTime time.Time) bool {
	if it == nil || ansTime.IsZero() {
		return false
	}
	for i := len(it.Messages) - 1; i >= 0; i-- {
		msg := it.Messages[i]
		if msg.Time.Equal(ansTime) && msg.By != "" {
			return true
		}
	}
	return false
}

// ForwardVerifiedNote formats the message sent by `decide forward` for a
// verified human UI answer or message.
func ForwardVerifiedNote(v VerifyResult) string {
	header := "[decide " + v.ID + " verified: " + VerifiedHumanUI
	if v.Cite != "" {
		header += " cite: " + v.Cite
	}
	header += "]"
	return header + "\n" + v.Body()
}

// ResolveForwardTarget resolves a `decide forward --to <agent>` destination
// into a target string accepted by ParseTarget.
//
// Resolution order:
//  1. An exact match in cfg.Targets uses that target's configured pane or target:<name>.
//  2. An explicit target scheme (agentbus:..., target:..., herdr:..., pull[:...],
//     custom <scheme>:...) or bare herdr pane id is kept as-is.
//  3. Any other agent name defaults to agentbus:<name>.
func ResolveForwardTarget(cfg Config, to string) string {
	name := strings.TrimSpace(to)
	if name == "" {
		return ""
	}
	if tg, ok := FindTarget(cfg.Targets, name); ok {
		return tg.TargetPane()
	}
	if hasExplicitTargetForm(name) {
		return name
	}
	return BusPanePrefix + name
}

func hasExplicitTargetForm(raw string) bool {
	if raw == SchemePull ||
		strings.HasPrefix(raw, PullPanePrefix) ||
		strings.HasPrefix(raw, BusPanePrefix) ||
		strings.HasPrefix(raw, TargetPanePrefix) ||
		strings.HasPrefix(raw, HerdrPanePrefix) ||
		isHerdrPaneID(raw) {
		return true
	}
	scheme, _, ok := strings.Cut(raw, ":")
	return ok && isValidTransportScheme(scheme)
}

// ForwardVerified sends a previously verified answer or human UI message with
// its cite key to the agent named by to through the configured messaging
// backend. Unverified results return an error and send nothing.
func ForwardVerified(item *Item, res VerifyResult, to string, cfg Config, busRun AgentbusRunner, runSendFn func([]string) error) (VerifyResult, Delivery, error) {
	if !res.Verified {
		id := res.ID
		if id == "" && item != nil {
			id = item.ID
		}
		return res, Delivery{}, fmt.Errorf("%s: %s", id, res.Reason)
	}
	pane := ResolveForwardTarget(cfg, to)
	if pane == "" {
		return res, Delivery{}, fmt.Errorf("decide forward target is empty")
	}
	note := ForwardVerifiedNote(res)
	d, err := deliverNoteWith(item, pane, "", note, cfg, busRun, runSendFn)
	return res, d, err
}

// ForwardAnswer verifies item and, only if verified, sends its answer text
// with its cite key to the agent named by to through the configured messaging
// backend. Unverified items return an error and send nothing.
func ForwardAnswer(item *Item, to string, cfg Config, busRun AgentbusRunner, runSendFn func([]string) error) (VerifyResult, Delivery, error) {
	return ForwardVerified(item, VerifyAnswer(item), to, cfg, busRun, runSendFn)
}
