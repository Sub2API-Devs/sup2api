package e2e

import (
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"testing"

	"github.com/tidwall/gjson"
)

// createMockProxy saves the mock as an http proxy record.
func createMockProxy(t testing.TB, e *Env, admin *Session) int64 {
	t.Helper()
	u, err := url.Parse(e.MockInternalURL)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil {
		t.Fatalf("mock address %s has no port", e.MockInternalURL)
	}
	id := admin.OK(t, http.MethodPost, "/proxies", map[string]any{
		"name": e.Name("mock-proxy"), "protocol": "http", "host": u.Hostname(), "port": port}).Get("id").Int()
	if id == 0 {
		t.Fatal("POST /proxies returned no id")
	}
	return id
}

// hubLogin logs an account in through the plugin's routes with the proxy
// chosen in the account form (proxy_id or proxy_url, as a proxy ticket) and
// returns the credentials.
func (e *Env) hubLogin(admin *Session, proxy map[string]any) gjson.Result {
	e.T.Helper()
	ticket := admin.OK(e.T, http.MethodPost, "/account-types/"+e.remoteHub+"/"+RemoteHubType+"/proxy-ticket", proxy).Get("ticket").String()
	sid := admin.OK(e.T, http.MethodPost, e.hubRoute("/login/start"), map[string]any{"proxy_ticket": ticket}).Get("session_id").String()
	if sid == "" {
		e.T.Fatal("the login has no session_id")
	}
	poll := func() gjson.Result {
		return admin.OK(e.T, http.MethodPost, e.hubRoute("/login/poll"), map[string]any{"session_id": sid})
	}
	if p := poll(); p.Get("status").String() != "pending" || p.Get("credentials").Exists() {
		e.T.Fatalf("first poll: %s", p.Raw)
	}
	p := poll()
	if p.Get("status").String() != "done" || p.Get("credentials.account_key").String() != "hk-"+sid {
		e.T.Fatalf("second poll: %s", p.Raw)
	}
	return p.Get("credentials")
}

// AC 38: the login of an account that does not exist yet, through a plugin's
// console routes (CONTRACTS §117). The proxy chosen in the account form - a
// saved one, a pasted URL or none - reaches the plugin as a proxy ticket; a
// pasted one leaves no proxy record. The hub is asked with the plugin's own
// key, and a request of the account made of the credentials is billed: the
// core calls the hub directly, as the plugin's only upstream is the one of its
// settings, and the plugin tells the hub the account's proxy. Without a ticket the route refuses.
func TestAC38_LoginThroughFormProxy(t *testing.T) {
	e := Setup(t)
	admin := e.Admin()
	e.InstallRemoteHub(admin)
	m := e.Mock()
	cl := &OwnershipCleanup{}
	defer cl.Run(e, admin)
	proxyID := createMockProxy(t, e, admin)
	cl.Proxies = append(cl.Proxies, proxyID)

	for _, c := range []struct {
		name    string
		choice  map[string]any // of the ticket, and of the account made after it
		proxied bool
	}{
		{"saved proxy", map[string]any{"proxy_id": proxyID}, true},
		{"pasted proxy url", map[string]any{"proxy_url": e.MockInternalURL}, true},
		{"no proxy", map[string]any{}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := e.With(t)
			proxies := IDSet(admin.ListAll(t, "/proxies"))
			mark := m.Mark(t)
			creds := e.hubLogin(admin, c.choice)
			calls := mockCallsOf(t, m, mark, hubAdminKey)
			if len(calls) != 3 || calls[0].Path != "/hub/login/start" || calls[1].Path != "/hub/login/poll" || calls[2].Path != "/hub/login/poll" {
				t.Fatalf("hub requests with the plugin's key: %+v", calls)
			}
			want := ""
			if c.proxied {
				want = e.MockInternalURL
			}
			if got := gjson.Get(calls[0].Body, "proxy_url").String(); got != want {
				t.Fatalf("the plugin resolved the ticket to proxy %q, want %q", got, want)
			}
			if after := IDSet(admin.ListAll(t, "/proxies")); len(after) != len(proxies) {
				t.Fatalf("proxy records %v after the login, %v before", after, proxies)
			}
			e.useHubAccount(admin, m, cl, creds, c.choice, want)
		})
	}

	t.Run("no ticket", func(t *testing.T) {
		mark := m.Mark(t)
		if r := admin.API(t, http.MethodPost, e.hubRoute("/login/start"), map[string]any{}); r.Status != http.StatusBadRequest {
			t.Fatalf("a login without a ticket: %s", r)
		}
		if calls := mockCallsOf(t, m, mark, hubAdminKey); len(calls) != 0 {
			t.Fatalf("the refused login reached the hub: %+v", calls)
		}
	})
}

// useHubAccount creates an account with creds and sends one request through
// the gateway: it reaches the hub with the account's key, naming proxy
// ("" = none), and is billed.
func (e *Env) useHubAccount(admin *Session, m *Mock, cl *OwnershipCleanup, creds gjson.Result, extra map[string]any, proxy string) {
	t := e.T
	t.Helper()
	key := creds.Get("account_key").String()
	spec := AccountSpec{PluginKey: RemoteHubPlugin, Type: RemoteHubType, Credentials: creds.Value().(map[string]any), Extra: extra}
	tn := e.singleAccount(admin, "grp-hublogin", spec, key, "gpt", fmt.Sprintf("hublogin-%d", nextSeq()))
	cl.Accounts = append(cl.Accounts, tn.Accounts[0].ID)
	mark := m.Mark(t)
	g := responsesCall(e, tn.APIKey, tn.Model, "hub login "+e.Name("p"), false)
	if g.Status != http.StatusOK {
		t.Fatalf("request with the new account: HTTP %d %s", g.Status, g.Body)
	}
	r := oneMockCall(t, m, mark, key, "the new account")
	if r.Path != "/v1/responses" || r.Proxied || r.Header(hubProxyHeader) != proxy {
		t.Fatalf("hub request %s (proxied=%v), want it direct with proxy %q: %s", r.Path, r.Proxied, proxy, r.Headers.Raw)
	}
	e.expectBilled(admin, tn.User.UserID, g.RequestID, tn.Accounts[0].ID, usageOpenAI, false)
}
