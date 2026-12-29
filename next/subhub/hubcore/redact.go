package hubcore

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strings"
)

var (
	plainUserinfoRE   = regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.-]*://)[^/\s@"']+@`)
	encodedUserinfoRE = regexp.MustCompile(`(?i)(?:https?|socks5h?|redis|rediss|postgres(?:ql)?)%3A%2F%2F[^\s"'&<>/]+?%40`)
	jwtRE             = regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.(?:[A-Za-z0-9_-]+\b)?`)
	refreshTokenRE    = regexp.MustCompile(`\brt_[A-Za-z0-9._-]{8,}\b`)
	passwordKVRE      = regexp.MustCompile(`(?i)\bpassword=[^\s&"']+`)
	bearerRE          = regexp.MustCompile(`(?i)\bBearer\s+[A-Za-z0-9._~+/=-]{8,}`)
	// genericHubKeyRE covers the key shape every Hub uses when the exact prefixes are not configured.
	genericHubKeyRE = regexp.MustCompile(`\b(?:[a-z0-9]{2,8}_(?:adm|ak)|s2h)_[A-Za-z0-9_-]{8,}\b`)

	kvPasswordScrubRE   = regexp.MustCompile(`(?i)\bpassword=(?:'[^']*'|"[^"]*"|\S+)`)
	kvPasswordExtractRE = regexp.MustCompile(`(?i)\bpassword=(?:'([^']*)'|"([^"]*)"|([^\s'"]+))`)
)

// Redactor masks credentials of recognizable shape in free-form text: URL userinfo, tokens issued by the Hub,
// JWTs, refresh tokens, bearer tokens, password= pairs and secret environment assignments.
type Redactor struct {
	hubKeys  *regexp.Regexp
	envs     []envPattern
	patterns []RedactPattern
}

// RedactPattern replaces what Match finds with Mask.
type RedactPattern struct {
	Match *regexp.Regexp
	Mask  string
}

// With adds the token shapes of one platform. They apply before the general ones. It returns r.
func (r *Redactor) With(patterns ...RedactPattern) *Redactor {
	r.patterns = append(r.patterns, patterns...)
	return r
}

type envPattern struct {
	name string
	re   *regexp.Regexp
}

// NewRedactor returns a Redactor for tokens starting with keyPrefixes and assignments of the secret environment
// variables envNames. Without prefixes it masks the generic Hub key shape.
func NewRedactor(keyPrefixes []string, envNames ...string) *Redactor {
	r := &Redactor{hubKeys: genericHubKeyRE}
	var quoted []string
	for _, p := range keyPrefixes {
		if p != "" {
			quoted = append(quoted, regexp.QuoteMeta(p))
		}
	}
	if len(quoted) > 0 {
		r.hubKeys = regexp.MustCompile(`\b(?:` + strings.Join(quoted, "|") + `)[A-Za-z0-9_-]{8,}\b`)
	}
	for _, name := range envNames {
		if name != "" {
			r.envs = append(r.envs, envPattern{name, regexp.MustCompile(`(?i)\b` + regexp.QuoteMeta(name) + `=[^\s&"']+`)})
		}
	}
	return r
}

// Redact returns s with every recognized credential masked. A nil Redactor masks the generic shapes.
func (r *Redactor) Redact(s string) string {
	if s == "" {
		return ""
	}
	hubKeys := genericHubKeyRE
	if r != nil {
		hubKeys = r.hubKeys
		for _, p := range r.patterns {
			s = p.Match.ReplaceAllLiteralString(s, p.Mask)
		}
	}
	s = plainUserinfoRE.ReplaceAllString(s, "${1}[redacted]@")
	s = encodedUserinfoRE.ReplaceAllString(s, "[redacted]@")
	s = hubKeys.ReplaceAllString(s, "[redacted-key]")
	s = jwtRE.ReplaceAllString(s, "[redacted-jwt]")
	s = refreshTokenRE.ReplaceAllString(s, "[redacted-rt]")
	s = passwordKVRE.ReplaceAllString(s, "password=[redacted]")
	if r != nil {
		for _, env := range r.envs {
			s = env.re.ReplaceAllLiteralString(s, env.name+"=[redacted]")
		}
	}
	return bearerRE.ReplaceAllString(s, "Bearer [redacted]")
}

// RedactSecrets replaces every known secret in msg, also in its URL-escaped and JSON-escaped forms. Values shorter
// than 4 bytes are skipped: replacing them would garble the text without hiding anything.
func RedactSecrets(msg string, secrets ...string) string {
	if msg == "" {
		return msg
	}
	for _, raw := range secrets {
		s := strings.TrimSpace(raw)
		if len(s) < 4 {
			continue
		}
		if esc := url.QueryEscape(s); esc != s {
			msg = strings.ReplaceAll(msg, esc, "[redacted]")
		}
		if jb, err := json.Marshal(s); err == nil {
			if esc := string(jb[1 : len(jb)-1]); esc != s {
				msg = strings.ReplaceAll(msg, esc, "[redacted]")
			}
		}
		msg = strings.ReplaceAll(msg, s, "[redacted]")
	}
	return msg
}

// ScrubURLCredentials removes from msg every trace of rawURL's credentials (URL or key=value DSN form), and any
// password= pair.
func ScrubURLCredentials(msg, rawURL string) string {
	msg = kvPasswordScrubRE.ReplaceAllString(msg, "password=[redacted]")
	clean := strings.TrimSpace(rawURL)
	if clean == "" {
		return msg
	}
	msg = strings.ReplaceAll(msg, clean, "[redacted-url]")
	if m := kvPasswordExtractRE.FindStringSubmatch(clean); len(m) == 4 {
		if kvPass := cmp.Or(m[1], m[2], m[3]); kvPass != "" {
			msg = strings.ReplaceAll(msg, kvPass, "[redacted]")
		}
	}
	u, err := url.Parse(clean)
	if err != nil || u.User == nil {
		return msg
	}
	if pass, hasPass := u.User.Password(); hasPass && pass != "" {
		msg = strings.ReplaceAll(msg, pass, "[redacted]")
		msg = strings.ReplaceAll(msg, url.QueryEscape(pass), "[redacted]")
	}
	if ui := u.User.String(); ui != "" {
		msg = strings.ReplaceAll(msg, ui+"@", "[redacted]@")
	}
	return msg
}

// WrapConnError prefixes a connection error, scrubbing the credentials of rawURLs. The error chain is kept only
// when the original text was already clean.
func WrapConnError(prefix string, err error, rawURLs ...string) error {
	if err == nil {
		return nil
	}
	msg := err.Error()
	redacted := msg
	for _, rawURL := range rawURLs {
		redacted = ScrubURLCredentials(redacted, rawURL)
	}
	if redacted != msg {
		return fmt.Errorf("%s: %s", prefix, redacted)
	}
	return fmt.Errorf("%s: %w", prefix, err)
}
