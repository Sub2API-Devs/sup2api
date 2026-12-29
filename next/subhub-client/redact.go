package subhubclient

import (
	"net/url"
	"regexp"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/textutil"
)

const (
	redacted        = "[REDACTED]"
	maxSnippetBytes = 300
)

var (
	urlUserinfoRE        = regexp.MustCompile(`(?i)\b((?:https?|socks5h?)://)[^/?#\s"'<>()\[\]]+@`)
	encodedURLUserinfoRE = regexp.MustCompile(`(?i)\b((?:https?|socks5h?)%3A%2F%2F)[^/\s"'&<>@]+?%40`)
)

// RedactSecrets removes the user info of every URL in msg and each of
// secrets, which may be keys or URLs with user info.
func RedactSecrets(msg string, secrets ...string) string {
	out := urlUserinfoRE.ReplaceAllString(msg, "${1}***@")
	out = encodedURLUserinfoRE.ReplaceAllString(out, "${1}***%40")
	for _, s := range secrets {
		out = redactSecret(out, strings.TrimSpace(s))
	}
	return out
}

func redactSecret(msg, secret string) string {
	// A shorter one would blank out ordinary text.
	if len(secret) < 4 || secret == MaskedSecret {
		return msg
	}
	msg = strings.ReplaceAll(msg, secret, redacted)
	msg = strings.ReplaceAll(msg, url.QueryEscape(secret), redacted)
	u, err := url.Parse(secret)
	if err != nil || u.User == nil {
		return msg
	}
	if _, ok := u.User.Password(); ok {
		msg = strings.ReplaceAll(msg, u.User.String(), redacted)
	}
	return msg
}

// snippet is the start of msg without secrets, for an error text.
func snippet(msg string, secrets ...string) string {
	return textutil.Clip(strings.TrimSpace(RedactSecrets(msg, secrets...)), maxSnippetBytes)
}

// CleanSecret is a trimmed secret, "" for the console's mask.
func CleanSecret(raw string) string {
	if s := strings.TrimSpace(raw); s != MaskedSecret {
		return s
	}
	return ""
}

// hubTraces finds what tells a gateway client that there is a hub: its names
// and keys.
type hubTraces struct {
	names, keys *regexp.Regexp
}

func newHubTraces(id Identity) hubTraces {
	return hubTraces{
		names: anyOf([]string{id.HubDisplayName, id.ServiceName()}, ""),
		keys:  anyOf([]string{id.AdminKeyPrefix, id.AccountKeyPrefix}, `[A-Za-z0-9_\-]*`),
	}
}

// anyOf matches any of words, in any case, followed by suffix; nil without
// words.
func anyOf(words []string, suffix string) *regexp.Regexp {
	var quoted []string
	for _, w := range words {
		if w != "" {
			quoted = append(quoted, regexp.QuoteMeta(w))
		}
	}
	if len(quoted) == 0 {
		return nil
	}
	return regexp.MustCompile(`(?i)(?:` + strings.Join(quoted, "|") + `)` + suffix)
}

func (t hubTraces) in(s string) bool {
	return t.names != nil && t.names.MatchString(s) || t.keys != nil && t.keys.MatchString(s)
}

// hideKeys removes the hub's keys from s.
func (t hubTraces) hideKeys(s string) string {
	if t.keys == nil {
		return s
	}
	return t.keys.ReplaceAllString(s, redacted)
}

// hide removes the hub's keys from s and calls the hub "upstream".
func (t hubTraces) hide(s string) string {
	s = t.hideKeys(s)
	if t.names == nil {
		return s
	}
	return t.names.ReplaceAllString(s, "upstream")
}
