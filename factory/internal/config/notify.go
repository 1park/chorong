package config

import (
	"fmt"
	"slices"

	"github.com/chorong-sh/chorong/pkg/notify"
)

func copyNotifyConfigs(in []notify.SinkConfig) []notify.SinkConfig {
	if len(in) == 0 {
		return nil
	}
	out := make([]notify.SinkConfig, len(in))
	for i, cfg := range in {
		cfg.Events = slices.Clone(cfg.Events)
		cfg.Argv = slices.Clone(cfg.Argv)
		out[i] = cfg
	}
	return out
}

func expandNotify(sinks []notify.SinkConfig, env Env) error {
	for i := range sinks {
		if sinks[i].Path != "" {
			path, err := expandUserPath(sinks[i].Path, env)
			if err != nil {
				return fmt.Errorf("notify[%d].path: %w", i, err)
			}
			sinks[i].Path = path
		}
		if sinks[i].Bin != "" {
			bin, err := expandUserPath(sinks[i].Bin, env)
			if err != nil {
				return fmt.Errorf("notify[%d].bin: %w", i, err)
			}
			sinks[i].Bin = bin
		}
		if len(sinks[i].Argv) > 0 && sinks[i].Argv[0] != "" {
			exe, err := expandUserPath(sinks[i].Argv[0], env)
			if err != nil {
				return fmt.Errorf("notify[%d].argv[0]: %w", i, err)
			}
			sinks[i].Argv[0] = exe
		}
	}
	return nil
}

func validateNotify(sinks []notify.SinkConfig) error {
	for i, sink := range sinks {
		if err := sink.Validate(); err != nil {
			return fmt.Errorf("notify[%d]: %w", i, err)
		}
	}
	return nil
}
