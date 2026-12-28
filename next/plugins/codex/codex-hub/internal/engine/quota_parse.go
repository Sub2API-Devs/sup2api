package engine

import (
	"math"
	"net/http"
	"strconv"
	"strings"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine/account"
)

func parseHTTPRateLimitHeaders(h http.Header) (account.ObservedRateLimits, bool) {
	var obs account.ObservedRateLimits
	var ok bool

	obs.PrimaryUsedPercent = parseHeaderFloat(h, "x-codex-primary-used-percent", &ok)
	obs.PrimaryWindowMinutes = parseHeaderInt(h, "x-codex-primary-window-minutes", &ok)
	obs.PrimaryResetAt = parseHeaderInt(h, "x-codex-primary-reset-at", &ok)
	obs.SecondaryUsedPercent = parseHeaderFloat(h, "x-codex-secondary-used-percent", &ok)
	obs.SecondaryWindowMinutes = parseHeaderInt(h, "x-codex-secondary-window-minutes", &ok)
	obs.SecondaryResetAt = parseHeaderInt(h, "x-codex-secondary-reset-at", &ok)
	obs.CreditsHasCredits = parseHeaderBool(h, "x-codex-credits-has-credits", &ok)
	obs.CreditsUnlimited = parseHeaderBool(h, "x-codex-credits-unlimited", &ok)
	if bal := strings.TrimSpace(h.Get("x-codex-credits-balance")); bal != "" {
		obs.CreditsBalance = &bal
		ok = true
	}
	return obs, ok
}

func parseHeaderFloat(h http.Header, name string, ok *bool) *float64 {
	v, err := strconv.ParseFloat(strings.TrimSpace(h.Get(name)), 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return nil
	}
	*ok = true
	return &v
}

func parseHeaderInt(h http.Header, name string, ok *bool) *int64 {
	raw := strings.TrimSpace(h.Get(name))
	if raw == "" {
		return nil
	}
	if n, err := strconv.ParseInt(raw, 10, 64); err == nil {
		*ok = true
		return &n
	}
	if f, err := strconv.ParseFloat(raw, 64); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) {
		n := int64(math.Round(f))
		*ok = true
		return &n
	}
	return nil
}

func parseHeaderBool(h http.Header, name string, ok *bool) *bool {
	raw := strings.ToLower(strings.TrimSpace(h.Get(name)))
	if raw != "true" && raw != "false" && raw != "1" && raw != "0" {
		return nil
	}
	b := raw == "true" || raw == "1"
	*ok = true
	return &b
}

func parseWSRateLimitsEvent(frameJSON []byte) (account.ObservedRateLimits, bool) {
	var obs account.ObservedRateLimits
	var ok bool
	root := gjson.ParseBytes(frameJSON)

	obs.PrimaryUsedPercent = parseJSONFloat(root, "rate_limits.primary.used_percent", &ok)
	obs.PrimaryWindowMinutes = parseJSONInt(root, "rate_limits.primary.window_minutes", &ok)
	obs.PrimaryResetAt = parseJSONInt(root, "rate_limits.primary.reset_at", &ok)
	if obs.PrimaryResetAt == nil {
		obs.PrimaryResetAt = parseJSONInt(root, "rate_limits.primary.resets_at", &ok)
	}
	obs.SecondaryUsedPercent = parseJSONFloat(root, "rate_limits.secondary.used_percent", &ok)
	obs.SecondaryWindowMinutes = parseJSONInt(root, "rate_limits.secondary.window_minutes", &ok)
	obs.SecondaryResetAt = parseJSONInt(root, "rate_limits.secondary.reset_at", &ok)
	if obs.SecondaryResetAt == nil {
		obs.SecondaryResetAt = parseJSONInt(root, "rate_limits.secondary.resets_at", &ok)
	}

	if hc := root.Get("rate_limits.credits.has_credits"); hc.Type == gjson.True || hc.Type == gjson.False {
		b := hc.Bool()
		obs.CreditsHasCredits, ok = &b, true
	}
	if ul := root.Get("rate_limits.credits.unlimited"); ul.Type == gjson.True || ul.Type == gjson.False {
		b := ul.Bool()
		obs.CreditsUnlimited, ok = &b, true
	}
	if bal := root.Get("rate_limits.credits.balance"); bal.Exists() && bal.Type != gjson.Null {
		s := strings.TrimSpace(bal.String())
		obs.CreditsBalance, ok = &s, true
	}
	return obs, ok
}

func parseJSONFloat(root gjson.Result, path string, ok *bool) *float64 {
	r := root.Get(path)
	if r.Type != gjson.Number {
		return nil
	}
	v := r.Float()
	*ok = true
	return &v
}

func parseJSONInt(root gjson.Result, path string, ok *bool) *int64 {
	r := root.Get(path)
	if r.Type != gjson.Number {
		return nil
	}
	v := r.Int()
	*ok = true
	return &v
}

func parseWSErrorHeaders(frameJSON []byte) http.Header {
	obj := gjson.GetBytes(frameJSON, "headers")
	if !obj.IsObject() {
		obj = gjson.GetBytes(frameJSON, "error.headers")
	}
	if !obj.IsObject() {
		obj = gjson.GetBytes(frameJSON, "response.headers")
	}
	if !obj.IsObject() {
		return nil
	}
	h := http.Header{}
	obj.ForEach(func(k, v gjson.Result) bool {
		if v.Type == gjson.String || v.Type == gjson.Number {
			h.Set(k.String(), v.String())
		}
		return true
	})
	return h
}
