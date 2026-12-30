package persona

import (
	"math"
	"strings"
	"testing"
)

func TestAutomationSettingsValidationAndDefaults(t *testing.T) {
	def := DefaultSettings()
	if def.AutoResetEnabled || def.AutoCreditsEnabled ||
		def.AutoResetThresholdDir != ThresholdDirGTE || def.AutoResetDays != DefaultAutoResetDays {
		t.Fatalf("unexpected DefaultSettings automation fields: %+v", def)
	}

	s, norm, err := ParseAndValidateSettings([]byte(`{}`))
	if err != nil || norm != nil {
		t.Fatalf("empty settings: norm=%s err=%v", norm, err)
	}
	if s.EffectiveAutoResetEnabled() || s.EffectiveAutoCreditsEnabled() ||
		s.EffectiveAutoResetThresholdDir() != "gte" || s.EffectiveAutoResetDays() != 3 {
		t.Fatalf("unexpected effective defaults: %+v", s)
	}

	// Explicit 0 days and trimmed "lte" direction.
	s, norm, err = ParseAndValidateSettings([]byte(`{
		"auto_reset_enabled": true,
		"auto_reset_threshold_dir": "  lte  ",
		"auto_reset_days": 0,
		"auto_credits_enabled": true
	}`))
	if err != nil {
		t.Fatalf("valid automation settings failed: %v", err)
	}
	if norm == nil || !strings.Contains(string(norm), `"auto_reset_threshold_dir":"lte"`) {
		t.Fatalf("expected trimmed normalized JSON, got %s", norm)
	}
	if !s.EffectiveAutoResetEnabled() || !s.EffectiveAutoCreditsEnabled() ||
		s.EffectiveAutoResetThresholdDir() != "lte" || s.EffectiveAutoResetDays() != 0 {
		t.Fatalf("unexpected parsed automation values: %+v", s)
	}

	// Empty string auto_reset_threshold_dir defaults and normalizes to "gte".
	s, norm, err = ParseAndValidateSettings([]byte(`{"auto_reset_threshold_dir": ""}`))
	if err != nil {
		t.Fatalf("empty threshold dir failed: %v", err)
	}
	if s.AutoResetThresholdDir != "gte" || norm == nil || !strings.Contains(string(norm), `"auto_reset_threshold_dir":"gte"`) {
		t.Fatalf("expected empty dir to normalize to gte, got dir=%q norm=%s", s.AutoResetThresholdDir, norm)
	}

	// Out-of-range and invalid enum/type cases.
	for _, tc := range []struct {
		name, raw, wantField string
	}{
		{"invalid dir enum", `{"auto_reset_threshold_dir":"gt"}`, "auto_reset_threshold_dir"},
		{"invalid dir type", `{"auto_reset_threshold_dir":123}`, "auto_reset_threshold_dir"},
		{"negative days", `{"auto_reset_days":-0.5}`, "auto_reset_days"},
		{"days over 7", `{"auto_reset_days":7.01}`, "auto_reset_days"},
		{"days wrong type", `{"auto_reset_days":"3"}`, "auto_reset_days"},
		{"enabled wrong type", `{"auto_reset_enabled":"yes"}`, "auto_reset_enabled"},
		{"credits wrong type", `{"auto_credits_enabled":1}`, "auto_credits_enabled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := ParseAndValidateSettings([]byte(tc.raw))
			if err == nil || !strings.Contains(err.Error(), tc.wantField) {
				t.Fatalf("input %s: err=%v, want field %q", tc.raw, err, tc.wantField)
			}
		})
	}

	// EffectiveAutoResetDays guards against NaN/Inf/out-of-range structs constructed directly.
	for _, badVal := range []float64{math.NaN(), math.Inf(1), math.Inf(-1), -1, 8} {
		st := &Settings{AutoResetDays: badVal}
		if got := st.EffectiveAutoResetDays(); got != DefaultAutoResetDays {
			t.Fatalf("EffectiveAutoResetDays(%v) = %v, want %v", badVal, got, DefaultAutoResetDays)
		}
	}
}
