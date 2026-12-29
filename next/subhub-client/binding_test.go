package subhubclient

import (
	"errors"
	"maps"
	"strings"
	"testing"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
)

func TestBindingStore(t *testing.T) {
	h := newFakeHost()
	s := NewBindingStore(h.fn())
	k1, k2 := hashOf("k1"), hashOf("k2")
	for i, step := range []struct {
		remote int64
		key    string
		want   HubBinding
	}{
		{5, "k1", HubBinding{5, k1}},
		{0, "k1", HubBinding{5, k1}},         // the id stays known
		{5, MaskedSecret, HubBinding{5, k1}}, // and the key
		{6, "k1", HubBinding{6, k1}},         // the hub's id of it changed
		{0, "k2", HubBinding{0, k2}},         // another key: the old id is not its
		{7, "", HubBinding{7, ""}},           // nothing says that the key is its
		{7, "k2", HubBinding{7, k2}},
		{8, "", HubBinding{8, ""}}, // another account: the old key is not its
	} {
		got, err := s.Store(t.Context(), 1, step.remote, step.key)
		stored, _, loadErr := s.Load(t.Context(), 1)
		if err != nil || loadErr != nil || got != step.want || stored != step.want {
			t.Fatalf("step %d: %+v, stored %+v (%v, %v), want %+v", i, got, stored, err, loadErr, step.want)
		}
	}
	if _, err := s.Store(t.Context(), 2, 0, ""); err != nil || h.kv.raw(KVHubBindingNamespace, "2") != "" {
		t.Errorf("stored nothing known (%v)", err)
	}
	all, err := s.LoadMany(t.Context(), []int64{1, 2})
	if err != nil || !maps.Equal(all, map[int64]HubBinding{1: {8, ""}}) {
		t.Errorf("LoadMany = %v, %v", all, err)
	}
	if err := s.Delete(t.Context(), 1); err != nil {
		t.Fatal(err)
	}
	if _, found, _ := s.Load(t.Context(), 1); found {
		t.Error("still bound")
	}
}

func TestVerifyKeyHashHeaders(t *testing.T) {
	h := hashOf("k")
	for _, tc := range []struct{ key, fallback, want string }{
		{" k ", "", h}, {"k", hashOf("other"), h}, {MaskedSecret, strings.ToUpper(h), h}, {"", h, h}, {"", "not a hash", ""}, {"", "", ""},
	} {
		if got := VerifyKeyHashHeaders(newID, tc.key, tc.fallback)["X-Grok-Hub-Verify-Key-Hash"]; got != tc.want {
			t.Errorf("%q, %q: %q, want %q", tc.key, tc.fallback, got, tc.want)
		}
	}
}

func TestVerifyAccountSelf(t *testing.T) {
	h := newFakeHost()
	st, body := 200, `{"data":{"account":{"id":5,"email":"a@b.test","account_id":"other"}}}`
	h.hub = func(r *pluginv1.SendPluginRequestRequest) (*pluginv1.ExecutionHTTPResponse, error) {
		if r.GetUrl() != "https://hub.test/api/v1/account/self" || r.GetHeaders()["Authorization"] != "Bearer gkh_ak_1" {
			t.Errorf("request %v", r)
		}
		return answer(st, body)
	}
	self, err := VerifyAccountSelf(t.Context(), h, "https://hub.test", " gkh_ak_1 ")
	if err != nil || self.RemoteAccountID != 5 || self.Email != "a@b.test" || !strings.Contains(string(self.Data), "a@b.test") {
		t.Fatalf("self %+v, %v", self, err)
	}
	if self.Owns(5) != nil || !errors.Is(self.Owns(6), ErrAccountKeyMismatch) || self.Owns(0) == nil {
		t.Error("Owns")
	}

	st, body = 401, errorBody("invalid_api_key", "bad gkh_ak_1")
	var he *HubError
	if _, err := VerifyAccountSelf(t.Context(), h, "https://hub.test", "gkh_ak_1"); !errors.As(err, &he) || he.Status != 401 || he.Code != CodeInvalidAPIKey || strings.Contains(err.Error(), "gkh_ak_1") {
		t.Errorf("error %v", err)
	}
	st, body = 200, `{"hello":1}`
	if _, err := VerifyAccountSelf(t.Context(), h, "https://hub.test", "gkh_ak_1"); err == nil {
		t.Error("another service passed")
	}
	n := len(h.requests)
	for _, key := range []string{"", MaskedSecret, "a b"} {
		if _, err := VerifyAccountSelf(t.Context(), h, "https://hub.test", key); err == nil {
			t.Errorf("key %q accepted", key)
		}
	}
	if len(h.requests) != n {
		t.Error("a malformed key was sent")
	}
}

func TestFormatAccountProxyURL(t *testing.T) {
	for want, p := range map[string]*pluginv1.AccountProxy{
		"":                              nil,
		"socks5h://u:p%40ss@[::1]:1080": {Protocol: "SOCKS5H", Host: "::1", Port: 1080, Username: "u", Password: "p@ss"},
		"http://h:80":                   {Protocol: "http", Host: "h", Port: 80},
	} {
		if got := FormatAccountProxyURL(p); got != want {
			t.Errorf("%q, want %q", got, want)
		}
	}
	if got := FormatAccountProxyURL(&pluginv1.AccountProxy{Protocol: "http", Host: "h"}); got != "" {
		t.Errorf("without a port: %q", got)
	}
}
