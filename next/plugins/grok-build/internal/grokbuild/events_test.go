package grokbuild

import (
	"context"
	"encoding/json"
	"slices"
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

const accountCall = " /api/v1/accounts/12"

func event(id int64, typ string, account int64, changed ...string) *pluginv1.Event {
	raw, _ := json.Marshal(map[string]any{"plugin_key": "grok_build", "account_id": account, "changed_fields": changed})
	return &pluginv1.Event{Id: id, Type: typ, PayloadJson: string(raw)}
}

func (h *harness) events(evs ...*pluginv1.Event) (int64, error) {
	out, err := h.p.OnEvents(context.Background(), &pluginv1.OnEventsRequest{Events: evs})
	return out.GetAckedThroughId(), err
}

func TestEventsReachTheHub(t *testing.T) {
	h := start(t, nil)
	h.hub.on("PATCH"+accountCall, ok(selfData))
	h.hub.on("DELETE"+accountCall, ok(`{}`))
	acc := h.account(7, thinCreds, `{}`)
	acc.Proxy = &pluginv1.AccountProxy{Protocol: "http", Host: "10.0.0.1", Port: 80}
	if acked, err := h.events(event(1, subhubclient.EventAccountCreated, 7)); err != nil || acked != 1 {
		t.Fatal(acked, err)
	}
	call := h.hub.last("PATCH" + accountCall)
	wantJSON(t, call.GetBody(), `{"name":"acct","proxy_url":"http://10.0.0.1:80"}`)
	if got := call.GetHeaders()[HubIdentity.HeaderVerifyKeyHash()]; got != subhubclient.NormalizeKeyHash(testAcctKey) {
		t.Errorf("key hash = %q", got)
	}
	// Whether an account is in use is the core's alone.
	before := len(h.hub.names())
	if _, err := h.events(event(2, subhubclient.EventAccountUpdated, 7, "status")); err != nil || len(h.hub.names()) != before {
		t.Errorf("a status change reached the hub: %v %v", h.hub.names(), err)
	}
	if _, err := h.events(event(3, subhubclient.EventAccountDeleted, 7)); err != nil {
		t.Fatal(err)
	}
	h.hub.last("DELETE" + accountCall)
	if _, found, _ := h.p.hub.Bindings.Load(t.Context(), 7); found {
		t.Error("the binding outlived the account")
	}
}

// Saving a form with the tokens of an old account imports it without its name
// and proxy: the event of the save brings them.
func TestNewCredentialsBringNameAndProxy(t *testing.T) {
	h := start(t, nil)
	h.hub.on("PATCH"+accountCall, ok(selfData))
	acc := h.account(7, thinCreds, `{}`)
	acc.Proxy = &pluginv1.AccountProxy{Protocol: "http", Host: "10.0.0.1", Port: 80}
	acc.Properties = &pluginv1.AccountProperties{Status: "auto_disabled"}
	h.p.hub.Gate.RecordCooldown(t.Context(), 7, "grok-4.6", testNow.AddDate(100, 0, 0), "used up")
	if err := h.p.hub.Issues.SaveIssue(t.Context(), 7, subhubclient.AccountIssue{Code: subhubclient.CodeAccountBanned, AppealURL: "https://x.ai/appeal"}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.events(event(1, subhubclient.EventAccountUpdated, 7, "credentials")); err != nil {
		t.Fatal(err)
	}
	wantJSON(t, h.hub.last("PATCH"+accountCall).GetBody(), `{"name":"acct","proxy_url":"http://10.0.0.1:80"}`)
	if blocked, _, _ := h.p.hub.Gate.Check(t.Context(), 7, "grok-4.6", 0); blocked {
		t.Error("the cooldown of the former credentials is still there")
	}
	if _, found, _ := h.p.hub.Issues.GetIssue(t.Context(), 7); found {
		t.Error("the issue of the former credentials is still there")
	}
}

// recordingClient records which automatic disables the plugin lifts.
type recordingClient struct {
	pluginv1.HostServiceClient
	lifted []string
}

func (c *recordingClient) SetAccountAutomaticState(_ context.Context, in *pluginv1.SetAccountAutomaticStateRequest, _ ...grpc.CallOption) (*pluginv1.SetAccountAutomaticStateResponse, error) {
	c.lifted = append(c.lifted, in.GetState().GetClearReasonPrefix())
	return &pluginv1.SetAccountAutomaticStateResponse{}, nil
}

type recordingHost struct {
	pluginsdk.Host
	client *recordingClient
}

func (h recordingHost) Client() pluginv1.HostServiceClient { return h.client }

func TestNewCredentialsLiftWhatTheOldOnesRanInto(t *testing.T) {
	h := start(t, nil)
	h.account(7, thinCreds, `{}`)
	h.hub.on("PATCH"+accountCall, ok(selfData))
	rec := &recordingClient{HostServiceClient: h.p.host().Client()}
	h.p.hub.SetHost(recordingHost{h.p.host(), rec})
	update := event(1, subhubclient.EventAccountUpdated, 7, "credentials")
	if _, err := h.events(update); err != nil || len(rec.lifted) != 0 {
		t.Fatalf("an account in use was touched: %v %v", rec.lifted, err)
	}
	h.Host.Accounts[7].Properties = &pluginv1.AccountProperties{Status: "auto_disabled"}
	if _, err := h.events(update); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(rec.lifted, subhubclient.ReasonAuthRejected) || !slices.Contains(rec.lifted, legacyQuotaReason) || slices.Contains(rec.lifted, subhubclient.ReasonAccountQuota) {
		t.Errorf("lifted = %q", rec.lifted)
	}
}

func TestEventsWaitForTheHub(t *testing.T) {
	h := start(t, nil)
	h.account(7, thinCreds, `{}`)
	h.hub.on("PATCH"+accountCall, refused(503, "upstream_unavailable"))
	if acked, err := h.events(event(1, "other", 7), event(2, subhubclient.EventAccountCreated, 7)); err != nil || acked != 1 {
		t.Fatal(acked, err)
	}
	if _, err := h.events(event(2, subhubclient.EventAccountCreated, 7)); err == nil {
		t.Fatal("an event the hub did not take was acknowledged")
	}
}

func TestClassifyAndModelAvailability(t *testing.T) {
	h := start(t, nil)
	classify := func(status int32, body string) *pluginv1.ClassifyErrorResponse {
		out, err := h.p.ClassifyError(t.Context(), &pluginv1.ClassifyErrorRequest{
			Account: &pluginv1.Account{Id: 7, Type: TypeOAuth}, Status: status, BodyPrefix: []byte(body),
			Meta: &pluginv1.RequestMeta{Model: "grok-4.6"}, Headers: map[string]string{"retry-after": "120"},
		})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	quota := classify(429, `{"error":{"code":"account_quota_exhausted","message":"no credits"}}`)
	if quota.GetAutomaticState().GetUntilUnix() != testNow.Unix()+120 {
		t.Errorf("quota = %v", quota)
	}
	// A usage back under 100 % must lift exactly what the classifier wrote.
	usage, err := h.p.ParseQuotaResponse(t.Context(), &pluginv1.ParseQuotaResponseRequest{
		Account: h.account(7, thinCreds, `{}`), Status: 200, Body: []byte(`{"code":0,"data":{"usage_percent":12}}`),
	})
	prefix := usage.GetAutomaticState().GetClearReasonPrefix()
	if err != nil || prefix == "" || !strings.HasPrefix(quota.GetAutomaticState().GetReason(), prefix) {
		t.Errorf("the reason %q does not start with the prefix lifted, %q (%v)", quota.GetAutomaticState().GetReason(), prefix, err)
	}
	banned := classify(403, `{"error":{"code":"account_banned","message":"banned"}}`)
	if banned.GetAutomaticState().GetAction() != pluginv1.AccountAutomaticState_ACTION_DISABLE {
		t.Errorf("banned = %v", banned)
	}
	h.p.hub.Gate.RecordCooldown(t.Context(), 7, "grok-4.6", testNow.AddDate(100, 0, 0), "used up")
	out, err := h.p.CheckModelAvailability(t.Context(), &pluginv1.CheckModelAvailabilityRequest{NowUnix: testNow.Unix(), Candidates: []*pluginv1.ModelAvailabilityCandidate{
		{AccountId: 7, Model: "grok-4.6"}, {AccountId: 7, Model: "grok-4.5"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	var states []pluginv1.ModelAvailability_State
	for _, r := range out.GetResults() {
		states = append(states, r.GetState())
	}
	if !slices.Equal(states, []pluginv1.ModelAvailability_State{pluginv1.ModelAvailability_UNAVAILABLE, pluginv1.ModelAvailability_AVAILABLE}) {
		t.Errorf("states = %v", states)
	}
}

const usageCall = "GET /api/v1/account/usage"

func TestQuota(t *testing.T) {
	h := start(t, nil)
	acc := h.account(7, thinCreds, `{}`)
	req, err := h.p.BuildQuotaRequest(t.Context(), &pluginv1.BuildQuotaRequestRequest{Account: acc})
	if err != nil || req.GetUrl() != testHubURL+"/api/v1/account/usage" || req.GetHeaders()["authorization"] != "Bearer "+testAcctKey {
		t.Fatalf("request = %v, %v", req, err)
	}
	const (
		clear     = pluginv1.AccountAutomaticState_ACTION_CLEAR
		transient = pluginv1.QuotaResult_ERROR_TYPE_TRANSIENT
		rejected  = pluginv1.QuotaResult_ERROR_TYPE_AUTH_REJECTED
	)
	for name, tc := range map[string]struct {
		reply   hubReply
		key     string
		percent float64
		resets  int64
		lifts   bool
		err     pluginv1.QuotaResult_ErrorType
	}{
		"credits":         {reply: ok(`{"config":{"creditUsagePercent":42.5,"currentPeriod":{"type":"PERIOD_TYPE_WEEKLY","end":"2027-01-20T00:00:00Z"}}}`), key: "weekly", percent: 42.5, resets: 1800403200, lifts: true},
		"wrapped credits": {reply: ok(`{"config":{"config":{"creditUsagePercent":{"val":100},"currentPeriod":{"type":"monthly"}}}}`), key: "monthly", percent: 100},
		"zero as cent":    {reply: ok(`{"config":{"creditUsagePercent":{},"currentPeriod":{"type":"odd","end":1800000500}}}`), key: "period", resets: 1800000500, lifts: true},
		"top level":       {reply: ok(`{"usage_percent":7,"period_type":"daily","period_end":"1800000500000"}`), key: "daily", percent: 7, resets: 1800000500, lifts: true},
		"xai rejected":    {reply: ok(`{"weekly_status_code":401}`), err: rejected},
		"xai away":        {reply: ok(`{"weekly_status_code":503}`), err: transient},
		// The month alone says nothing about the credits.
		"month but rejected": {reply: ok(`{"weekly_status_code":401,"monthly_status_code":200,"billing":{"config":{"billingPeriodEnd":"2027-02-01"}},"period_end":"2027-02-01"}`), err: rejected},
		"month but away":     {reply: ok(`{"weekly_status_code":503,"monthly_status_code":200,"usage_percent":0,"period_end":"2027-02-01"}`), err: transient},
		"nothing":            {reply: ok(`{}`), err: transient},
		"key rejected":       {reply: refused(401, "invalid_api_key"), err: rejected},
		"hub away":           {reply: hubReply{status: 0}, err: transient},
	} {
		res, err := h.p.ParseQuotaResponse(t.Context(), &pluginv1.ParseQuotaResponseRequest{Account: acc, Status: tc.reply.status, Body: []byte(tc.reply.body)})
		if err != nil || res.GetErrorType() != tc.err {
			t.Errorf("%s: %v %v", name, res, err)
			continue
		}
		if tc.err != 0 {
			if res.GetErrorMessage() == "" || res.GetAutomaticState() != nil {
				t.Errorf("%s: %v", name, res)
			}
			continue
		}
		w := res.GetWindows()[0]
		if w.GetKey() != tc.key || w.GetUtilization() != tc.percent || w.GetResetsAtUnix() != tc.resets || len(res.GetWindows()) != 4 {
			t.Errorf("%s: windows = %v", name, res.GetWindows())
		}
		if lifts := res.GetAutomaticState().GetAction() == clear; lifts != tc.lifts {
			t.Errorf("%s: lifts = %v", name, lifts)
		}
	}
}

func TestBillingProbe(t *testing.T) {
	h := start(t, nil)
	h.account(7, thinCreds, `{}`)
	h.account(8, legacyCreds, `{}`)
	h.hub.on(usageCall+"?include_monthly=true", ok(`{"weekly_status_code":200,"monthly_status_code":200,
		"config":{"creditUsagePercent":10,"prepaidBalance":{"val":1250},"currentPeriod":{"type":"weekly","start":"2027-01-13","end":"2027-01-20"}},
		"billing":{"config":{"monthlyLimit":{"val":15000},"used":{},"billingPeriodEnd":"2027-02-01"}}}`))
	got := data(t, h.post("/billing/probe", "", map[string]any{"account_id": 7}))
	wantJSON(t, []byte(got.Raw), `{"weekly_status_code":200,"monthly_status_code":200,"usage_percent":10,"prepaid_balance_cents":1250,"period_type":"weekly","period_start":"2027-01-13","period_end":"2027-01-20","monthly_limit_cents":15000,"used_cents":0,"plan":"SuperGrok"}`)
	h.hub.on(usageCall+"?include_monthly=true", ok(`{"usage_percent":3,"plan_type":"supergrok_heavy","monthly_used_cents":5}`))
	wantJSON(t, []byte(data(t, h.post("/billing/probe", "", map[string]any{"account_id": 7})).Raw), `{"usage_percent":3,"plan":"supergrok_heavy","used_cents":5}`)
	h.hub.on(usageCall+"?include_monthly=true", ok(`{"weekly_status_code":503,"monthly_status_code":200,"billing":{"config":{"used":{"val":5},"billingPeriodStart":"2027-01-01","billingPeriodEnd":"2027-02-01"}}}`))
	wantJSON(t, []byte(data(t, h.post("/billing/probe", "", map[string]any{"account_id": 7})).Raw), `{"weekly_status_code":503,"monthly_status_code":200,"used_cents":5}`)
	wantStatus(t, h.post("/billing/probe", "", map[string]any{"account_id": 8}), 400, "account_not_migrated")
	if gjson.GetBytes(h.post("/billing/probe", "", nil).GetBody(), "error").Raw == "" {
		t.Error("a probe without an account passed")
	}
}

// While the hub refuses the account's proxy nothing is sent for it, and the
// next proxy the hub takes ends that.
func TestRefusedProxyHoldsRequestsBack(t *testing.T) {
	h := start(t, nil)
	acc := h.account(7, thinCreds, `{}`)
	acc.Proxy = &pluginv1.AccountProxy{Protocol: "http", Host: "10.0.0.1", Port: 80, Username: "u", Password: "hidden"}
	h.hub.on("PATCH"+accountCall, refused(422, "invalid_proxy"), ok(selfData))
	in := &pluginv1.ExecuteRequest{Account: acc, Meta: &pluginv1.RequestMeta{Protocol: ProtocolResponses, Model: "grok-4.6"}, Body: []byte(`{}`)}
	if _, err := h.p.BuildUpstream(t.Context(), in); err != nil {
		t.Fatal(err)
	}
	if acked, err := h.events(event(1, subhubclient.EventAccountUpdated, 7, "proxy_id")); err != nil || acked != 1 {
		t.Fatalf("a refused proxy holds up the events: %d, %v", acked, err)
	}
	// ExecuteDefault answers what BuildUpstream returned as a classification.
	out, err := pluginsdk.ExecuteDefault(t.Context(), h.p, in)
	if err != nil {
		t.Fatal(err)
	}
	c := out.GetClassification()
	if c.GetAction() != pluginv1.ClassifyErrorResponse_ACTION_FAILOVER || !c.GetLocalFailure() || strings.Contains(c.String(), "hidden") ||
		!strings.HasPrefix(c.GetAutomaticState().GetReason(), subhubclient.ReasonProxySyncRejected) || c.GetAutomaticState().GetDurationSeconds() == 0 {
		t.Errorf("classification %v", c)
	}
	avail, err := h.p.CheckModelAvailability(t.Context(), &pluginv1.CheckModelAvailabilityRequest{Candidates: []*pluginv1.ModelAvailabilityCandidate{{AccountId: 7, Model: "any"}}})
	if err != nil || avail.GetResults()[0].GetReason() != subhubclient.CodeProxySyncRejected {
		t.Errorf("availability %v, %v", avail, err)
	}
	issues := func() gjson.Result {
		return data(t, h.post(subhubclient.IssueSummaryRoutePath, "", map[string]any{"account_ids": []int64{7, 8}})).Get("accounts")
	}
	if got := issues(); got.Get("7.code").Str != subhubclient.CodeProxySyncRejected || got.Get("7.message").Str == "" || got.Get("7.detected_at_unix").Int() == 0 || got.Get("8").Exists() {
		t.Errorf("issues %s", got.Raw)
	}
	// Nor what is sent beside the requests: it would go through the previous proxy.
	beside := func() map[string]error {
		_, test := h.p.BuildTestRequest(t.Context(), &pluginv1.BuildTestRequestRequest{Account: acc})
		_, models := h.p.BuildModelsRequest(t.Context(), &pluginv1.BuildModelsRequestRequest{Account: acc})
		_, quota := h.p.BuildQuotaRequest(t.Context(), &pluginv1.BuildQuotaRequestRequest{Account: acc})
		return map[string]error{"test": test, "models": models, "quota": quota}
	}
	sent := len(h.hub.names())
	for name, err := range beside() {
		if status.Code(err) != codes.FailedPrecondition || strings.Contains(err.Error(), "hidden") {
			t.Errorf("%s with a refused proxy: %v", name, err)
		}
	}
	probe := map[string]any{"account_id": 7}
	wantStatus(t, h.post("/billing/probe", "", probe), 409, subhubclient.CodeProxySyncRejected)
	if got := h.hub.names(); len(got) != sent {
		t.Errorf("sent with a refused proxy: %v", got[sent:])
	}
	if _, err := h.events(event(2, subhubclient.EventAccountUpdated, 7, "credentials")); err != nil {
		t.Fatal(err)
	}
	for name, err := range beside() {
		if err != nil {
			t.Errorf("%s still held back: %v", name, err)
		}
	}
	h.hub.on(usageCall+"?include_monthly=true", ok(`{"usage_percent":3}`))
	data(t, h.post("/billing/probe", "", probe))
	if _, err := h.p.BuildUpstream(t.Context(), in); err != nil {
		t.Errorf("still held back: %v", err)
	}
	if got := issues(); got.Raw != "{}" {
		t.Errorf("issues left %s", got.Raw)
	}
}
