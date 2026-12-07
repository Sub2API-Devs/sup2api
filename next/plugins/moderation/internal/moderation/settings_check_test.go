package moderation

import (
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"strings"
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

// The settings of 0.16.0 as plain data: the defaults of every key, and the
// bounds of the integer keys (CONTRACTS §72.10). CheckSettings holds the
// same rules; these tests keep it to them. mode, retired, is accepted (the
// console keeps it for 0.15.x nodes) but has no default of its own.
var schemaDefaults = map[string]any{
	"enabled": false, "fail_policy": "open", "block_status": 403, "block_message": DefaultBlockMessage,
	"auto_watch": true, "watch_days": 30, "error_rate_alert_percent": 5, "notify_webhook_url": "",
	"notify_webhook_secret": "", "record_pass": false, "store_text": true, "hit_retention_days": 180, "other_retention_days": 30,
	"stats_retention_days": 90, "max_concurrency": 16, "queue_size": 1000, "ttft_timeout_ms": 10000,
	"verdict_cache_days": 7, "input_max_chars": 12000, "input_max_chunks": 8, "input_max_images": 8, "max_inflight_mb": 128, "min_chars": 2,
	"sim_enabled": false, "sim_block_threshold": 0.85, "sim_review_threshold": 0.5, "sim_containment": 0.9, "sim_confirmed_threshold": 0.8,
	"sim_min_shingles": 30,
}

var schemaIntegers = map[string][2]float64{
	"block_status": {400, 599}, "watch_days": {1, 365}, "error_rate_alert_percent": {0, 100},
	"hit_retention_days": {1, 3650}, "other_retention_days": {1, 3650},
	"stats_retention_days": {7, 3650}, "max_concurrency": {1, 256}, "queue_size": {1, 100000}, "ttft_timeout_ms": {1000, 60000},
	"verdict_cache_days": {0, 30}, "input_max_chars": {256, 100000}, "input_max_chunks": {1, 32},
	"input_max_images": {0, 32}, "max_inflight_mb": {16, 4096}, "min_chars": {0, 1000}, "sim_min_shingles": {1, 1000},
}

var schemaBools = []string{"enabled", "auto_watch", "record_pass", "store_text", "sim_enabled"}

// schemaFractions are the number keys between 0 and 1.
var schemaFractions = []string{"sim_block_threshold", "sim_review_threshold", "sim_containment", "sim_confirmed_threshold"}

// retired016 are the keys 0.16.0 retired; a save with one is refused (the
// console drops them), mode aside.
var retired016 = []string{"escalate_violations", "escalate_window_seconds", "ban_threshold", "ban_window_seconds", "ban_duration_hours",
	"record_overturned", "record_errors", "record_pass_input_message", "error_text_max_chars", "overturned_retention_days",
	"error_retention_days", "pass_retention_days", "hit_replay", "cache_entries", "input_overflow", "jev_default_set"}

// fullSettings: every key set, the optional ones (secrets, mode) too.
func fullSettings() map[string]any {
	m := maps.Clone(schemaDefaults)
	m["notify_webhook_url"] = "https://hooks.example/x"
	m["notify_webhook_secret"] = "s3cret"
	m["mode"] = ModeEnforce
	return m
}

func check(t *testing.T, m map[string]any) map[string]string {
	t.Helper()
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return byField(t, CheckSettings(b))
}

// byField is the code of each error by its field; a field with two errors
// fails the test (CheckSettings reports one per field).
func byField(t *testing.T, errs pluginsdk.FieldErrors) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, e := range errs {
		if c, ok := out[e.GetField()]; ok {
			t.Errorf("%s reported twice: %s and %s", e.GetField(), c, e.GetCode())
		}
		out[e.GetField()] = e.GetCode()
	}
	return out
}

func TestCheckSettingsAcceptsTheDefaults(t *testing.T) {
	if len(schemaDefaults) != 29 {
		t.Fatalf("%d keys", len(schemaDefaults))
	}
	if errs := check(t, schemaDefaults); len(errs) > 0 {
		t.Fatalf("defaults refused: %v", errs)
	}
	if errs := check(t, fullSettings()); len(errs) > 0 {
		t.Fatalf("every key set refused: %v", errs)
	}
	if errs := check(t, map[string]any{}); len(errs) > 0 {
		t.Fatalf("no key refused: %v", errs)
	}
	// DefaultSettings is the same defaults.
	b, _ := json.Marshal(DefaultSettings())
	var d map[string]any
	_ = json.Unmarshal(b, &d)
	for k, v := range schemaDefaults {
		if fmt.Sprint(d[k]) != fmt.Sprint(v) {
			t.Errorf("DefaultSettings %s = %v, the form's default %v", k, d[k], v)
		}
	}
	for _, raw := range []string{"", "null", " {} "} {
		if errs := CheckSettings([]byte(raw)); len(errs) > 0 {
			t.Errorf("%q: %v", raw, errs)
		}
	}
}

// TestCheckSettingsRefusals: a key settingsRules does not list (retired ones
// included) and one value breaking each of its rules, each refused at its
// key with its code.
func TestCheckSettingsRefusals(t *testing.T) {
	type tc struct {
		key   string
		value string // JSON
		field string
		code  string
	}
	cases := []tc{
		{"unknown", `1`, "unknown", "unknown"},
		{"cache_ttl_seconds", `600`, "cache_ttl_seconds", "unknown"},
		{"allowlist_user_ids", `["7"]`, "allowlist_user_ids", "unknown"},
		{"api_key", `"sk-old"`, "api_key", "unknown"},
		{"mode", `"bogus"`, "mode", "enum"},
		{"mode", `1`, "mode", "type"},
		{"fail_policy", `"closed"`, "fail_policy", "enum"},
		{"block_message", `"` + strings.Repeat("é", 501) + `"`, "block_message", "maxLength"},
		{"block_message", `5`, "block_message", "type"},
		{"notify_webhook_url", `"https://` + strings.Repeat("x", 993) + `"`, "notify_webhook_url", "maxLength"},
		{"notify_webhook_url", `"ftp://x"`, "notify_webhook_url", "pattern"},
		{"notify_webhook_url", `"https://a b"`, "notify_webhook_url", "pattern"},
		{"notify_webhook_url", `" https://x"`, "notify_webhook_url", "pattern"},
		{"notify_webhook_secret", `"` + strings.Repeat("x", 201) + `"`, "notify_webhook_secret", "maxLength"},
		{"notify_webhook_secret", `true`, "notify_webhook_secret", "type"},
		// the review band ends below the block threshold
		{"sim_review_threshold", `0.85`, "sim_review_threshold", "range"},
		{"sim_block_threshold", `0.4`, "sim_review_threshold", "range"},
	}
	for _, k := range retired016 {
		cases = append(cases, tc{k, `1`, k, "unknown"})
	}
	for _, k := range schemaFractions {
		cases = append(cases, tc{k, `"0.5"`, k, "type"}, tc{k, `1.01`, k, "maximum"})
	}
	cases = append(cases, tc{"sim_containment", `-0.1`, "sim_containment", "minimum"})
	for k, b := range schemaIntegers {
		cases = append(cases,
			tc{k, fmt.Sprint(b[0] - 1), k, "minimum"},
			tc{k, fmt.Sprint(b[1] + 1), k, "maximum"},
			tc{k, fmt.Sprint(b[0] + 0.5), k, "type"},
			tc{k, `"1"`, k, "type"},
			tc{k, `null`, k, "type"})
	}
	for _, k := range schemaBools {
		cases = append(cases, tc{k, `"true"`, k, "type"}, tc{k, `null`, k, "type"})
	}
	for _, c := range cases {
		m := maps.Clone(schemaDefaults)
		var v any
		if err := json.Unmarshal([]byte(c.value), &v); err != nil {
			t.Fatalf("%s: %v", c.key, err)
		}
		m[c.key] = v
		got := check(t, m)
		if got[c.field] != c.code || len(got) != 1 {
			t.Errorf("%s = %.60s: errors %v, want %s %s", c.key, c.value, got, c.field, c.code)
		}
	}
	if errs := CheckSettings([]byte(`[1]`)); len(errs) != 1 || errs[0].GetField() != "" || errs[0].GetCode() != "invalid_json" {
		t.Errorf("not an object: %v", errs)
	}
}

// The values at the bounds of the form are accepted.
func TestCheckSettingsAcceptsTheBounds(t *testing.T) {
	for k, b := range schemaIntegers {
		for _, v := range b {
			m := maps.Clone(schemaDefaults)
			m[k] = v
			if errs := check(t, m); len(errs) > 0 {
				t.Errorf("%s = %v: %v", k, v, errs)
			}
		}
	}
	m := maps.Clone(schemaDefaults)
	m["block_message"] = strings.Repeat("é", 500)
	m["notify_webhook_url"] = "https://" + strings.Repeat("例", 992)
	m["notify_webhook_secret"] = strings.Repeat("x", 200)
	m["sim_block_threshold"], m["sim_review_threshold"], m["sim_containment"], m["sim_confirmed_threshold"] = 1, 0, 0, 1
	if errs := check(t, m); len(errs) > 0 {
		t.Errorf("bounds refused: %v", errs)
	}
}

// P12: a string the decoder cuts or drops is refused on save by the same
// limit in CheckSettings, so a value is never changed silently; the decoder
// keeps the cut as a backstop for stored values.
func TestCheckLimitsMatchDecoding(t *testing.T) {
	decode := func(key, value string) Settings {
		t.Helper()
		b, _ := json.Marshal(map[string]string{key: value})
		s, err := DecodeSettings(b)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	accepted := func(key, value string) bool {
		b, _ := json.Marshal(map[string]string{key: value})
		return len(CheckSettings(b)) == 0
	}
	for key, get := range map[string]func(Settings) string{
		"block_message":         func(s Settings) string { return s.BlockMessage },
		"notify_webhook_secret": func(s Settings) string { return s.NotifyWebhookSecret },
		"notify_webhook_url":    func(s Settings) string { return s.NotifyWebhookURL },
	} {
		limit := map[string]int{"block_message": 500, "notify_webhook_secret": 200, "notify_webhook_url": 1000}[key]
		prefix := ""
		if key == "notify_webhook_url" {
			prefix = "https://例.example/"
		}
		at := prefix + strings.Repeat("é", limit-len([]rune(prefix)))
		if got := get(decode(key, at)); got != at || !accepted(key, at) {
			t.Errorf("%s: a value of the limit (%d characters) is changed by the decoder or refused", key, limit)
		}
		if got := get(decode(key, at+"é")); got == at+"é" || accepted(key, at+"é") {
			t.Errorf("%s: a value beyond the limit is kept by the decoder or accepted", key)
		}
	}
	re := regexp.MustCompile(`^$|^https?://\S+$`)
	for _, u := range []string{"", "https://x", "http://x/y", "ftp://x", "https://a b", " https://x"} {
		s := decode("notify_webhook_url", u)
		if kept := s.NotifyWebhookURL == u; kept != accepted("notify_webhook_url", u) && strings.TrimSpace(u) == u {
			t.Errorf("notify_webhook_url %q: decoder keeps %v, check accepts %v", u, kept, accepted("notify_webhook_url", u))
		}
		if accepted("notify_webhook_url", u) != re.MatchString(u) {
			t.Errorf("notify_webhook_url %q: check differs from the form's pattern", u)
		}
	}
}

// Stored settings the check refuses still configure: retired keys and
// values of older bounds are read and clamped, as before ValidateSettings.
func TestParseSettingsAppliesStoredSettings(t *testing.T) {
	s, refused, err := parseSettings([]byte(`{"cache_ttl_seconds":0,"pass_retention_days":9,"mode":"observe","ban_threshold":3}`))
	if err != nil || len(refused) != 3 {
		t.Fatalf("err %v, refused %v", err, refused)
	}
	if s.VerdictCacheDays != 0 || !s.Enabled || s.legacyMode != ModeObserve {
		t.Fatalf("settings = %+v", s)
	}
	if _, _, err := parseSettings([]byte(`[1]`)); err == nil {
		t.Fatal("not an object must fail")
	}
}

// A stored jev_default_set (retired) stays the default question set of the
// auditors without questions until the settings drop it (upgrade.go copies
// it into them); one Validate refuses gives the built-in set.
func TestStoredJevSetIsTheDefaultUntilDropped(t *testing.T) {
	valid := llmqQuestions()
	raw, _ := json.Marshal(map[string]any{"jev_default_set": valid})
	s, _ := DecodeSettings(raw)
	if c := compile(s); RulesVersionOf(&c.jevDefault) != RulesVersionOf(valid) {
		t.Fatalf("default set %s, want the stored one", RulesVersionOf(&c.jevDefault))
	}
	s, _ = DecodeSettings([]byte(`{"jev_default_set":{"items":[{"category":"custom/x","question":"q","threshold":0.5}]}}`))
	if c := compile(s); c.jevDefault.RulesVersion != RulesVersionZH || s.legacyJevSet != nil {
		t.Fatalf("invalid stored set used: %s", c.jevDefault.RulesVersion)
	}
}
