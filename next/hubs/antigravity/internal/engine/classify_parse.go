package engine

import (
	"encoding/json"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// ExtractReasonCode extracts an official Google IneligibleTier / ErrorInfo reasonCode from JSON or raw text.
func ExtractReasonCode(body []byte) string {
	if len(body) == 0 {
		return ""
	}
	var parsed any
	if json.Unmarshal(body, &parsed) == nil && parsed != nil {
		if code := walkJSONReasonKey(parsed, 0); code != "" {
			return code
		}
	}
	text := string(body)
	for _, code := range orderedReasonCodes {
		if strings.Contains(text, code) {
			return code
		}
	}
	return ""
}

func walkJSONReasonKey(node any, depth int) string {
	if node == nil || depth > 7 {
		return ""
	}
	switch v := node.(type) {
	case map[string]any:
		return walkMapReasonKey(v, depth)
	case []any:
		for _, elem := range v {
			if hit := walkJSONReasonKey(elem, depth+1); hit != "" {
				return hit
			}
		}
	}
	return ""
}

func walkMapReasonKey(m map[string]any, depth int) string {
	for _, k := range []string{"reasonCode", "reason_code", "reason"} {
		if raw, ok := m[k].(string); ok {
			norm := strings.ToUpper(strings.TrimSpace(raw))
			if knownReasonSet[norm] {
				return norm
			}
		}
	}
	for _, val := range m {
		if hit := walkJSONReasonKey(val, depth+1); hit != "" {
			return hit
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

func parseBodyRetrySeconds(body []byte) int {
	m := reDurationSec.FindSubmatch(body)
	if len(m) != 2 {
		return 0
	}
	f, err := strconv.ParseFloat(string(m[1]), 64)
	if err != nil || f <= 0 {
		return 0
	}
	return int(math.Ceil(f))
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

func clipString(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	return s[:maxBytes]
}
