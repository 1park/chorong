package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"
)

// Sink kind identifiers accepted by SinkConfig.Kind.
const (
	KindNone     = "none"
	KindAgentbus = "agentbus"
	KindDecide   = "decide"
	KindCommand  = "command"
	KindStderr   = "stderr"
	KindFile     = "file"
)

// Output formats accepted by stderr and file sinks.
const (
	FormatText  = "text"
	FormatJSONL = "jsonl"
)

// DefaultTimeout bounds one sink delivery when SinkConfig.Timeout is zero.
const DefaultTimeout = 10 * time.Second

// Duration is a time.Duration that supports both TOML and JSON marshaling and
// unmarshaling from either Go duration strings (such as "10s") or integer
// nanosecond counts.
type Duration time.Duration

// Duration returns d as a standard time.Duration.
func (d Duration) Duration() time.Duration {
	return time.Duration(d)
}

// String formats d using time.Duration.String.
func (d Duration) String() string {
	return time.Duration(d).String()
}

// UnmarshalText parses a Go duration string (empty parses as zero).
func (d *Duration) UnmarshalText(text []byte) error {
	s := strings.TrimSpace(string(text))
	if s == "" {
		*d = 0
		return nil
	}
	parsed, err := time.ParseDuration(s)
	if err != nil {
		return err
	}
	*d = Duration(parsed)
	return nil
}

// MarshalText formats d as a Go duration string.
func (d Duration) MarshalText() ([]byte, error) {
	return []byte(time.Duration(d).String()), nil
}

// UnmarshalJSON parses either a Go duration string or an integer nanosecond count.
func (d *Duration) UnmarshalJSON(data []byte) error {
	parsed, err := parseJSONDuration(data)
	if err != nil {
		return err
	}
	*d = Duration(parsed)
	return nil
}

// MarshalJSON formats d as a Go duration string.
func (d Duration) MarshalJSON() ([]byte, error) {
	return json.Marshal(time.Duration(d).String())
}

// SinkConfig configures a single notification boundary sink.
// It supports both TOML (e.g. [[notify]]) and JSON unmarshaling.
type SinkConfig struct {
	Kind        string   `toml:"kind" json:"kind"`
	Events      []string `toml:"events,omitempty" json:"events,omitempty"`
	MinSeverity Severity `toml:"min_severity,omitempty" json:"min_severity,omitempty"`
	Timeout     Duration `toml:"timeout,omitempty" json:"timeout,omitempty"`

	// Shared binary override for agentbus and decide sinks.
	Bin string `toml:"bin,omitempty" json:"bin,omitempty"`

	// agentbus sink target (recipient name or handle).
	To string `toml:"to,omitempty" json:"to,omitempty"`

	// decide sink options.
	Class      string `toml:"class,omitempty" json:"class,omitempty"`
	DecideKind string `toml:"decide_kind,omitempty" json:"decide_kind,omitempty"`
	Owner      string `toml:"owner,omitempty" json:"owner,omitempty"`

	// command sink executable and arguments (invoked directly, never via shell).
	Argv []string `toml:"argv,omitempty" json:"argv,omitempty"`

	// stderr and file sink options.
	Format string `toml:"format,omitempty" json:"format,omitempty"`
	Path   string `toml:"path,omitempty" json:"path,omitempty"`
}

func parseJSONDuration(raw json.RawMessage) (time.Duration, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return 0, nil
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return 0, err
		}
		if strings.TrimSpace(s) == "" {
			return 0, nil
		}
		return time.ParseDuration(s)
	}
	var ns int64
	if err := json.Unmarshal(trimmed, &ns); err != nil {
		return 0, err
	}
	return time.Duration(ns), nil
}

// Validate checks that c is well-formed and has all required fields for Kind.
func (c SinkConfig) Validate() error {
	if c.Timeout < 0 {
		return fmt.Errorf("negative timeout %s", c.Timeout)
	}
	if c.MinSeverity != "" && !c.MinSeverity.Valid() {
		return fmt.Errorf("invalid min_severity %q (want info, warn, or error)", c.MinSeverity)
	}
	for i, ev := range c.Events {
		if strings.TrimSpace(ev) == "" {
			return fmt.Errorf("events[%d] must not be empty", i)
		}
	}

	switch c.Kind {
	case KindNone:
		return nil
	case KindAgentbus:
		if strings.TrimSpace(c.To) == "" {
			return errors.New(`agentbus sink requires non-empty "to"`)
		}
		return nil
	case KindDecide:
		return nil
	case KindCommand:
		if len(c.Argv) == 0 || strings.TrimSpace(c.Argv[0]) == "" {
			return errors.New(`command sink requires non-empty "argv"`)
		}
		return nil
	case KindStderr:
		return validateFormat(c.Format)
	case KindFile:
		if strings.TrimSpace(c.Path) == "" {
			return errors.New(`file sink requires non-empty "path"`)
		}
		return validateFormat(c.Format)
	default:
		return fmt.Errorf("unknown sink kind %q (want none, agentbus, decide, command, stderr, or file)", c.Kind)
	}
}

func validateFormat(format string) error {
	switch format {
	case "", FormatText, FormatJSONL:
		return nil
	default:
		return fmt.Errorf("invalid format %q (want text or jsonl)", format)
	}
}

func (c SinkConfig) effectiveTimeout() time.Duration {
	if c.Timeout > 0 {
		return c.Timeout.Duration()
	}
	return DefaultTimeout
}

func (c SinkConfig) effectiveFormat() string {
	if c.Format != "" {
		return c.Format
	}
	return FormatText
}

// Runner abstracts external binary lookup and command execution for sinks and
// preflight checks.
type Runner interface {
	LookPath(file string) (string, error)
	Run(ctx context.Context, argv []string, stdin []byte) (stdout, stderr []byte, err error)
}

// BuildOptions supplies optional runtime dependencies for Build and Check.
// Zero values fall back to standard OS implementations.
type BuildOptions struct {
	Runner Runner
	Stderr io.Writer
	Now    func() time.Time
}

func (o BuildOptions) resolved() BuildOptions {
	if o.Runner == nil {
		o.Runner = osRunner{}
	}
	if o.Stderr == nil {
		o.Stderr = os.Stderr
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return o
}

type osRunner struct{}

func (osRunner) LookPath(file string) (string, error) {
	return exec.LookPath(file)
}

func (osRunner) Run(ctx context.Context, argv []string, stdin []byte) ([]byte, []byte, error) {
	if len(argv) == 0 || strings.TrimSpace(argv[0]) == "" {
		return nil, nil, errors.New("command argv must be non-empty")
	}
	// argv[0] comes from operator sink config or built-in adapter binary names; never invoked via a shell.
	// nosemgrep: go.lang.security.audit.dangerous-exec-command.dangerous-exec-command
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...) //nolint:gosec // G204: operator-configured executable and args, no shell
	cmd.WaitDelay = 200 * time.Millisecond
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	return stdout.Bytes(), stderr.Bytes(), err
}

// Build validates cfgs and constructs a Notifier that fans out to all active
// sinks with per-sink filtering. It returns Nop{} when cfgs is empty or
// contains only "none" sinks.
func Build(cfgs []SinkConfig, opts BuildOptions) (Notifier, error) {
	for i, cfg := range cfgs {
		if err := cfg.Validate(); err != nil {
			return nil, fmt.Errorf("notify sink[%d]: %w", i, err)
		}
	}

	resolved := opts.resolved()
	sinks := make([]Notifier, 0, len(cfgs))
	for _, cfg := range cfgs {
		sink, ok := buildSink(cfg, resolved)
		if !ok {
			continue
		}
		if len(cfg.Events) > 0 || cfg.MinSeverity != "" {
			sink = Filter{
				Notifier:    sink,
				Events:      slices.Clone(cfg.Events),
				MinSeverity: cfg.MinSeverity,
			}
		}
		sinks = append(sinks, sink)
	}

	switch len(sinks) {
	case 0:
		return Nop{}, nil
	case 1:
		return sinks[0], nil
	default:
		return Multi(sinks), nil
	}
}

func buildSink(cfg SinkConfig, opts BuildOptions) (Notifier, bool) {
	switch cfg.Kind {
	case KindNone:
		return nil, false
	case KindAgentbus:
		return &agentbusSink{
			to:      cfg.To,
			bin:     cfg.Bin,
			timeout: cfg.effectiveTimeout(),
			runner:  opts.Runner,
		}, true
	case KindDecide:
		return &decideSink{
			class:      cfg.Class,
			decideKind: cfg.DecideKind,
			owner:      cfg.Owner,
			bin:        cfg.Bin,
			timeout:    cfg.effectiveTimeout(),
			runner:     opts.Runner,
		}, true
	case KindCommand:
		return &commandSink{
			argv:    slices.Clone(cfg.Argv),
			timeout: cfg.effectiveTimeout(),
			runner:  opts.Runner,
			now:     opts.Now,
		}, true
	case KindStderr:
		return &writerSink{
			label:  "stderr",
			format: cfg.effectiveFormat(),
			w:      opts.Stderr,
			now:    opts.Now,
		}, true
	case KindFile:
		return &fileSink{
			path:   cfg.Path,
			format: cfg.effectiveFormat(),
			now:    opts.Now,
		}, true
	default:
		return nil, false
	}
}
