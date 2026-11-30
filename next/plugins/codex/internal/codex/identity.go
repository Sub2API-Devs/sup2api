package codex

import (
	"cmp"

	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/oauthutil"
)

// identity is what the plugin reads from OpenAI's tokens.
type identity struct {
	Email     string
	AccountID string // chatgpt_account_id
	PlanType  string // chatgpt_plan_type
}

// authClaim and profileClaim are the OpenAI-specific claim objects of
// OpenAI's tokens: the ChatGPT account and the user's profile.
const (
	authClaim    = "https://api.openai.com/auth"
	profileClaim = "https://api.openai.com/profile"
)

// jwtClaims decodes the payload of a JWT WITHOUT verifying its signature.
//
// Tokens come either directly over TLS from OpenAI's token endpoint or from the
// account owner's own credentials, and no sup2api authorization decision is
// made on these claims.
func jwtClaims(token string) map[string]any {
	claims, _ := oauthutil.DecodeJWTClaims(token)
	return claims
}

// parseIdentity reads the identity as the Codex CLI reads it
// (codex-rs login/src/token_data.rs): email at the top level, else in the
// profile claim; chatgpt_account_id and chatgpt_plan_type in the auth
// claim. The id_token comes first, the access token (which carries the same
// claims) fills what it lacks. Missing values stay empty.
func parseIdentity(idToken, accessToken string) identity {
	var id identity
	for _, tok := range []string{idToken, accessToken} {
		if c := jwtClaims(tok); c != nil {
			id.fill(c)
		}
	}
	return id
}

// fill sets the fields of id still empty from the claims c of one token.
func (id *identity) fill(c map[string]any) {
	profile, _ := c[profileClaim].(map[string]any)
	auth, _ := c[authClaim].(map[string]any)
	id.Email = cmp.Or(id.Email, claimString(c, "email"), claimString(profile, "email"))
	id.AccountID = cmp.Or(id.AccountID, claimString(auth, "chatgpt_account_id"))
	id.PlanType = cmp.Or(id.PlanType, claimString(auth, "chatgpt_plan_type"))
}

// isFedRAMP reports a FedRAMP ChatGPT account: chatgpt_account_is_fedramp in
// the id_token's auth claim, where the Codex CLI reads it
// (codex-rs login/src/token_data.rs).
func isFedRAMP(idToken string) bool {
	auth, _ := jwtClaims(idToken)[authClaim].(map[string]any)
	fedramp, _ := auth["chatgpt_account_is_fedramp"].(bool)
	return fedramp
}

// claimString is the string claim key of c, "" when c or the claim is
// missing or not a string.
func claimString(c map[string]any, key string) string {
	s, _ := c[key].(string)
	return s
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
