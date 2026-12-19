package telemetry

import (
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	MaxCookiesPerJar    = 16
	MaxCookieValueBytes = 4096
)

var exactAllowedCookies = map[string]bool{
	"__cf_bm":         true,
	"__cflb":          true,
	"__cfruid":        true,
	"__cfseq":         true,
	"__cfwaitingroom": true,
	"__oailb":         true,
	"_cfuvid":         true,
	"cf_clearance":    true,
	"cf_ob_info":      true,
	"cf_use_ob":       true,
}

const allowedCookiePrefix = "cf_chl_"

var routingAffinityCookies = []string{"__oailb", "__cflb"}

// CookieJar stores the bounded per-(account, proxy_fp) ChatGPT Cloudflare and
// load-balancer affinity cookies.
type CookieJar struct {
	Cookies     map[string]string `json:"cookies"`
	UpdatedAtMs int64             `json:"updated_at_ms"`
}

// Clone returns a deep copy of CookieJar.
func (j CookieJar) Clone() CookieJar {
	out := CookieJar{UpdatedAtMs: j.UpdatedAtMs}
	if len(j.Cookies) > 0 {
		out.Cookies = maps.Clone(j.Cookies)
	}
	return out
}

// IsAllowedCookieName reports whether cookie name is in the official Cloudflare/LB allowlist.
func IsAllowedCookieName(name string) bool {
	return exactAllowedCookies[name] || strings.HasPrefix(name, allowedCookiePrefix)
}

// IsChatGPTCookieTarget reports whether targetURL belongs to the primary ChatGPT
// backend host (e.g. chatgpt.com, gov.chatgpt.com, or configured test ChatGPT host)
// and STRICTLY rejects ab.chatgpt.com and Statsig/OTLP paths.
func IsChatGPTCookieTarget(targetURL, configuredChatGPTHost string) bool {
	raw := strings.TrimSpace(targetURL)
	if raw == "" {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	switch strings.ToLower(u.Scheme) {
	case "https", "wss", "http", "ws":
	default:
		return false
	}
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return false
	}
	// Strictly isolate ab.chatgpt.com (Statsig / OTLP) and non-ChatGPT OpenAI hosts.
	if host == "ab.chatgpt.com" || strings.HasSuffix(host, ".ab.chatgpt.com") {
		return false
	}
	pathLower := strings.ToLower(u.Path)
	if strings.HasPrefix(pathLower, "/otlp/") ||
		pathLower == "/v1/rgstr" ||
		pathLower == "/v1/initialize" ||
		pathLower == "/v1/sdk_exception" {
		return false
	}

	cfgHost := strings.ToLower(strings.TrimSpace(configuredChatGPTHost))
	if cfgHost != "" && host == cfgHost {
		return true
	}
	return host == "chatgpt.com" ||
		host == "gov.chatgpt.com" ||
		host == "chat.openai.com"
}

// ApplySetCookies updates the jar from raw Set-Cookie header lines and reports
// whether the stored cookie map changed.
func (j *CookieJar) ApplySetCookies(setCookies []string, now time.Time) bool {
	if len(setCookies) == 0 {
		return false
	}
	changed := false
	for _, raw := range setCookies {
		name, val, del, ok := parseAllowedSetCookie(raw, now)
		if !ok {
			continue
		}
		if del {
			if _, exists := j.Cookies[name]; exists {
				delete(j.Cookies, name)
				changed = true
			}
			continue
		}
		if j.Cookies == nil {
			j.Cookies = make(map[string]string)
		}
		if prev, exists := j.Cookies[name]; exists {
			if prev != val {
				j.Cookies[name] = val
				changed = true
			}
			continue
		}
		if len(j.Cookies) >= MaxCookiesPerJar {
			// Evict lexicographically last non-essential cf_chl_* entry if possible,
			// otherwise drop oldest/last key so fresh challenge cookies are retained.
			victim := pickEvictionVictim(j.Cookies)
			if victim == "" {
				continue
			}
			delete(j.Cookies, victim)
		}
		j.Cookies[name] = val
		changed = true
	}
	if changed {
		j.UpdatedAtMs = now.UnixMilli()
	}
	return changed
}

func pickEvictionVictim(m map[string]string) string {
	var chlVictim, anyVictim string
	for k := range m {
		if strings.HasPrefix(k, allowedCookiePrefix) && (chlVictim == "" || k > chlVictim) {
			chlVictim = k
		}
		if anyVictim == "" || k > anyVictim {
			anyVictim = k
		}
	}
	if chlVictim != "" {
		return chlVictim
	}
	return anyVictim
}

// EvictRoutingAffinity removes sticky load-balancer affinity cookies (__oailb, __cflb)
// while preserving Cloudflare bot-protection cookies (__cf_bm, cf_clearance, cf_chl_*).
func (j *CookieJar) EvictRoutingAffinity(now time.Time) bool {
	if len(j.Cookies) == 0 {
		return false
	}
	changed := false
	for _, name := range routingAffinityCookies {
		if _, exists := j.Cookies[name]; exists {
			delete(j.Cookies, name)
			changed = true
		}
	}
	if changed {
		j.UpdatedAtMs = now.UnixMilli()
	}
	return changed
}

// HeaderValue formats the stored cookies sorted by name as a single Cookie header value.
func (j CookieJar) HeaderValue() string {
	return j.MergedHeaderValue("")
}

// MergedHeaderValue merges existing cookie pairs (if any) with the jar's cookies,
// preserving caller-supplied names first and appending sorted jar cookies.
func (j CookieJar) MergedHeaderValue(existing string) string {
	ex := strings.TrimSpace(existing)
	if len(j.Cookies) == 0 {
		return ex
	}
	var existingNames map[string]bool
	var sb strings.Builder
	if ex != "" {
		existingNames = make(map[string]bool)
		for part := range strings.SplitSeq(ex, ";") {
			if k, _, ok := strings.Cut(part, "="); ok {
				if trimmed := strings.TrimSpace(k); trimmed != "" {
					existingNames[trimmed] = true
				}
			}
		}
		sb.WriteString(strings.TrimSpace(strings.TrimRight(ex, ";")))
	}

	keys := make([]string, 0, len(j.Cookies))
	for k := range j.Cookies {
		if !existingNames[k] {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	for _, k := range keys {
		if sb.Len() > 0 {
			sb.WriteString("; ")
		}
		sb.WriteString(k)
		sb.WriteByte('=')
		sb.WriteString(j.Cookies[k])
	}
	return sb.String()
}

func parseAllowedSetCookie(raw string, now time.Time) (name, value string, deleteCookie, ok bool) {
	first, attrs, _ := strings.Cut(raw, ";")
	rawName, rawVal, hasEq := strings.Cut(first, "=")
	if !hasEq {
		return "", "", false, false
	}
	name = strings.TrimSpace(rawName)
	if name == "" || !IsAllowedCookieName(name) {
		return "", "", false, false
	}
	value = strings.TrimSpace(rawVal)
	if value == "" {
		return name, "", true, true
	}
	if len(value) > MaxCookieValueBytes || hasUnsafeCookieChars(value) {
		return "", "", false, false
	}

	for seg := range strings.SplitSeq(attrs, ";") {
		ak, av, hasAttrEq := strings.Cut(seg, "=")
		if !hasAttrEq {
			continue
		}
		ak = strings.TrimSpace(ak)
		av = strings.TrimSpace(av)
		if strings.EqualFold(ak, "max-age") {
			if secs, err := strconv.ParseInt(av, 10, 64); err == nil && secs <= 0 {
				return name, "", true, true
			}
		} else if strings.EqualFold(ak, "expires") {
			if exp, err := http.ParseTime(av); err == nil && !exp.After(now) {
				return name, "", true, true
			}
		}
	}
	return name, value, false, true
}

func hasUnsafeCookieChars(v string) bool {
	for i := 0; i < len(v); i++ {
		c := v[i]
		if c < 0x20 || c == 0x7f || c == ';' {
			return true
		}
	}
	return false
}
