package engine

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/simstate"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	subhubtest "github.com/Sub2API-Devs/sup2api/next/subhub/bridge/bridgetest"
	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

func startGuardEngine(t *testing.T, settings string, accounts *MemoryAccountBackend) (*Engine, *scriptedBridge) {
	t.Helper()
	br, script := newScriptedBridge(t, respond(200, nil, `{}`))
	eng, err := New(Config{
		Endpoints: Endpoints{Auth: "https://auth.openai.com", ChatGPT: "https://chatgpt.com"}, Bridge: br, Accounts: accounts,
		InitialSettings: []byte(settings), DisableProactiveLoop: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = eng.Shutdown(context.Background()) })
	return eng, script
}

func expiringAccount(id int64, proxyURL string) AccountRuntimeInfo {
	return AccountRuntimeInfo{ID: id, Status: "active", ProxyURL: proxyURL, Credentials: AccountCredentials{
		AccessToken: "at", RefreshToken: "rt", ExpiresAt: time.Now().Add(time.Minute).Unix(),
	}}
}

func TestRequireProxyRefusesEveryDirectCall(t *testing.T) {
	ctx := context.Background()
	mem := NewMemoryAccountBackend()
	direct := expiringAccount(1, "")
	mem.Put(direct)
	eng, script := startGuardEngine(t, `{"require_proxy":true,"telemetry_enabled":false}`, mem)

	body := []byte(`{"model":"gpt-6-sol","input":"hi","stream":true}`)
	start, err := eng.StartCodexOAuth(ctx, OAuthStartInput{})
	if err != nil {
		t.Fatal(err)
	}
	authorize, _ := url.Parse(start.AuthorizeURL)
	exchange := func(proxyURL string) error {
		_, err := eng.ExchangeCodexOAuth(ctx, CodexOAuthExchangeInput{
			SessionID: start.SessionID, ProxyURL: proxyURL,
			CallbackURL: "http://localhost:1455/auth/callback?code=c&state=" + authorize.Query().Get("state"),
		})
		return err
	}
	for name, call := range map[string]func() error{
		"responses": func() error { _, err := eng.ExecuteResponsesHTTP(ctx, direct, RelayMeta{}, nil, body); return err },
		"images": func() error {
			_, err := eng.ExecuteImagesHTTP(ctx, direct, RelayMeta{}, "/v1/images/generations", nil, []byte(`{"prompt":"x"}`))
			return err
		},
		"websocket": func() error { _, _, err := eng.OpenResponsesWS(ctx, direct, RelayMeta{}, nil, body); return err },
		"test http": func() error {
			_, err := eng.TestAccountWithOptions(ctx, direct, TestAccountOptions{Transport: "http"})
			return err
		},
		"test auto":     func() error { _, err := eng.TestAccount(ctx, direct, ""); return err },
		"usage":         func() error { _, err := eng.QueryUsage(ctx, direct); return err },
		"reset list":    func() error { _, err := eng.ListResetCredits(ctx, direct); return err },
		"reset consume": func() error { _, err := eng.ConsumeResetCredit(ctx, direct, ""); return err },
		"refresh":       func() error { _, err := eng.RefreshToken(ctx, 1, "forced"); return err },
		"device start":  func() error { _, err := eng.StartDeviceOAuth(ctx, OAuthStartInput{}); return err },
		"pkce exchange": func() error { return exchange("") },
	} {
		var hubErr *hubcore.HubError
		if err := call(); !errors.As(err, &hubErr) || hubErr.Code != CodeProxyRequired || hubErr.HTTPStatus != http.StatusBadRequest {
			t.Errorf("%s: err = %v, want proxy_required", name, err)
		}
	}
	if n := eng.RunProactiveRefreshPass(ctx); n != 0 {
		t.Errorf("proactive pass refreshed %d accounts", n)
	}
	resp, err := eng.host.Client().SendAccountRequest(ctx, &pluginv1.SendAccountRequestRequest{AccountId: 1, Method: "GET", Url: "https://chatgpt.com/x"})
	if err != nil || resp.GetTransportError() == "" {
		t.Errorf("background request = %v, %v", resp, err)
	}
	if calls := script.take(); len(calls) != 0 {
		t.Fatalf("%d calls left directly: %+v", len(calls), calls)
	}
	if reason := mem.RejectedReason(1); reason != "" {
		t.Fatalf("the account was marked: %s", reason)
	}

	// The refused exchange did not use up the login: with a proxy it goes on.
	var hubErr *hubcore.HubError
	if err := exchange(testProxy); errors.As(err, &hubErr) {
		t.Fatalf("exchange with a proxy: %v", err)
	}
	if calls := script.take(); len(calls) != 1 || calls[0].Proxy != testProxy {
		t.Fatalf("exchange calls = %+v", calls)
	}
}

func TestRequireProxyStopsResidencyOnlyWithoutAProxy(t *testing.T) {
	mem := NewMemoryAccountBackend()
	mem.Put(expiringAccount(1, ""))
	mem.Put(expiringAccount(2, testProxy))
	eng, _ := startGuardEngine(t, `{"telemetry_enabled":false}`, mem)
	enabled := func() (out [2]bool) {
		list, _, err := eng.host.ListAccounts(context.Background(), pluginsdk.AccountQuery{IncludeInactive: true})
		if err != nil || len(list) != 2 {
			t.Fatalf("ListAccounts = %v, %v", list, err)
		}
		return [2]bool{list[0].Enabled, list[1].Enabled}
	}
	if got := enabled(); got != [2]bool{true, true} {
		t.Fatalf("by default enabled = %v", got)
	}
	if err := eng.UpdateSettings(context.Background(), []byte(`{"require_proxy":true,"telemetry_enabled":false}`)); err != nil {
		t.Fatal(err)
	}
	if got := enabled(); got != [2]bool{false, true} {
		t.Fatalf("with require_proxy enabled = %v", got)
	}
}

func TestDirectConnectionsStayAllowedByDefault(t *testing.T) {
	mem := NewMemoryAccountBackend()
	acc := expiringAccount(1, "")
	acc.Credentials.ExpiresAt = time.Now().Add(24 * time.Hour).Unix()
	mem.Put(acc)
	eng, script := startGuardEngine(t, `{"telemetry_enabled":false}`, mem)
	if _, err := eng.QueryUsage(context.Background(), acc); err != nil {
		t.Fatal(err)
	}
	if calls := script.take(); len(calls) != 1 || calls[0].Proxy != "" {
		t.Fatalf("calls = %+v", calls)
	}
}

func TestProxyChangeDropsCookiesOfQueuedBackgroundRequests(t *testing.T) {
	ctx := context.Background()
	const (
		oldProxy  = "http://old:p%40ss%21@203.0.113.1:8080"
		newProxy  = "http://new:p%40ss%21@203.0.113.2:8080"
		targetURL = "https://chatgpt.com/backend-api/wham/tasks"
	)
	mem := NewMemoryAccountBackend()
	acc := expiringAccount(3, oldProxy)
	mem.Put(acc)
	eng, script := startGuardEngine(t, `{}`, mem)
	script.answer = respond(200, http.Header{
		"Set-Cookie":           {"__cf_bm=new; Path=/; Domain=.chatgpt.com; Secure"},
		simstate.ObsHeaderName: {`{"account_id":3,"proxy_fp":"forged"}`},
	}, `{}`)

	svc := eng.sim.Service()
	svc.State().ApplyCookieUpdatesForURL(ctx, 3, accountProxyFP(oldProxy), targetURL, []string{"__cf_bm=old; Path=/; Domain=.chatgpt.com; Secure"}, time.Now())
	snapshot := func() map[string]string {
		h := map[string]string{"authorization": "Bearer at"}
		eng.sim.DecorateAux(ctx, acc.ToProtoAccount(), "tasks", targetURL, h)
		return h
	}
	send := func(headers map[string]string) (subhubtest.Call, *pluginv1.ExecutionHTTPResponse) {
		t.Helper()
		resp, err := eng.host.Client().SendAccountRequest(ctx, &pluginv1.SendAccountRequestRequest{AccountId: 3, Method: "GET", Url: targetURL, Headers: headers})
		if err != nil || resp.GetTransportError() != "" {
			t.Fatalf("send = %v, %v", resp, err)
		}
		calls := script.take()
		if len(calls) != 1 {
			t.Fatalf("%d calls", len(calls))
		}
		return calls[0], resp
	}

	queued := snapshot()
	if queued["cookie"] != "__cf_bm=old" {
		t.Fatalf("snapshot headers = %v", queued)
	}
	call, resp := send(queued)
	if call.Header("cookie") != "__cf_bm=old" || resp.GetHeaders()[simstate.ObsHeaderName] != "" {
		t.Fatalf("unchanged proxy: call %+v, response %v", call, resp.GetHeaders())
	}

	acc.ProxyURL = newProxy
	mem.Put(acc)
	call, resp = send(queued)
	if call.Proxy != newProxy || call.Header("cookie") != "" {
		t.Fatalf("changed proxy: call %+v", call)
	}
	for where, raw := range map[string]string{"request": call.Header(simstate.ObsHeaderName), "response": resp.GetHeaders()[simstate.ObsHeaderName]} {
		if obs, ok := simstate.ParseObsContext(raw); !ok || obs.ProxyFP != accountProxyFP(newProxy) || obs.RequestKind != "tasks" {
			t.Fatalf("%s context = %q", where, raw)
		}
	}
	if queued["cookie"] == "" || strings.Contains(queued[simstate.ObsHeaderName], accountProxyFP(newProxy)) {
		t.Fatalf("the caller's headers were changed: %v", queued)
	}
	if accountProxyFP("") != codexprim.ProxyFingerprint("") {
		t.Fatal("no proxy must stay direct")
	}
}
