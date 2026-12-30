package engine

import (
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/grok"
	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

func wantProxyRequired(t *testing.T, name string, err error) {
	t.Helper()
	var hub *hubcore.HubError
	if !errors.As(err, &hub) || hub.Code != codeProxyRequired || hub.HTTPStatus != http.StatusBadRequest {
		t.Errorf("%s = %v, want %s", name, err, codeProxyRequired)
	}
}

func TestRequiredProxy(t *testing.T) {
	e := newEnv(t)
	ctx := t.Context()
	e.on("/oauth2/device/code", canned{status: 200, body: `{"device_code":"dc","user_code":"AB-CD"}`})
	e.on("/v1/models", canned{status: 200, body: `{"data":[]}`})
	// It expires soon: what is missing is the proxy, not the refresh.
	bare := e.account(t, "", time.Minute)
	device, err := e.StartDevice(ctx, AccountOptions{}, false) // allowed by default
	must(t, err)
	if e.SettingsView().RequireProxy {
		t.Error("a proxy is required by default")
	}
	e.set(t, `{"require_proxy":true}`)
	if !e.SettingsView().RequireProxy {
		t.Error("the setting is not shown")
	}
	e.taken()

	models := func(acc *store.AccountRuntime) error {
		answer, err := e.Forward(ctx, ForwardRequest{Account: acc, Kind: grok.KindModels, Path: "/models", Header: http.Header{}})
		if err == nil {
			_ = answer.Body.Close()
		}
		return err
	}
	_, billing := e.QueryBilling(ctx, bare)
	_, start := e.StartDevice(ctx, AccountOptions{}, false)
	_, cleared := e.StartDevice(ctx, AccountOptions{ProxyURL: testProxy, ClearProxy: true}, false)
	_, poll := e.PollDevice(ctx, device.SessionID, AccountOptions{})
	_, _, form := e.postForm(ctx, bare, "", "/oauth2/token", nil, nil)
	for name, err := range map[string]error{
		"forward": models(bare), "billing": billing, "device start": start, "cleared proxy": cleared, "device poll": poll, "form": form,
	} {
		wantProxyRequired(t, name, err)
	}
	e.refreshExpiring(ctx)
	if calls := e.taken(); len(calls) != 0 {
		t.Errorf("sent without a proxy: %s", paths(calls))
	}
	if acc := e.load(t, bare.ID); acc.Status != store.StatusActive || acc.LastError != "" {
		t.Errorf("the account became %s: %s", acc.Status, acc.LastError)
	}

	proxied := e.account(t, testProxy, 6*time.Hour)
	must(t, models(proxied))
	if calls := e.taken(); len(calls) != 1 || calls[0].Proxy != testProxy {
		t.Errorf("calls through the proxy = %+v", calls)
	}
}

// With the setting off, a refused refresh is still tried: the account without a proxy connects directly.
func TestRefreshWithoutRequiredProxy(t *testing.T) {
	e := newEnv(t)
	acc := e.account(t, "", time.Minute)
	e.on("/oauth2/token", canned{status: 200, body: `{"access_token":"at-2","refresh_token":"rt-2","expires_in":21600}`})
	e.refreshExpiring(t.Context())
	if got := e.load(t, acc.ID).Tokens.AccessToken; got != "at-2" {
		t.Errorf("token = %q", got)
	}
}

func TestWebSSOIsOffByDefault(t *testing.T) {
	e := newEnv(t)
	convert := func() error {
		_, err := e.ConvertSSO(t.Context(), "sso=synthetic", AccountOptions{})
		return err
	}
	var refused *FlowError
	if err := convert(); !errors.As(err, &refused) || refused.Status != http.StatusForbidden || refused.Code != "sso_disabled" {
		t.Errorf("conversion = %v", err)
	}
	if calls := e.taken(); len(calls) != 0 || e.SettingsView().WebSSOEnabled {
		t.Errorf("calls %s", paths(calls))
	}
	e.set(t, `{"web_sso_enabled":true}`)
	e.on("/", canned{status: 200, body: `{}`})
	e.on("/oauth2/device/code", canned{status: 200, body: `{"device_code":"dc","user_code":"AB-CD"}`})
	e.on("/oauth2/device/verify", canned{status: 200, body: `{}`})
	e.on("/oauth2/device/approve", canned{status: 200, body: `{}`})
	e.on("/oauth2/token", canned{status: 200, body: `{"access_token":"at-9","refresh_token":"rt-9","expires_in":21600}`})
	must(t, convert())
	must(t, e.WaitIdle(t.Context()))
	e.set(t, `{"web_sso_enabled":null}`)
	if err := convert(); !errors.As(err, &refused) {
		t.Errorf("null did not turn it off: %v", err)
	}
}
