package httpapi_test

import (
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"
)

func tokenAnswer(access string) http.HandlerFunc {
	id := jwt(map[string]any{"sub": "user-9", "email": "nine@example.com"})
	return answer(200, fmt.Sprintf(`{"access_token":%q,"refresh_token":"rt-9","id_token":%q,"expires_in":21600}`, access, id))
}

func TestPKCE(t *testing.T) {
	e := newEnv(t)
	for _, prefix := range []string{"/api/v1/oauth/grok", "/api/v1/oauth"} {
		start := e.want(e.do("POST", prefix+"/start", e.admin, `{"name":"from browser","upsert_by_identity":true}`), 200)
		page, err := url.Parse(start.get("data.authorize_url").String())
		must(t, err)
		if page.Path != "/oauth2/authorize" || page.Query().Get("code_challenge_method") != "S256" || page.Query().Get("redirect_uri") != start.get("data.redirect_uri").String() {
			t.Errorf("start = %s", start.Body)
		}
		redirect, err := url.Parse(start.get("data.redirect_uri").String())
		must(t, err)
		if port, _ := strconv.Atoi(redirect.Port()); redirect.Hostname() != "127.0.0.1" || redirect.Path != "/callback" || port < 49152 || port > 65535 {
			t.Errorf("redirect_uri = %s", redirect)
		}
		exchange := func(state string) reply {
			return e.do("POST", prefix+"/exchange", e.admin, fmt.Sprintf(`{"session_id":%q,"callback_url":"%s?code=c-1&state=%s"}`,
				start.get("data.session_id").String(), redirect, state))
		}
		e.wantManagementError(exchange("forged"), 400, "state_mismatch")
		e.xai.on("/oauth2/token", tokenAnswer("at-9"))
		r := e.want(exchange(page.Query().Get("state")), 200)
		if r.get("data.account.user_id").String() != "user-9" || r.get("data.account.name").String() != "from browser" || r.get("data.account.auth_type").String() != "grok_oauth" {
			t.Errorf("login = %s", r.Body)
		}
		if f := form(t, e.xai.last(t, "/oauth2/token")); f.Get("grant_type") != "authorization_code" || f.Get("code") != "c-1" || f.Get("code_verifier") == "" || f.Get("redirect_uri") != redirect.String() {
			t.Errorf("token request = %v", f)
		}
		e.wantManagementError(exchange(page.Query().Get("state")), 400, "session_expired")
	}
	e.want(e.do("POST", "/api/v1/oauth/start", e.admin, `{"redirect_uri":"https://evil.example/cb"}`), 400)
}

func TestExchangeWithCodeAndState(t *testing.T) {
	e := newEnv(t)
	start := e.want(e.do("POST", "/api/v1/oauth/grok/start", e.admin, `{"team":true}`), 200)
	page, err := url.Parse(start.get("data.authorize_url").String())
	must(t, err)
	if page.Query().Get("principal_type") != "Team" {
		t.Errorf("team login = %s", page)
	}
	e.xai.on("/oauth2/token", tokenAnswer("at-9"))
	e.want(e.do("POST", "/api/v1/oauth/grok/exchange", e.admin, fmt.Sprintf(`{"session_id":%q,"code":"a+b/c=","state":%q}`,
		start.get("data.session_id").String(), page.Query().Get("state"))), 200)
	if got := form(t, e.xai.last(t, "/oauth2/token")).Get("code"); got != "a+b/c=" {
		t.Errorf("code = %q", got)
	}
}

// A gateway creates a new account when the Hub no longer knows the one it had, and proves with the key that an
// account is its own.
func TestReauthorizationTarget(t *testing.T) {
	e := newEnv(t)
	acc := e.importAccount(nil)
	imp := func(body string) reply { return e.do("POST", "/api/v1/accounts/import", e.admin, body) }
	e.wantManagementError(imp(`{"access_token":"a","account_id":999}`), 404, "account_not_found")
	e.wantManagementError(imp(fmt.Sprintf(`{"access_token":"a","account_id":%d,"account_api_key":"gkh_ak_unknown"}`, acc.id)), 404, "account_not_found")
	e.want(imp(fmt.Sprintf(`{"access_token":"a","account_id":999,"account_api_key":%q}`, acc.key)), 400)
	for _, target := range []string{fmt.Sprintf(`"account_id":%d`, acc.id), fmt.Sprintf(`"remote_account_id":%d`, acc.id), fmt.Sprintf(`"account_api_key":%q`, acc.key)} {
		r := e.want(imp(`{"access_token":"at-2",`+target+`}`), 200)
		if r.get("data.account.id").Int() != acc.id || r.get("data.account_api_key").String() != acc.key {
			t.Errorf("%s = %s", target, r.Body)
		}
	}

	expiry := time.Now().Add(3 * time.Hour).Unix()
	r := e.want(imp(fmt.Sprintf(`{"access_token":"m","auth_type":"import","expires_at":%d}`, expiry*1000)), 200)
	at, err := time.Parse(time.RFC3339, r.get("data.account.token_expires_at").String())
	if err != nil || at.Unix() != expiry || r.get("data.account.auth_type").String() != "import" {
		t.Errorf("milliseconds = %s", r.Body)
	}
}

func (e *env) wantManagementError(r reply, status int, code string) {
	e.t.Helper()
	e.want(r, status)
	if !strings.Contains(string(r.Body), code) {
		e.t.Fatalf("answer = %s, want %s", r.Body, code)
	}
}

func TestDeviceFlow(t *testing.T) {
	e := newEnv(t)
	e.xai.on("/oauth2/device/code", answer(200, `{"device_code":"dc","user_code":"AB-CD","verification_uri":"https://x.ai/d","interval":1,"expires_in":600}`))
	start := e.want(e.do("POST", "/api/v1/oauth/device/start", e.admin, `{}`), 200)
	if start.get("data.user_code").String() != "AB-CD" || strings.Contains(string(start.Body), `"dc"`) {
		t.Fatalf("start = %s", start.Body)
	}
	poll := func() reply {
		return e.want(e.do("POST", "/api/v1/oauth/device/poll", e.admin, `{"session_id":"`+start.get("data.session_id").String()+`"}`), 200)
	}
	e.xai.on("/oauth2/token", answer(400, `{"error":"authorization_pending"}`))
	if r := poll(); r.get("data.status").String() != "pending" {
		t.Fatalf("poll = %s", r.Body)
	}
	poll() // too early: not passed on
	if n := len(e.xai.seen("/oauth2/token")); n != 1 {
		t.Errorf("%d token requests, want 1", n)
	}
	e.xai.on("/oauth2/token", tokenAnswer("at-9"))
	time.Sleep(1100 * time.Millisecond) // the interval of the device code
	r := poll()
	if r.get("data.status").String() != "done" || r.get("data.account.auth_type").String() != "grok_device" || !strings.HasPrefix(r.get("data.account_api_key").String(), "gkh_ak_") {
		t.Fatalf("poll = %s", r.Body)
	}
	if r := poll(); r.get("data.status").String() != "expired" {
		t.Errorf("poll after the end = %s", r.Body)
	}
}

func TestSSOConversionNeverStoresTheCookie(t *testing.T) {
	e := newEnv(t)
	const cookie = "synthetic-sso-cookie-value"
	must(t, e.eng.UpdateSettings(t.Context(), []byte(`{"web_sso_enabled":true}`)))
	e.xai.on("/web/", answer(302, "", "Location", "/web/sign-in"))
	field := "sso_token"
	convert := func() reply {
		return e.do("POST", "/api/v1/oauth/sso/convert", e.admin, `{"`+field+`":"sso=`+cookie+`"}`)
	}
	for _, field = range []string{"sso_cookie", "cookie", "sso_token"} {
		e.wantManagementError(convert(), 400, "sso_unauthorized")
	}

	e.xai.on("/web/", answer(200, `{}`))
	e.xai.on("/oauth2/device/code", answer(200, `{"device_code":"dc","user_code":"AB-CD"}`))
	e.xai.on("/oauth2/device/verify", answer(200, `{}`))
	e.xai.on("/oauth2/device/approve", answer(200, `{}`))
	e.xai.on("/oauth2/token", tokenAnswer("at-9"))
	r := e.want(convert(), 200)
	if r.get("data.account.auth_type").String() != "grok_sso" {
		t.Errorf("login = %s", r.Body)
	}
	if got := e.xai.last(t, "/oauth2/device/approve"); got.Header.Get("Cookie") != "sso="+cookie+"; sso-rw="+cookie || form(t, got).Get("action") != "allow" {
		t.Errorf("approval = %v %s", got.Header, got.Body)
	}
	// The device code is the client's own request, not the browser's.
	if h := e.xai.last(t, "/oauth2/device/code").Header; h.Get("Cookie") != "" || strings.Contains(h.Get("User-Agent"), "Mozilla") {
		t.Errorf("device code request = %v", h)
	}
	if got := e.xai.last(t, "/oauth2/token").Header.Get("Cookie"); got != "" {
		t.Errorf("the token request carries the web cookie")
	}
	if strings.Contains(e.mr.Dump(), cookie) || strings.Contains(string(r.Body), cookie) {
		t.Error("the web cookie was kept")
	}
	acc, err := e.st.GetAccountRuntime(t.Context(), r.get("data.account.id").Int())
	must(t, err)
	if strings.Contains(fmt.Sprintf("%+v", acc), cookie) {
		t.Error("the web cookie is in the account")
	}
}
