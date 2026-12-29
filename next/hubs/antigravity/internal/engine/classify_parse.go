package engine

import (
	"encoding/json"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

// rePlainReason finds a reason code in a 403 that is not JSON. UNKNOWN is an ordinary word there and left out.
var rePlainReason = regexp.MustCompile(`\b(?:GOOGLE_TOS_NOT_SUPPORTED_BY_CLIENT|PUP_ACCOUNT_RESTRICTED|RESTRICTED_DASHER_USER|UNSUPPORTED_LOCATION|VALIDATION_REQUIRED|RESTRICTED_NETWORK|CONSUMER_SUSPENDED|INELIGIBLE_ACCOUNT|UNSUPPORTED_CLIENT|PROXY_UNREACHABLE|ACCOUNT_DISABLED|SERVICE_DISABLED|UNKNOWN_LOCATION|NON_USER_ACCOUNT|RESTRICTED_AGE|TOS_VIOLATION|DASHER_USER|BYOID_USER)\b`)

// ExtractReasonCode reads Google's reason code from the fields made for it: the reason of an error, of one of its
// details or of an ineligible tier. Free text is never searched in JSON, for messages quote what the caller sent.
func ExtractReasonCode(status int, body []byte) string {
	var parsed any
	if json.Unmarshal(body, &parsed) != nil {
		if status == http.StatusForbidden {
			return string(rePlainReason.Find(body))
		}
		return ""
	}
	if list, ok := parsed.([]any); ok && len(list) > 0 {
		parsed = list[0]
	}
	root, _ := parsed.(map[string]any)
	for _, node := range []any{root["error"], root["response"], root} {
		obj, _ := node.(map[string]any)
		if code := reasonOfError(obj); code != "" {
			return code
		}
	}
	return ""
}

func reasonOfError(obj map[string]any) string {
	if code := knownReason(obj); code != "" {
		return code
	}
	for _, key := range []string{"details", "ineligibleTiers", "errors"} {
		list, _ := obj[key].([]any)
		for _, item := range list {
			detail, _ := item.(map[string]any)
			if code := knownReason(detail); code != "" {
				return code
			}
			meta, _ := detail["metadata"].(map[string]any)
			if code := knownReason(meta); code != "" {
				return code
			}
		}
	}
	return ""
}

func knownReason(obj map[string]any) string {
	for _, key := range []string{"reasonCode", "reason_code", "reason"} {
		if code := strings.ToUpper(strings.TrimSpace(strField(obj, key))); knownReasonSet[code] {
			return code
		}
	}
	return ""
}

// ExtractBanAndVerifyDetails parses appeal_url, verify_url, and upstream error.message from a 403 payload.
func ExtractBanAndVerifyDetails(body []byte) (appealURL, verifyURL, upstreamMsg string) {
	if len(body) == 0 {
		return "", "", ""
	}
	var root map[string]any
	if json.Unmarshal(body, &root) == nil {
		errObj, _ := root["error"].(map[string]any)
		if errObj == nil {
			errObj = root
		}
		if msg, _ := errObj["message"].(string); strings.TrimSpace(msg) != "" {
			upstreamMsg = clipString(strings.TrimSpace(msg), 300)
		}
		appealURL, verifyURL = extractURLsFromDetails(errObj)
	}
	text := strings.ReplaceAll(string(body), `\u0026`, "&")
	if appealURL == "" {
		appealURL = reAppealURLFallback.FindString(text)
	}
	if verifyURL == "" {
		verifyURL = reVerifyURLFallback.FindString(text)
	}
	return SanitizeHTTPSURL(appealURL), SanitizeHTTPSURL(verifyURL), upstreamMsg
}

func extractURLsFromDetails(errObj map[string]any) (appealURL, verifyURL string) {
	if list, _ := errObj["details"].([]any); len(list) > 0 {
		for _, item := range list {
			dm, _ := item.(map[string]any)
			a, v := readDetailURLFields(dm)
			if appealURL == "" && a != "" {
				appealURL = a
			}
			if verifyURL == "" && v != "" {
				verifyURL = v
			}
		}
	}
	if tiers, _ := errObj["ineligibleTiers"].([]any); len(tiers) > 0 && verifyURL == "" {
		for _, item := range tiers {
			tm, _ := item.(map[string]any)
			if v, _ := tm["validationUrl"].(string); SanitizeHTTPSURL(v) != "" {
				verifyURL = v
				break
			}
		}
	}
	return appealURL, verifyURL
}

func readDetailURLFields(dm map[string]any) (appealURL, verifyURL string) {
	if dm == nil {
		return "", ""
	}
	meta, _ := dm["metadata"].(map[string]any)
	for _, src := range []map[string]any{meta, dm} {
		if src == nil {
			continue
		}
		for _, k := range []string{"appeal_url", "appealUrl"} {
			if s, _ := src[k].(string); appealURL == "" && SanitizeHTTPSURL(s) != "" {
				appealURL = s
			}
		}
		for _, k := range []string{"validation_url", "verify_url", "verification_url", "validationUrl", "verifyUrl"} {
			if s, _ := src[k].(string); verifyURL == "" && SanitizeHTTPSURL(s) != "" {
				verifyURL = s
			}
		}
	}
	return appealURL, verifyURL
}

// SanitizeHTTPSURL validates that raw is a clean https:// URL without embedded credentials.
func SanitizeHTTPSURL(raw string) string {
	s := strings.TrimSpace(strings.ReplaceAll(raw, `\u0026`, "&"))
	s = strings.TrimRight(s, ".,;)>]\"'")
	if s == "" || len(s) > 2048 {
		return ""
	}
	u, err := url.Parse(s)
	if err != nil || !strings.EqualFold(u.Scheme, "https") || u.Host == "" || u.User != nil {
		return ""
	}
	return u.String()
}

// ParseRetryAfterHeader parses an HTTP Retry-After value (integer seconds or RFC 7231 HTTP-Date).
func ParseRetryAfterHeader(raw string, now time.Time) int {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0
	}
	if n, err := strconv.ParseFloat(s, 64); err == nil && n > 0 {
		return int(math.Ceil(n))
	}
	if dt, err := http.ParseTime(s); err == nil && dt.After(now) {
		return int(math.Ceil(dt.Sub(now).Seconds()))
	}
	return 0
}

// parseBodyRetrySeconds returns the longest wait an error body asks for, as a duration ("42s", "4h32m10s") or as the
// time of a quota reset.
func parseBodyRetrySeconds(body []byte, now time.Time) int {
	longest := 0
	for _, m := range reRetryDelay.FindAllSubmatch(body, -1) {
		if d, err := time.ParseDuration(strings.TrimSpace(string(m[1]))); err == nil {
			longest = max(longest, hubcore.RetryAfterSeconds(d))
		}
	}
	for _, m := range reQuotaResetTime.FindAllSubmatch(body, -1) {
		if at, err := time.Parse(time.RFC3339, strings.TrimSpace(string(m[1]))); err == nil {
			longest = max(longest, hubcore.RetryAfterSeconds(at.Sub(now)))
		}
	}
	return longest
}

func extractUpstreamMessage(body []byte) string {
	if len(body) == 0 {
		return ""
	}
	var root map[string]any
	if json.Unmarshal(body, &root) == nil {
		if errObj, ok := root["error"].(map[string]any); ok {
			if msg, _ := errObj["message"].(string); strings.TrimSpace(msg) != "" {
				return clipString(strings.TrimSpace(msg), 300)
			}
		}
		if msg, _ := root["message"].(string); strings.TrimSpace(msg) != "" {
			return clipString(strings.TrimSpace(msg), 300)
		}
	}
	return clipString(strings.TrimSpace(string(body)), 240)
}

func containsVerifyPrompt(body []byte) bool {
	lower := strings.ToLower(string(body))
	return strings.Contains(lower, "verify your account") || strings.Contains(lower, "verification required")
}

// clipString cuts s to at most maxBytes without splitting a character, and drops what was not UTF-8 to begin with:
// PostgreSQL takes neither.
func clipString(s string, maxBytes int) string {
	s = strings.ReplaceAll(strings.ToValidUTF8(s, ""), "\x00", "")
	if len(s) <= maxBytes {
		return s
	}
	for maxBytes > 0 && !utf8.RuneStart(s[maxBytes]) {
		maxBytes--
	}
	return s[:maxBytes]
}
