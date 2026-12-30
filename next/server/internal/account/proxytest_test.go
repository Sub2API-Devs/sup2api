package account

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/proxy"
)

const (
	proxyTestPath     = "/account-types/anthropic/apikey/proxy/test"
	proxyTestPassword = "s3cret-proxy-pw"
)

// proxyTestEnv is an env with a saved proxy of the admin and another proxy
// that is not saved; both are HTTP forward proxies.
type proxyTestEnv struct {
	*env
	az               fakeAuthz
	savedID          int64
	saved, pasted    string // host:port
	alice, tester    int64
	asked            []*pluginv1.TestProxyRequest
	accountOfAdmin   int64
	proxiesAtTheOpen int
}

func newProxyTestEnv(t *testing.T) *proxyTestEnv {
	az := fakeAuthz{keys: map[int64][]string{}}
	e := &proxyTestEnv{env: setupWith(t, az), az: az}
	e.alice, e.tester = e.addUser("alice@x.com"), e.addUser("tester@x.com")
	az.keys[e.uid], az.keys[e.alice], az.keys[e.tester] = adminKeys, supplierKeys, []string{"account:test"}
	host, port, _ := forwardProxy(t)
	e.saved = fmt.Sprintf("%s:%d", host, port)
	host, port, _ = forwardProxy(t)
	e.pasted = fmt.Sprintf("%s:%d", host, port)
	account := e.createAs(e.uid, "saved", map[string]any{"proxy_url": "http://agent:" + proxyTestPassword + "@" + e.saved})
	e.savedID, e.accountOfAdmin = int64(account["proxy_id"].(float64)), int64(account["id"].(float64))
	e.proxiesAtTheOpen = e.proxies()
	return e
}

func (e *proxyTestEnv) proxies() (n int) {
	e.t.Helper()
	if err := e.db.SQL.QueryRowContext(context.Background(), `SELECT count(*) FROM proxies`).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

// override has the type's plugin answer the tests, by the proxy's protocol.
func (e *proxyTestEnv) override(answers map[string]*pluginv1.TestProxyResponse) {
	e.gen.types[0].Type.ProxyTest = true
	e.asked = nil
	e.plat.proxyTest = func(in *pluginv1.TestProxyRequest) (*pluginv1.TestProxyResponse, error) {
		e.asked = append(e.asked, in)
		return answers[in.GetProxy().GetProtocol()], nil
	}
}

func (e *proxyTestEnv) protocolsAsked() (out []string) {
	for _, in := range e.asked {
		out = append(out, in.GetProxy().GetProtocol())
	}
	return out
}

// test calls the endpoint and decodes a result.
func (e *proxyTestEnv) test(uid int64, body map[string]any) (AccountProxyTestResult, string) {
	e.t.Helper()
	code, raw := e.doRaw(uid, "POST", proxyTestPath, body)
	var out struct {
		Data AccountProxyTestResult `json:"data"`
	}
	if err := json.Unmarshal(raw, &out); code != http.StatusOK || err != nil {
		e.t.Fatalf("%v: %d %s", body, code, raw)
	}
	return out.Data, string(raw)
}

func TestProxyTestFromThisNode(t *testing.T) {
	e := newProxyTestEnv(t)
	for _, unimplemented := range []bool{false, true} { // no override; one the plugin does not implement
		e.gen.types[0].Type.ProxyTest = unimplemented

		got, raw := e.test(e.uid, map[string]any{"proxy_id": e.savedID})
		require.True(t, got.OK, raw)
		require.Equal(t, []string{"reachable", "http", "", "http://" + e.saved, "gateway", "203.0.113.9"},
			[]string{got.Verdict, got.Protocol, got.ProxyURL, got.ProxyDisplay, got.Via, got.IP})
		require.NotContains(t, raw, "proxy_url")
		require.NotContains(t, raw, proxyTestPassword)

		// With a scheme: that one alone, and nothing to fill in.
		got, raw = e.test(e.uid, map[string]any{"proxy_url": " http://u:" + proxyTestPassword + "@" + e.pasted})
		require.True(t, got.OK, raw)
		require.NotContains(t, raw, proxyTestPassword)
		require.Empty(t, got.ProxyURL)
		got, raw = e.test(e.uid, map[string]any{"proxy_url": "socks5://u:" + proxyTestPassword + "@" + e.pasted})
		require.False(t, got.OK, raw)
		require.Equal(t, []string{"proxy_error", "socks5", "", "socks5://" + e.pasted, "proxy_connect_failed"},
			[]string{got.Verdict, got.Protocol, got.ProxyURL, got.ProxyDisplay, got.ErrorCode})
		require.NotContains(t, raw, proxyTestPassword)

		// Without one the protocol is found.
		for _, pasted := range []string{e.pasted + ":u:" + proxyTestPassword, "u:" + proxyTestPassword + "@" + e.pasted} {
			got, raw = e.test(e.uid, map[string]any{"proxy_url": pasted})
			require.True(t, got.OK, raw)
			require.Equal(t, []string{"http", "http://u:" + proxyTestPassword + "@" + e.pasted}, []string{got.Protocol, got.ProxyURL})
		}
	}

	// A disabled proxy is tested as it is stored.
	_, err := e.db.SQL.ExecContext(t.Context(), `UPDATE proxies SET status = 'disabled' WHERE id = $1`, e.savedID)
	require.NoError(t, err)
	got, raw := e.test(e.uid, map[string]any{"proxy_id": e.savedID})
	require.True(t, got.OK, raw)

	// Nothing answers: how each protocol failed.
	got, raw = e.test(e.uid, map[string]any{"proxy_url": "127.0.0.1:1:u:" + proxyTestPassword})
	require.False(t, got.OK, raw)
	require.Equal(t, "proxy_error", got.Verdict)
	for _, p := range []string{"socks5: ", "http: ", "https: "} {
		require.Contains(t, got.Message, p)
	}
	require.NotContains(t, raw, proxyTestPassword)
	require.Equal(t, e.proxiesAtTheOpen, e.proxies(), "a test stored a proxy")
}

func TestProxyTestByThePlugin(t *testing.T) {
	e := newProxyTestEnv(t)
	failed := &pluginv1.TestProxyResponse{Verdict: "proxy_error", Message: "no answer / 没有应答"}
	blocked := &pluginv1.TestProxyResponse{Verdict: "edge_blocked", Target: "https://up/v1", Via: "hub / cli", StatusCode: 403, LatencyMs: 7, ErrorCode: "waf",
		ProxyDisplay: "http://u:" + proxyTestPassword + "@h:1", Message: "via http://u:" + proxyTestPassword + "@h:1 and " + proxyTestPassword}
	reachable := &pluginv1.TestProxyResponse{Ok: true, Verdict: "reachable"}

	// The plugin gets the saved proxy with its password, the answer has none.
	e.override(map[string]*pluginv1.TestProxyResponse{"http": blocked})
	got, raw := e.test(e.uid, map[string]any{"proxy_id": e.savedID, "account_id": e.accountOfAdmin})
	require.NotContains(t, raw, proxyTestPassword)
	require.NotContains(t, raw, "proxy_url")
	require.Equal(t, AccountProxyTestResult{Verdict: "edge_blocked", Protocol: "http", ProxyDisplay: "http://***@h:1", Target: "https://up/v1", Via: "hub / cli",
		StatusCode: 403, LatencyMs: 7, ErrorCode: "waf", Message: "via http://***@h:1 and ****"}, got)
	require.Len(t, e.asked, 1)
	in := e.asked[0]
	leaky := &pluginv1.TestProxyResponse{Verdict: "proxy_error", Via: "hub " + proxyTestPassword, ErrorCode: "refused_" + proxyTestPassword}
	e.override(map[string]*pluginv1.TestProxyResponse{"http": leaky})
	got, raw = e.test(e.uid, map[string]any{"proxy_id": e.savedID})
	require.NotContains(t, raw, proxyTestPassword)
	require.Equal(t, []string{"hub ****", "refused_****"}, []string{got.Via, got.ErrorCode})
	require.Equal(t, []any{"apikey", e.accountOfAdmin, e.savedID, proxyTestPassword},
		[]any{in.GetAccountType(), in.GetAccountId(), in.GetProxy().GetId(), in.GetProxy().GetPassword()})

	pasted := "h.example:1080:u:" + proxyTestPassword
	full := func(scheme string) string { return scheme + "://u:" + proxyTestPassword + "@h.example:1080" }
	for name, tc := range map[string]struct {
		url     string
		answers map[string]*pluginv1.TestProxyResponse
		asked   []string
		verdict string
		found   string
		message string
	}{
		"socks5 stays socks5":   {url: pasted, answers: map[string]*pluginv1.TestProxyResponse{"socks5": reachable}, asked: []string{"socks5"}, verdict: "reachable", found: full("socks5")},
		"blocked settles it":    {url: pasted, answers: map[string]*pluginv1.TestProxyResponse{"socks5": failed, "http": {Verdict: "edge_blocked"}}, asked: []string{"socks5", "http"}, verdict: "edge_blocked", found: full("http")},
		"invalid ends it":       {url: pasted, answers: map[string]*pluginv1.TestProxyResponse{"socks5": {Verdict: "invalid_proxy"}}, asked: []string{"socks5"}, verdict: "invalid_proxy"},
		"given scheme is kept":  {url: full("socks5"), answers: map[string]*pluginv1.TestProxyResponse{"socks5": reachable}, asked: []string{"socks5"}, verdict: "reachable"},
		"socks5h is kept":       {url: full("socks5h"), answers: map[string]*pluginv1.TestProxyResponse{"socks5h": reachable}, asked: []string{"socks5h"}, verdict: "reachable"},
		"unknown verdict":       {url: full("http"), answers: map[string]*pluginv1.TestProxyResponse{"http": {Ok: true, Verdict: "great"}}, asked: []string{"http"}, verdict: "upstream_error"},
		"none works":            {url: pasted, answers: map[string]*pluginv1.TestProxyResponse{"socks5": failed, "http": failed, "https": failed}, asked: []string{"socks5", "http", "https"}, verdict: "proxy_error", message: "socks5: no answer; http: no answer; https: no answer / socks5: 没有应答；http: 没有应答；https: 没有应答"},
		"the furthest is shown": {url: pasted, answers: map[string]*pluginv1.TestProxyResponse{"socks5": failed, "http": {Verdict: "upstream_error", Message: "500"}, "https": failed}, asked: []string{"socks5", "http", "https"}, verdict: "upstream_error"},
	} {
		t.Run(name, func(t *testing.T) {
			e.override(tc.answers)
			got, raw := e.test(e.uid, map[string]any{"proxy_url": tc.url})
			require.Equal(t, tc.asked, e.protocolsAsked())
			require.Equal(t, []string{tc.verdict, tc.found}, []string{got.Verdict, got.ProxyURL}, raw)
			require.Equal(t, tc.verdict == "reachable", got.OK)
			if tc.message != "" {
				require.Equal(t, tc.message, got.Message)
			}
			if tc.found == "" {
				require.NotContains(t, raw, proxyTestPassword)
			}
		})
	}

	// Why the plugin could not test.
	e.plat.proxyTest = func(*pluginv1.TestProxyRequest) (*pluginv1.TestProxyResponse, error) {
		return nil, core.ErrProxyTestUnavailable.WithMessage("set the address of " + proxyTestPassword + " / 请设置地址")
	}
	code, out := e.do("POST", proxyTestPath, map[string]any{"proxy_id": e.savedID})
	require.Equal(t, http.StatusBadRequest, code)
	require.Equal(t, "proxy_test_unavailable", out["error"].(map[string]any)["code"])
	require.Equal(t, "set the address of ****", out["error"].(map[string]any)["message"])
	e.plat.proxyTest = func(*pluginv1.TestProxyRequest) (*pluginv1.TestProxyResponse, error) {
		return nil, fmt.Errorf("plugin x: %w", context.DeadlineExceeded)
	}
	if code, out = e.do("POST", proxyTestPath, map[string]any{"proxy_id": e.savedID}); code != http.StatusServiceUnavailable {
		t.Errorf("timeout: %d %v", code, out)
	}
	require.Equal(t, e.proxiesAtTheOpen, e.proxies(), "a test stored a proxy")
}

func TestProxyTestPermissions(t *testing.T) {
	e := newProxyTestEnv(t)
	carol, reader := e.addUser("carol@x.com"), e.addUser("reader@x.com")
	e.az.keys[carol] = []string{"account:create:own", "account:update:own"}
	e.az.keys[reader] = readerKeys
	aliceAccount := int64(e.createAs(e.alice, "hers", nil)["id"].(float64))
	reachable := map[string]*pluginv1.TestProxyResponse{"http": {Ok: true, Verdict: "reachable"}, "socks5": {Verdict: "proxy_error"}}
	url := "http://u:" + proxyTestPassword + "@" + e.pasted
	for _, override := range []bool{false, true} {
		e.override(reachable)
		e.gen.types[0].Type.ProxyTest = override
		for name, tc := range map[string]struct {
			uid  int64
			body map[string]any
			code int
			want string
		}{
			"another user's proxy":        {e.alice, map[string]any{"proxy_id": e.savedID}, 400, "proxy_id:not_found"},
			"no such proxy":               {e.uid, map[string]any{"proxy_id": 999999}, 400, "proxy_id:not_found"},
			"both":                        {e.uid, map[string]any{"proxy_id": e.savedID, "proxy_url": url}, 400, "proxy_url:conflict"},
			"neither":                     {e.uid, map[string]any{}, 400, "proxy_url:required"},
			"blank":                       {e.uid, map[string]any{"proxy_url": "  "}, 400, "proxy_url:required"},
			"malformed":                   {e.uid, map[string]any{"proxy_url": "u:" + proxyTestPassword + "@h"}, 400, "proxy_url:invalid"},
			"bad scheme":                  {e.uid, map[string]any{"proxy_url": "ftp://u:" + proxyTestPassword + "@h:1"}, 400, "proxy_url:invalid"},
			"pasted without a proxy key":  {carol, map[string]any{"proxy_url": url}, 403, ""},
			"neither creates nor updates": {reader, map[string]any{"proxy_url": url}, 403, ""},
			"tests accounts, names none":  {e.tester, map[string]any{"proxy_id": e.savedID}, 403, ""},
			"another user's account":      {e.alice, map[string]any{"proxy_url": url, "account_id": e.accountOfAdmin}, 404, ""},
			"no such account":             {e.uid, map[string]any{"proxy_url": url, "account_id": 999999}, 404, ""},
		} {
			code, out := e.doAs(tc.uid, "POST", proxyTestPath, tc.body)
			if code != tc.code || strings.Join(fieldsOf(out), ",") != tc.want || strings.Contains(fmt.Sprint(out), proxyTestPassword) {
				t.Errorf("%s (override %v): %d %v", name, override, code, out)
			}
		}
		require.Empty(t, e.asked, "a refused test reached the plugin")
		for name, tc := range map[string]struct {
			uid  int64
			body map[string]any
		}{
			"supplier, pasted":      {e.alice, map[string]any{"proxy_url": url}},
			"supplier, her account": {e.alice, map[string]any{"proxy_url": url, "account_id": aliceAccount}},
			"tester, an account":    {e.tester, map[string]any{"proxy_id": e.savedID, "account_id": e.accountOfAdmin}},
		} {
			if got, raw := e.test(tc.uid, tc.body); !got.OK {
				t.Errorf("%s (override %v): %s", name, override, raw)
			}
		}
	}
	if code, out := e.do("POST", "/account-types/ghost/apikey/proxy/test", map[string]any{"proxy_id": e.savedID}); code != 400 || !slices.Equal(fieldsOf(out), []string{"type:unknown"}) {
		t.Errorf("unknown type: %d %v", code, out)
	}
	if code, out := e.do("POST", "/account-types/relay/relay_key/proxy/test", map[string]any{"proxy_id": e.savedID, "account_id": e.accountOfAdmin}); code != 404 {
		t.Errorf("an account of another plugin: %d %v", code, out)
	}

	// A private address takes proxy:manage for every proxy, whoever tests it.
	e.svc.d.ProxyProber = proxy.New(e.db, nil, nil, proxy.Options{})
	e.override(reachable)
	if code, out := e.doAs(e.alice, "POST", proxyTestPath, map[string]any{"proxy_url": url}); code != 403 || permission(out) != "proxy:manage" || len(e.asked) != 0 {
		t.Errorf("private address: %d %v", code, out)
	}
	if got, raw := e.test(e.uid, map[string]any{"proxy_url": url}); !got.OK {
		t.Errorf("private address, proxy:manage: %s", raw)
	}
}

// An account type shows nothing of how its proxies are tested.
func TestTypeViewHasNoProxyTest(t *testing.T) {
	g := testGen(&fakePlatform{})
	g.types[0].Type.ProxyTest = true
	raw, err := json.Marshal(typeView(context.Background(), g, g.types[0], nil))
	require.NoError(t, err)
	require.NotContains(t, string(raw), "proxy_test")
}
