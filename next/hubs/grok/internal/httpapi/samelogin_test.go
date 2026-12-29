package httpapi_test

import (
	"fmt"
	"net/url"
	"testing"
)

const secondAgent = "0a4e7d0c-3f0f-4a53-9d5e-0d1b6a4b9c22"

// wantSeparate checks that b, a second account of a's login, left a alone, also once b is deleted.
func (e *env) wantSeparate(a, b account) {
	e.t.Helper()
	if a.id == b.id || a.key == b.key || b.key == "" {
		e.t.Fatalf("two accounts of one login share the hub's account: %d and %d", a.id, b.id)
	}
	if got := e.runtime(b.id); got.Name != "B" || got.AgentID != secondAgent || got.ProxyURL != "" {
		e.t.Errorf("B is %s, agent %s, proxy %q", got.Name, got.AgentID, got.ProxyURL)
	}
	got := e.runtime(a.id)
	if got.Name != "A" || got.AgentID != legacyAgent || got.ProxyURL != "http://127.0.0.1:3128" || got.Tokens.AccessToken != "at-a" || got.Tokens.RefreshToken != "rt-a" {
		e.t.Errorf("A became %s, agent %s, proxy %q, tokens %+v", got.Name, got.AgentID, got.ProxyURL, got.Tokens)
	}
	e.want(e.do("DELETE", fmt.Sprintf("/api/v1/accounts/%d", b.id), e.admin, ""), 200)
	e.want(e.do("GET", "/api/v1/account/self", b.key, ""), 401)
	e.want(e.do("GET", "/api/v1/account/self", a.key, ""), 200)
}

func (e *env) importA() account {
	e.t.Helper()
	return e.importAccount(map[string]any{"agent_id": legacyAgent, "upsert_by_identity": true, "name": "A",
		"access_token": "at-a", "refresh_token": "rt-a", "proxy_url": "http://127.0.0.1:3128"})
}

// A gateway may have two accounts of one xAI login. Each has its own agent_id and gets its own account here.
func TestImportingASecondAccountOfOneLogin(t *testing.T) {
	e := newEnv(t)
	a := e.importA()
	second := map[string]any{"agent_id": secondAgent, "upsert_by_identity": true, "name": "B",
		"access_token": "at-b", "refresh_token": "rt-b", "clear_proxy": true}
	b := e.importAccount(second)
	if again := e.importAccount(second); again != b {
		t.Errorf("importing B again made %+v, not %+v", again, b)
	}
	e.wantSeparate(a, b)
}

func TestAuthorizingASecondAccountOfOneLogin(t *testing.T) {
	e := newEnv(t)
	a := e.importA()
	login := jwt(map[string]any{"sub": "user-1", "email": "owner@example.com"})
	e.xai.on("/oauth2/token", answer(200, `{"access_token":"at-b","refresh_token":"rt-b","id_token":"`+login+`","expires_in":21600}`))
	start := e.want(e.do("POST", "/api/v1/oauth/grok/start", e.admin, `{"name":"B","agent_id":"`+secondAgent+`","upsert_by_identity":true}`), 200)
	page, err := url.Parse(start.get("data.authorize_url").String())
	must(t, err)
	r := e.want(e.do("POST", "/api/v1/oauth/grok/exchange", e.admin, fmt.Sprintf(`{"session_id":%q,"code":"c","state":%q}`,
		start.get("data.session_id").String(), page.Query().Get("state"))), 200)
	e.wantSeparate(a, account{id: r.get("data.account.id").Int(), key: r.get("data.account_api_key").String()})
}
