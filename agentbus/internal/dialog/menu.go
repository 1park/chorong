package dialog

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// Option is one choice of a menu dialog. Key is what a person types to
// pick it: the menu number, or "esc".
type Option struct {
	Key   string
	Label string
}

// Menu is a Claude Code dialog read from a screen: what it asks and the
// choices it offers.
type Menu struct {
	// Rule is the dialog's kind, as Detect names it.
	Rule string
	// Text is the whole dialog as it stands on the screen, from the rule
	// that opens it to its footer, without the cursor.
	Text string
	// Options are the numbered choices, then "esc" when the footer offers
	// Esc to cancel.
	Options []Option
	// Fingerprint names this dialog, not the cursor on it: the same dialog
	// read twice has the same one.
	Fingerprint string
}

// KeyEsc is the key of the cancel option.
const KeyEsc = "esc"

// footerMarkers are the words of the line under the choices.
var footerMarkers = []string{"Esc to cancel", "Enter to select", "to navigate"}

// typeSomethingElse is a choice Claude Code adds to a question. Picking it
// opens a text box instead of answering, so it is not offered.
const typeSomethingElse = "Type something else"

// menuOption is a numbered choice, with or without the selection arrow.
var menuOption = regexp.MustCompile(`^\s*(?:` + PromptMarker + `\s*)?(\d)\.\s*(\S.*?)\s*$`)

// ParseMenu reads the dialog a Claude Code agent shows on screen. ok is
// false for another kind of agent, for a screen with no built-in dialog,
// for a dialog whose numbered choices cannot be read, and for a dialog
// whose opening rule is not on the screen: its request cannot be read in
// full, so it is neither shown to a person nor answered.
func ParseMenu(kind, screen string) (Menu, bool) {
	if kind != "claude" {
		return Menu{}, false
	}
	match, ok := Detect(kind, screen, nil)
	if !ok {
		return Menu{}, false
	}
	lines := strings.Split(StripANSI(strings.TrimRight(screen, "\n")), "\n")
	first := lastOptionOne(lines)
	if first < 0 {
		return Menu{}, false
	}
	top := openingRule(lines, first)
	if top < 0 {
		return Menu{}, false
	}
	var options []Option
	numbered, end := 0, first
	for i := first; i < len(lines); i++ {
		sub := menuOption.FindStringSubmatch(lines[i])
		if sub == nil || sub[1] != string(rune('1'+numbered)) {
			continue
		}
		numbered++
		end = i
		if sub[2] != typeSomethingElse {
			options = append(options, Option{Key: sub[1], Label: sub[2]})
		}
	}
	if numbered < 2 {
		return Menu{}, false
	}
	for i := first; i < len(lines); i++ {
		if !slices.ContainsFunc(footerMarkers, func(m string) bool { return strings.Contains(lines[i], m) }) {
			continue
		}
		end = i
		if strings.Contains(lines[i], "Esc to cancel") && !slices.ContainsFunc(options, func(o Option) bool { return o.Key == KeyEsc }) {
			options = append(options, Option{Key: KeyEsc, Label: "Cancel (Esc)"})
		}
	}
	if len(options) < 2 {
		return Menu{}, false
	}
	menu := Menu{Rule: match.Rule, Text: dialogText(lines[top+1 : end+1]), Options: options}
	menu.Fingerprint = fingerprint(menu)
	return menu, true
}

var (
	codexNumberedOption = regexp.MustCompile(`^(› +)?[0-9]+\. +\S`)
	codexApprovalChoice = regexp.MustCompile(`^[0-9]+\. +(Yes, |No(?:[, (]|$))`)
	codexReverseVideo   = regexp.MustCompile(`\x1b\[(?:[012];)*7(?:;[012])*m`)
	codexQuestionHeader = regexp.MustCompile(`^(Question [1-9][0-9]*/[1-9][0-9]*) \([0-9]+ unanswered\)(?: · .+)?$`)
)

// ParseCodexPrompt recognizes a visible Codex approval or question by its
// built-in TUI title and footer. Its fingerprint is for notice deduplication.
// A screen cannot establish request identity or authorize a reply.
func ParseCodexPrompt(screen string) (Menu, bool) {
	if _, ok := CodexComposerDraftText(screen); ok {
		return Menu{}, false
	}
	raw := strings.Split(screen, "\n")
	lines := make([]string, len(raw))
	for i, line := range raw {
		lines[i] = strings.TrimSpace(StripANSI(line))
	}
	for len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	if len(lines) < 3 {
		return Menu{}, false
	}
	footer := lines[len(lines)-1]
	body := lines[:len(lines)-1]
	if footer == "Press enter to confirm or esc to cancel" ||
		strings.HasSuffix(footer, " to open thread") && strings.HasPrefix(footer, "Press enter to confirm or esc to cancel or ") {
		return codexApprovalPrompt(body, raw)
	}
	if !strings.HasSuffix(footer, "esc to interrupt") {
		return Menu{}, false
	}
	// Codex can wrap the footer onto a second line at narrow widths.
	if !strings.Contains(footer, "enter to submit ") {
		if !strings.Contains(body[len(body)-1], "enter to submit ") {
			return Menu{}, false
		}
		body = body[:len(body)-1]
	}
	return codexQuestionPrompt(body, raw)
}

func codexApprovalPrompt(lines, raw []string) (Menu, bool) {
	for i := len(lines) - 1; i >= 0; i-- {
		title := lines[i]
		switch title {
		case "Would you like to run the following command?",
			"Would you like to grant these permissions?",
			"Would you like to make the following edits?",
			"Would you like to send input to the existing terminal?":
		default:
			if !strings.HasPrefix(title, "Do you want to approve network access to \"") &&
				!strings.HasPrefix(title, "Would you like to send input to terminal ") {
				continue
			}
		}
		if !strings.Contains(raw[i], "\x1b[1m") {
			return Menu{}, false
		}
		var content []string
		options, selected := 0, false
		for j := i; j < len(lines); j++ {
			line := lines[j]
			if codexNumberedOption.MatchString(line) {
				after, cursor := strings.CutPrefix(line, "› ")
				line = strings.TrimSpace(after)
				if codexApprovalChoice.MatchString(line) {
					options++
					selected = selected || cursor && codexSelectionStyled(raw[j])
				}
			}
			content = append(content, line)
		}
		if options >= 2 && selected {
			return codexNotice("permission prompt", content), true
		}
		break
	}
	return Menu{}, false
}

func codexQuestionPrompt(lines, raw []string) (Menu, bool) {
	for i := len(lines) - 1; i > 0; i-- {
		header := codexQuestionHeader.FindStringSubmatch(lines[i])
		if header == nil {
			continue
		}
		if !strings.Contains(raw[i], "\x1b[2m") {
			return Menu{}, false
		}
		background := codexBackground.FindString(raw[i])
		styled := background != "" && lines[i-1] == "" && strings.Contains(raw[i-1], background)
		content := []string{header[1]}
		j := i + 1
		for ; j < len(lines); j++ {
			if lines[j] == "" || strings.HasPrefix(lines[j], "›") || codexNumberedOption.MatchString(lines[j]) {
				break
			}
			content = append(content, lines[j])
		}
		if len(content) == 1 {
			return Menu{}, false
		}
		// Include visible choices, then stop before any notes or answer input.
		for ; j < len(lines); j++ {
			if lines[j] == "" {
				continue
			}
			if !codexNumberedOption.MatchString(lines[j]) {
				break
			}
			if strings.HasPrefix(lines[j], "› ") {
				styled = styled || codexSelectionStyled(raw[j])
			}
			content = append(content, strings.TrimSpace(strings.TrimPrefix(lines[j], "› ")))
		}
		if styled {
			return codexNotice("question prompt", content), true
		}
		break
	}
	return Menu{}, false
}

func codexSelectionStyled(line string) bool {
	return codexBackground.MatchString(line) || codexReverseVideo.MatchString(line)
}

func codexNotice(rule string, content []string) Menu {
	return Menu{
		Rule:        rule,
		Fingerprint: fingerprint(Menu{Rule: "codex " + rule, Text: strings.Join(content, "\n")}),
	}
}

// lastOptionOne is the index of the last line that is choice 1, or -1.
// An older numbered list in the output above is not the menu.
func lastOptionOne(lines []string) int {
	for i := len(lines) - 1; i >= 0; i-- {
		if sub := menuOption.FindStringSubmatch(lines[i]); sub != nil && sub[1] == "1" {
			return i
		}
	}
	return -1
}

// openingRule is the index of the solid rule above line first that opens
// the dialog, or -1 when it is not on the screen. Dashed rules inside the
// dialog do not open it.
func openingRule(lines []string, first int) int {
	for i := first - 1; i >= 0; i-- {
		text := strings.TrimSpace(lines[i])
		if text != "" && strings.Trim(text, "─") == "" {
			return i
		}
	}
	return -1
}

// dialogText joins the dialog's lines the way a person reads them: the
// cursor is a space, trailing space is gone, and a run of blank lines is
// one. Nothing else changes, so a request that differs anywhere differs here.
func dialogText(lines []string) string {
	rows := make([]string, 0, len(lines))
	for _, l := range lines {
		if t := strings.TrimLeft(l, " "); strings.HasPrefix(t, PromptMarker) {
			l = strings.Repeat(" ", len(l)-len(t)) + " " + t[len(PromptMarker):]
		}
		if l = strings.TrimRightFunc(l, unicode.IsSpace); l == "" && (len(rows) == 0 || rows[len(rows)-1] == "") {
			continue
		}
		rows = append(rows, l)
	}
	return strings.TrimRight(strings.Join(rows, "\n"), "\n")
}

func fingerprint(m Menu) string {
	h := sha256.New()
	h.Write([]byte(m.Rule + "\x00" + m.Text))
	for _, o := range m.Options {
		h.Write([]byte("\x00" + o.Key + "\x00" + o.Label))
	}
	return hex.EncodeToString(h.Sum(nil)[:8])
}
