package grok

import (
	"cmp"
	"crypto/rand"
	"math/big"
	"net/url"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/oauthutil"
)

const (
	deviceGrant = "urn:ietf:params:oauth:grant-type:device_code"

	// The official client takes a free port of the dynamic range for its callback.
	firstCallbackPort = 49152
	lastCallbackPort  = 65535
)

// Form is a form body or query in wire order; url.Values would sort it.
type Form [][2]string

// The official client escapes a form differently from url.QueryEscape in these two characters.
var formEscapes = strings.NewReplacer("~", "%7E", "%2A", "*")

// Encode returns the body of the form.
func (f Form) Encode() string {
	return f.join(func(s string) string { return formEscapes.Replace(url.QueryEscape(s)) })
}

// query returns the form as the query of a URL.
func (f Form) query() string {
	return f.join(func(s string) string { return strings.ReplaceAll(url.QueryEscape(s), "+", "%20") })
}

func (f Form) join(escape func(string) string) string {
	parts := make([]string, 0, len(f))
	for _, kv := range f {
		parts = append(parts, kv[0]+"="+escape(kv[1]))
	}
	return strings.Join(parts, "&")
}

// RefreshForm is the refresh request of the official client.
func RefreshForm(refreshToken, principalType, principalID string) Form {
	form := Form{{"grant_type", "refresh_token"}, {"refresh_token", refreshToken}, {"client_id", ClientID}}
	if principalType != "" {
		form = append(form, [2]string{"principal_type", principalType})
	}
	if principalID != "" {
		form = append(form, [2]string{"principal_id", principalID})
	}
	return form
}

// Authorization is a PKCE authorization under way.
type Authorization struct {
	State       string `json:"state"`
	Verifier    string `json:"code_verifier"`
	RedirectURI string `json:"redirect_uri"`
}

// NewAuthorization starts a PKCE authorization and returns the page the account owner opens. An empty redirectURI
// stands for a callback on a random local port.
func (e Endpoints) NewAuthorization(redirectURI string, team bool) (Authorization, string) {
	a := Authorization{State: NewSessionID(), Verifier: oauthutil.RandomToken(32), RedirectURI: cmp.Or(redirectURI, randomCallback())}
	q := Form{
		{"response_type", "code"},
		{"client_id", ClientID},
		{"redirect_uri", a.RedirectURI},
		{"scope", scopeFor(team)},
		{"code_challenge", oauthutil.PKCEChallenge(a.Verifier)},
		{"code_challenge_method", "S256"},
		{"state", a.State},
		{"nonce", NewSessionID()},
	}
	if team {
		q = append(q, [2]string{"principal_type", "Team"})
	}
	q = append(q, [2]string{"referrer", Referrer})
	return a, e.Auth + "/oauth2/authorize?" + q.query()
}

func randomCallback() string {
	n, err := rand.Int(rand.Reader, big.NewInt(lastCallbackPort-firstCallbackPort+1))
	if err != nil {
		panic(err) // crypto/rand does not fail
	}
	return "http://127.0.0.1:" + strconv.FormatInt(firstCallbackPort+n.Int64(), 10) + "/callback"
}

func scopeFor(team bool) string {
	if team {
		return TeamScope
	}
	return Scope
}

// CodeForm redeems the code of a.
func (a Authorization) CodeForm(code string) Form {
	return Form{
		{"grant_type", "authorization_code"}, {"code", code}, {"redirect_uri", a.RedirectURI},
		{"client_id", ClientID}, {"code_verifier", a.Verifier},
	}
}

// DeviceCodeForm asks for a device code.
func DeviceCodeForm(team bool) Form {
	return Form{{"client_id", ClientID}, {"scope", scopeFor(team)}, {"referrer", Referrer}}
}

// DeviceTokenForm redeems a device code.
func DeviceTokenForm(deviceCode string) Form {
	return Form{{"grant_type", deviceGrant}, {"device_code", deviceCode}, {"client_id", ClientID}}
}

// NewSessionID returns a new UUID v7, the official client's kind of session, state and nonce.
func NewSessionID() string { return uuid.Must(uuid.NewV7()).String() }
