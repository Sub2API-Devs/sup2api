package account

import (
	"encoding/json"
	"math"
	"slices"
	"strings"
	"sync"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/persona"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/accountform"
)

const (
	// AutomationDefaultsPath and AutomationSummaryPath are the read-only automation admin routes.
	AutomationDefaultsPath = "/automation/defaults"
	AutomationSummaryPath  = "/automation/summary"

	// AutoModeInherit, AutoModeOn, and AutoModeOff are per-account automation override modes.
	AutoModeInherit = "inherit"
	AutoModeOn      = "on"
	AutoModeOff     = "off"
)

var knownAccountSettingKeys = []string{
	"auto_reset_mode",
	"auto_reset_threshold_dir",
	"auto_reset_days",
	"auto_credits_mode",
}

// AutomationDefaults describes the plugin's global automation defaults.
type AutomationDefaults struct {
	AutoResetEnabled      bool    `json:"auto_reset_enabled"`
	AutoResetThresholdDir string  `json:"auto_reset_threshold_dir"` // "gte" | "lte"
	AutoResetDays         float64 `json:"auto_reset_days"`
	AutoCreditsEnabled    bool    `json:"auto_credits_enabled"`
}

// AccountOverride holds an account's parsed settingsFields overrides.
type AccountOverride struct {
	AutoResetMode        string
	OverrideThresholdDir string
	OverrideDays         *float64
	AutoCreditsMode      string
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

// ValidateAccountSettings validates and normalizes submitted account settings JSON.
func ValidateAccountSettings(raw string) (string, *pluginv1.ValidateCredentialsResponse) {
	if strings.TrimSpace(raw) == "" {
		return "", nil
	}
	obj, err := accountform.Decode(raw)
	if err != nil {
		return "", invalidCredField("", "invalid_json", "settings must be a JSON object / 设置必须是 JSON 对象")
	}
	for k := range obj {
		if !slices.Contains(knownAccountSettingKeys, k) {
			return "", invalidCredField(k, "unknown", k+" is not a known field / "+k+" 不是可识别的字段")
		}
	}
	changed := false
	for _, k := range []string{"auto_reset_mode", "auto_credits_mode"} {
		bad, mod := validateEnumSettingField(obj, k, "inherit, on, or off / inherit、on 或 off", AutoModeInherit, AutoModeOn, AutoModeOff)
		if bad != nil {
			return "", bad
		}
		changed = changed || mod
	}
	bad, mod := validateEnumSettingField(obj, "auto_reset_threshold_dir", "gte or lte / gte 或 lte", persona.ThresholdDirGTE, persona.ThresholdDirLTE)
	if bad != nil {
		return "", bad
	}
	changed = changed || mod

	bad, mod = validateAutoDaysField(obj, "auto_reset_days")
	if bad != nil {
		return "", bad
	}
	changed = changed || mod
	if !changed {
		return "", nil
	}
	return string(obj.JSON()), nil
}

func validateEnumSettingField(obj accountform.Object, field, label string, allowed ...string) (*pluginv1.ValidateCredentialsResponse, bool) {
	v, present := obj[field]
	if !present {
		return nil, false
	}
	if v == nil {
		delete(obj, field)
		return nil, true
	}
	s, ok := v.(string)
	if !ok {
		return invalidCredField(field, "type", field+" must be a string / "+field+" 必须是字符串"), false
	}
	clean := strings.TrimSpace(s)
	if clean == "" {
		delete(obj, field)
		return nil, true
	}
	if !slices.Contains(allowed, clean) {
		return invalidCredField(field, "enum", field+" must be "+label), false
	}
	if clean != s {
		obj[field] = clean
		return nil, true
	}
	return nil, false
}

func validateAutoDaysField(obj accountform.Object, field string) (*pluginv1.ValidateCredentialsResponse, bool) {
	v, present := obj[field]
	if !present {
		return nil, false
	}
	switch val := v.(type) {
	case nil:
		delete(obj, field)
		return nil, true
	case string:
		if strings.TrimSpace(val) == "" {
			delete(obj, field)
			return nil, true
		}
		return invalidCredField(field, "type", field+" must be a number / "+field+" 必须是数值"), false
	case json.Number:
		f, err := val.Float64()
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return invalidCredField(field, "type", field+" must be a finite number / "+field+" 必须是有限数值"), false
		}
		if f < 0 || f > persona.MaxAutoResetDays {
			return invalidCredField(field, "range", field+" must be between 0 and 7 / "+field+" 必须在 0 到 7 之间"), false
		}
		return nil, false
	case float64:
		if math.IsNaN(val) || math.IsInf(val, 0) {
			return invalidCredField(field, "type", field+" must be a finite number / "+field+" 必须是有限数值"), false
		}
		if val < 0 || val > persona.MaxAutoResetDays {
			return invalidCredField(field, "range", field+" must be between 0 and 7 / "+field+" 必须在 0 到 7 之间"), false
		}
		return nil, false
	default:
		return invalidCredField(field, "type", field+" must be a number / "+field+" 必须是数值"), false
	}
}

// ParseAccountOverride leniently decodes stored account settings JSON into an AccountOverride.
func ParseAccountOverride(raw string) AccountOverride {
	ov := AccountOverride{AutoResetMode: AutoModeInherit, AutoCreditsMode: AutoModeInherit}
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
		var f float64
		var okNum bool
		switch n := rawDays.(type) {
		case json.Number:
			v, err := n.Float64()
			f, okNum = v, err == nil
		case float64:
			f, okNum = n, true
		}
		if okNum && !math.IsNaN(f) && !math.IsInf(f, 0) && f >= 0 && f <= persona.MaxAutoResetDays {
			ov.OverrideDays = &f
		}
	}
	if m := obj.Str("auto_credits_mode"); m == AutoModeOn || m == AutoModeOff {
		ov.AutoCreditsMode = m
	}
	return ov
}

func (m credMap) normalizePlanField() bool {
	cur, ok := m.str("plan_type")
	if !ok || cur == "" {
		return false
	}
	norm := codexprim.NormalizePlanType(cur)
	if norm == cur {
		return false
	}
	m["plan_type"] = norm
	return true
}

func (m credMap) normalizeSubscriptionField() bool {
	cur, _ := m.str(subscriptionUntilField)
	norm := NormalizeSubscriptionTime(cur)
	if cur == "" || norm == cur {
		return false
	}
	m[subscriptionUntilField] = norm
	return true
}

var legacyWeakInstallationIDs = sync.OnceValue(func() map[string]bool {
	const scanMax = 16384
	m := make(map[string]bool, scanMax+1)
	for i := int64(0); i <= scanMax; i++ {
		m[codexprim.LegacyDeterministicInstallationID(i)] = true
	}
	return m
})

func (m credMap) fillInstallationID() bool {
	cur, _ := m.str("installation_id")
	trimmed := strings.ToLower(strings.TrimSpace(cur))
	if trimmed != "" && !legacyWeakInstallationIDs()[trimmed] {
		return false
	}
	m["installation_id"] = codexprim.NewUUIDv4()
	return true
}

func invalidCredField(field, code, msg string) *pluginv1.ValidateCredentialsResponse {
	return accountform.Invalid(accountform.FieldError(field, code, msg))
}

func orEmptyObject(s string) string {
	if strings.TrimSpace(s) == "" {
		return "{}"
	}
	return s
}
