package simstate

import (
	"cmp"
	"encoding/binary"
	"math"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	MaxCookiesPerJar      = 16
	MaxCookieValueBytes   = 4096
	defaultCookieJarURL   = defaultChatGPTResponses
	allowedCookiePrefix   = "cf_chl_"
	sipHashDefaultSeedXor = uint64(0x736f6d6570736575)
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

var extraCookieDateLayouts = []string{
	"Mon, 02-Jan-06 15:04:05 MST",
	"Mon, _2-Jan-06 15:04:05 MST",
	"Mon, 02-Jan-2006 15:04:05 MST",
	"Mon, _2-Jan-2006 15:04:05 MST",
	"Monday, 02-Jan-2006 15:04:05 MST",
	time.RFC1123Z,
}

// CookieEntry stores RFC 6265 cookie metadata matching reqwest::cookie::Jar in
// ChatGptCloudflareCookieStore (chatgpt_cloudflare_cookies.rs).
type CookieEntry struct {
	Name        string `json:"name"`
	Value       string `json:"value"`
	Domain      string `json:"domain,omitempty"`
	HostOnly    bool   `json:"host_only,omitempty"`
	Path        string `json:"path,omitempty"`
	Secure      bool   `json:"secure,omitempty"`
	ExpiresAtMs int64  `json:"expires_at_ms,omitempty"`
}

func cookieStorageKey(name, domain, path string) string {
	return name + "\x00" + strings.ToLower(domain) + "\x00" + cmp.Or(path, "/")
}

// IsAllowedCookieName reports whether cookie name is in the official Cloudflare/LB allowlist.
func IsAllowedCookieName(name string) bool {
	return exactAllowedCookies[name] || strings.HasPrefix(name, allowedCookiePrefix)
}

func isLoopbackHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

// IsChatGPTCookieTarget reports whether targetURL belongs to a primary or staging ChatGPT
// backend host over https/wss (or loopback / configured test endpoint host) while strictly
// excluding (*)ab.chatgpt.com and Statsig/OTLP paths (matching chatgpt_hosts.rs).
func IsChatGPTCookieTarget(targetURL, configuredChatGPTHost string) bool {
	raw := strings.TrimSpace(targetURL)
	if raw == "" {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return false
	}
	cfgHost := strings.ToLower(strings.TrimSpace(configuredChatGPTHost))
	switch strings.ToLower(u.Scheme) {
	case "https", "wss":
	case "http", "ws":
		if !isLoopbackHost(host) && (cfgHost == "" || host != cfgHost) {
			return false
		}
	default:
		return false
	}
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
	if cfgHost != "" && host == cfgHost {
		return true
	}
	return host == "chatgpt.com" ||
		strings.HasSuffix(host, ".chatgpt.com") ||
		host == "chatgpt-staging.com" ||
		strings.HasSuffix(host, ".chatgpt-staging.com") ||
		host == "chat.openai.com"
}

func parseCookieContextURL(rawURL string) (*url.URL, bool) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Hostname() == "" {
		return nil, false
	}
	if u.Path == "" {
		u.Path = "/"
	}
	return u, true
}

func cookieEntryBeats(cand, cur CookieEntry) bool {
	if len(cand.Path) != len(cur.Path) {
		return len(cand.Path) > len(cur.Path)
	}
	if cand.HostOnly != cur.HostOnly {
		return cand.HostOnly
	}
	if len(cand.Domain) != len(cur.Domain) {
		return len(cand.Domain) > len(cur.Domain)
	}
	if cand.Domain != cur.Domain {
		return cand.Domain < cur.Domain
	}
	if cand.Path != cur.Path {
		return cand.Path < cur.Path
	}
	if cand.ExpiresAtMs != cur.ExpiresAtMs {
		return cand.ExpiresAtMs > cur.ExpiresAtMs
	}
	return cand.Value < cur.Value
}

func isSecureOrLoopbackURL(u *url.URL) bool {
	if u == nil {
		return false
	}
	switch strings.ToLower(u.Scheme) {
	case "https", "wss":
		return true
	case "http", "ws":
		return isLoopbackHost(u.Hostname())
	default:
		return false
	}
}

func domainMatches(reqHost, cookieDomain string, hostOnly bool) bool {
	h := strings.ToLower(strings.TrimSpace(reqHost))
	d := strings.ToLower(strings.TrimSpace(cookieDomain))
	if h == "" || d == "" {
		return false
	}
	if h == d {
		return true
	}
	if hostOnly {
		return false
	}
	return strings.HasSuffix(h, "."+d) && net.ParseIP(h) == nil
}

func defaultCookiePath(reqPath string) string {
	if reqPath == "" || reqPath[0] != '/' {
		return "/"
	}
	lastSlash := strings.LastIndexByte(reqPath, '/')
	if lastSlash <= 0 {
		return "/"
	}
	return reqPath[:lastSlash]
}

func cookiePathMatches(reqPath, cookiePath string) bool {
	rp := cmp.Or(reqPath, "/")
	cp := cmp.Or(cookiePath, "/")
	if rp == cp {
		return true
	}
	if !strings.HasPrefix(rp, cp) {
		return false
	}
	return strings.HasSuffix(cp, "/") || (len(rp) > len(cp) && rp[len(cp)] == '/')
}

func parseCookieExpiresTime(val string) (time.Time, bool) {
	trimmed := strings.Trim(strings.TrimSpace(val), `"`)
	if trimmed == "" {
		return time.Time{}, false
	}
	if t, err := http.ParseTime(trimmed); err == nil {
		return t, true
	}
	for _, layout := range extraCookieDateLayouts {
		if t, err := time.Parse(layout, trimmed); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

func validateCookieDomainAttr(rawAttr, reqHost string) (string, bool) {
	if strings.HasSuffix(rawAttr, ".") || strings.Contains(rawAttr, "..") {
		return "", false
	}
	cleanDom := strings.ToLower(strings.TrimPrefix(rawAttr, "."))
	if cleanDom == "" || strings.HasPrefix(cleanDom, ".") {
		return "", false
	}
	if !strings.Contains(cleanDom, ".") && cleanDom != "localhost" && net.ParseIP(cleanDom) == nil {
		return "", false
	}
	if net.ParseIP(cleanDom) != nil && cleanDom != reqHost {
		return "", false
	}
	if !domainMatches(reqHost, cleanDom, false) {
		return "", false
	}
	return cleanDom, true
}

func parseAllowedSetCookieForURL(raw string, u *url.URL, nowMs int64) (entry CookieEntry, deleteCookie, ok bool) {
	first, attrs, _ := strings.Cut(raw, ";")
	rawName, rawVal, hasEq := strings.Cut(first, "=")
	if !hasEq {
		return CookieEntry{}, false, false
	}
	name := strings.TrimSpace(rawName)
	value := strings.TrimSpace(rawVal)
	if name == "" || !IsAllowedCookieName(name) || len(value) > MaxCookieValueBytes || hasUnsafeCookieChars(value) {
		return CookieEntry{}, false, false
	}

	reqHost := strings.ToLower(u.Hostname())
	domain, hostOnly := reqHost, true
	cookiePath := defaultCookiePath(cmp.Or(u.Path, "/"))
	secure := false
	hasMaxAge, maxAgeSec := false, int64(0)
	hasExpires, expiresAtMs := false, int64(0)

	for seg := range strings.SplitSeq(attrs, ";") {
		seg = strings.TrimSpace(seg)
		if seg == "" {
			continue
		}
		ak, av, hasAttrEq := strings.Cut(seg, "=")
		ak, av = strings.TrimSpace(ak), strings.TrimSpace(av)
		if !hasAttrEq {
			if strings.EqualFold(ak, "secure") {
				secure = true
			}
			continue
		}
		switch {
		case strings.EqualFold(ak, "max-age"):
			if secs, err := strconv.ParseInt(av, 10, 64); err == nil {
				hasMaxAge, maxAgeSec = true, secs
			}
		case strings.EqualFold(ak, "expires"):
			if exp, parsed := parseCookieExpiresTime(av); parsed {
				hasExpires, expiresAtMs = true, exp.UnixMilli()
			}
		case strings.EqualFold(ak, "domain") && av != "":
			cleanDom, domOK := validateCookieDomainAttr(av, reqHost)
			if !domOK {
				return CookieEntry{}, false, false
			}
			domain, hostOnly = cleanDom, false
		case strings.EqualFold(ak, "path") && strings.HasPrefix(av, "/"):
			cookiePath = av
		}
	}

	if secure && !isSecureOrLoopbackURL(u) {
		return CookieEntry{}, false, false
	}
	finalExpiresMs, deleteCookie := computeCookieExpiry(hasMaxAge, maxAgeSec, hasExpires, expiresAtMs, nowMs)
	return CookieEntry{
		Name: name, Value: value, Domain: domain, HostOnly: hostOnly,
		Path: cookiePath, Secure: secure, ExpiresAtMs: finalExpiresMs,
	}, deleteCookie, true
}

func computeCookieExpiry(hasMaxAge bool, maxAgeSec int64, hasExpires bool, expiresAtMs, nowMs int64) (int64, bool) {
	if hasMaxAge {
		if maxAgeSec <= 0 {
			return 0, true
		}
		if maxAgeSec > (math.MaxInt64-nowMs)/1000 {
			return math.MaxInt64, false
		}
		return nowMs + maxAgeSec*1000, false
	}
	if hasExpires {
		if expiresAtMs <= nowMs {
			return 0, true
		}
		return expiresAtMs, false
	}
	return 0, false
}

func hasUnsafeCookieChars(v string) bool {
	for i := 0; i < len(v); i++ {
		if c := v[i]; c < 0x20 || c == 0x7f || c == ';' {
			return true
		}
	}
	return false
}

func sipHash24(k0, k1 uint64, s string) uint64 {
	v0 := k0 ^ 0x736f6d6570736575
	v1 := k1 ^ 0x646f72616e646f6d
	v2 := k0 ^ 0x6c7967656e657261
	v3 := k1 ^ 0x7465646279746573
	sipRound := func() {
		v0 += v1
		v1 = ((v1 << 13) | (v1 >> 51)) ^ v0
		v0 = (v0 << 32) | (v0 >> 32)
		v2 += v3
		v3 = ((v3 << 16) | (v3 >> 48)) ^ v2
		v0 += v3
		v3 = ((v3 << 21) | (v3 >> 43)) ^ v0
		v2 += v1
		v1 = ((v1 << 17) | (v1 >> 47)) ^ v2
		v2 = (v2 << 32) | (v2 >> 32)
	}
	b := []byte(s)
	full := len(b) &^ 7
	for i := 0; i < full; i += 8 {
		m := binary.LittleEndian.Uint64(b[i : i+8])
		v3 ^= m
		sipRound()
		sipRound()
		v0 ^= m
	}
	last := uint64(len(b)&0xff) << 56
	for i, ch := range b[full:] {
		last |= uint64(ch) << (uint(i) * 8)
	}
	v3 ^= last
	sipRound()
	sipRound()
	v0 ^= last
	v2 ^= 0xff
	for range 4 {
		sipRound()
	}
	return v0 ^ v1 ^ v2 ^ v3
}
