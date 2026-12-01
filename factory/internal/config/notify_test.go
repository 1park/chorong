package config_test

import (
	"strings"
	"testing"
	"time"

	"github.com/chorong-sh/chorong/pkg/notify"
)

func TestNotifyConfigLoadAndExpand(t *testing.T) {
	body := `
[[notify]]
kind = "agentbus"
to = "coordinator"
events = ["stuck", "error"]
min_severity = "warn"
timeout = "15s"
bin = "~/bin/agentbus"

[[notify]]
kind = "decide"
events = ["stuck"]
class = "request"
decide_kind = "relay"
owner = "factory"

[[notify]]
kind = "command"
argv = ["~/bin/alert-hook", "--json"]

[[notify]]
kind = "file"
path = "~/.local/state/factory/events.jsonl"
format = "jsonl"
`
	cfg, err := loadConfigBody(t, body)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if len(cfg.Notify) != 4 {
		t.Fatalf("len(Notify) = %d, want 4", len(cfg.Notify))
	}
	if cfg.Notify[0].Kind != notify.KindAgentbus || cfg.Notify[0].To != "coordinator" {
		t.Errorf("Notify[0] = %+v", cfg.Notify[0])
	}
	if cfg.Notify[0].Timeout.Duration() != 15*time.Second {
		t.Errorf("Notify[0].Timeout = %v, want 15s", cfg.Notify[0].Timeout)
	}
	if cfg.Notify[0].Bin != "/home/u/bin/agentbus" {
		t.Errorf("Notify[0].Bin = %q, want /home/u/bin/agentbus", cfg.Notify[0].Bin)
	}
	if cfg.Notify[1].Kind != notify.KindDecide || cfg.Notify[1].Owner != "factory" {
		t.Errorf("Notify[1] = %+v", cfg.Notify[1])
	}
	if cfg.Notify[2].Argv[0] != "/home/u/bin/alert-hook" {
		t.Errorf("Notify[2].Argv[0] = %q, want /home/u/bin/alert-hook", cfg.Notify[2].Argv[0])
	}
	if cfg.Notify[3].Path != "/home/u/.local/state/factory/events.jsonl" || cfg.Notify[3].Format != notify.FormatJSONL {
		t.Errorf("Notify[3] = %+v", cfg.Notify[3])
	}
}

func TestNotifyConfigValidationErrors(t *testing.T) {
	tests := []struct {
		name    string
		body    string
		wantErr string
	}{
		{
			name:    "unknown kind",
			body:    "[[notify]]\nkind = \"email\"",
			wantErr: "unknown sink kind",
		},
		{
			name:    "agentbus missing to",
			body:    "[[notify]]\nkind = \"agentbus\"",
			wantErr: `agentbus sink requires non-empty "to"`,
		},
		{
			name:    "command missing argv",
			body:    "[[notify]]\nkind = \"command\"",
			wantErr: `command sink requires non-empty "argv"`,
		},
		{
			name:    "file missing path",
			body:    "[[notify]]\nkind = \"file\"",
			wantErr: `file sink requires non-empty "path"`,
		},
		{
			name:    "invalid min_severity",
			body:    "[[notify]]\nkind = \"stderr\"\nmin_severity = \"critical\"",
			wantErr: "min_severity",
		},
		{
			name:    "unknown field",
			body:    "[[notify]]\nkind = \"stderr\"\nextra = \"x\"",
			wantErr: "unknown key notify.extra",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := loadConfigBody(t, tc.body)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("Load() error = %v, want substring %q", err, tc.wantErr)
			}
		})
	}
}
