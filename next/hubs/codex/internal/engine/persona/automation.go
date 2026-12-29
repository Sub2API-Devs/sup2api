package persona

import (
	"math"

	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/fieldcheck"
)

const (
	// ThresholdDirGTE and ThresholdDirLTE select weekly remaining-days comparison direction.
	ThresholdDirGTE = "gte"
	ThresholdDirLTE = "lte"

	// DefaultAutoResetDays and MaxAutoResetDays bound the weekly auto-reset remaining-days threshold.
	DefaultAutoResetDays = 3.0
	MaxAutoResetDays     = 7.0
)

// EffectiveAutoResetEnabled reports whether global automatic reset-credit consumption is enabled.
func (s *Settings) EffectiveAutoResetEnabled() bool {
	return s != nil && s.AutoResetEnabled
}

// EffectiveAutoCreditsEnabled reports whether global automatic Credits consumption is enabled.
func (s *Settings) EffectiveAutoCreditsEnabled() bool {
	return s != nil && s.AutoCreditsEnabled
}

// EffectiveAutoResetThresholdDir returns "lte" when explicitly selected, otherwise "gte".
func (s *Settings) EffectiveAutoResetThresholdDir() string {
	if s != nil && s.AutoResetThresholdDir == ThresholdDirLTE {
		return ThresholdDirLTE
	}
	return ThresholdDirGTE
}

// EffectiveAutoResetDays returns a finite [0, 7] day threshold, falling back to 3.
func (s *Settings) EffectiveAutoResetDays() float64 {
	if s == nil || math.IsNaN(s.AutoResetDays) || math.IsInf(s.AutoResetDays, 0) ||
		s.AutoResetDays < 0 || s.AutoResetDays > MaxAutoResetDays {
		return DefaultAutoResetDays
	}
	return s.AutoResetDays
}

func applyAutomationSettings(s *Settings, m map[string]any) (bool, error) {
	if math.IsNaN(s.AutoResetDays) || math.IsInf(s.AutoResetDays, 0) ||
		s.AutoResetDays < 0 || s.AutoResetDays > MaxAutoResetDays {
		return false, fieldcheck.Check(nil).Add(
			"auto_reset_days",
			"range",
			"auto_reset_days must be between 0 and 7 / auto_reset_days 必须在 0 到 7 之间",
		).Err()
	}
	changed := false
	if rawDir, present := m["auto_reset_threshold_dir"]; present {
		dir, _ := rawDir.(string)
		switch dir {
		case "":
			s.AutoResetThresholdDir = ThresholdDirGTE
			m["auto_reset_threshold_dir"] = ThresholdDirGTE
			changed = true
		case ThresholdDirGTE, ThresholdDirLTE:
			s.AutoResetThresholdDir = dir
		default:
			return false, fieldcheck.Check(nil).Add(
				"auto_reset_threshold_dir",
				"enum",
				"auto_reset_threshold_dir must be gte or lte / auto_reset_threshold_dir 必须是 gte 或 lte",
			).Err()
		}
	} else {
		s.AutoResetThresholdDir = ThresholdDirGTE
	}
	return changed, nil
}
