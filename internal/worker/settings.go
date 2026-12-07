package worker

import "github.com/LDKhangg/nexus-hub/internal/behavior"

// jobLimits are the limits one job runs under.
type jobLimits struct {
	WallMinutes     int
	MaxTurns        int
	MaxChangedLines int
}

// effectiveSettings merges the hub settings of one lease over worker.yaml.
// A hub value that fails the check is ignored and its code returned in
// rejected (WorkerSettingCodes order). A model for the executor this worker
// does not run is ignored without a rejection. cfg is not changed.
func effectiveSettings(cfg *Config, hub behavior.WorkerSettings) (model string, lim jobLimits, rejected []string) {
	modelCode := "claude_model"
	model = cfg.Claude.Model
	if cfg.Executor == ExecutorOpencode {
		modelCode = "opencode_model"
		model = cfg.Opencode.Model
	}
	lim = jobLimits{WallMinutes: cfg.Limits.WallMinutes, MaxTurns: cfg.Limits.MaxTurns, MaxChangedLines: cfg.Limits.MaxChangedLines}
	for _, code := range behavior.WorkerSettingCodes {
		if code == "claude_model" || code == "opencode_model" {
			if code != modelCode {
				continue
			}
		}
		var only behavior.WorkerSettings
		switch code {
		case "claude_model":
			only.ClaudeModel = hub.ClaudeModel
		case "opencode_model":
			only.OpencodeModel = hub.OpencodeModel
		case "limits_wall_minutes":
			only.WallMinutes = hub.WallMinutes
		case "limits_max_turns":
			only.MaxTurns = hub.MaxTurns
		case "limits_max_changed_lines":
			only.MaxChangedLines = hub.MaxChangedLines
		}
		if _, set := only.Get(code); !set {
			continue
		}
		if only.CheckKey(code) != nil {
			rejected = append(rejected, code)
			continue
		}
		v, _ := only.Get(code)
		switch code {
		case "claude_model", "opencode_model":
			model = v
		case "limits_wall_minutes":
			lim.WallMinutes = *only.WallMinutes
		case "limits_max_turns":
			lim.MaxTurns = *only.MaxTurns
		case "limits_max_changed_lines":
			lim.MaxChangedLines = *only.MaxChangedLines
		}
	}
	return model, lim, rejected
}

// localSettings are the worker.yaml values reported in telemetry.
func localSettings(cfg *Config) *behavior.WorkerSettings {
	if cfg == nil {
		return nil
	}
	wall, turns, lines := cfg.Limits.WallMinutes, cfg.Limits.MaxTurns, cfg.Limits.MaxChangedLines
	s := &behavior.WorkerSettings{WallMinutes: &wall, MaxTurns: &turns, MaxChangedLines: &lines}
	if cfg.Executor == ExecutorOpencode {
		if m := cfg.Opencode.Model; m != "" {
			s.OpencodeModel = &m
		}
	} else if m := cfg.Claude.Model; m != "" {
		s.ClaudeModel = &m
	}
	return s
}
