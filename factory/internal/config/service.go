package config

import (
	"errors"
	"fmt"
	"strings"
	"time"

	pkgservice "github.com/chorong-sh/chorong/pkg/service"
)

const (
	// ServiceModeSchedule runs periodic `factory tick --apply` executions.
	ServiceModeSchedule = string(pkgservice.ModeSchedule)
	// ServiceModeDaemon runs `factory run --interval <interval> --apply` supervised for restarts.
	ServiceModeDaemon = string(pkgservice.ModeDaemon)
	// DefaultServiceInterval is the default schedule/daemon tick interval.
	DefaultServiceInterval = 10 * time.Minute
)

// Service configures `factory service` background management.
type Service struct {
	Backend  string
	Mode     string
	Interval time.Duration
	Cron     string
	Source   string
	All      bool

	intervalSet bool
}

// IntervalExplicit reports whether interval was explicitly configured in TOML.
func (s Service) IntervalExplicit() bool {
	return s.intervalSet
}

type rawService struct {
	Backend  *string `toml:"backend"`
	Mode     *string `toml:"mode"`
	Interval *string `toml:"interval"`
	Cron     *string `toml:"cron"`
	Source   *string `toml:"source"`
	All      *bool   `toml:"all"`
}

func defaultService() Service {
	return Service{
		Backend:  pkgservice.BackendAuto,
		Mode:     ServiceModeSchedule,
		Interval: DefaultServiceInterval,
	}
}

func (raw *rawService) toService() (Service, error) {
	s := defaultService()
	if raw == nil {
		return s, nil
	}
	if raw.Backend != nil {
		trimmed := strings.ToLower(strings.TrimSpace(*raw.Backend))
		if trimmed == "" {
			return Service{}, errors.New("service.backend: expected auto, launchd, systemd, or cron, found empty")
		}
		s.Backend = trimmed
	}
	if raw.Mode != nil {
		trimmed := strings.ToLower(strings.TrimSpace(*raw.Mode))
		if trimmed == "" {
			return Service{}, fmt.Errorf("service.mode: expected %q or %q, found empty", ServiceModeSchedule, ServiceModeDaemon)
		}
		s.Mode = trimmed
	}
	if raw.Interval != nil {
		trimmed := strings.TrimSpace(*raw.Interval)
		if trimmed == "" {
			return Service{}, errors.New("service.interval: expected a duration >= 1m, found empty")
		}
		d, err := time.ParseDuration(trimmed)
		if err != nil {
			return Service{}, fmt.Errorf("service.interval: expected a duration, found %q: %w", *raw.Interval, err)
		}
		s.Interval = d
		s.intervalSet = true
	}
	if raw.Cron != nil {
		trimmed := strings.TrimSpace(*raw.Cron)
		if trimmed == "" {
			return Service{}, errors.New("service.cron: expected a 5-field cron expression, found empty")
		}
		s.Cron = trimmed
	}
	if raw.Source != nil {
		trimmed := strings.TrimSpace(*raw.Source)
		if trimmed == "" {
			return Service{}, errors.New("service.source: expected a non-empty source key, found empty")
		}
		s.Source = trimmed
	}
	if raw.All != nil {
		s.All = *raw.All
	}
	return s, nil
}

func validateService(cfg *Config) error {
	s := cfg.Service
	if err := (pkgservice.Config{Backend: s.Backend}).Validate(); err != nil {
		return fmt.Errorf("service.backend: %w", err)
	}
	switch s.Mode {
	case ServiceModeSchedule, ServiceModeDaemon:
	default:
		return fmt.Errorf("service.mode: expected %q or %q, found %q", ServiceModeSchedule, ServiceModeDaemon, s.Mode)
	}
	if s.Interval < time.Minute {
		return fmt.Errorf("service.interval: expected duration >= 1m, found %s", s.Interval)
	}
	if s.Cron != "" {
		if s.Mode == ServiceModeDaemon {
			return errors.New("service.cron: cannot be set in daemon mode")
		}
		if s.intervalSet {
			return errors.New("service: interval and cron are mutually exclusive")
		}
		if err := (pkgservice.Spec{
			Name: "factory",
			Mode: pkgservice.ModeSchedule,
			Args: []string{"factory"},
			Cron: s.Cron,
		}).Validate(); err != nil {
			return fmt.Errorf("service.cron: %w", err)
		}
	}
	if s.All && s.Source != "" {
		return errors.New("service: expected all or source, found both")
	}
	if s.Source != "" && !hasSourceKey(cfg.Sources, s.Source) {
		return fmt.Errorf("service.source: expected a configured source key, found %q", s.Source)
	}
	return nil
}

func hasSourceKey(sources []Source, key string) bool {
	for i := range sources {
		if sources[i].Kind+":"+sources[i].Name == key {
			return true
		}
	}
	return false
}
