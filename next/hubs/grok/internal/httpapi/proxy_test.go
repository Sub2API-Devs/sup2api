package httpapi_test

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/subhub/store"
)

const proxySecret = "synthetic-proxy-secret"

// newProxy is an HTTP proxy that asks for a login. It returns its address with that login and counts what it passed on.
func newProxy(t *testing.T) (string, *atomic.Int32) {
	t.Helper()
	passed := &atomic.Int32{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		want := &http.Request{Header: http.Header{}}
		want.SetBasicAuth("owner", proxySecret)
		if r.Header.Get("Proxy-Authorization") != want.Header.Get("Authorization") {
			w.WriteHeader(http.StatusProxyAuthRequired)
			return
		}
		r.RequestURI = ""
		r.Header.Del("Proxy-Authorization")
		resp, err := http.DefaultTransport.RoundTrip(r)
		if err != nil {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		passed.Add(1)
		w.Header().Set("Content-Type", resp.Header.Get("Content-Type"))
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, resp.Body)
	}))
	t.Cleanup(srv.Close)
	return strings.Replace(srv.URL, "http://", "http://owner:"+proxySecret+"@", 1), passed
}

func (e *env) session(role string) string {
	e.t.Helper()
	ctx := e.t.Context()
	user, err := e.st.AuthenticateUser(ctx, "admin", adminPassword)
	must(e.t, err)
	must(e.t, e.st.DB().Model(&store.User{}).Where("id = ?", user.ID).Update("role", role).Error)
	return e.want(e.do("POST", "/api/v1/admin/login", "", `{"username":"admin","password":"`+adminPassword+`"}`), 200).get("data.token").String()
}

func TestProxyTest(t *testing.T) {
	const path = "/api/v1/proxies/test"
	e := newEnv(t)
	proxy, passed := newProxy(t)
	e.xai.on("/v1/models", answer(401, `{"error":"no token"}`))
	acc := e.importAccount(map[string]any{"proxy_url": proxy})
	bare := e.importAccount(map[string]any{"user_id": "user-2", "email": "second@example.com"})
	passed.Store(0)

	candidate := fmt.Sprintf(`{"proxy_url":%q}`, proxy)
	e.wantError(e.do("POST", path, e.session(store.RoleViewer), candidate), 403, "forbidden")
	e.wantError(e.do("POST", path, acc.key, candidate), 403, "forbidden")
	e.want(e.do("POST", path, "", candidate), 401)
	if passed.Load() != 0 {
		t.Fatal("a refused call reached the proxy")
	}
	admin := e.session(store.RoleAdmin)
	for name, body := range map[string]string{"candidate": candidate, "saved": fmt.Sprintf(`{"account_id":%d}`, acc.id)} {
		passed.Store(0)
		r := e.want(e.do("POST", path, admin, body), 200)
		if !r.get("data.ok").Bool() || r.get("data.verdict").String() != "reachable" || r.get("data.hub").String() != "grok-hub" ||
			r.get("data.helper").String() != "sub2api-grok-cli" || r.get("data.target").String() != e.xai.URL+"/v1/models" || r.get("data.status_code").Int() != 401 {
			t.Errorf("%s = %s", name, r.Body)
		}
		if passed.Load() != 1 || r.get("data.proxy_display").String() == "" || strings.Contains(string(r.Body), proxySecret) {
			t.Errorf("%s: %d calls through the proxy, %s", name, passed.Load(), r.Body)
		}
		if h := e.xai.last(t, "/v1/models").Header; h.Get("Authorization") != "" {
			t.Errorf("%s: the test sent a login", name)
		}
	}

	wrong := strings.Replace(proxy, proxySecret, "wrong-synthetic-secret", 1)
	r := e.want(e.do("POST", path, e.admin, fmt.Sprintf(`{"proxy_url":%q}`, wrong)), 200)
	if r.get("data.ok").Bool() || r.get("data.error_code").String() != "proxy_auth_required" || strings.Contains(string(r.Body), "wrong-synthetic-secret") {
		t.Errorf("wrong login = %s", r.Body)
	}
	// Never a direct connection.
	seen := len(e.xai.seen("/v1/models"))
	r = e.want(e.do("POST", path, e.admin, fmt.Sprintf(`{"account_id":%d}`, bare.id)), 200)
	if r.get("data.verdict").String() != "invalid_proxy" || len(e.xai.seen("/v1/models")) != seen {
		t.Errorf("account without a proxy = %s", r.Body)
	}
	e.want(e.do("POST", path, e.admin, `{"account_id":999}`), 404)
	e.wantError(e.do("POST", path, e.admin, `{}`), 400, "missing_proxy_url")
}

func TestUsageAsksForTheMonthlyBillOnlyOnDemand(t *testing.T) {
	e := newEnv(t)
	acc := e.importAccount(nil)
	refresh := fmt.Sprintf("/api/v1/accounts/%d/refresh-usage", acc.id)
	const credits, monthly = "/v1/billing?format=credits", "/v1/billing"
	for _, tc := range []struct {
		method, path, key string
		want              []string
	}{
		{"GET", "/api/v1/account/usage", acc.key, []string{credits}},
		{"GET", "/api/v1/account/usage?include_monthly=false", acc.key, []string{credits}},
		{"POST", refresh, e.admin, []string{credits}},
		{"GET", "/api/v1/account/usage?include_monthly=true", acc.key, []string{credits, monthly}},
		{"POST", refresh + "?include_monthly=1", e.admin, []string{credits, monthly}},
		{"GET", "/api/v1/account/usage", acc.key, []string{credits}},
	} {
		before := len(e.xai.seen("/v1/billing"))
		r := e.want(e.do(tc.method, tc.path, tc.key, ""), 200)
		got := map[string]int{}
		for _, call := range e.xai.seen("/v1/billing")[before:] {
			got[call.Path]++
		}
		if len(got) != len(tc.want) {
			t.Errorf("%s asked %v, want %v", tc.path, got, tc.want)
		}
		for _, path := range tc.want {
			if got[path] != 1 {
				t.Errorf("%s asked %v, want %v", tc.path, got, tc.want)
			}
		}
		usage := r.get("data")
		if tc.method == "POST" {
			usage = r.get("data.usage")
		}
		if usage.Get("usage_percent").Float() != 12.5 {
			t.Errorf("%s = %s", tc.path, r.Body)
		}
	}
	// The last answer had no monthly bill; the known amounts stay.
	r := e.want(e.do("GET", "/api/v1/account/usage", acc.key, ""), 200)
	if r.get("data.monthly_limit_cents").Int() != 15000 || r.get("data.monthly_used_cents").Int() != 1200 {
		t.Errorf("usage without the monthly bill = %s", r.Body)
	}
}

func TestSettingsOfProxyAndWebSSO(t *testing.T) {
	e := newEnv(t)
	settings := func(method, body string) (sso, proxy bool) {
		t.Helper()
		r := e.want(e.do(method, "/api/v1/settings", e.admin, body), 200)
		a, b := r.get("data.web_sso_enabled"), r.get("data.require_proxy")
		if !a.IsBool() || !b.IsBool() {
			t.Fatalf("settings = %s", r.Body)
		}
		return a.Bool(), b.Bool()
	}
	if sso, proxy := settings("GET", ""); sso || proxy {
		t.Errorf("defaults: sso %t, proxy %t", sso, proxy)
	}
	const body = `{"sso_token":"sso=synthetic"}`
	e.wantError(e.do("POST", "/api/v1/oauth/sso/convert", e.admin, body), 403, "sso_disabled")
	if sso, proxy := settings("PUT", `{"web_sso_enabled":true}`); !sso || proxy {
		t.Errorf("after enabling web SSO: sso %t, proxy %t", sso, proxy)
	}
	e.xai.on("/web/", answer(200, `{}`))
	e.xai.on("/oauth2/device/code", answer(200, `{"device_code":"dc","user_code":"AB-CD"}`))
	e.xai.on("/oauth2/device/verify", answer(200, `{}`))
	e.xai.on("/oauth2/device/approve", answer(200, `{}`))
	e.xai.on("/oauth2/token", tokenAnswer("at-9"))
	if r := e.want(e.do("POST", "/api/v1/oauth/sso/convert", e.admin, body), 200); r.get("data.account.auth_type").String() != "grok_sso" {
		t.Errorf("conversion = %s", r.Body)
	}
	if sso, proxy := settings("PUT", `{"web_sso_enabled":false,"require_proxy":true}`); sso || !proxy {
		t.Errorf("after the change: sso %t, proxy %t", sso, proxy)
	}
	if sso, proxy := settings("GET", ""); sso || !proxy {
		t.Errorf("kept: sso %t, proxy %t", sso, proxy)
	}
}

func TestRequiredProxyOfAccounts(t *testing.T) {
	e := newEnv(t)
	proxy, _ := newProxy(t)
	proxied := e.importAccount(map[string]any{"proxy_url": proxy})
	bare := e.importAccount(map[string]any{"user_id": "user-2", "email": "second@example.com"})
	e.want(e.do("PUT", "/api/v1/settings", e.admin, `{"require_proxy":true}`), 200)

	path := func(a account) string { return fmt.Sprintf("/api/v1/accounts/%d", a.id) }
	for _, body := range []string{`{"clear_proxy":true}`, `{"proxy_url":" "}`, `{"name":"lost","clear_proxy":true}`} {
		e.wantError(e.do("PATCH", path(proxied), e.admin, body), 400, "proxy_required")
		e.wantError(e.do("PATCH", "/api/v1/account/self", proxied.key, body), 400, "proxy_required")
	}
	if v, err := e.st.GetAccountView(t.Context(), proxied.id); err != nil || !v.HasProxy || v.Name == "lost" {
		t.Errorf("a refused change was saved: %+v, %v", v, err)
	}
	e.want(e.do("PATCH", path(bare), e.admin, `{"name":"renamed"}`), 200)

	imp := func(fields string) reply {
		return e.do("POST", "/api/v1/accounts/import", e.admin, fmt.Sprintf(`{"access_token":"at-2","expires_at":%d,%s}`, time.Now().Add(6*time.Hour).Unix(), fields))
	}
	for name, fields := range map[string]string{
		"new":                      `"user_id":"user-3"`,
		"new by login":             `"user_id":"user-3","email":"third@example.com","upsert_by_identity":true`,
		"the one without a proxy":  fmt.Sprintf(`"account_id":%d`, bare.id),
		"that one by login":        `"user_id":"user-2","email":"second@example.com","upsert_by_identity":true`,
		"clears the known proxy":   fmt.Sprintf(`"account_id":%d,"clear_proxy":true`, proxied.id),
		"another account no proxy": `"user_id":"user-1","email":"owner@example.com"`,
	} {
		if r := imp(fields); r.Status != 400 || r.get("error.code").String() != "proxy_required" {
			t.Errorf("%s = %d %s", name, r.Status, r.Body)
		}
	}
	if r := e.do("GET", "/api/v1/accounts", e.admin, ""); r.get("data.total").Int() != 2 {
		t.Errorf("a refused import left an account: %s", r.Body)
	}
	e.want(imp(fmt.Sprintf(`"account_id":%d`, proxied.id)), 200)
	e.want(imp(`"user_id":"user-1","email":"owner@example.com","upsert_by_identity":true`), 200)
	e.want(imp(fmt.Sprintf(`"user_id":"user-3","proxy_url":%q`, proxy)), 200)
	e.want(e.do("PATCH", path(bare), e.admin, fmt.Sprintf(`{"proxy_url":%q}`, proxy)), 200)
}
