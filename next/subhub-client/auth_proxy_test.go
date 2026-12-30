package subhubclient

import (
	"errors"
	"slices"
	"strings"
	"testing"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
)

// The form authorizes an account through a proxy, then its proxy is taken out
// before it is saved, as a new account or an edited one: the hub must not go on
// with the proxy.
func TestAccountSavedDirectAfterAnAuthorizationThroughAProxy(t *testing.T) {
	const (
		patch    = "PATCH /api/v1/accounts/8 "
		direct   = patch + `{"name":"n"}`
		cleared  = patch + `{"clear_proxy":true,"name":"n"}`
		finished = `{"data":{"account":{"id":8},"account_api_key":"gkh_ak_new"}}`
	)
	type step struct{ route, ticket, body, answer string }
	start := step{"/start", "proxied", `{}`, `{"data":{"session_id":"s1"}}`}
	saves := map[string]*pluginv1.Event{
		"created":                    event(1, EventAccountCreated, 9),
		"edited, new key":            event(1, EventAccountUpdated, 9, "name", "credentials"),
		"authorized again, same key": event(1, EventAccountUpdated, 9, "name"),
	}
	for name, tc := range map[string]struct {
		steps []step
		proxy *pluginv1.AccountProxy
		want  string
	}{
		"through a proxy":              {steps: []step{{"/start", "proxied", `{}`, finished}}, want: cleared},
		"by device code":               {steps: []step{start, {"/poll", "proxied", `{}`, finished}}, want: cleared},
		"key in the account":           {steps: []step{{"/start", "proxied", `{}`, `{"data":{"account":{"id":8,"account_api_key":"gkh_ak_new"}}}`}}, want: cleared},
		"key of the form, not named":   {steps: []step{{"/start", "proxied", `{"account_api_key":"gkh_ak_new"}`, `{"data":{"account":{"id":8}}}`}}, want: cleared},
		"only started for a known key": {steps: []step{{"/start", "proxied", `{"account_api_key":"gkh_ak_new"}`, `{"data":{"session_id":"s1"}}`}}, want: direct},
		"directly":                     {steps: []step{{"/start", "direct", `{}`, finished}}, want: direct},
		"again, directly":              {steps: []step{{"/start", "proxied", `{}`, finished}, {"/start", "direct", `{}`, finished}}, want: direct},
		"key only pasted":              {steps: []step{{"/verify", "", `{"account_api_key":"gkh_ak_new"}`, `{"data":{"account":{"id":8}}}`}}, want: direct},
		"saved with the proxy": {steps: []step{{"/start", "proxied", `{}`, finished}}, proxy: &pluginv1.AccountProxy{Protocol: "http", Host: "p", Port: 80},
			want: patch + `{"name":"n","proxy_url":"http://p:80"}`},
	} {
		for how, save := range saves {
			t.Run(name+"/"+how, func(t *testing.T) {
				ct := newClientTest(t, AuthFlow{})
				for _, s := range tc.steps {
					ct.hub = always(200, s.answer)
					if st, code := ct.post(t, 1, s.route, s.ticket, s.body); st != 200 {
						t.Fatalf("%s: %d %s", s.route, st, code)
					}
				}
				ct.h.Host.Accounts[9] = &pluginv1.Account{Id: 9, Type: "known", Name: "n", Proxy: tc.proxy,
					CredentialsJson: `{"account_api_key":"gkh_ak_new","remote_account_id":8}`}
				ct.hub = always(200, `{"data":{"id":8}}`)
				ct.calls = nil
				want := []string{tc.want, direct}
				if tc.proxy != nil && how == "authorized again, same key" {
					want[0] = direct // its proxy did not change
				}
				// Saved once more, the account is as the hub has it.
				for id, ev := range []*pluginv1.Event{save, event(2, EventAccountUpdated, 9, "name")} {
					if _, err := ct.Syncer.ProcessEvents(t.Context(), []*pluginv1.Event{ev}); err != nil {
						t.Fatal(id, err)
					}
				}
				if !slices.Equal(ct.calls, want) {
					t.Errorf("sent %q, want %q", ct.calls, want)
				}
			})
		}
	}
}

func TestSyncerKeepsTheAuthProxyMarkerUntilTheHubForgotIt(t *testing.T) {
	h := newFakeHost()
	h.accounts[1] = testAccount()
	h.accounts[1].Proxy = nil
	st := 503
	h.hub = func(*pluginv1.SendPluginRequestRequest) (*pluginv1.ExecutionHTTPResponse, error) {
		return answer(st, `{"data":{"id":5}}`)
	}
	if err := h.kv.Set(t.Context(), KVAuthProxiedNamespace, hashOf("gkh_ak_1"), []byte("1"), authProxiedTTL); err != nil {
		t.Fatal(err)
	}
	s := newTestSyncer(h)
	created := []*pluginv1.Event{event(1, EventAccountCreated, 1)}
	if _, err := s.ProcessEvents(t.Context(), created); err == nil || h.kv.raw(KVAuthProxiedNamespace, hashOf("gkh_ak_1")) == "" {
		t.Fatalf("the hub is away: %v", err)
	}
	st = 200
	for range 2 {
		if _, err := s.ProcessEvents(t.Context(), created); err != nil {
			t.Fatal(err)
		}
	}
	got := h.sent()
	if len(got) != 3 || !strings.Contains(got[1], "clear_proxy") || strings.Contains(got[2], "clear_proxy") {
		t.Errorf("sent %q", got)
	}
	h.kv.err = errors.New("kv down")
	if _, err := s.ProcessEvents(t.Context(), created); err == nil {
		t.Error("the proxy would stay on the hub")
	}
}
