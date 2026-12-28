package account

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine/codexprim"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/classify"
)

func normalizeImageLimitID(raw string) (string, bool) {
	norm := strings.ReplaceAll(strings.ToLower(strings.TrimSpace(raw)), "-", "_")
	switch norm {
	case "image_gen", "imagegen_premium":
		return norm, true
	default:
		return "", false
	}
}

func extractImageLimitFromJSON(body []byte) (string, bool) {
	if len(body) == 0 || !gjson.ValidBytes(body) {
		return "", false
	}
	for _, path := range []string{
		"error.limit_id", "limit_id",
		"error.rate_limit_reached_type", "rate_limit_reached_type",
		"error.metered_limit_name", "metered_limit_name",
		"error.limit_name", "limit_name",
	} {
		if id, ok := normalizeImageLimitID(gjson.GetBytes(body, path).String()); ok {
			return id, true
		}
	}
	return "", false
}

func detectImageLimitID(in *pluginv1.ClassifyErrorRequest) (string, bool) {
	if id, ok := extractImageLimitFromJSON(in.GetBodyPrefix()); ok {
		return id, true
	}
	headers := in.GetHeaders()
	for _, hdr := range []string{"x-codex-active-limit", "x-codex-rate-limit-reached-type"} {
		if id, ok := normalizeImageLimitID(codexprim.LookupHeaderCI(headers, hdr)); ok {
			return id, true
		}
	}
	if raw, ok := decodeBase64ErrorJSON(codexprim.LookupHeaderCI(headers, errorJSONHeader)); ok {
		if id, ok := extractImageLimitFromJSON(raw); ok {
			return id, true
		}
	}
	for _, pair := range []struct {
		prefix string
		id     string
	}{
		{"x-image-gen", "image_gen"},
		{"x-imagegen-premium", "imagegen_premium"},
	} {
		for _, suffix := range []string{"-primary-used-percent", "-secondary-used-percent"} {
			if pct, err := strconv.ParseFloat(codexprim.LookupHeaderCI(headers, pair.prefix+suffix), 64); err == nil && pct >= 100 {
				return pair.id, true
			}
		}
	}
	return "", false
}

func parseImageBodyOrHeaderReset(in *pluginv1.ClassifyErrorRequest, imgLimit string, now time.Time) (time.Time, string, bool) {
	body := in.GetBodyPrefix()
	if t, src, ok := parseBodyReset(body, now); ok {
		return t, src, true
	}
	if t, src, ok := parseExtendedJSONReset(body, now); ok {
		return t, src, true
	}
	hdrPrefix := "x-" + strings.ReplaceAll(imgLimit, "_", "-")
	return parseImageHeaderReset(in.GetHeaders(), hdrPrefix, now)
}

func parseExtendedJSONReset(body []byte, now time.Time) (time.Time, string, bool) {
	if len(body) == 0 || !gjson.ValidBytes(body) {
		return time.Time{}, "", false
	}
	for _, path := range []string{"error.reset_at", "resets_at", "reset_at"} {
		v := gjson.GetBytes(body, path)
		if v.Type == gjson.Number {
			if t, ok := unixOrMillisFutureTime(v.Float(), now); ok {
				return t, "reset_at", true
			}
		}
	}
	for _, path := range []string{"error.reset_after_seconds", "resets_in_seconds", "reset_after_seconds"} {
		v := gjson.GetBytes(body, path)
		if v.Type == gjson.Number {
			if t, ok := deltaSecondsFutureTime(v.Float(), now); ok {
				return t, "reset_after_seconds", true
			}
		}
	}
	return time.Time{}, "", false
}

func parseImageHeaderReset(headers map[string]string, hdrPrefix string, now time.Time) (time.Time, string, bool) {
	for _, suffix := range []string{"-primary-reset-at", "-secondary-reset-at"} {
		sec, err := strconv.ParseFloat(codexprim.LookupHeaderCI(headers, hdrPrefix+suffix), 64)
		if err == nil {
			if t, ok := unixOrMillisFutureTime(sec, now); ok {
				return t, hdrPrefix + suffix, true
			}
		}
	}
	for _, suffix := range []string{"-primary-reset-after-seconds", "-secondary-reset-after-seconds"} {
		secs, err := strconv.ParseFloat(codexprim.LookupHeaderCI(headers, hdrPrefix+suffix), 64)
		if err == nil {
			if t, ok := deltaSecondsFutureTime(secs, now); ok {
				return t, hdrPrefix + suffix, true
			}
		}
	}
	return time.Time{}, "", false
}

func unixOrMillisFutureTime(sec float64, now time.Time) (time.Time, bool) {
	if sec <= 0 {
		return time.Time{}, false
	}
	if sec > 1e11 {
		sec /= 1000
	}
	t := time.Unix(int64(sec), 0)
	return t, t.After(now) && !t.After(now.Add(maxBodyReset))
}

func deltaSecondsFutureTime(secs float64, now time.Time) (time.Time, bool) {
	if secs <= 0 || secs > maxBodyReset.Seconds() {
		return time.Time{}, false
	}
	return now.Add(time.Duration(secs * float64(time.Second))), true
}

// classifyImageRateLimit429 handles image-specific 429s ("image_gen", "imagegen_premium")
// when the account's primary 5h/7d text quota is NOT exhausted, returning a transient
// retryable cooldown without AutomaticState ACTION_DISABLE.
func classifyImageRateLimit429(
	in *pluginv1.ClassifyErrorRequest,
	e classify.Error,
	quotaHeaders []manifest.QuotaHeader,
	now time.Time,
) (*pluginv1.ClassifyErrorResponse, bool) {
	if in.GetStatus() != http.StatusTooManyRequests {
		return nil, false
	}
	imgLimit, ok := detectImageLimitID(in)
	if !ok {
		return nil, false
	}
	if _, textQuotaFull := UsedUpUntil(quotaHeaders, in, now); textQuotaFull {
		return nil, false
	}
	rule := classify.Rule{
		When:   classify.Status(http.StatusTooManyRequests),
		Effect: classify.Cooldown,
		Reason: "image generation rate limit (" + imgLimit + ")",
		Until: func(inp *classify.Input) (time.Time, string, bool) {
			if t, src, ok := parseImageBodyOrHeaderReset(in, imgLimit, now); ok {
				return t, src, true
			}
			return classify.RetryAfter(inp)
		},
	}
	resp := markWSSession(withClientCode(basePolicy.With(rule).Classify(now, in), e), in.GetStatus(), e)
	return resp, true
}
