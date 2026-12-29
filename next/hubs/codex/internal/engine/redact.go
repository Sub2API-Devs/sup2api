package engine

import (
	"net/url"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/identity"
	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

var redactor = hubcore.NewRedactor(identity.CodexIdentity.SecretPrefixes(), identity.CodexIdentity.BridgeTokenEnv)

// RedactText scrubs hub keys, JWTs, refresh and bearer tokens, plain and URL-encoded
// URL userinfo credentials, and password= key-value pairs from free-form text.
func RedactText(s string) string { return redactor.Redact(s) }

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
	msg = hubcore.RedactSecrets(msg, secrets...)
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
