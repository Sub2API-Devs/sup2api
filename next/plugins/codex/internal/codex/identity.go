package codex

import "github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/oauthutil"

// identity is what the plugin reads from OpenAI's tokens.
type identity struct {
	Email     string
	AccountID string // chatgpt_account_id
	PlanType  string // chatgpt_plan_type
}

// authClaim is the OpenAI-specific claim object of OpenAI's tokens.
const authClaim = "https://api.openai.com/auth"

// parseIdentity reads email (top level), chatgpt_account_id and
// chatgpt_plan_type (in the https://api.openai.com/auth claim) from the
// id_token, falling back to the access token, which carries the same auth
// claim. Missing values stay empty.
//
// Tokens are decoded without signature verification via oauthutil.DecodeJWTClaims:
// they come either directly over TLS from OpenAI's token endpoint or from the
// account owner's own credentials, and no sup2api authorization decision is
// made on these claims.
func parseIdentity(idToken, accessToken string) identity {
	var id identity
	for _, tok := range []string{idToken, accessToken} {
		c, ok := oauthutil.DecodeJWTClaims(tok)
		if !ok {
			continue
		}
		if id.Email == "" {
			id.Email, _ = c["email"].(string)
		}
		if auth, ok := c[authClaim].(map[string]any); ok {
			if id.AccountID == "" {
				id.AccountID, _ = auth["chatgpt_account_id"].(string)
			}
			if id.PlanType == "" {
				id.PlanType, _ = auth["chatgpt_plan_type"].(string)
			}
		}
	}
	return id
}

// tokenExpiry returns the exp claim of a JWT access token, 0 when it has none.
func tokenExpiry(accessToken string) int64 {
	claims, ok := oauthutil.DecodeJWTClaims(accessToken)
	if !ok {
		return 0
	}
	exp, _ := oauthutil.ParseExpiresAt(claims["exp"])
	return exp
}
