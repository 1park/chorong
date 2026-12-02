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
	// answer came from the human via the UI.
	VerifiedHumanUI = "human/ui"

	// ReasonNotAnswered is the verification failure reason when an item is not
	// currently in StateAnswered or has no answer.
	ReasonNotAnswered = "not answered"
	// ReasonAnsweredByAgent is the verification failure reason when an answer
	// was recorded by an agent rather than the human.
	ReasonAnsweredByAgent = "answered by an agent"
	// ReasonAnsweredViaCLI is the verification failure reason when an answer
	// came from the command line rather than the UI.
	ReasonAnsweredViaCLI = "answered via the CLI"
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

// VerifyResult is the outcome of checking whether an item's current answer
// came from the human via the UI.
type VerifyResult struct {
	ID          string     `json:"id"`
	Verified    bool       `json:"verified"`
	Reason      string     `json:"reason,omitempty"`
	Cite        string     `json:"cite,omitempty"`
	Answer      string     `json:"answer,omitempty"`
	OptionKey   string     `json:"optionKey,omitempty"`
	OptionLabel string     `json:"optionLabel,omitempty"`
	AnsweredBy  string     `json:"answeredBy,omitempty"`
	Via         string     `json:"via,omitempty"`
	AnsweredAt  *time.Time `json:"answeredAt,omitempty"`
}

// VerifyAnswer checks whether it is answered and its answer came from the
// human via the UI. When Verified is true, Cite carries the <item>@<time>
// cite key and Reason is empty; otherwise Reason explains why verification
// failed.
func VerifyAnswer(it *Item) VerifyResult {
	if it == nil {
		return VerifyResult{Reason: ReasonNotAnswered}
	}
	res := VerifyResult{ID: it.ID}
	if it.State != StateAnswered || it.Answer == nil {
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
// verified human UI answer.
func ForwardVerifiedNote(v VerifyResult) string {
	header := "[decide " + v.ID + " verified: " + VerifiedHumanUI
	if v.Cite != "" {
		header += " cite: " + v.Cite
	}
	header += "]"
	return header + "\n" + v.Answer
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

// ForwardAnswer verifies item and, only if verified, sends its answer text
// with its cite key to the agent named by to through the configured messaging
// backend. Unverified items return an error and send nothing.
func ForwardAnswer(item *Item, to string, cfg Config, busRun AgentbusRunner, runSendFn func([]string) error) (VerifyResult, Delivery, error) {
	res := VerifyAnswer(item)
	if !res.Verified {
		return res, Delivery{}, fmt.Errorf("%s: %s", res.ID, res.Reason)
	}
	pane := ResolveForwardTarget(cfg, to)
	if pane == "" {
		return res, Delivery{}, fmt.Errorf("decide forward target is empty")
	}
	note := ForwardVerifiedNote(res)
	d, err := deliverNoteWith(item, pane, "", note, cfg, busRun, runSendFn)
	return res, d, err
}
