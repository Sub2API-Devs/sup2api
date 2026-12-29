package httpapi_test

import (
	"fmt"
	"net/http"
	"net/url"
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
		if page.Path != "/oauth2/authorize" || page.Query().Get("code_challenge_method") != "S256" || start.get("data.redirect_uri").String() != "http://127.0.0.1:56121/callback" {
			t.Errorf("start = %s", start.Body)
		}
		exchange := func(state string) reply {
			return e.do("POST", prefix+"/exchange", e.admin, fmt.Sprintf(`{"session_id":%q,"callback_url":"http://127.0.0.1:56121/callback?code=c-1&state=%s"}`,
				start.get("data.session_id").String(), state))
		}
		e.wantManagementError(exchange("forged"), 400, "state_mismatch")
		e.xai.on("/oauth2/token", tokenAnswer("at-9"))
		r := e.want(exchange(page.Query().Get("state")), 200)
		if r.get("data.account.user_id").String() != "user-9" || r.get("data.account.name").String() != "from browser" || r.get("data.account.auth_type").String() != "grok_oauth" {
			t.Errorf("login = %s", r.Body)
		}
		if f := form(t, e.xai.last(t, "/oauth2/token")); f.Get("grant_type") != "authorization_code" || f.Get("code") != "c-1" || f.Get("code_verifier") == "" {
			t.Errorf("token request = %v", f)
		}
		e.wantManagementError(exchange(page.Query().Get("state")), 400, "session_expired")
	}
	e.want(e.do("POST", "/api/v1/oauth/start", e.admin, `{"redirect_uri":"https://evil.example/cb"}`), 400)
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
	e.xai.on("/web/", answer(302, "", "Location", "/web/sign-in"))
	convert := func() reply {
		return e.do("POST", "/api/v1/oauth/sso/convert", e.admin, `{"sso_token":"sso=`+cookie+`"}`)
	}
	e.wantManagementError(convert(), 400, "sso_unauthorized")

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
