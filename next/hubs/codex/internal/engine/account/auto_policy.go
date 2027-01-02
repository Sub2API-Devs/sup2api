package account

import (
	"encoding/json"
	"math"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/persona"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/accountform"
)

const (
	// AutoModeInherit, AutoModeOn, and AutoModeOff are per-account automation override modes.
	AutoModeInherit = "inherit"
	AutoModeOn      = "on"
	AutoModeOff     = "off"
)

// AutomationDefaults describes global automation defaults.
type AutomationDefaults struct {
	AutoResetEnabled      bool    `json:"auto_reset_enabled"`
	AutoResetThresholdDir string  `json:"auto_reset_threshold_dir"` // "gte" | "lte"
	AutoResetDays         float64 `json:"auto_reset_days"`
	AutoCreditsEnabled    bool    `json:"auto_credits_enabled"`
}

// AccountOverride holds an account's parsed settings overrides.
type AccountOverride struct {
	AutoResetMode        string
	OverrideThresholdDir string
	OverrideDays         *float64
	AutoCreditsMode      string
	TelemetryMode        string
}

// AccountAutomationPolicy merges an account's settings overrides with global defaults.
type AccountAutomationPolicy struct {
	AutoResetMode         string   `json:"auto_reset_mode"`                  // "inherit" | "on" | "off"
	OverrideThresholdDir  string   `json:"override_threshold_dir,omitempty"` // "gte" | "lte" | ""
	OverrideDays          *float64 `json:"override_days,omitempty"`
	AutoCreditsMode       string   `json:"auto_credits_mode"` // "inherit" | "on" | "off"
	EffectiveAutoReset    bool     `json:"effective_auto_reset"`
	EffectiveThresholdDir string   `json:"effective_threshold_dir"` // "gte" | "lte"
	EffectiveDays         float64  `json:"effective_days"`
	EffectiveAutoCredits  bool     `json:"effective_auto_credits"`
}

// ParseAccountOverride leniently decodes stored account settings JSON into an AccountOverride.
func ParseAccountOverride(raw string) AccountOverride {
	ov := AccountOverride{AutoResetMode: AutoModeInherit, AutoCreditsMode: AutoModeInherit, TelemetryMode: AutoModeInherit}
	obj, err := accountform.Decode(raw)
	if err != nil {
		return ov
	}
	if m := obj.Str("auto_reset_mode"); m == AutoModeOn || m == AutoModeOff {
		ov.AutoResetMode = m
	}
	if d := obj.Str("auto_reset_threshold_dir"); d == persona.ThresholdDirGTE || d == persona.ThresholdDirLTE {
		ov.OverrideThresholdDir = d
	}
	if rawDays, ok := obj["auto_reset_days"]; ok && rawDays != nil {
		if f, okNum := decodeAutoOverrideDays(rawDays); okNum {
			ov.OverrideDays = &f
		}
	}
	if m := obj.Str("auto_credits_mode"); m == AutoModeOn || m == AutoModeOff {
		ov.AutoCreditsMode = m
	}
	if m := obj.Str("telemetry_mode"); m == AutoModeOn || m == AutoModeOff {
		ov.TelemetryMode = m
	}
	return ov
}

// ResolveAccountTelemetryEnabled resolves effective telemetry/analytics reporting for an account.
func ResolveAccountTelemetryEnabled(globalEnabled bool, settingsJSON string) bool {
	switch ParseAccountOverride(settingsJSON).TelemetryMode {
	case AutoModeOn:
		return true
	case AutoModeOff:
		return false
	default:
		return globalEnabled
	}
}

func decodeAutoOverrideDays(rawDays any) (float64, bool) {
	var f float64
	switch n := rawDays.(type) {
	case json.Number:
		v, err := n.Float64()
		if err != nil {
			return 0, false
		}
		f = v
	case float64:
		f = n
	default:
		return 0, false
	}
	if math.IsNaN(f) || math.IsInf(f, 0) || f < 0 || f > persona.MaxAutoResetDays {
		return 0, false
	}
	return f, true
}
