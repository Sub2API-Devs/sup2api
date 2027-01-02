package persona

import (
	"bytes"
	"encoding/json"
	"math"
	"slices"
	"strings"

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

var remoteOwnedSettingKeys = []string{
	"user_agent",
	"originator",
	"session_pool_size",
	"session_ttl_minutes",
	"turn_pool_size",
	"turn_ttl_minutes",
	"native_websocket_enabled",
	"native_websocket",
	"ws_max_connections",
	"telemetry_enabled",
	"encrypted_rectify_enabled",
	"auto_reset_enabled",
	"auto_reset_threshold_dir",
	"auto_reset_days",
	"auto_credits_enabled",
	"require_proxy",
	"timezone",
}

// HasRemoteOwnedSettingsKeys reports whether rawJSON explicitly includes any
// codex-hub remote-owned global setting fields.
func HasRemoteOwnedSettingsKeys(rawJSON []byte) bool {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(bytes.TrimSpace(rawJSON), &m); err != nil || len(m) == 0 {
		return false
	}
	for _, k := range remoteOwnedSettingKeys {
		if _, ok := m[k]; ok {
			return true
		}
	}
	return false
}

// HasAllRemoteOwnedSettingsKeys reports whether rawJSON names every codex-hub remote-owned
// global setting, so that sending it changes nothing the caller did not decide.
func HasAllRemoteOwnedSettingsKeys(rawJSON []byte) bool {
	m := map[string]json.RawMessage{}
	if json.Unmarshal(rawJSON, &m) != nil {
		return false
	}
	if ws, ok := m["native_websocket"]; ok { // one setting, two names
		m["native_websocket_enabled"] = ws
	}
	return !slices.ContainsFunc(remoteOwnedSettingKeys, func(k string) bool {
		_, ok := m[k]
		return !ok && k != "native_websocket"
	})
}

// MergeSettings is current with the fields of submitted, a settings object, in place of its own.
func MergeSettings(current *Settings, submitted []byte) (*Settings, error) {
	_, norm, err := ParseAndValidateSettings(submitted)
	if err != nil {
		return nil, err
	}
	if norm == nil {
		norm = submitted
	}
	merged := current.HubSettingsPayload()
	delete(merged, "native_websocket")
	if err := json.Unmarshal(norm, &merged); err != nil {
		return nil, err
	}
	raw, err := json.Marshal(merged)
	if err != nil {
		return nil, err
	}
	st, _, err := ParseAndValidateSettings(raw)
	return st, err
}

// NeedsConnectionOnlyNormalization reports whether rawJSON contains non-connection keys,
// required value normalization, or explicit empty connection keys that should be omitted.
func NeedsConnectionOnlyNormalization(rawJSON []byte, norm json.RawMessage) bool {
	if norm != nil || HasRemoteOwnedSettingsKeys(rawJSON) {
		return true
	}
	var m map[string]string
	if err := json.Unmarshal(bytes.TrimSpace(rawJSON), &m); err != nil {
		return false
	}
	for _, k := range []string{"hub_base_url", "hub_api_key"} {
		if v, ok := m[k]; ok && strings.TrimSpace(v) == "" {
			return true
		}
	}
	return false
}

// ConnectionOnlyJSON serializes only the local Codex Hub connection fields
// ("hub_base_url", "hub_api_key"), omitting empty keys so local DB stays minimal.
func ConnectionOnlyJSON(s *Settings) json.RawMessage {
	out := make(map[string]string, 2)
	if s != nil {
		if s.HubBaseURL != "" {
			out["hub_base_url"] = s.HubBaseURL
		}
		if s.HubAPIKey != "" {
			out["hub_api_key"] = s.HubAPIKey
		}
	}
	b, _ := json.Marshal(out)
	return b
}
