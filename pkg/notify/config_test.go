package notify_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pelletier/go-toml/v2"

	"github.com/chorong-sh/chorong/pkg/notify"
)

func TestSinkConfigTOMLUnmarshal(t *testing.T) {
	const rawTOML = `
[[notify]]
kind = "agentbus"
to = "ops/inbox"
events = ["stuck", "error"]
min_severity = "warn"
timeout = "15s"
bin = "/opt/bin/agentbus"

[[notify]]
kind = "decide"
class = "request"
decide_kind = "relay"
owner = "factory"

[[notify]]
kind = "command"
argv = ["my-hook", "--channel", "ops"]
timeout = "3s"

[[notify]]
kind = "file"
path = "/tmp/notify.jsonl"
format = "jsonl"
`
	var doc struct {
		Notify []notify.SinkConfig `toml:"notify"`
	}
	if err := toml.Unmarshal([]byte(rawTOML), &doc); err != nil {
		t.Fatalf("toml.Unmarshal() error = %v", err)
	}
	if len(doc.Notify) != 4 {
		t.Fatalf("got %d sinks, want 4", len(doc.Notify))
	}
	for i, cfg := range doc.Notify {
		if err := cfg.Validate(); err != nil {
			t.Errorf("sink[%d].Validate() = %v", i, err)
		}
	}
	if doc.Notify[0].Timeout.Duration() != 15*time.Second {
		t.Errorf("sink[0].Timeout = %v, want 15s", doc.Notify[0].Timeout)
	}
	if doc.Notify[0].To != "ops/inbox" || doc.Notify[0].Bin != "/opt/bin/agentbus" {
		t.Errorf("sink[0] = %+v", doc.Notify[0])
	}
	if doc.Notify[1].Class != "request" || doc.Notify[1].DecideKind != "relay" || doc.Notify[1].Owner != "factory" {
		t.Errorf("sink[1] = %+v", doc.Notify[1])
	}
	if len(doc.Notify[2].Argv) != 3 || doc.Notify[2].Timeout.Duration() != 3*time.Second {
		t.Errorf("sink[2] = %+v", doc.Notify[2])
	}
	if doc.Notify[3].Format != notify.FormatJSONL || doc.Notify[3].Path != "/tmp/notify.jsonl" {
		t.Errorf("sink[3] = %+v", doc.Notify[3])
	}
}

func TestSinkConfigJSONUnmarshal(t *testing.T) {
	const rawJSON = `[
		{
			"kind": "agentbus",
			"to": "pm/coord",
			"events": ["settled"],
			"min_severity": "info",
			"timeout": "12s"
		},
		{
			"kind": "command",
			"argv": ["webhook-notify"],
			"timeout": 5000000000
		},
		{
			"kind": "stderr",
			"format": "text"
		}
	]`
	var cfgs []notify.SinkConfig
	if err := json.Unmarshal([]byte(rawJSON), &cfgs); err != nil {
		t.Fatalf("json.Unmarshal() error = %v", err)
	}
	if len(cfgs) != 3 {
		t.Fatalf("got %d sinks, want 3", len(cfgs))
	}
	for i, cfg := range cfgs {
		if err := cfg.Validate(); err != nil {
			t.Errorf("sink[%d].Validate() = %v", i, err)
		}
	}
	if cfgs[0].Timeout.Duration() != 12*time.Second {
		t.Errorf("cfgs[0].Timeout = %v, want 12s", cfgs[0].Timeout)
	}
	if cfgs[1].Timeout.Duration() != 5*time.Second {
		t.Errorf("cfgs[1].Timeout = %v, want 5s", cfgs[1].Timeout)
	}
}

func TestSinkConfigJSONUnmarshalInvalidTimeout(t *testing.T) {
	var cfg notify.SinkConfig
	err := json.Unmarshal([]byte(`{"kind":"stderr","timeout":"not-a-duration"}`), &cfg)
	if err == nil {
		t.Fatal("expected error for invalid JSON duration")
	}

	const negTOML = `
kind = "stderr"
timeout = "-2s"
`
	var tomlCfg notify.SinkConfig
	if err := toml.Unmarshal([]byte(negTOML), &tomlCfg); err != nil {
		t.Fatalf("toml.Unmarshal() error = %v", err)
	}
	if err := tomlCfg.Validate(); err == nil || !strings.Contains(err.Error(), "negative timeout") {
		t.Fatalf("Validate() error = %v, want negative timeout", err)
	}
}

func TestSinkConfigValidate(t *testing.T) {
	tests := []struct {
		name    string
		cfg     notify.SinkConfig
		wantErr string
	}{
		{
			name: "valid none",
			cfg:  notify.SinkConfig{Kind: notify.KindNone},
		},
		{
			name: "valid agentbus",
			cfg:  notify.SinkConfig{Kind: notify.KindAgentbus, To: "ops/inbox"},
		},
		{
			name: "valid decide",
			cfg:  notify.SinkConfig{Kind: notify.KindDecide},
		},
		{
			name: "valid command",
			cfg:  notify.SinkConfig{Kind: notify.KindCommand, Argv: []string{"echo"}},
		},
		{
			name: "valid stderr",
			cfg:  notify.SinkConfig{Kind: notify.KindStderr, Format: notify.FormatJSONL},
		},
		{
			name: "valid file",
			cfg:  notify.SinkConfig{Kind: notify.KindFile, Path: "/tmp/out.log"},
		},
		{
			name:    "empty kind",
			cfg:     notify.SinkConfig{},
			wantErr: "unknown sink kind",
		},
		{
			name:    "unknown kind",
			cfg:     notify.SinkConfig{Kind: "slack"},
			wantErr: "unknown sink kind",
		},
		{
			name:    "agentbus without to",
			cfg:     notify.SinkConfig{Kind: notify.KindAgentbus},
			wantErr: `requires non-empty "to"`,
		},
		{
			name:    "agentbus whitespace to",
			cfg:     notify.SinkConfig{Kind: notify.KindAgentbus, To: "   "},
			wantErr: `requires non-empty "to"`,
		},
		{
			name:    "command without argv",
			cfg:     notify.SinkConfig{Kind: notify.KindCommand},
			wantErr: `requires non-empty "argv"`,
		},
		{
			name:    "command empty argv[0]",
			cfg:     notify.SinkConfig{Kind: notify.KindCommand, Argv: []string{"  ", "arg"}},
			wantErr: `requires non-empty "argv"`,
		},
		{
			name:    "file without path",
			cfg:     notify.SinkConfig{Kind: notify.KindFile},
			wantErr: `requires non-empty "path"`,
		},
		{
			name:    "file invalid format",
			cfg:     notify.SinkConfig{Kind: notify.KindFile, Path: "/tmp/a.log", Format: "yaml"},
			wantErr: "invalid format",
		},
		{
			name:    "stderr invalid format",
			cfg:     notify.SinkConfig{Kind: notify.KindStderr, Format: "xml"},
			wantErr: "invalid format",
		},
		{
			name:    "invalid min_severity",
			cfg:     notify.SinkConfig{Kind: notify.KindStderr, MinSeverity: "critical"},
			wantErr: "invalid min_severity",
		},
		{
			name:    "negative timeout",
			cfg:     notify.SinkConfig{Kind: notify.KindStderr, Timeout: notify.Duration(-time.Second)},
			wantErr: "negative timeout",
		},
		{
			name:    "empty event entry",
			cfg:     notify.SinkConfig{Kind: notify.KindStderr, Events: []string{"stuck", " "}},
			wantErr: "events[1] must not be empty",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.cfg.Validate()
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("Validate() unexpected error = %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("Validate() error = %v, want substring %q", err, tc.wantErr)
			}
		})
	}
}

func TestBuildEmptyAndNoneReturnsNop(t *testing.T) {
	n, err := notify.Build(nil, notify.BuildOptions{})
	if err != nil {
		t.Fatalf("Build(nil) error = %v", err)
	}
	if _, ok := n.(notify.Nop); !ok {
		t.Fatalf("Build(nil) type = %T, want notify.Nop", n)
	}

	n, err = notify.Build([]notify.SinkConfig{{Kind: notify.KindNone}}, notify.BuildOptions{})
	if err != nil {
		t.Fatalf("Build(none) error = %v", err)
	}
	if _, ok := n.(notify.Nop); !ok {
		t.Fatalf("Build(none) type = %T, want notify.Nop", n)
	}
}

func TestBuildRejectsInvalidConfig(t *testing.T) {
	_, err := notify.Build([]notify.SinkConfig{
		{Kind: notify.KindStderr},
		{Kind: notify.KindAgentbus},
	}, notify.BuildOptions{})
	if err == nil || !strings.Contains(err.Error(), "notify sink[1]") {
		t.Fatalf("Build() error = %v, want notify sink[1] error", err)
	}
}

func TestBuildFiltersAndContinuesPastFailure(t *testing.T) {
	runner := &fakeRunner{
		runFn: func(_ context.Context, argv []string, _ []byte) ([]byte, []byte, error) {
			return nil, []byte("daemon down"), errors.New("exit status 1")
		},
	}
	var stderr bytes.Buffer
	filePath := filepath.Join(t.TempDir(), "events.jsonl")

	n, err := notify.Build([]notify.SinkConfig{
		{
			Kind:        notify.KindAgentbus,
			To:          "ops/inbox",
			MinSeverity: notify.SeverityWarn,
		},
		{
			Kind:   notify.KindStderr,
			Events: []string{"stuck"},
			Format: notify.FormatText,
		},
		{
			Kind:        notify.KindFile,
			MinSeverity: notify.SeverityInfo,
			Format:      notify.FormatJSONL,
			Path:        filePath,
		},
	}, notify.BuildOptions{
		Runner: runner,
		Stderr: &stderr,
		Now:    func() time.Time { return time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatalf("Build() error = %v", err)
	}

	// Warn + "stuck" hits all 3 sinks; agentbus fails, stderr and file still receive.
	err = n.Notify(context.Background(), notify.Event{
		Source:   "factory",
		Kind:     "stuck",
		Severity: notify.SeverityWarn,
		Title:    "worker stalled",
	})
	if err == nil || !strings.Contains(err.Error(), "daemon down") {
		t.Fatalf("Notify() error = %v, want daemon down", err)
	}
	if !strings.Contains(stderr.String(), "worker stalled") {
		t.Errorf("stderr = %q, want worker stalled", stderr.String())
	}

	// Info + "settled" skips agentbus (min_severity=warn) and stderr (events=[stuck]), hits file only.
	if err := n.Notify(context.Background(), notify.Event{
		Source:   "factory",
		Kind:     "settled",
		Severity: notify.SeverityInfo,
		Title:    "PR merged",
	}); err != nil {
		t.Fatalf("second Notify() unexpected error = %v", err)
	}
}
