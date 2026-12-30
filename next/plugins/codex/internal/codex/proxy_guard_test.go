package codex

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/tidwall/gjson"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	subhubclient "github.com/Sub2API-Devs/sup2api/next/subhub-client"
)

// While the hub refuses the account's proxy nothing is sent for it, over HTTP or
// WebSocket, and the next proxy the hub takes ends that.
func TestRefusedProxyHoldsRequestsBack(t *testing.T) {
	hub := newFakeHubServer(t)
	p := newTestPlugin(hub.srv.URL)
	h := startPlugin(t, p)
	acc := &pluginv1.Account{
		Id: 7, Platform: PlatformID, Type: TypeOAuth, CredentialsJson: `{"account_api_key":"cxh_ak_7","remote_account_id":70}`,
		Properties: &pluginv1.AccountProperties{Status: "active"},
		Proxy:      &pluginv1.AccountProxy{Protocol: "http", Host: "10.0.0.1", Port: 80, Username: "u", Password: "hidden"},
	}
	h.Host.Accounts = map[int64]*pluginv1.Account{7: acc}
	proxyChanged := func(id int64) {
		t.Helper()
		resp, err := p.OnEvents(t.Context(), &pluginv1.OnEventsRequest{Events: []*pluginv1.Event{{
			Id: id, Type: subhubclient.EventAccountUpdated, PayloadJson: `{"account_id":7,"plugin_key":"codex","changed_fields":["proxy_id"]}`,
		}}})
		if err != nil || resp.GetAckedThroughId() != id {
			t.Fatalf("OnEvents = %v, %v", resp, err)
		}
	}
	hub.on("/api/v1/accounts/70", replyHub(http.StatusUnprocessableEntity, `{"error":{"code":"invalid_proxy","message":"bad http://u:hidden@10.0.0.1:80"}}`))
	proxyChanged(1)
	for _, proto := range []string{ProtocolResponses, ProtocolResponsesWS, ProtocolImages} {
		in := &pluginv1.ExecuteRequest{Account: acc, Meta: &pluginv1.RequestMeta{Protocol: proto, Model: "gpt-6.3"}, Body: []byte(`{"input":"hi"}`)}
		out, err := pluginsdk.ExecuteDefault(t.Context(), p, in)
		if err != nil {
			t.Fatal(err)
		}
		c := out.GetClassification()
		if c.GetAction() != pluginv1.ClassifyErrorResponse_ACTION_FAILOVER || strings.Contains(c.String(), "hidden") ||
			!strings.HasPrefix(c.GetAutomaticState().GetReason(), subhubclient.ReasonProxySyncRejected) {
			t.Errorf("%s: classification = %v", proto, c)
		}
	}
	avail, err := p.CheckModelAvailability(t.Context(), &pluginv1.CheckModelAvailabilityRequest{
		Candidates: []*pluginv1.ModelAvailabilityCandidate{{AccountId: 7, AccountType: TypeOAuth, Model: "gpt-6.3"}},
	})
	if err != nil || avail.GetResults()[0].GetReason() != subhubclient.CodeProxySyncRejected {
		t.Errorf("availability = %v, %v", avail, err)
	}
	// Neither a test nor a usage query may go out through the proxy the hub still has, and that is
	// all: the account is not disabled for it.
	states := &stateHost{Host: p.Host()}
	p.acct.SetHost(states)
	beside := func() (errs []error) {
		_, testErr := p.BuildTestRequest(t.Context(), &pluginv1.BuildTestRequestRequest{Account: acc})
		_, quotaErr := p.BuildQuotaRequest(t.Context(), &pluginv1.BuildQuotaRequestRequest{Account: acc})
		return []error{testErr, quotaErr}
	}
	for i, err := range beside() {
		if status.Code(err) != codes.FailedPrecondition || !strings.Contains(err.Error(), "Codex Hub") || strings.Contains(err.Error(), "hidden") {
			t.Errorf("request %d: %v", i, err)
		}
	}
	if states.changes != 0 {
		t.Errorf("the account's state was changed %d times", states.changes)
	}
	p.acct.SetHost(states.Host)
	issues := func() string {
		r := h.Do(http.MethodPost, subhubclient.IssueSummaryRoutePath, nil, map[string]any{"account_ids": []int64{7, 8}})
		return gjson.GetBytes(r.GetBody(), "data.accounts.7.code").Str
	}
	if code := issues(); code != subhubclient.CodeProxySyncRejected {
		t.Errorf("issue = %q", code)
	}
	hub.on("/api/v1/accounts/70", replyHub(http.StatusOK, `{"data":{"account_id":70}}`))
	proxyChanged(2)
	in := &pluginv1.ExecuteRequest{Account: acc, Meta: &pluginv1.RequestMeta{Protocol: ProtocolResponses, Model: "gpt-6.3"}, Body: []byte(`{"input":"hi"}`)}
	if _, err := p.BuildUpstream(t.Context(), in); err != nil {
		t.Errorf("still held back: %v", err)
	}
	for i, err := range beside() {
		if err != nil {
			t.Errorf("request %d still held back: %v", i, err)
		}
	}
	if code := issues(); code != "" {
		t.Errorf("issue left = %q", code)
	}
}

// The console's proxy test goes to codex-hub with the proxy of its ticket, or the saved one.
func TestProxyTestAsksTheHub(t *testing.T) {
	hub := newFakeHubServer(t)
	p := newTestPlugin(hub.srv.URL)
	h := startPlugin(t, p)
	h.Host.Accounts = map[int64]*pluginv1.Account{7: {
		Id: 7, Type: TypeOAuth, CredentialsJson: `{"account_api_key":"cxh_ak_7"}`,
		Proxy: &pluginv1.AccountProxy{Protocol: "socks5h", Host: "203.0.113.7", Port: 1080, Username: "u", Password: "hidden"},
	}, 8: {Id: 8, Type: TypeOAuth, CredentialsJson: `{"account_api_key":"cxh_ak_8"}`}}
	hub.on(subhubclient.HubProxiesTestPath, replyHub(http.StatusOK,
		`{"data":{"ok":true,"verdict":"reachable","helper":"sub2api-codex-cli","status_code":401,"latency_ms":12,"proxy_display":"socks5h://u:hidden@203.0.113.7:1080"}}`))
	reached := func(name, proxyURL string, r *pluginv1.HTTPResponse) {
		t.Helper()
		data := gjson.GetBytes(r.GetBody(), "data")
		if r.GetStatus() != http.StatusOK || !data.Get("ok").Bool() || data.Get("helper").Str != "sub2api-codex-cli" || strings.Contains(data.Raw, "hidden") {
			t.Errorf("%s = %d %s", name, r.GetStatus(), r.GetBody())
		}
		if got := gjson.Get(hub.lastBody(subhubclient.HubProxiesTestPath), "proxy_url").Str; got != proxyURL {
			t.Errorf("%s: the hub tested %q", name, got)
		}
	}
	reached("ticket", "http://127.0.0.1:8899", doWithProxyTicket(t, h, subhubclient.ProxyTestRoutePath, 8899, map[string]any{}))
	reached("saved", "socks5h://u:hidden@203.0.113.7:1080", h.Do(http.MethodPost, subhubclient.ProxyTestRoutePath, nil, map[string]any{"account_id": 7}))
	asked := hub.count(subhubclient.HubProxiesTestPath)
	for name, body := range map[string]map[string]any{"no proxy": {"account_id": 8}, "nothing": {}, "raw address": {"proxy_url": "http://h:1"}} {
		if r := h.Do(http.MethodPost, subhubclient.ProxyTestRoutePath, nil, body); r.GetStatus() != http.StatusBadRequest {
			t.Errorf("%s = %d %s", name, r.GetStatus(), r.GetBody())
		}
	}
	if r := h.DoAs(0, http.MethodPost, subhubclient.ProxyTestRoutePath, nil, map[string]any{"account_id": 7}); r.GetStatus() != http.StatusUnauthorized {
		t.Errorf("nobody signed in = %d", r.GetStatus())
	}
	if n := hub.count(subhubclient.HubProxiesTestPath); n != asked {
		t.Errorf("the hub was asked %d times more", n-asked)
	}
}

// A host that cannot tell what the caller may do refuses.
func TestAccountRoutesFailClosedWithoutScope(t *testing.T) {
	hub := newFakeHubServer(t)
	p := newTestPlugin(hub.srv.URL)
	h := startPlugin(t, p)
	h.Host.Accounts = map[int64]*pluginv1.Account{7: {Id: 7, Type: TypeOAuth, CredentialsJson: `{"account_api_key":"cxh_ak_7"}`}}
	p.acct.SetHost(clientlessHost{p.Host()})
	for _, path := range []string{AccountRemotePath, "/auth/codex/start", "/auth/device/start", KeyVerifyPath} {
		r := h.Do(http.MethodPost, path, nil, map[string]any{"account_id": 7, "account_api_key": "cxh_ak_7"})
		if r.GetStatus() < 400 {
			t.Errorf("%s = %d %s", path, r.GetStatus(), r.GetBody())
		}
	}
	if n := hub.count(subhubclient.HubAccountInfoPath); n != 0 {
		t.Errorf("the hub was asked %d times", n)
	}
}

// stateHost counts the changes of account states.
type stateHost struct {
	pluginsdk.Host
	changes int
}

type stateClient struct {
	pluginv1.HostServiceClient
	h *stateHost
}

func (h *stateHost) Client() pluginv1.HostServiceClient { return stateClient{h.Host.Client(), h} }

func (c stateClient) SetAccountAutomaticState(ctx context.Context, in *pluginv1.SetAccountAutomaticStateRequest, opts ...grpc.CallOption) (*pluginv1.SetAccountAutomaticStateResponse, error) {
	c.h.changes++
	return c.HostServiceClient.SetAccountAutomaticState(ctx, in, opts...)
}

type clientlessHost struct{ pluginsdk.Host }

func (clientlessHost) Client() pluginv1.HostServiceClient { return nil }

// Credentials whose key the hub could not be asked about are not saved.
func TestUnverifiedCredentialsAreRefused(t *testing.T) {
	p := newTestPlugin(defaultHubURL)
	h := startPlugin(t, p)
	h.Host.SendPluginRequestFunc = func(context.Context, *pluginv1.SendPluginRequestRequest) (*pluginv1.ExecutionHTTPResponse, error) {
		return nil, status.Error(codes.Unimplemented, "not supported")
	}
	r, err := p.ValidateCredentials(t.Context(), &pluginv1.ValidateCredentialsRequest{
		AccountType: TypeOAuth, CredentialsJson: `{"account_api_key":"cxh_ak_7","remote_account_id":99}`,
	})
	if err != nil || len(r.GetErrors()) == 0 {
		t.Errorf("answer = %v, %v", r, err)
	}
}
