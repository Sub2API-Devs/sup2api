package account

import (
	"cmp"
	"encoding/json"
	"net/url"
	"strings"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/oauthutil"
)

const (
	openAIAuthClaim    = "https://api.openai.com/auth"
	openAIProfileClaim = "https://api.openai.com/profile"
	tokenMaxTTLSeconds = 10 * 86400
)

// JWTIdentity holds non-authoritative account metadata extracted from OpenAI
// id_token and access_token JWT payloads (matching codex-rs/login/src/token_data.rs).
type JWTIdentity struct {
	Email     string
	AccountID string
	PlanType  string
	FedRAMP   bool
	ExpiresAt int64
	IssuedAt  int64
	// SubscriptionActiveUntil is the end of the current ChatGPT billing
	// period (chatgpt_subscription_active_until) as RFC 3339 UTC, choosing
	// the newer valid timestamp across idToken and accessToken; "" when absent.
	SubscriptionActiveUntil string
}

// ParseJWTIdentity extracts Email, AccountID (chatgpt_account_id), normalized
// PlanType (chatgpt_plan_type), FedRAMP flag (idToken only), SubscriptionActiveUntil
// (newer valid timestamp across idToken and accessToken), IssuedAt, and ExpiresAt.
func ParseJWTIdentity(idToken, accessToken string) JWTIdentity {
	var id JWTIdentity
	var idUntil, atUntil string
	if idClaims, ok := oauthutil.DecodeJWTClaims(idToken); ok && idClaims != nil {
		id.fillFromClaims(idClaims)
		if auth, _ := idClaims[openAIAuthClaim].(map[string]any); auth != nil {
			id.FedRAMP, _ = auth["chatgpt_account_is_fedramp"].(bool)
			idUntil = NormalizeSubscriptionTime(claimString(auth, "chatgpt_subscription_active_until"))
		}
		if iat, okIat := oauthutil.ParseExpiresAt(idClaims["iat"]); okIat && iat > id.IssuedAt {
			id.IssuedAt = iat
		}
	}
	if atClaims, ok := oauthutil.DecodeJWTClaims(accessToken); ok && atClaims != nil {
		id.fillFromClaims(atClaims)
		if auth, _ := atClaims[openAIAuthClaim].(map[string]any); auth != nil {
			atUntil = NormalizeSubscriptionTime(claimString(auth, "chatgpt_subscription_active_until"))
		}
		if exp, okExp := oauthutil.ParseExpiresAt(atClaims["exp"]); okExp {
			id.ExpiresAt = exp
		}
		if iat, okIat := oauthutil.ParseExpiresAt(atClaims["iat"]); okIat && iat > id.IssuedAt {
			id.IssuedAt = iat
		}
	}
	id.SubscriptionActiveUntil = newerSubscriptionTime(idUntil, atUntil)
	if id.IssuedAt <= 0 && id.ExpiresAt > 0 {
		id.IssuedAt = max(id.ExpiresAt-tokenMaxTTLSeconds, 0)
	}
	return id
}

func (id *JWTIdentity) fillFromClaims(c map[string]any) {
	profile, _ := c[openAIProfileClaim].(map[string]any)
	auth, _ := c[openAIAuthClaim].(map[string]any)
	id.Email = cmp.Or(id.Email, claimString(c, "email"), claimString(profile, "email"))
	id.AccountID = cmp.Or(id.AccountID, claimString(auth, "chatgpt_account_id"))
	id.PlanType = cmp.Or(id.PlanType, codexprim.NormalizePlanType(claimString(auth, "chatgpt_plan_type")))
}

func newerSubscriptionTime(a, b string) string {
	a, b = NormalizeSubscriptionTime(a), NormalizeSubscriptionTime(b)
	if a == "" {
		return b
	}
	if b == "" {
		return a
	}
	ta, okA := parseRFC3339Unix(a)
	tb, okB := parseRFC3339Unix(b)
	if okA && okB && tb > ta {
		return b
	}
	return a
}

// IsFedRAMP reports whether idToken marks a FedRAMP ChatGPT account.
func IsFedRAMP(idToken string) bool {
	claims, ok := oauthutil.DecodeJWTClaims(idToken)
	if !ok || claims == nil {
		return false
	}
	auth, _ := claims[openAIAuthClaim].(map[string]any)
	fedramp, _ := auth["chatgpt_account_is_fedramp"].(bool)
	return fedramp
}

// TokenExpiry extracts the Unix-second exp claim from accessToken, returning 0 if absent.
func TokenExpiry(accessToken string) int64 {
	claims, ok := oauthutil.DecodeJWTClaims(accessToken)
	if !ok || claims == nil {
		return 0
	}
	exp, _ := oauthutil.ParseExpiresAt(claims["exp"])
	return exp
}

// NormalizeSubscriptionTime canonicalizes an RFC 3339 timestamp to UTC
// (time.RFC3339), returning "" for an empty or malformed value.
func NormalizeSubscriptionTime(v string) string {
	t, err := time.Parse(time.RFC3339, strings.TrimSpace(v))
	if err != nil {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func claimString(c map[string]any, key string) string {
	s, _ := c[key].(string)
	return s
}

// RedactSecrets replaces echoed non-empty secrets (verbatim, URL-query-escaped,
// and JSON-escaped forms) with "[redacted]" before error or log formatting
// (matching codex-rs/login/src/oauth/error.rs).
func RedactSecrets(msg string, secrets ...string) string {
	if msg == "" || len(secrets) == 0 {
		return msg
	}
	for _, raw := range secrets {
		s := strings.TrimSpace(raw)
		if len(s) < 4 {
			continue
		}
		if esc := url.QueryEscape(s); esc != s && esc != "" {
			msg = strings.ReplaceAll(msg, esc, "[redacted]")
		}
		if jb, err := json.Marshal(s); err == nil && len(jb) > 2 {
			if jEsc := string(jb[1 : len(jb)-1]); jEsc != s && jEsc != "" {
				msg = strings.ReplaceAll(msg, jEsc, "[redacted]")
			}
		}
		msg = strings.ReplaceAll(msg, s, "[redacted]")
	}
	return msg
}
