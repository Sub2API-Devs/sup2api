package codex

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/tidwall/gjson"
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
	if code := issues(); code != "" {
		t.Errorf("issue left = %q", code)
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
