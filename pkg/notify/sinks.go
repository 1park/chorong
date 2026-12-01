package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	defaultAgentbusBin = "agentbus"
	defaultDecideBin   = "decide"
	defaultDecideClass = "note"
	defaultDecideOwner = "notify"

	// decideMaxFirstLineRunes matches decide's inbox first-line readability limit.
	decideMaxFirstLineRunes = 100
	// decideMaxBodyChars bounds details appended to a decide ask question.
	decideMaxBodyChars = 900
)

type agentbusSink struct {
	to      string
	bin     string
	timeout time.Duration
	runner  Runner
}

func (s *agentbusSink) Notify(ctx context.Context, ev Event) error {
	bin := s.bin
	if bin == "" {
		bin = defaultAgentbusBin
	}
	if _, err := s.runner.LookPath(bin); err != nil {
		return fmt.Errorf("agentbus sink: binary %q not found: %w", bin, err)
	}
	msg := formatAgentbusMessage(ev)
	argv := []string{bin, "send", s.to, msg}
	return runExternal(ctx, s.runner, "agentbus sink", argv, nil, s.timeout)
}

type decideSink struct {
	class      string
	decideKind string
	owner      string
	bin        string
	timeout    time.Duration
	runner     Runner
}

func (s *decideSink) Notify(ctx context.Context, ev Event) error {
	bin := s.bin
	if bin == "" {
		bin = defaultDecideBin
	}
	if _, err := s.runner.LookPath(bin); err != nil {
		return fmt.Errorf("decide sink: binary %q not found: %w", bin, err)
	}
	class := s.class
	if class == "" {
		class = defaultDecideClass
	}
	owner := s.owner
	if owner == "" {
		owner = strings.TrimSpace(ev.Source)
	}
	if owner == "" {
		owner = defaultDecideOwner
	}

	argv := []string{bin, "ask", "--class", class, "--owner", owner}
	if s.decideKind != "" {
		argv = append(argv, "--kind", s.decideKind)
	}
	argv = append(argv, formatDecideQuestion(ev))

	err := runExternal(ctx, s.runner, "decide sink", argv, nil, s.timeout)
	if olderDecideFlag(err, "-class") {
		argv = withoutFlagValue(argv, "--class")
		err = runExternal(ctx, s.runner, "decide sink", argv, nil, s.timeout)
	}
	if olderDecideFlag(err, "-kind") {
		argv = withoutFlagValue(argv, "--kind")
		err = runExternal(ctx, s.runner, "decide sink", argv, nil, s.timeout)
	}
	return err
}

func olderDecideFlag(err error, flag string) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "flag provided but not defined: "+flag) ||
		strings.Contains(msg, "unknown flag: -"+flag)
}

func withoutFlagValue(argv []string, flag string) []string {
	out := make([]string, 0, len(argv))
	for i := 0; i < len(argv); i++ {
		if argv[i] == flag {
			if i+1 < len(argv) {
				i++
			}
			continue
		}
		out = append(out, argv[i])
	}
	return out
}

type commandSink struct {
	argv    []string
	timeout time.Duration
	runner  Runner
	now     func() time.Time
}

func (s *commandSink) Notify(ctx context.Context, ev Event) error {
	if len(s.argv) == 0 || strings.TrimSpace(s.argv[0]) == "" {
		return errors.New("command sink: empty argv")
	}
	if _, err := s.runner.LookPath(s.argv[0]); err != nil {
		return fmt.Errorf("command sink: executable %q not found: %w", s.argv[0], err)
	}
	payload, err := encodeEventJSONLine(normalizeEvent(ev, s.now))
	if err != nil {
		return fmt.Errorf("command sink: encode event: %w", err)
	}
	return runExternal(ctx, s.runner, "command sink", slices.Clone(s.argv), payload, s.timeout)
}

type writerSink struct {
	mu     sync.Mutex
	label  string
	format string
	w      io.Writer
	now    func() time.Time
}

func (s *writerSink) Notify(_ context.Context, ev Event) error {
	line, err := formatLine(normalizeEvent(ev, s.now), s.format)
	if err != nil {
		return fmt.Errorf("%s sink: %w", s.label, err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.w.Write(line); err != nil {
		return fmt.Errorf("%s sink: write: %w", s.label, err)
	}
	return nil
}

type fileSink struct {
	mu     sync.Mutex
	path   string
	format string
	now    func() time.Time
}

func (s *fileSink) Notify(_ context.Context, ev Event) error {
	line, err := formatLine(normalizeEvent(ev, s.now), s.format)
	if err != nil {
		return fmt.Errorf("file sink: %w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("file sink: create directory %s: %w", dir, err)
	}
	f, err := os.OpenFile(s.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return fmt.Errorf("file sink: open %s: %w", s.path, err)
	}
	_, writeErr := f.Write(line)
	closeErr := f.Close()
	if writeErr != nil {
		return fmt.Errorf("file sink: write %s: %w", s.path, writeErr)
	}
	if closeErr != nil {
		return fmt.Errorf("file sink: close %s: %w", s.path, closeErr)
	}
	return nil
}

func runExternal(ctx context.Context, runner Runner, label string, argv []string, stdin []byte, timeout time.Duration) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	_, stderr, err := runner.Run(callCtx, argv, stdin)
	if err == nil {
		return nil
	}
	suffix := formatStderrSuffix(stderr)
	if errors.Is(callCtx.Err(), context.DeadlineExceeded) {
		return fmt.Errorf("%s %q timed out after %s%s", label, argv[0], timeout, suffix)
	}
	return fmt.Errorf("%s %q: %w%s", label, argv[0], err, suffix)
}

func formatStderrSuffix(stderr []byte) string {
	trimmed := strings.TrimSpace(string(stderr))
	if trimmed == "" {
		return ""
	}
	return ": " + trimmed
}

func encodeEventJSONLine(ev Event) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(ev); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func formatLine(ev Event, format string) ([]byte, error) {
	if format == FormatJSONL {
		return encodeEventJSONLine(ev)
	}
	return []byte(formatTextLine(ev) + "\n"), nil
}

func formatTextLine(ev Event) string {
	var b strings.Builder
	b.WriteString(ev.Timestamp.UTC().Format(time.RFC3339))
	b.WriteString(" [")
	b.WriteString(string(ev.Severity))
	b.WriteString("]")
	if tag := formatSourceKind(ev.Source, ev.Kind); tag != "" {
		b.WriteByte(' ')
		b.WriteString(tag)
	}
	if subj := collapseWhitespace(ev.Subject); subj != "" {
		b.WriteString(" (")
		b.WriteString(subj)
		b.WriteByte(')')
	}
	if title := collapseWhitespace(ev.Title); title != "" {
		b.WriteString(": ")
		b.WriteString(title)
	}
	if body := collapseWhitespace(ev.Body); body != "" {
		b.WriteString(" - ")
		b.WriteString(body)
	}
	return b.String()
}

func formatAgentbusMessage(ev Event) string {
	sev := ev.Severity
	if sev == "" {
		sev = SeverityInfo
	}
	var head strings.Builder
	if src := strings.TrimSpace(ev.Source); src != "" {
		head.WriteByte('[')
		head.WriteString(src)
		head.WriteString("] ")
	}
	head.WriteString(string(sev))
	if kind := strings.TrimSpace(ev.Kind); kind != "" {
		head.WriteByte(' ')
		head.WriteString(kind)
	}
	if subj := strings.TrimSpace(ev.Subject); subj != "" {
		head.WriteString(" (")
		head.WriteString(subj)
		head.WriteByte(')')
	}
	if title := strings.TrimSpace(ev.Title); title != "" {
		head.WriteString(": ")
		head.WriteString(title)
	}
	msg := strings.TrimSpace(head.String())
	if body := strings.TrimSpace(ev.Body); body != "" {
		if msg == "" {
			msg = body
		} else {
			msg += "\n" + body
		}
	}
	if msg == "" {
		return "notification"
	}
	return msg
}

func formatDecideQuestion(ev Event) string {
	sev := ev.Severity
	if sev == "" {
		sev = SeverityInfo
	}
	var first strings.Builder
	if tag := formatSourceKind(ev.Source, ev.Kind); tag != "" {
		first.WriteString(tag)
		first.WriteString(" [")
		first.WriteString(string(sev))
		first.WriteByte(']')
	} else {
		first.WriteByte('[')
		first.WriteString(string(sev))
		first.WriteByte(']')
	}
	if title := collapseWhitespace(ev.Title); title != "" {
		first.WriteString(": ")
		first.WriteString(title)
	}
	header := truncateRunes(first.String(), decideMaxFirstLineRunes)

	var bullets []string
	if subj := truncateRunes(collapseWhitespace(ev.Subject), 140); subj != "" {
		bullets = append(bullets, "- subject: "+subj)
	}
	if body := strings.TrimSpace(ev.Body); body != "" {
		remaining := decideMaxBodyChars
		for _, rawLine := range strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n") {
			line := strings.TrimSpace(rawLine)
			if line == "" {
				continue
			}
			line = truncateRunes(line, 150)
			if len(line)+4 > remaining {
				break
			}
			bullets = append(bullets, "- "+line)
			remaining -= len(line) + 3
		}
	}
	if len(bullets) == 0 {
		return header
	}
	return header + "\n\n" + strings.Join(bullets, "\n")
}

func formatSourceKind(source, kind string) string {
	src := collapseWhitespace(source)
	k := collapseWhitespace(kind)
	switch {
	case src != "" && k != "":
		return src + "/" + k
	case src != "":
		return src
	default:
		return k
	}
}

func collapseWhitespace(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func truncateRunes(s string, max int) string {
	if max <= 0 {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	if max <= 3 {
		return string(runes[:max])
	}
	return string(runes[:max-3]) + "..."
}
