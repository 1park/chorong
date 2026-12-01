package config_test

import (
	"strings"
	"testing"
	"time"

	"github.com/chorong-sh/chorong/factory/internal/config"
	pkgservice "github.com/chorong-sh/chorong/pkg/service"
)

func loadConfigBody(t *testing.T, body string) (*config.Config, error) {
	t.Helper()
	fsys := newFake(t)
	fsys.file("/work/factory.toml", body+"\n"+docNamed("experimental", "/work/repo"), 0o600)
	return config.Load("", fsys.environment())
}

func TestServiceDefaultsWhenOmitted(t *testing.T) {
	cfg, err := loadConfigBody(t, "")
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.ServiceConfigured {
		t.Fatal("ServiceConfigured = true, want false")
	}
	if cfg.Service.Backend != pkgservice.BackendAuto {
		t.Errorf("Backend = %q, want %q", cfg.Service.Backend, pkgservice.BackendAuto)
	}
	if cfg.Service.Mode != config.ServiceModeSchedule {
		t.Errorf("Mode = %q, want %q", cfg.Service.Mode, config.ServiceModeSchedule)
	}
	if cfg.Service.Interval != 10*time.Minute {
		t.Errorf("Interval = %s, want 10m", cfg.Service.Interval)
	}
	if cfg.Service.IntervalExplicit() {
		t.Error("IntervalExplicit = true, want false")
	}
	if cfg.Defaults.StuckAfter != 30*time.Minute {
		t.Errorf("StuckAfter = %s, want 30m", cfg.Defaults.StuckAfter)
	}
	if cfg.Defaults.NotifyCooldown != 0 {
		t.Errorf("NotifyCooldown = %s, want 0", cfg.Defaults.NotifyCooldown)
	}
}

func TestServiceValidConfigs(t *testing.T) {
	tests := []struct {
		name string
		body string
		want config.Service
	}{
		{
			name: "empty service table",
			body: "[service]",
			want: config.Service{
				Backend:  "auto",
				Mode:     "schedule",
				Interval: 10 * time.Minute,
			},
		},
		{
			name: "launchd daemon with interval and source",
			body: `
[service]
backend = "launchd"
mode = "daemon"
interval = "5m"
source = "github:experimental"
`,
			want: config.Service{
				Backend:  "launchd",
				Mode:     "daemon",
				Interval: 5 * time.Minute,
				Source:   "github:experimental",
			},
		},
		{
			name: "cron schedule with expression and all",
			body: `
[service]
backend = "cron"
mode = "schedule"
cron = "*/15 * * * *"
all = true
`,
			want: config.Service{
				Backend:  "cron",
				Mode:     "schedule",
				Interval: 10 * time.Minute,
				Cron:     "*/15 * * * *",
				All:      true,
			},
		},
		{
			name: "systemd schedule with interval",
			body: `
[service]
backend = "systemd"
interval = "15m"
`,
			want: config.Service{
				Backend:  "systemd",
				Mode:     "schedule",
				Interval: 15 * time.Minute,
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := loadConfigBody(t, tc.body)
			if err != nil {
				t.Fatalf("Load() error = %v", err)
			}
			if !cfg.ServiceConfigured {
				t.Fatal("ServiceConfigured = false, want true")
			}
			got := cfg.Service
			if got.Backend != tc.want.Backend || got.Mode != tc.want.Mode ||
				got.Interval != tc.want.Interval || got.Cron != tc.want.Cron ||
				got.Source != tc.want.Source || got.All != tc.want.All {
				t.Fatalf("Service = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestServiceValidationErrors(t *testing.T) {
	tests := []struct {
		name    string
		body    string
		wantErr string
	}{
		{
			name:    "unknown backend",
			body:    "[service]\nbackend = \"runit\"",
			wantErr: "service.backend",
		},
		{
			name:    "empty backend",
			body:    "[service]\nbackend = \"\"",
			wantErr: "service.backend",
		},
		{
			name:    "unknown mode",
			body:    "[service]\nmode = \"oneshot\"",
			wantErr: "service.mode",
		},
		{
			name:    "interval under 1m",
			body:    "[service]\ninterval = \"30s\"",
			wantErr: "service.interval",
		},
		{
			name:    "bad interval",
			body:    "[service]\ninterval = \"fast\"",
			wantErr: "service.interval",
		},
		{
			name:    "cron in daemon mode",
			body:    "[service]\nmode = \"daemon\"\ncron = \"*/5 * * * *\"",
			wantErr: "cannot be set in daemon mode",
		},
		{
			name:    "interval and cron together",
			body:    "[service]\nmode = \"schedule\"\ninterval = \"5m\"\ncron = \"*/5 * * * *\"",
			wantErr: "mutually exclusive",
		},
		{
			name:    "invalid cron expression",
			body:    "[service]\ncron = \"* * *\"",
			wantErr: "service.cron",
		},
		{
			name:    "both source and all",
			body:    "[service]\nsource = \"github:experimental\"\nall = true",
			wantErr: "found both",
		},
		{
			name:    "unknown source",
			body:    "[service]\nsource = \"github:missing\"",
			wantErr: "service.source",
		},
		{
			name:    "unknown key",
			body:    "[service]\nunknown = 1",
			wantErr: "unknown key service.unknown",
		},
		{
			name:    "negative stuck_after",
			body:    "[defaults]\nstuck_after = \"-1m\"",
			wantErr: "defaults.stuck_after",
		},
		{
			name:    "negative notify_cooldown",
			body:    "[defaults]\nnotify_cooldown = \"-1m\"",
			wantErr: "defaults.notify_cooldown",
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
