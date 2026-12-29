package account

import (
	"fmt"
	"net/http"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	subhubclient "github.com/Sub2API-Devs/sup2api/next/subhub-client"
)

var errUnimplemented = status.Error(codes.Unimplemented, "not supported")

func accountEvent(id int64, typ string, accountID int64, changed ...string) *pluginv1.Event {
	fields := ""
	for i, f := range changed {
		if i > 0 {
			fields += ","
		}
		fields += fmt.Sprintf("%q", f)
	}
	return &pluginv1.Event{Id: id, Type: typ, PayloadJson: fmt.Sprintf(`{"plugin_key":"antigravity","account_id":%d,"changed_fields":[%s]}`, accountID, fields)}
}

// An account saved with the key of another hub account gives that one its name
// and proxy, also when the hub fails at first and the event comes again.
func TestReboundAccountGetsNameAndProxy(t *testing.T) {
	s, h := newFixture(t)
	h.saved(t, s, 1, 50, "agh_ak_50", subhubclient.ReasonAccountQuota+": x")
	acc := h.accounts[1]
	acc.CredentialsJson = `{"account_api_key":"agh_ak_60","remote_account_id":60}`
	acc.Proxy = &pluginv1.AccountProxy{Protocol: "socks5h", Host: "198.51.100.7", Port: 1080}

	down := true
	h.hub = func(c hubCall) (int32, string) {
		if c.method != http.MethodPatch || c.path != "/api/v1/accounts/60" {
			t.Errorf("unexpected hub call %+v", c)
		}
		if down {
			return 503, `{"error":{"code":"service_unavailable","message":"x"}}`
		}
		return 200, `{"data":{"id":60}}`
	}
	ev := []*pluginv1.Event{accountEvent(7, subhubclient.EventAccountUpdated, 1, "credentials")}
	if acked, err := s.ProcessRawEvents(t.Context(), ev); err == nil || acked != 0 {
		t.Fatalf("acked %d, %v; want a retry", acked, err)
	}
	down, h.calls = false, nil
	if acked, err := s.ProcessRawEvents(t.Context(), ev); err != nil || acked != 7 {
		t.Fatalf("acked %d, %v", acked, err)
	}
	if len(h.calls) != 1 || h.calls[0].body["name"] != "local-name" || h.calls[0].body["proxy_url"] != "socks5h://198.51.100.7:1080" {
		t.Fatalf("hub calls = %+v, want one with name and proxy", h.calls)
	}
	if b, _ := s.LoadHubBinding(t.Context(), 1); b.RemoteAccountID != 60 {
		t.Fatalf("binding = %+v, want #60", b)
	}
	// New credentials do not lift a used-up quota.
	if got := h.status(1); got != "auto_disabled" {
		t.Fatalf("status = %q, want auto_disabled", got)
	}
}

// Without a proxy of its own, the account leaves the hub's as it is: clearing
// it would send that account's traffic out directly.
func TestReboundAccountWithoutProxyKeepsHubProxy(t *testing.T) {
	s, h := newFixture(t)
	h.saved(t, s, 1, 60, "agh_ak_60", "")
	h.hub = func(hubCall) (int32, string) { return 200, `{"data":{"id":60}}` }
	if _, err := s.ProcessRawEvents(t.Context(), []*pluginv1.Event{accountEvent(7, subhubclient.EventAccountUpdated, 1, "credentials")}); err != nil {
		t.Fatal(err)
	}
	for _, c := range h.calls {
		if c.body["clear_proxy"] != nil || c.body["proxy_url"] != nil {
			t.Fatalf("hub call = %+v, want no proxy change", c)
		}
	}
}
