package grok

import (
	"cmp"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/sdk/paramoverride"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/oauthutil"
)

const deviceGrant = "urn:ietf:params:oauth:grant-type:device_code"

// Identity is what the claims of a token say about its owner.
type Identity struct {
	Email         string
	UserID        string
	PrincipalType string
	PrincipalID   string
	TeamID        string
	ExpiresAt     int64
}

// TokenSet is an answer of the token endpoint.
type TokenSet struct {
	AccessToken  string
	RefreshToken string
	IDToken      string
	ExpiresAt    int64 // Unix seconds, 0 when unknown
	Identity     Identity
}

// ParseTokenAnswer reads a successful token answer.
func ParseTokenAnswer(body []byte, now time.Time) (TokenSet, error) {
	var raw struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		IDToken      string `json:"id_token"`
		ExpiresIn    int64  `json:"expires_in"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return TokenSet{}, errors.New("the token answer is not valid JSON")
	}
	t := TokenSet{
		AccessToken:  strings.TrimSpace(raw.AccessToken),
		RefreshToken: strings.TrimSpace(raw.RefreshToken),
		IDToken:      strings.TrimSpace(raw.IDToken),
	}
	if t.AccessToken == "" {
		return TokenSet{}, errors.New("the token answer has no access_token")
	}
	t.Identity = IdentityOf(t.IDToken, t.AccessToken)
	t.ExpiresAt = t.Identity.ExpiresAt
	if raw.ExpiresIn > 0 {
		t.ExpiresAt = now.Unix() + raw.ExpiresIn
	}
	return t, nil
}

// IdentityOf merges the claims of both tokens. The ID token knows the person best, the access token the principal it
// acts for; the expiry is the access token's.
func IdentityOf(idToken, accessToken string) Identity {
	id, access := claimsOf(idToken), claimsOf(accessToken)
	out := Identity{
		Email:         cmp.Or(id.text("email"), access.text("email")),
		UserID:        cmp.Or(id.text("sub", "user_id"), access.text("sub", "user_id")),
		PrincipalType: cmp.Or(access.text("principal_type", "principalType"), id.text("principal_type", "principalType")),
		PrincipalID:   cmp.Or(access.text("principal_id", "principalId"), id.text("principal_id", "principalId")),
		TeamID:        cmp.Or(access.text("team_id", "teamId"), id.text("team_id", "teamId")),
	}
	out.ExpiresAt, _ = oauthutil.ParseExpiresAt(access["exp"])
	return out
}

type jwtClaims map[string]any

func claimsOf(token string) jwtClaims {
	claims, _ := oauthutil.DecodeJWTClaims(token)
	return claims
}

func (c jwtClaims) text(names ...string) string {
	for _, name := range names {
		if v, _ := c[name].(string); strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// RefreshForm is the refresh request of the official client.
func RefreshForm(refreshToken, principalType, principalID string) url.Values {
	form := url.Values{"grant_type": {"refresh_token"}, "client_id": {ClientID}, "refresh_token": {refreshToken}}
	if principalType != "" {
		form.Set("principal_type", principalType)
	}
	if principalID != "" {
		form.Set("principal_id", principalID)
	}
	return form
}

// RefreshRejected reports whether a failed refresh is final: the login itself is gone.
func RefreshRejected(status int, body []byte) bool {
	code := OAuthErrorCode(body)
	return status == http.StatusUnauthorized || oauthutil.IsTerminalRefreshCode(code) || strings.EqualFold(code, "invalid_client")
}

// OAuthErrorCode returns the error code of an OAuth answer, or "".
func OAuthErrorCode(body []byte) string {
	if code, _ := oauthutil.ExtractError(body); code != "" {
		return code
	}
	return strings.TrimSpace(cmp.Or(gjson.GetBytes(body, "code").String(), gjson.GetBytes(body, "error_code").String()))
}

// DescribeOAuthError is a short text for a failed authorization answer. It quotes only the standard error fields: other
// parts of the body may repeat what was sent.
func DescribeOAuthError(status int, body []byte) string {
	code, desc := oauthutil.ExtractError(body)
	text := "HTTP " + strconv.Itoa(status)
	if code != "" {
		text += ": " + code
	}
	if desc != "" {
		text += " (" + desc + ")"
	}
	return text
}

// Authorization is a PKCE authorization under way.
type Authorization struct {
	State       string `json:"state"`
	Verifier    string `json:"code_verifier"`
	RedirectURI string `json:"redirect_uri"`
}

// NewAuthorization starts a PKCE authorization and returns the page the account owner opens.
func (e Endpoints) NewAuthorization(redirectURI string, team bool) (Authorization, string) {
	a := Authorization{State: oauthutil.RandomToken(24), Verifier: oauthutil.RandomToken(32), RedirectURI: cmp.Or(redirectURI, RedirectURI)}
	q := url.Values{
		"response_type":         {"code"},
		"client_id":             {ClientID},
		"redirect_uri":          {a.RedirectURI},
		"scope":                 {scopeFor(team)},
		"code_challenge":        {oauthutil.PKCEChallenge(a.Verifier)},
		"code_challenge_method": {"S256"},
		"state":                 {a.State},
		"nonce":                 {oauthutil.RandomToken(24)},
		"referrer":              {Referrer},
	}
	if team {
		q.Set("principal_type", "Team")
	}
	return a, e.Auth + "/oauth2/authorize?" + q.Encode()
}

func scopeFor(team bool) string {
	if team {
		return TeamScope
	}
	return Scope
}

// CodeForm redeems the code of a.
func (a Authorization) CodeForm(code string) url.Values {
	return url.Values{
		"grant_type": {"authorization_code"}, "client_id": {ClientID}, "code": {code},
		"redirect_uri": {a.RedirectURI}, "code_verifier": {a.Verifier},
	}
}

// DeviceCodeForm asks for a device code.
func DeviceCodeForm(team bool) url.Values {
	return url.Values{"client_id": {ClientID}, "scope": {scopeFor(team)}, "referrer": {Referrer}}
}

// DeviceTokenForm redeems a device code.
func DeviceTokenForm(deviceCode string) url.Values {
	return url.Values{"grant_type": {deviceGrant}, "client_id": {ClientID}, "device_code": {deviceCode}}
}

// ValidRedirectURI accepts loopback addresses only: the code must not be sent to another machine.
func ValidRedirectURI(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || !paramoverride.ValidHeaderValue(raw) || u.Scheme != "http" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return false
	}
	if host := u.Hostname(); host != "127.0.0.1" && !strings.EqualFold(host, "localhost") {
		return false
	}
	port, err := strconv.Atoi(cmp.Or(u.Port(), "80"))
	return err == nil && port > 0 && port <= 65535
}

// Callback is what the authorization server appended to the redirect URI.
type Callback struct {
	Code             string
	State            string
	Error            string
	ErrorDescription string
}

// ParseCallback reads a pasted callback: the whole URL, or only its query.
func ParseCallback(raw string) (Callback, error) {
	raw = strings.Trim(strings.TrimSpace(raw), "\"'<>` \t\r\n")
	raw = strings.ReplaceAll(raw, "&amp;", "&")
	rest, fragment, _ := strings.Cut(raw, "#")
	_, query, found := strings.Cut(rest, "?")
	if !found && !strings.Contains(rest, "://") {
		query = rest
	}
	values, err := url.ParseQuery(query)
	if err != nil {
		return Callback{}, err
	}
	if values.Get("code") == "" && values.Get("error") == "" && fragment != "" {
		if values, err = url.ParseQuery(fragment); err != nil {
			return Callback{}, err
		}
	}
	get := func(name string) string { return strings.TrimSpace(values.Get(name)) }
	return Callback{Code: get("code"), State: get("state"), Error: get("error"), ErrorDescription: get("error_description")}, nil
}

// SSOCookie builds the cookie header of a web login from what a user pastes: the bare value, "sso=<value>" or a whole
// cookie header. It returns "" when there is none.
func SSOCookie(raw string) string {
	raw = strings.TrimSpace(raw)
	if !paramoverride.ValidHeaderValue(raw) {
		return ""
	}
	found := map[string]string{}
	for part := range strings.SplitSeq(raw, ";") {
		name, value, ok := strings.Cut(strings.TrimSpace(part), "=")
		if name = strings.ToLower(strings.TrimSpace(name)); ok && (name == "sso" || name == "sso-rw") {
			found[name] = cmp.Or(found[name], strings.TrimSpace(value))
		}
	}
	value := cmp.Or(found["sso"], found["sso-rw"])
	if len(found) == 0 && !strings.ContainsAny(raw, "; ") {
		value = raw
	}
	if value == "" {
		return ""
	}
	return "sso=" + value + "; sso-rw=" + value
}
