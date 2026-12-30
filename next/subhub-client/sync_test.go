package subhubclient

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
)

const testHub = "https://hub.test"

func newTestSyncer(h *fakeHost) *Syncer {
	return &Syncer{Identity: newID, Host: h.fn(), Bindings: NewBindingStore(h.fn()),
		Connection: func() (string, string) { return testHub + "/", "gkh_adm_1" }}
}

func event(id int64, typ string, account int64, fields ...string) *pluginv1.Event {
	quoted := make([]string, len(fields))
	for i, f := range fields {
		quoted[i] = `"` + f + `"`
	}
	return &pluginv1.Event{Id: id, Type: typ, PayloadJson: fmt.Sprintf(`{"plugin_key":"grok_build","account_id":%d,"changed_fields":[%s]}`, account, strings.Join(quoted, ","))}
}

// sent is a request as "METHOD path body".
func sent(r *pluginv1.SendPluginRequestRequest) string {
	return strings.TrimSpace(r.GetMethod() + " " + strings.TrimPrefix(r.GetUrl(), testHub) + " " + string(r.GetBody()))
}

func (h *fakeHost) sent() (out []string) {
	for _, r := range h.requests {
		out = append(out, sent(r))
	}
	return out
}

func testAccount() *pluginv1.Account {
	return &pluginv1.Account{Id: 1, Name: "n", CredentialsJson: `{"account_api_key":"gkh_ak_1","remote_account_id":5}`,
		Proxy: &pluginv1.AccountProxy{Protocol: "http", Host: "p", Port: 80, Username: "u", Password: "pass"}}
}

func TestSyncerPatchesWhatChanged(t *testing.T) {
	const byID = "PATCH /api/v1/accounts/5 "
	noProxy, brokenProxy := testAccount(), testAccount()
	noProxy.Proxy = nil
	brokenProxy.Proxy.Port = 0
	for name, tc := range map[string]struct {
		acc  *pluginv1.Account
		ev   *pluginv1.Event
		want string
	}{
		"created":                       {testAccount(), event(1, EventAccountCreated, 1), byID + `{"name":"n","proxy_url":"http://u:pass@p:80"}`},
		"created direct":                {noProxy, event(1, EventAccountCreated, 1), byID + `{"name":"n"}`},
		"name":                          {testAccount(), event(1, EventAccountUpdated, 1, "Name", "status"), byID + `{"name":"n"}`},
		"proxy":                         {testAccount(), event(1, EventAccountUpdated, 1, "proxy_id"), byID + `{"proxy_url":"http://u:pass@p:80"}`},
		"proxy removed":                 {noProxy, event(1, EventAccountUpdated, 1, "proxy"), byID + `{"clear_proxy":true}`},
		"proxy pasted":                  {testAccount(), event(1, EventAccountUpdated, 1, "proxy_url"), byID + `{"proxy_url":"http://u:pass@p:80"}`},
		"nothing pasted":                {noProxy, event(1, EventAccountUpdated, 1, "proxy_url"), ""},
		"proxy unreadable":              {brokenProxy, event(1, EventAccountUpdated, 1, "proxy"), ""},
		"status":                        {testAccount(), event(1, EventAccountUpdated, 1, "status"), ""},
		"token renewal":                 {testAccount(), event(1, EventAccountUpdated, 1), ""},
		"credentials":                   {testAccount(), event(1, EventAccountUpdated, 1, "credentials"), byID + `{"name":"n","proxy_url":"http://u:pass@p:80"}`},
		"credentials direct":            {noProxy, event(1, EventAccountUpdated, 1, "credentials"), byID + `{"name":"n"}`},
		"credentials and proxy removed": {noProxy, event(1, EventAccountUpdated, 1, "credentials", "proxy_id"), byID + `{"clear_proxy":true,"name":"n"}`},
		"another plugin":                {testAccount(), &pluginv1.Event{Id: 1, Type: EventAccountCreated, PayloadJson: `{"plugin_key":"openai","account_id":1}`}, ""},
		"gone":                          {nil, event(1, EventAccountCreated, 1), ""},
		"another event":                 {testAccount(), event(1, "usage.recorded", 1), ""},
	} {
		t.Run(name, func(t *testing.T) {
			h := newFakeHost()
			h.accounts[1] = tc.acc
			h.hub = func(*pluginv1.SendPluginRequestRequest) (*pluginv1.ExecutionHTTPResponse, error) {
				return answer(200, `{"data":{"id":5}}`)
			}
			acked, err := newTestSyncer(h).ProcessEvents(t.Context(), []*pluginv1.Event{tc.ev})
			if err != nil || acked != 1 {
				t.Fatalf("acked %d, %v", acked, err)
			}
			if got := strings.Join(h.sent(), "\n"); got != tc.want {
				t.Fatalf("sent %s\nwant %s", got, tc.want)
			}
			if tc.want == "" {
				return
			}
			r := h.requests[0].GetHeaders()
			if r["Authorization"] != "Bearer gkh_adm_1" || r["X-Grok-Hub-Verify-Key-Hash"] != hashOf("gkh_ak_1") {
				t.Errorf("headers %v", r)
			}
			if b := h.kv.raw(KVHubBindingNamespace, "1"); b != `{"remote_account_id":5,"key_hash":"`+hashOf("gkh_ak_1")+`"}` {
				t.Errorf("binding %s", b)
			}
		})
	}
}

// An account may have its proxy on the hub alone, set there before the core knew
// the account. No event but the removal of a proxy the core had may take it.
func TestSyncerKeepsAProxyOnlyTheHubHas(t *testing.T) {
	h := newFakeHost()
	h.accounts[1] = testAccount()
	h.accounts[1].Proxy = nil
	h.hub = func(*pluginv1.SendPluginRequestRequest) (*pluginv1.ExecutionHTTPResponse, error) {
		return answer(200, `{"data":{"id":5}}`)
	}
	// Another account's authorization went through a proxy.
	if err := h.kv.Set(t.Context(), KVAuthProxiedNamespace, hashOf("gkh_ak_2"), []byte("1"), authProxiedTTL); err != nil {
		t.Fatal(err)
	}
	s := newTestSyncer(h)
	events := []*pluginv1.Event{event(1, EventAccountCreated, 1)}
	for _, fields := range [][]string{{}, {"name"}, {"status"}, {"settings"}, {"proxy_url"}, {"credentials"},
		{"name", "priority", "schedulable"}, {"name", "credentials", "settings"}} {
		events = append(events, event(int64(len(events)+1), EventAccountUpdated, 1, fields...))
	}
	if acked, err := s.ProcessEvents(t.Context(), events); err != nil || acked != int64(len(events)) {
		t.Fatalf("acked %d, %v", acked, err)
	}
	// Bound to another account of the hub by a pasted key.
	h.accounts[1].CredentialsJson = `{"account_api_key":"gkh_ak_3","remote_account_id":6}`
	if err := s.HandleEvent(t.Context(), AccountEvent{Type: EventAccountUpdated, AccountID: 1, ChangedFields: []string{"credentials"}}); err != nil {
		t.Fatal(err)
	}
	got := h.sent()
	if len(got) != 6 {
		t.Errorf("sent %q", got)
	}
	for _, r := range got {
		if strings.Contains(r, "proxy") {
			t.Errorf("sent %s", r)
		}
	}
}

// The hub no longer has the id: the key finds the account, and its id is
// remembered.
func TestSyncerFallsBackToTheAccountKey(t *testing.T) {
	h := newFakeHost()
	h.accounts[1] = testAccount()
	h.hub = func(r *pluginv1.SendPluginRequestRequest) (*pluginv1.ExecutionHTTPResponse, error) {
		if strings.Contains(r.GetUrl(), "/accounts/") {
			return answer(404, errorBody("account_not_found", ""))
		}
		if r.GetHeaders()["Authorization"] != "Bearer gkh_ak_1" {
			t.Errorf("headers %v", r.GetHeaders())
		}
		return answer(200, `{"data":{"account_id":9}}`)
	}
	s := newTestSyncer(h)
	if _, err := s.ProcessEvents(t.Context(), []*pluginv1.Event{event(1, EventAccountUpdated, 1, "name")}); err != nil {
		t.Fatal(err)
	}
	if got := h.sent(); len(got) != 2 || got[1] != `PATCH /api/v1/account/self {"name":"n"}` {
		t.Errorf("sent %q", got)
	}
	if b, _, _ := s.Bindings.Load(t.Context(), 1); b.RemoteAccountID != 9 || b.KeyHash != hashOf("gkh_ak_1") {
		t.Errorf("binding %+v", b)
	}
}

func TestSyncerStopsAtARetryableFailure(t *testing.T) {
	h := newFakeHost()
	h.accounts[1] = testAccount()
	var st int
	h.hub = func(*pluginv1.SendPluginRequestRequest) (*pluginv1.ExecutionHTTPResponse, error) {
		return answer(st, errorBody("x", "failed for gkh_adm_1 via http://u:pass@p:80"))
	}
	events := []*pluginv1.Event{event(1, "usage.recorded", 1), event(2, EventAccountUpdated, 1, "name"), event(3, "usage.recorded", 1)}
	s := newTestSyncer(h)
	var after []int64
	s.AfterEvent = func(_ context.Context, e AccountEvent) { after = append(after, e.ID) }
	for _, st = range []int{0, 429, 503} {
		acked, err := s.ProcessEvents(t.Context(), events)
		if acked != 1 || err == nil || strings.Contains(err.Error(), "gkh_adm_1") || strings.Contains(err.Error(), "pass") {
			t.Errorf("%d: acked %d, %v", st, acked, err)
		}
	}
	// One the hub will never take does not hold up the rest.
	st = 409
	if acked, err := s.ProcessEvents(t.Context(), events); acked != 3 || err != nil || !strings.Contains(h.logs.String(), "refused") {
		t.Errorf("409: acked %d, %v", acked, err)
	}
	if strings.Contains(h.logs.String(), "gkh_adm_1") || strings.Contains(h.logs.String(), "pass@") {
		t.Errorf("secrets in the log: %s", h.logs.String())
	}
	if len(after) != 1 || after[0] != 2 {
		t.Errorf("AfterEvent ran for %v", after)
	}
}

func TestSyncerDeletes(t *testing.T) {
	bound := HubBinding{5, hashOf("gkh_ak_1")}
	for name, tc := range map[string]struct {
		binding HubBinding
		status  int
		code    string
		calls   int
		kept    bool
		fails   bool
	}{
		"deleted":         {bound, 204, "", 1, false, false},
		"gone":            {bound, 404, "account_not_found", 1, false, false},
		"bound elsewhere": {bound, 409, codeAccountKeyMismatch, 1, false, false},
		"conflict":        {bound, 409, "busy", 1, true, false},
		"refused":         {bound, 403, "", 1, true, false},
		"hub down":        {bound, 503, "", 1, true, true},
		"never bound":     {HubBinding{}, 0, "", 0, false, false},
		"key unknown":     {HubBinding{RemoteAccountID: 5}, 0, "", 0, false, false},
	} {
		t.Run(name, func(t *testing.T) {
			h := newFakeHost()
			h.hub = func(r *pluginv1.SendPluginRequestRequest) (*pluginv1.ExecutionHTTPResponse, error) {
				if sent(r) != "DELETE /api/v1/accounts/5" || r.GetHeaders()["X-Grok-Hub-Verify-Key-Hash"] != bound.KeyHash {
					t.Errorf("request %v", r)
				}
				return answer(tc.status, errorBody(tc.code, ""))
			}
			s := newTestSyncer(h)
			if tc.binding.known() {
				raw := fmt.Sprintf(`{"remote_account_id":%d,"key_hash":%q}`, tc.binding.RemoteAccountID, tc.binding.KeyHash)
				if err := h.kv.Set(t.Context(), KVHubBindingNamespace, "1", []byte(raw), 0); err != nil {
					t.Fatal(err)
				}
			}
			err := s.HandleEvent(t.Context(), AccountEvent{Type: EventAccountDeleted, AccountID: 1})
			_, kept, _ := s.Bindings.Load(t.Context(), 1)
			if (err != nil) != tc.fails || kept != tc.kept || len(h.requests) != tc.calls {
				t.Errorf("error %v, kept %v, %d calls", err, kept, len(h.requests))
			}
		})
	}

	h := newFakeHost()
	h.kv.err = errors.New("kv down")
	if newTestSyncer(h).HandleEvent(t.Context(), AccountEvent{Type: EventAccountDeleted, AccountID: 1}) == nil {
		t.Error("the account would stay on the hub for good")
	}
}
