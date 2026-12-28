package engine

import (
	"net/url"
	"regexp"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine/account"
)

var (
	embeddedURLUserinfoRE = regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.-]*://)[^/\s@"']+@`)
	encodedURLUserinfoRE  = regexp.MustCompile(`(?i)(?:https?|socks5h?|redis|rediss|postgres(?:ql)?)%3A%2F%2F[^\s"'&<>/]+?%40`)
	hubKeyTokenRE         = regexp.MustCompile(`\b(?:cxh_adm|cxh_ak|s2h)_[A-Za-z0-9_-]{8,}\b`)
	jwtTokenRE            = regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.(?:[A-Za-z0-9_-]+\b)?`)
	refreshTokenRE        = regexp.MustCompile(`\brt_[A-Za-z0-9._-]{8,}\b`)
	passwordKVRE          = regexp.MustCompile(`(?i)\bpassword=[^\s&"']+`)
)

// RedactText scrubs hub keys, JWTs, refresh tokens, plain and URL-encoded
// URL userinfo credentials, and password= key-value pairs from free-form text.
func RedactText(s string) string {
	if s == "" {
		return ""
	}
	s = embeddedURLUserinfoRE.ReplaceAllString(s, "${1}[redacted]@")
	s = encodedURLUserinfoRE.ReplaceAllString(s, "[redacted]@")
	s = hubKeyTokenRE.ReplaceAllString(s, "[redacted-key]")
	s = jwtTokenRE.ReplaceAllString(s, "[redacted-jwt]")
	s = refreshTokenRE.ReplaceAllString(s, "[redacted-rt]")
	s = passwordKVRE.ReplaceAllString(s, "password=[redacted]")
	return s
}

// RedactRuntimeSecrets strips proxy username/password credentials, embedded URL
// userinfo, and OAuth AccessToken/RefreshToken/IDToken secrets from msg before
// persisting last_error/status_reason, returning API errors, or logging.
func RedactRuntimeSecrets(msg, proxyURL string, creds AccountCredentials, extra ...string) string {
	if msg == "" {
		return ""
	}
	secrets := make([]string, 0, 6+len(extra))
	msg = scrubKnownProxyURL(msg, proxyURL, &secrets)
	secrets = append(secrets, creds.AccessToken, creds.RefreshToken, creds.IDToken)
	secrets = append(secrets, extra...)
	msg = account.RedactSecrets(msg, secrets...)
	return RedactText(msg)
}

func scrubKnownProxyURL(msg, proxyURL string, secrets *[]string) string {
	clean := strings.TrimSpace(proxyURL)
	if clean == "" {
		return msg
	}
	u, err := url.Parse(clean)
	if err != nil || u.User == nil {
		return msg
	}
	masked := u.Scheme + "://[redacted]@" + u.Host
	msg = strings.ReplaceAll(msg, clean, masked)
	if canonical := u.String(); canonical != clean && canonical != "" {
		msg = strings.ReplaceAll(msg, canonical, masked)
	}
	if userInfo := u.User.String(); userInfo != "" {
		msg = strings.ReplaceAll(msg, userInfo+"@", "[redacted]@")
	}
	if pass, ok := u.User.Password(); ok && pass != "" {
		msg = strings.ReplaceAll(msg, ":"+pass+"@", ":[redacted]@")
		*secrets = append(*secrets, pass)
	}
	if user := u.User.Username(); user != "" {
		msg = strings.ReplaceAll(msg, "://"+user+"@", "://[redacted]@")
		*secrets = append(*secrets, user)
	}
	return msg
}
