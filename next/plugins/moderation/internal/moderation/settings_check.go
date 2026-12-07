package moderation

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/fieldcheck"
)

// The rules of the settings (CONTRACTS §72.10, §75.1): the keys the plugin
// accepts with their type, bounds, options and lengths (those of the
// settings schema the plugin shipped up to 0.12.1). The console's settings
// pages (ui/native settingsForm.ts) show the same
// limits while typing; ValidateSettings is the final check. Every key not
// listed is refused (code "unknown"), the retired ones too: the pages drop
// them before saving.
var settingsRules = fieldcheck.Fields{
	"enabled": fieldcheck.Bool(),
	// mode is retired (enabled and the binding modes replaced it) but
	// accepted as it is: the console keeps it for the 0.15.x nodes of a
	// rolling upgrade or a rollback (settings.go ModeOff).
	"mode":                     fieldcheck.String().OneOf(ModeOff, ModeObserve, ModeEnforce),
	"fail_policy":              fieldcheck.String().OneOf(FailOpen, FailClosePre),
	"block_status":             fieldcheck.Integer().Range(400, 599),
	"block_message":            fieldcheck.String().MaxLen(500),
	"auto_watch":               fieldcheck.Bool(),
	"watch_days":               fieldcheck.Integer().Range(1, 365),
	"error_rate_alert_percent": fieldcheck.Integer().Range(0, 100),
	"notify_webhook_url":       fieldcheck.String().MaxLen(1000).Pattern(`^$|^https?://\S+$`),
	"notify_webhook_secret":    fieldcheck.String().MaxLen(200),
	"record_pass":              fieldcheck.Bool(),
	"store_text":               fieldcheck.Bool(),
	"hit_retention_days":       fieldcheck.Integer().Range(1, 3650),
	"other_retention_days":     fieldcheck.Integer().Range(1, 3650),
	"stats_retention_days":     fieldcheck.Integer().Range(7, 3650),
	"max_concurrency":          fieldcheck.Integer().Range(1, 256),
	"queue_size":               fieldcheck.Integer().Range(1, 100000),
	"ttft_timeout_ms":          fieldcheck.Integer().Range(1000, 60000),
	"verdict_cache_days":       fieldcheck.Integer().Range(0, 30),
	"input_max_chars":          fieldcheck.Integer().Range(256, 100000),
	"input_max_chunks":         fieldcheck.Integer().Range(1, 32),
	"input_max_images":         fieldcheck.Integer().Range(0, 32),
	"max_inflight_mb":          fieldcheck.Integer().Range(16, 4096),
	"min_chars":                fieldcheck.Integer().Range(0, 1000),
	"sim_enabled":              fieldcheck.Bool(),
	"sim_block_threshold":      fieldcheck.Number().Min(0).Max(1),
	"sim_review_threshold":     fieldcheck.Number().Min(0).Max(1),
	"sim_containment":          fieldcheck.Number().Min(0).Max(1),
	"sim_confirmed_threshold":  fieldcheck.Number().Min(0).Max(1),
	"sim_min_shingles":         fieldcheck.Integer().Range(1, 1000),
}

// CheckSettings reports what the rules refuse in raw settings (one error per
// field, JSON pointers below the settings); a document that is no JSON
// object is refused as a whole, an empty one or null (no settings, as
// DecodeSettings reads it) is not. ValidateSettings refuses what it reports;
// Configure (parseSettings) applies stored settings anyway.
func CheckSettings(raw []byte) pluginsdk.FieldErrors {
	if t := strings.TrimSpace(string(raw)); t == "" || t == "null" {
		return nil
	}
	var values map[string]any
	if json.Unmarshal(raw, &values) != nil {
		return pluginsdk.FieldErrors{}.Add("", "invalid_json", "settings must be a JSON object / 设置必须是 JSON 对象")
	}
	errs := fieldcheck.Check(settingsRules, values)
	return checkSimThresholds(errs, values)
}

// checkSimThresholds refuses a review threshold that is not below the block
// threshold (each as saved, or its default), when both are valid otherwise.
func checkSimThresholds(errs pluginsdk.FieldErrors, values map[string]any) pluginsdk.FieldErrors {
	for _, e := range errs {
		if f := e.GetField(); f == "sim_block_threshold" || f == "sim_review_threshold" {
			return errs // one error per field: its own comes first
		}
	}
	d := DefaultSettings()
	block, review := d.SimBlockThreshold, d.SimReviewThreshold
	if v, ok := values["sim_block_threshold"].(float64); ok {
		block = v
	}
	if v, ok := values["sim_review_threshold"].(float64); ok {
		review = v
	}
	if review >= block {
		errs = errs.Add("sim_review_threshold", "range", "sim_review_threshold must be below sim_block_threshold / 复审带下限必须小于直接拦截阈值")
	}
	return errs
}

// ValidateSettings implements pluginsdk.SettingsValidator: the core stores
// the settings only when CheckSettings finds nothing.
func (p *Plugin) ValidateSettings(_ context.Context, cfg pluginsdk.Config) (json.RawMessage, error) {
	return nil, CheckSettings(cfg.JSON).Err()
}

// parseSettings is the settings as Configure applies them (DecodeSettings)
// and what CheckSettings refuses in them. Stored settings are applied even
// when it refuses something: settings saved before ValidateSettings existed
// may hold retired keys (read by retiredKeys until saved again) or values
// of older bounds, which DecodeSettings clamps; refusing them would keep
// the plugin from starting.
func parseSettings(raw []byte) (Settings, pluginsdk.FieldErrors, error) {
	s, err := DecodeSettings(raw)
	if err != nil {
		return s, nil, err
	}
	return s, CheckSettings(raw), nil
}
