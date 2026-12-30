package httpapi_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/subhub/httpapi"
	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
	"github.com/Sub2API-Devs/sup2api/next/subhub/store"
)

const proxyTestPath = "/api/v1/proxies/test"

func TestProxyTestNotConfigured(t *testing.T) {
	h := openHub(t)
	mountConsole(h, nil)
	expect(t, h.call("POST", proxyTestPath, adminKey, `{"proxy_url":"http://h:1"}`), 501, "proxy_test_not_configured")
	expect(t, h.call("POST", proxyTestPath, "", `{"proxy_url":"http://h:1"}`), 401, "unauthorized")
}

func TestProxyTest(t *testing.T) {
	h := openHub(t)
	var calls []httpapi.ProxyTestInput
	var res *httpapi.ProxyTestResult
	var err error
	mountConsole(h, func(c *httpapi.Console) {
		c.TestProxy = func(_ context.Context, in httpapi.ProxyTestInput) (*httpapi.ProxyTestResult, error) {
			calls = append(calls, in)
			return res, err
		}
	})
	user, authErr := h.st.AuthenticateUser(t.Context(), "admin", "synthetic-pass")
	if authErr != nil {
		t.Fatal(authErr)
	}
	session := func(role string) string {
		if e := h.st.DB().Model(&store.User{}).Where("id = ?", user.ID).Update("role", role).Error; e != nil {
			t.Fatal(e)
		}
		token, e := h.vk.CreateSession(t.Context(), user.ID, role, time.Hour)
		if e != nil {
			t.Fatal(e)
		}
		return token
	}

	res = &httpapi.ProxyTestResult{OK: true, Verdict: httpapi.ProxyTestVerdictReachable, Hub: "codex-hub", StatusCode: 401, LatencyMs: 12}
	expect(t, h.call("POST", proxyTestPath, session(store.RoleViewer), `{"proxy_url":"http://h:1"}`), 403, "forbidden")
	if len(calls) != 0 {
		t.Fatalf("a viewer ran a test: %v", calls)
	}
	for name, token := range map[string]string{"admin": session(store.RoleAdmin), "management key": adminKey} {
		doc := expect(t, h.call("POST", proxyTestPath, token, `{"proxy_url":" http://h:1 ","account_id":7}`), 200, "")
		if !doc.Get("data.ok").Bool() || doc.Get("data.verdict").Str != "reachable" || doc.Get("data.latency_ms").Int() != 12 {
			t.Errorf("%s: %s", name, doc)
		}
	}
	if want := (httpapi.ProxyTestInput{ProxyURL: "http://h:1", AccountID: 7}); len(calls) != 2 || calls[0] != want {
		t.Errorf("calls %v, want two of %v", calls, want)
	}

	calls = nil
	for body, code := range map[string]string{
		"": "missing_proxy_url", "{}": "missing_proxy_url", `{"proxy_url":"  ","account_id":0}`: "missing_proxy_url",
		`{"account_id":-1}`: "invalid_request", `{"proxy_url":`: "invalid_request", `{"proxy_url":1}`: "invalid_request",
		`{"proxy":"http://h:1"}`: "invalid_request", `null`: "invalid_request", `{"account_id":1} {}`: "invalid_request",
	} {
		t.Run(body, func(t *testing.T) { expect(t, h.call("POST", proxyTestPath, adminKey, body), 400, code) })
	}
	if len(calls) != 0 {
		t.Errorf("a refused request ran a test: %v", calls)
	}
	expect(t, h.call("POST", proxyTestPath, adminKey, `{"account_id":7}`), 200, "")

	res = nil
	expect(t, h.call("POST", proxyTestPath, adminKey, `{"account_id":7}`), 500, "internal_error")
	err = fmt.Errorf("load: %w", store.ErrNotFound)
	expect(t, h.call("POST", proxyTestPath, adminKey, `{"account_id":7}`), 404, "not_found")
}

func TestProxyTestAnswersWithoutCredentials(t *testing.T) {
	h := openHub(t)
	const raw = `failed: http://alice:s3cr%25t-pw@h:1 with s3cr%t-pw, stored socks5://bob:hunter22@k:2`
	var res *httpapi.ProxyTestResult
	var err error
	mountConsole(h, func(c *httpapi.Console) {
		c.TestProxy = func(context.Context, httpapi.ProxyTestInput) (*httpapi.ProxyTestResult, error) { return res, err }
	})
	call := func(status int, code string) string {
		t.Helper()
		doc := expect(t, h.call("POST", proxyTestPath, adminKey, `{"proxy_url":"http://alice:s3cr%25t-pw@h:1"}`), status, code)
		for _, secret := range []string{"s3cr", "hunter22"} {
			if strings.Contains(doc.Raw, secret) {
				t.Errorf("%s in %s", secret, doc)
			}
		}
		return doc.Get("data.proxy_display").Str
	}
	for display, want := range map[string]string{
		"http://alice:s3cr%25t-pw@h:1": "http://a***@h:1",
		"http://a***@h:1":              "http://a***@h:1",
		"http://h:1":                   "http://h:1",
		"":                             "",
	} {
		res = &httpapi.ProxyTestResult{Verdict: httpapi.ProxyTestVerdictProxyError, Message: raw, ProxyDisplay: display}
		if got := call(200, ""); got != want {
			t.Errorf("display %q = %q, want %q", display, got, want)
		}
		if res.Message != raw {
			t.Error("the hook's own result was changed")
		}
	}
	res = &httpapi.ProxyTestResult{ProxyDisplay: "via http://alice:s3cr%25t-pw@h:1"}
	call(200, "")
	err = &hubcore.HubError{HTTPStatus: 503, Code: "bridge_down", Message: raw}
	call(503, "bridge_down")
	err = errors.New(raw)
	call(500, "internal_error")
}
