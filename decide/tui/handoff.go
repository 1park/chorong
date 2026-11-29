package tui

import (
	"errors"
	"fmt"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/chorong-sh/chorong/decide"
)

const (
	handoffHint = "↑/↓ move  type filter  enter hand off  esc cancel"
	returnHint  = "type summary  enter return  esc cancel"
)

func (m *Model) handoffBackend() (HandoffBackend, bool) {
	hb, ok := m.store().(HandoffBackend)
	return hb, ok
}

func (m *Model) beginHandoff() {
	if _, ok := m.handoffBackend(); !ok {
		m.status = "hand-off is not supported by this backend"
		return
	}
	it, ok := m.selectedFlagItem()
	if !ok {
		return
	}
	if it.State == decide.StateDone || it.State == decide.StateDoneUnread || it.State == decide.StateWithdrawn {
		m.status = fmt.Sprintf("cannot hand off %s item %s", it.State, it.ID)
		return
	}
	m.handoffPick = true
	m.handoffItemID = it.ID
	m.handoffFrom = it.Owner
	m.handoffManager = it.Manager
	m.handoffCursor = 0
	m.handoffFilter = ""
	m.handoffErr = ""
	if !m.busKnown && !m.busLoading {
		m.busWant = true
	}
}

func (m *Model) handoffChoices() []Target {
	needle := strings.ToLower(strings.TrimSpace(m.handoffFilter))
	var out []Target
	seen := map[string]bool{}
	for _, tg := range m.busNames {
		name := strings.TrimSpace(tg.Name)
		if name == "" || seen[name] || name == m.handoffFrom || (m.handoffManager != "" && name == m.handoffManager) {
			continue
		}
		seen[name] = true
		if needle != "" && !strings.Contains(strings.ToLower(name), needle) && !strings.Contains(strings.ToLower(tg.When), needle) {
			continue
		}
		out = append(out, tg)
	}
	return out
}

func (m *Model) moveHandoffCursor(delta int) {
	choices := m.handoffChoices()
	if len(choices) == 0 {
		m.handoffCursor = 0
		return
	}
	m.handoffCursor = max(min(m.handoffCursor+delta, len(choices)-1), 0)
}

func (m *Model) handoffOverlayKeyMsg(msg tea.KeyMsg) bool {
	if !m.handoffPick {
		return false
	}
	switch msg.Type {
	case tea.KeyUp, tea.KeyCtrlP:
		m.moveHandoffCursor(-1)
		return true
	case tea.KeyDown, tea.KeyCtrlN:
		m.moveHandoffCursor(1)
		return true
	}
	return false
}

func (m *Model) handoffPickKey(r rune) (bool, error) {
	switch r {
	case '\x1b':
		if m.handoffFilter != "" {
			m.handoffFilter = ""
			m.handoffCursor = 0
			m.handoffErr = ""
			return false, nil
		}
		m.handoffPick = false
		m.handoffErr = ""
		return false, nil
	case '\r', '\n':
		return false, m.submitHandoff()
	case '\b', '\x7f':
		m.handoffFilter = dropLastRune(m.handoffFilter)
		m.handoffCursor = 0
		m.handoffErr = ""
		return false, nil
	default:
		if r >= ' ' {
			m.handoffFilter += string(r)
			m.handoffCursor = 0
			m.handoffErr = ""
		}
		return false, nil
	}
}

func (m *Model) submitHandoff() error {
	hb, ok := m.handoffBackend()
	if !ok {
		m.handoffErr = "hand-off is not supported"
		return nil
	}
	choices := m.handoffChoices()
	if len(choices) == 0 {
		m.handoffErr = "no agentbus agent selected"
		return nil
	}
	if m.handoffCursor < 0 || m.handoffCursor >= len(choices) {
		m.handoffCursor = 0
	}
	target := choices[m.handoffCursor].Name
	updated, err := hb.Handoff(m.handoffItemID, target)
	var notifyErr *NotifyError
	switch {
	case errors.As(err, &notifyErr):
		m.handoffPick = false
		m.status = fmt.Sprintf("handed off %s to %s (notify error: %s)", updated.ID, target, notifyErr.Error())
		return m.Reload()
	case err != nil:
		m.handoffErr = err.Error()
		return nil
	default:
		m.handoffPick = false
		m.status = fmt.Sprintf("handed off %s to %s", updated.ID, target)
		return m.Reload()
	}
}

func (m *Model) handoffPickLines() []screenLine {
	header := fmt.Sprintf("hand off %s (currently %s) to", m.handoffItemID, m.handoffFrom)
	lines := []screenLine{{text: plainText(header)}}
	if m.handoffFilter != "" {
		lines = append(lines, screenLine{text: plainText("  filter: " + m.handoffFilter)})
	}
	choices := m.handoffChoices()
	switch {
	case len(choices) == 0 && m.busLoading:
		lines = append(lines, screenLine{text: plainText("  (loading agentbus names...)")})
	case len(choices) == 0:
		lines = append(lines, screenLine{text: plainText("  (no agentbus agents available)")})
	default:
		if m.handoffCursor >= len(choices) {
			m.handoffCursor = len(choices) - 1
		}
		for i, tg := range choices {
			prefix := "  "
			if i == m.handoffCursor {
				prefix = "> "
			}
			label := tg.Name
			if tg.Dead {
				label += " (dead)"
			}
			if when := strings.TrimSpace(tg.When); when != "" {
				label += "  " + when
			}
			lines = append(lines, screenLine{text: plainText(prefix + label)})
		}
	}
	if m.handoffErr != "" {
		lines = append(lines, screenLine{text: plainText(m.handoffErr)})
	}
	return boxLines(lines)
}

func (m *Model) beginReturn() {
	if _, ok := m.handoffBackend(); !ok {
		m.status = "return is not supported by this backend"
		return
	}
	it, ok := m.selectedFlagItem()
	if !ok {
		return
	}
	if it.State == decide.StateDone || it.State == decide.StateDoneUnread || it.State == decide.StateWithdrawn {
		m.status = fmt.Sprintf("cannot return %s item %s", it.State, it.ID)
		return
	}
	if !it.HandedOff() {
		m.status = fmt.Sprintf("%s is not handed off", it.ID)
		return
	}
	m.returning = true
	m.returnItemID = it.ID
	m.returnFrom = it.Owner
	m.returnManager = it.Manager
	m.returnBuf = ""
	m.returnErr = ""
}

func (m *Model) returnKey(r rune) (bool, error) {
	switch r {
	case '\x1b':
		m.returning = false
		m.returnErr = ""
		return false, nil
	case '\r', '\n':
		return false, m.submitReturn()
	case '\b', '\x7f':
		m.returnBuf = dropLastRune(m.returnBuf)
		m.returnErr = ""
		return false, nil
	default:
		if r >= ' ' {
			m.returnBuf += string(r)
			m.returnErr = ""
		}
		return false, nil
	}
}

func (m *Model) submitReturn() error {
	hb, ok := m.handoffBackend()
	if !ok {
		m.returnErr = "return is not supported"
		return nil
	}
	summary := strings.TrimSpace(m.returnBuf)
	if summary == "" {
		summary = fmt.Sprintf("returned from %s to %s", m.returnFrom, m.returnManager)
	}
	updated, err := hb.Return(m.returnItemID, summary)
	var notifyErr *NotifyError
	switch {
	case errors.As(err, &notifyErr):
		m.returning = false
		m.status = fmt.Sprintf("returned %s to %s (notify error: %s)", updated.ID, m.returnManager, notifyErr.Error())
		return m.Reload()
	case err != nil:
		m.returnErr = err.Error()
		return nil
	default:
		m.returning = false
		m.status = fmt.Sprintf("returned %s to %s", updated.ID, m.returnManager)
		return m.Reload()
	}
}

func (m *Model) returnLines() []screenLine {
	header := fmt.Sprintf("return %s from %s to %s", m.returnItemID, m.returnFrom, m.returnManager)
	lines := []screenLine{
		{text: plainText(header)},
		flagFieldLine("summary: ", m.returnBuf, true),
	}
	if m.returnErr != "" {
		lines = append(lines, screenLine{text: plainText(m.returnErr)})
	}
	return boxLines(lines)
}
