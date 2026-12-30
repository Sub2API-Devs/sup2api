package httpapi_test

import (
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/store"
)

const legacyAgent = "0a4e7d0c-3f0f-4a53-9d5e-0d1b6a4b9c11"

func (e *env) runtime(id int64) *store.AccountRuntime {
	e.t.Helper()
	acc, err := e.st.GetAccountRuntime(e.t.Context(), id)
	must(e.t, err)
	return acc
}

// The gateway may have failed to save the first import. By then the Hub has refreshed the token, and xAI no longer
// takes the one that is imported again.
func TestImportingAgainKeepsTheRefreshedTokens(t *testing.T) {
	e := newEnv(t)
	e.xai.on("/v1/models", answer(200, `{"data":[]}`))
	e.xai.on("/oauth2/token", answer(200, `{"access_token":"at-new","refresh_token":"rt-new","expires_in":21600}`))
	fields := map[string]any{"agent_id": legacyAgent, "upsert_by_identity": true, "expires_at": time.Now().Add(-time.Hour).Unix()}
	first := e.importAccount(fields)
	e.xai.on("/oauth2/token", answer(400, `{"error":"invalid_grant"}`))
	before := e.runtime(first.id)
	if before.Tokens.RefreshToken != "rt-new" {
		t.Fatalf("the first import was not refreshed: %+v", before.Tokens)
	}

	fields["name"], fields["proxy_url"] = "renamed", "http://127.0.0.1:3128"
	if again := e.importAccount(fields); again != first {
		t.Errorf("the second import is %+v, the first %+v", again, first)
	}
	after := e.runtime(first.id)
	if after.Tokens != before.Tokens || !after.TokenExpiresAt.Equal(*before.TokenExpiresAt) || after.Status != store.StatusActive {
		t.Errorf("after importing again: %+v %v %s", after.Tokens, after.TokenExpiresAt, after.Status)
	}
	if after.Name != "renamed" || after.ProxyURL != "http://127.0.0.1:3128" {
		t.Errorf("name %q, proxy %q", after.Name, after.ProxyURL)
	}
	delete(fields, "proxy_url")
	fields["clear_proxy"] = true
	e.importAccount(fields)
	if r := e.want(e.do("GET", "/v1/models", first.key, ""), 200); len(r.Body) == 0 {
		t.Error("empty answer")
	}
	if got := e.xai.last(t, "/v1/models").Header.Get("Authorization"); got != "Bearer at-new" {
		t.Errorf("sent with %q", got)
	}

	// Naming the account, or new tokens, still replaces them.
	e.importAccount(map[string]any{"account_api_key": first.key, "access_token": "at-named"})
	if got := e.runtime(first.id).Tokens; got.AccessToken != "at-named" || got.RefreshToken != "rt-1" {
		t.Errorf("a named import left %+v", got)
	}
	fields["access_token"], fields["refresh_token"], fields["expires_at"] = "at-3", "rt-3", time.Now().Add(6*time.Hour).Unix()
	e.importAccount(fields)
	if got := e.runtime(first.id).Tokens; got.RefreshToken != "rt-3" {
		t.Errorf("newer tokens left %+v", got)
	}
}

// agent_id is derived from a local account ID: two gateways can send the same one for different users.
func TestImportNeverTakesOverAnotherLogin(t *testing.T) {
	e := newEnv(t)
	first := e.importAccount(map[string]any{"agent_id": legacyAgent, "upsert_by_identity": true})
	before := e.runtime(first.id)
	for _, who := range []string{`"user_id":"user-2","email":"b@example.com"`, `"email":"b@example.com"`, `"user_id":"user-1","email":"owner@example.com","team_id":"t-2","principal_id":"t-2"`} {
		if strings.Contains(who, "t-2") {
			e.importAccount(map[string]any{"agent_id": legacyAgent, "upsert_by_identity": true, "team_id": "t-1", "principal_id": "t-1"})
			before = e.runtime(first.id)
		}
		r := e.do("POST", "/api/v1/accounts/import", e.admin, `{"access_token":"at-b","refresh_token":"rt-b","upsert_by_identity":true,"agent_id":"`+legacyAgent+`",`+who+`}`)
		e.wantManagementError(r, 409, "duplicate")
		after := e.runtime(first.id)
		if after.Tokens != before.Tokens || after.Profile != before.Profile || after.Email != before.Email || !after.UpdatedAt.Equal(before.UpdatedAt) {
			t.Errorf("%s changed the account: %+v", who, after)
		}
	}
	e.want(e.do("GET", "/api/v1/account/self", first.key, ""), 200)
}

func TestEmailsMatchWhateverTheirCase(t *testing.T) {
	e := newEnv(t)
	first := e.importAccount(map[string]any{"upsert_by_identity": true, "email": "Owner@Example.com"})
	if again := e.importAccount(map[string]any{"upsert_by_identity": true, "email": "owner@example.COM"}); again != first {
		t.Errorf("one login has the accounts %+v and %+v", first, again)
	}
}

// Nobody saved the form after the first authorization, so the second one brings the same agent_id.
func TestAuthorizingTwiceBeforeSaving(t *testing.T) {
	e := newEnv(t)
	must(t, e.eng.UpdateSettings(t.Context(), []byte(`{"web_sso_enabled":true}`)))
	options := `"name":"legacy","agent_id":"` + legacyAgent + `","upsert_by_identity":true`
	pkce := func() reply {
		start := e.want(e.do("POST", "/api/v1/oauth/grok/start", e.admin, `{`+options+`}`), 200)
		page, err := url.Parse(start.get("data.authorize_url").String())
		must(t, err)
		// The options of the start also hold for the exchange.
		return e.do("POST", "/api/v1/oauth/grok/exchange", e.admin, fmt.Sprintf(`{"session_id":%q,"code":"c","state":%q}`,
			start.get("data.session_id").String(), page.Query().Get("state")))
	}
	device := func() reply {
		start := e.want(e.do("POST", "/api/v1/oauth/device/start", e.admin, `{`+options+`}`), 200)
		return e.do("POST", "/api/v1/oauth/device/poll", e.admin, `{"session_id":"`+start.get("data.session_id").String()+`"}`)
	}
	sso := func() reply {
		return e.do("POST", "/api/v1/oauth/sso/convert", e.admin, `{"sso_token":"sso=x",`+options+`}`)
	}
	e.xai.on("/oauth2/device/code", answer(200, `{"device_code":"dc","user_code":"AB-CD","verification_uri":"https://x.ai/d","interval":1}`))
	for _, path := range []string{"/web/", "/oauth2/device/verify", "/oauth2/device/approve"} {
		e.xai.on(path, answer(200, `{}`))
	}

	first := int64(0)
	for i, authorize := range []func() reply{pkce, pkce, device, device, sso, sso} {
		access := fmt.Sprintf("at-%d", i)
		e.xai.on("/oauth2/token", tokenAnswer(access))
		r := e.want(authorize(), 200)
		id := r.get("data.account.id").Int()
		if first == 0 {
			first = id
		}
		if id != first || e.runtime(id).Tokens.AccessToken != access {
			t.Errorf("authorization %d: account %d with %s, want %d with the new token", i, id, e.runtime(id).Tokens.AccessToken, first)
		}
	}
	other := jwt(map[string]any{"sub": "user-10", "email": "ten@example.com"})
	e.xai.on("/oauth2/token", answer(200, `{"access_token":"at-x","refresh_token":"rt-x","id_token":"`+other+`","expires_in":21600}`))
	e.wantManagementError(pkce(), 409, "duplicate")
	if got := e.runtime(first); got.UserID != "user-9" || got.Tokens.AccessToken != "at-5" {
		t.Errorf("another user's login changed the account: %+v", got.Profile)
	}
}
