package grokbuild

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	"google.golang.org/grpc"
)

const quotaTestToken = "at-quota-secret"

func quotaAccount(id int64, typ string) *pluginv1.Account {
	return &pluginv1.Account{
		Id:              id,
		Type:            typ,
		CredentialsJson: `{"access_token":"` + quotaTestToken + `","user_id":"u-9"}`,
	}
}

// quotaPlugin is a plugin with the fake host (KV) and its clock fixed at now.
func quotaPlugin(t *testing.T, now time.Time) *Plugin {
	t.Helper()
	p, _ := startTestPlugin(t, Endpoints{Auth: "https://auth.x.ai", Accounts: "https://accounts.x.ai", CLIBase: DefaultCLIBaseURL})
	p.fixedNowUnixNano.Store(now.UnixNano())
	return p
}

func TestBuildQuotaRequest(t *testing.T) {
	p, err := New(nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, typ := range []string{TypeOAuth, TypeDevice, TypeSSO} {
		req, err := p.BuildQuotaRequest(context.Background(), &pluginv1.BuildQuotaRequestRequest{Account: quotaAccount(5, typ)})
		if err != nil {
			t.Fatalf("%s: %v", typ, err)
		}
		if req.GetMethod() != http.MethodGet || req.GetUrl() != DefaultCLIBaseURL+"/billing?format=credits" {
			t.Fatalf("%s: request = %s %s", typ, req.GetMethod(), req.GetUrl())
		}
		h := req.GetHeaders()
		if h["authorization"] != "Bearer "+quotaTestToken || h["x-userid"] != "u-9" || h["accept"] != "application/json" ||
			h["x-grok-client-version"] != OfficialCLIVersion || h["x-xai-token-auth"] != OfficialTokenAuth || h["user-agent"] == "" {
			t.Fatalf("%s: headers = %v", typ, h)
		}
	}
	// The account's own base URL (api.x.ai): no cli-chat-proxy headers.
	acc := quotaAccount(6, TypeOAuth)
	acc.SettingsJson = `{"base_url":"https://api.x.ai/v1"}`
	req, err := p.BuildQuotaRequest(context.Background(), &pluginv1.BuildQuotaRequestRequest{Account: acc})
	if err != nil || req.GetUrl() != "https://api.x.ai/v1/billing?format=credits" || req.GetHeaders()["x-xai-token-auth"] != "" {
		t.Fatalf("api.x.ai request = %+v, %v", req, err)
	}
	// No token, unknown type.
	if _, err := p.BuildQuotaRequest(context.Background(), &pluginv1.BuildQuotaRequestRequest{Account: &pluginv1.Account{Id: 1, Type: TypeOAuth, CredentialsJson: `{}`}}); err == nil {
		t.Fatal("no access_token: want an error")
	}
	if _, err := p.BuildQuotaRequest(context.Background(), &pluginv1.BuildQuotaRequestRequest{Account: &pluginv1.Account{Id: 1, Type: "other", CredentialsJson: `{"access_token":"x"}`}}); err == nil {
		t.Fatal("unknown type: want an error")
	}
}

func TestParseQuotaResponse(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	end := now.Add(72 * time.Hour)
	p := quotaPlugin(t, now)
	ctx := context.Background()
	parse := func(id int64, st int32, body string) *pluginv1.QuotaResult {
		t.Helper()
		res, err := p.ParseQuotaResponse(ctx, &pluginv1.ParseQuotaResponseRequest{Account: quotaAccount(id, TypeOAuth), Status: st, Body: []byte(body)})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	clears := func(res *pluginv1.QuotaResult) bool {
		st := res.GetAutomaticState()
		if st == nil {
			return false
		}
		if st.GetAction() != pluginv1.AccountAutomaticState_ACTION_CLEAR || st.GetClearReasonPrefix() != usageLimitReason || st.GetRelease() != nil {
			t.Fatalf("automatic_state = %+v", st)
		}
		return true
	}

	// Weekly period, RFC 3339 end: one window, the period end kept, the hold lifted.
	res := parse(11, 200, `{"config":{"creditUsagePercent":24.5,"currentPeriod":{"type":"weekly","start":"2026-11-23T00:00:00Z","end":"`+end.Format(time.RFC3339)+`"}}}`)
	if len(res.GetWindows()) != 1 || res.GetErrorType() != pluginv1.QuotaResult_ERROR_TYPE_UNSPECIFIED {
		t.Fatalf("result = %+v", res)
	}
	w := res.GetWindows()[0]
	if w.GetKey() != "weekly" || w.GetUtilization() != 24.5 || w.GetUtilizationUnknown() || w.GetResetsAtUnix() != end.Unix() {
		t.Fatalf("window = %+v", w)
	}
	if !clears(res) {
		t.Fatal("usage under 100 %: want the usage-limit CLEAR")
	}
	if got, ok := p.storedPeriodEnd(ctx, 11, now); !ok || !got.Equal(end) {
		t.Fatalf("stored period end = %v %v, want %v", got, ok, end)
	}

	// Over 100 %, proto enum type, date-only end, Cent-encoded percent: no CLEAR.
	res = parse(12, 200, `{"config":{"creditUsagePercent":{"val":"130"},"currentPeriod":{"type":"PERIOD_TYPE_MONTHLY","end":"2030-01-01"}}}`)
	w = res.GetWindows()[0]
	if w.GetKey() != "monthly" || w.GetUtilization() != 130 || w.GetResetsAtUnix() != time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC).Unix() || clears(res) {
		t.Fatalf("over 100 %%: %+v", res)
	}
	// Exactly 100 %: still used up.
	if res := parse(13, 200, `{"config":{"creditUsagePercent":100,"currentPeriod":{"type":"weekly"}}}`); clears(res) {
		t.Fatal("100 %: no CLEAR")
	}

	// Missing fields: unknown usage, no reset, unknown type -> "period", no CLEAR, nothing stored.
	res = parse(14, 200, `{"config":{"prepaidBalance":{"val":5}}}`)
	w = res.GetWindows()[0]
	if w.GetKey() != "period" || !w.GetUtilizationUnknown() || w.GetUtilization() != 0 || w.GetResetsAtUnix() != 0 || clears(res) {
		t.Fatalf("missing fields: %+v", res)
	}
	if _, ok := p.storedPeriodEnd(ctx, 14, now); ok {
		t.Fatal("no period end: nothing stored")
	}
	// Unix seconds / milliseconds ends; a null end is unknown.
	if w := parse(15, 200, `{"config":{"creditUsagePercent":1,"currentPeriod":{"type":"daily","end":`+strconv.FormatInt(end.UnixMilli(), 10)+`}}}`).GetWindows()[0]; w.GetKey() != "daily" || w.GetResetsAtUnix() != end.Unix() {
		t.Fatalf("millisecond end: %+v", w)
	}
	if w := parse(16, 200, `{"config":{"creditUsagePercent":1,"currentPeriod":{"type":"weekly","end":null}}}`).GetWindows()[0]; w.GetResetsAtUnix() != 0 {
		t.Fatalf("null end: %+v", w)
	}
	// A past end is shown but not kept for ClassifyError.
	past := now.Add(-time.Hour)
	if w := parse(17, 200, `{"config":{"creditUsagePercent":5,"currentPeriod":{"type":"weekly","end":"`+past.Format(time.RFC3339)+`"}}}`).GetWindows()[0]; w.GetResetsAtUnix() != past.Unix() {
		t.Fatalf("past end: %+v", w)
	}
	if _, ok := p.storedPeriodEnd(ctx, 17, now); ok {
		t.Fatal("past end: nothing stored")
	}

	// Failures: an error type, no windows, no state change, the token redacted.
	for _, tc := range []struct {
		st   int32
		body string
		want pluginv1.QuotaResult_ErrorType
	}{
		{401, `{"error":"bad token ` + quotaTestToken + `"}`, pluginv1.QuotaResult_ERROR_TYPE_AUTH_REJECTED},
		{403, `{"error":"forbidden"}`, pluginv1.QuotaResult_ERROR_TYPE_AUTH_REJECTED},
		{500, `oops ` + quotaTestToken, pluginv1.QuotaResult_ERROR_TYPE_TRANSIENT},
		{0, ``, pluginv1.QuotaResult_ERROR_TYPE_TRANSIENT},
		{200, `not json`, pluginv1.QuotaResult_ERROR_TYPE_TRANSIENT},
		{200, `{"other":1}`, pluginv1.QuotaResult_ERROR_TYPE_TRANSIENT},
	} {
		res := parse(18, tc.st, tc.body)
		if res.GetErrorType() != tc.want || len(res.GetWindows()) != 0 || res.GetAutomaticState() != nil ||
			res.GetErrorMessage() == "" || strings.Contains(res.GetErrorMessage(), quotaTestToken) {
			t.Fatalf("status %d %q: %+v", tc.st, tc.body, res)
		}
	}
	if _, ok := p.storedPeriodEnd(ctx, 18, now); ok {
		t.Fatal("failed queries store nothing")
	}
}

// usageLimitCases are the used-up answers ClassifyError holds until the period end.
var usageLimitCases = []struct {
	name   string
	status int32
	body   string
}{
	{"402", http.StatusPaymentRequired, `{"error":{"message":"Payment required"}}`},
	{"403 spending limit", http.StatusForbidden, `{"error":{"code":"personal-team-blocked:spending-limit","message":"blocked"}}`},
	{"429 out of credits", http.StatusTooManyRequests, `{"error":"Team ran out of credits [WKE=personal-team-blocked:spending-limit]"}`},
}

func TestClassifyUsageLimitUntilPeriodEnd(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	ctx := context.Background()
	p := quotaPlugin(t, now)
	classifyErr := func(id int64, st int32, headers map[string]string, body string) *pluginv1.ClassifyErrorResponse {
		t.Helper()
		resp, err := p.ClassifyError(ctx, &pluginv1.ClassifyErrorRequest{Account: quotaAccount(id, TypeOAuth), Status: st, Headers: headers, BodyPrefix: []byte(body)})
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	held := func(name string, resp *pluginv1.ClassifyErrorResponse, until time.Time, src string) {
		t.Helper()
		st := resp.GetAutomaticState()
		if resp.GetAction() != pluginv1.ClassifyErrorResponse_ACTION_FAILOVER ||
			resp.GetAccountEffect() != pluginv1.ClassifyErrorResponse_ACCOUNT_EFFECT_COOLDOWN ||
			resp.GetCooldownUntilUnix() != until.Unix() ||
			st.GetAction() != pluginv1.AccountAutomaticState_ACTION_DISABLE || st.GetUntilUnix() != until.Unix() ||
			!strings.HasPrefix(resp.GetReason(), usageLimitReason+" until "+until.Format(time.RFC3339)+" ("+src) ||
			st.GetReason() != resp.GetReason() {
			t.Fatalf("%s: want held until %v (%s), got %+v", name, until, src, resp)
		}
	}

	// 1. Nothing known: the 15-minute hold, no disable, the shared prefix.
	for _, c := range usageLimitCases {
		resp := classifyErr(21, c.status, nil, c.body)
		if resp.GetAccountEffect() != pluginv1.ClassifyErrorResponse_ACCOUNT_EFFECT_COOLDOWN || resp.GetCooldownUntilUnix() != now.Add(billingCooldown).Unix() ||
			resp.GetAutomaticState() != nil || !strings.HasPrefix(resp.GetReason(), usageLimitReason+" (") {
			t.Fatalf("%s fallback: %+v", c.name, resp)
		}
	}

	// 2. The last credits query's period end.
	end := now.Add(4 * 24 * time.Hour)
	p.storePeriodEnd(ctx, 22, end, now)
	for _, c := range usageLimitCases {
		held(c.name+" stored", classifyErr(22, c.status, nil, c.body), end, "billing period end")
	}

	// 3. A reset in the error body wins over the stored end; a short
	// Retry-After never cuts the stored period end; without a stored end the
	// Retry-After applies.
	bodyReset := now.Add(36 * time.Hour)
	resp := classifyErr(22, http.StatusTooManyRequests, nil, `{"error":{"code":"out_of_credits","message":"out of credits","reset_at":"`+bodyReset.Format(time.RFC3339)+`"}}`)
	held("body reset", resp, bodyReset, "error response")
	if resp.GetClientErrorCode() != "out_of_credits" {
		t.Fatalf("client error code = %q", resp.GetClientErrorCode())
	}
	held("short retry-after, stored end", classifyErr(22, http.StatusTooManyRequests, map[string]string{"Retry-After": "60"}, `{"error":"Team ran out of credits"}`), end, "billing period end")
	held("retry-after, no stored end", classifyErr(25, http.StatusPaymentRequired, map[string]string{"Retry-After": "7200"}, `{"error":"payment required"}`), now.Add(2*time.Hour), "retry-after")
	held("body beats retry-after", classifyErr(25, http.StatusPaymentRequired, map[string]string{"Retry-After": "60"}, `{"period_end":"`+bodyReset.Format(time.RFC3339)+`"}`), bodyReset, "error response")
	// A reset already past is ignored (the stored end applies).
	held("past body reset", classifyErr(22, http.StatusPaymentRequired, nil, `{"reset_at":`+strconv.FormatInt(now.Add(-time.Minute).Unix(), 10)+`}`), end, "billing period end")

	// 4. Bounded by 31 days, from any source.
	far := now.Add(90 * 24 * time.Hour)
	held("capped body", classifyErr(23, http.StatusPaymentRequired, nil, `{"error":{"resets_at":"`+far.Format(time.RFC3339)+`"}}`), now.Add(maxUsageLimitHold), "error response")
	p.storePeriodEnd(ctx, 24, far, now)
	held("capped stored", classifyErr(24, http.StatusPaymentRequired, nil, `{}`), now.Add(maxUsageLimitHold), "billing period end")

	// 5. Not usage limits: unchanged (and no KV read needed).
	if r := classifyErr(22, http.StatusTooManyRequests, map[string]string{"retry-after": "30"}, `{"error":"slow down"}`); r.GetAutomaticState() != nil ||
		r.GetCooldownUntilUnix() != now.Add(30*time.Second).Unix() || strings.HasPrefix(r.GetReason(), usageLimitReason) {
		t.Fatalf("plain 429: %+v", r)
	}
	if r := classifyErr(22, http.StatusForbidden, nil, `{"error":{"code":"account_suspended","message":"spending limit"}}`); r.GetAccountEffect() != pluginv1.ClassifyErrorResponse_ACCOUNT_EFFECT_DISABLE || r.GetAutomaticState() != nil {
		t.Fatalf("suspended 403: %+v", r)
	}
	if r := classifyErr(22, http.StatusForbidden, nil, `{"error":"content policy"}`); r.GetAction() != pluginv1.ClassifyErrorResponse_ACTION_RETURN_TO_CLIENT || r.GetAutomaticState() != nil {
		t.Fatalf("policy 403: %+v", r)
	}
}

// The CLEAR of a recovered usage names exactly the prefix every usage-limit
// reason starts with, and no other reason of the plugin.
func TestUsageLimitClearPrefixMatchesOnlyItsReasons(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	p := quotaPlugin(t, now)
	ctx := context.Background()
	p.storePeriodEnd(ctx, 31, now.Add(time.Hour), now)
	res, err := p.ParseQuotaResponse(ctx, &pluginv1.ParseQuotaResponseRequest{Account: quotaAccount(31, TypeOAuth), Status: 200, Body: []byte(`{"config":{"creditUsagePercent":3}}`)})
	if err != nil {
		t.Fatal(err)
	}
	prefix := res.GetAutomaticState().GetClearReasonPrefix()
	for _, id := range []int64{31, 32} { // stored end, fallback
		for _, c := range usageLimitCases {
			resp, _ := p.ClassifyError(ctx, &pluginv1.ClassifyErrorRequest{Account: quotaAccount(id, TypeOAuth), Status: c.status, BodyPrefix: []byte(c.body)})
			if !strings.HasPrefix(resp.GetReason(), prefix) {
				t.Fatalf("%s (account %d): reason %q does not start with %q", c.name, id, resp.GetReason(), prefix)
			}
		}
	}
	for _, other := range []struct {
		st   int32
		body string
	}{
		{http.StatusUnauthorized, `{"error":"expired"}`},
		{http.StatusForbidden, `{"error":{"code":"account_suspended"}}`},
		{http.StatusUpgradeRequired, `{}`},
		{http.StatusTooManyRequests, `{"error":"slow down"}`},
		{http.StatusBadGateway, `{}`},
	} {
		resp, _ := p.ClassifyError(ctx, &pluginv1.ClassifyErrorRequest{Account: quotaAccount(31, TypeOAuth), Status: other.st, BodyPrefix: []byte(other.body)})
		if strings.HasPrefix(resp.GetReason(), prefix) {
			t.Fatalf("status %d reason %q must not be cleared by the usage CLEAR", other.st, resp.GetReason())
		}
	}
}

func TestQuotaReaderThroughSDK(t *testing.T) {
	_, h := startTestPlugin(t, Endpoints{Auth: "https://auth.x.ai", Accounts: "https://accounts.x.ai", CLIBase: DefaultCLIBaseURL})
	ctx := context.Background()
	req, err := h.Platform.BuildQuotaRequest(ctx, &pluginv1.BuildQuotaRequestRequest{Account: quotaAccount(41, TypeDevice)})
	if err != nil || !strings.HasSuffix(req.GetUrl(), "/billing?format=credits") {
		t.Fatalf("BuildQuotaRequest = %+v, %v", req, err)
	}
	res, err := h.Platform.ParseQuotaResponse(ctx, &pluginv1.ParseQuotaResponseRequest{Account: quotaAccount(41, TypeDevice), Status: 200, Body: []byte(`{"config":{"creditUsagePercent":50,"currentPeriod":{"type":"weekly"}}}`)})
	if err != nil || len(res.GetWindows()) != 1 || res.GetWindows()[0].GetKey() != "weekly" {
		t.Fatalf("ParseQuotaResponse = %+v, %v", res, err)
	}
	var _ pluginsdk.QuotaReader = (*Plugin)(nil)
}

// probeHost answers SendAccountRequest (the fake host does not) and passes
// everything else to the fake host.
type probeHost struct {
	pluginsdk.Host
	send func(*pluginv1.SendAccountRequestRequest) *pluginv1.ExecutionHTTPResponse
}

func (h probeHost) Client() pluginv1.HostServiceClient {
	return probeClient{HostServiceClient: h.Host.Client(), send: h.send}
}

type probeClient struct {
	pluginv1.HostServiceClient
	send func(*pluginv1.SendAccountRequestRequest) *pluginv1.ExecutionHTTPResponse
}

func (c probeClient) SendAccountRequest(_ context.Context, in *pluginv1.SendAccountRequestRequest, _ ...grpc.CallOption) (*pluginv1.ExecutionHTTPResponse, error) {
	return c.send(in), nil
}

// The billing tab's probe remembers the period end for ClassifyError, and
// does not when the credits answer failed.
func TestBillingProbeStoresPeriodEnd(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	end := now.Add(5 * 24 * time.Hour)
	p, h := startTestPlugin(t, Endpoints{Auth: "https://auth.x.ai", Accounts: "https://accounts.x.ai", CLIBase: DefaultCLIBaseURL})
	p.fixedNowUnixNano.Store(now.UnixNano())
	h.Host.Accounts = map[int64]*pluginv1.Account{51: quotaAccount(51, TypeOAuth), 52: quotaAccount(52, TypeOAuth)}
	weeklyStatus := int32(200)
	var urls []string
	p.host = probeHost{Host: p.host, send: func(in *pluginv1.SendAccountRequestRequest) *pluginv1.ExecutionHTTPResponse {
		urls = append(urls, in.GetUrl())
		if in.GetHeaders()["x-userid"] != "u-9" || in.GetHeaders()["authorization"] != "Bearer "+quotaTestToken {
			t.Errorf("probe headers = %v", in.GetHeaders())
		}
		if strings.HasSuffix(in.GetUrl(), billingCreditsPath) {
			return &pluginv1.ExecutionHTTPResponse{Status: weeklyStatus, Body: []byte(`{"config":{"creditUsagePercent":100,"currentPeriod":{"type":"weekly","end":"` + end.Format(time.RFC3339) + `"}}}`)}
		}
		return &pluginv1.ExecutionHTTPResponse{Status: 200, Body: []byte(`{"config":{"monthlyLimit":15000,"used":100}}`)}
	}}
	ctx := context.Background()

	resp, err := p.handleBillingProbe(ctx, &pluginv1.HTTPRequest{Body: []byte(`{"account_id":51}`)})
	if err != nil || resp.GetStatus() != http.StatusOK {
		t.Fatalf("probe = %+v, %v", resp, err)
	}
	if len(urls) != 2 || urls[0] != DefaultCLIBaseURL+billingCreditsPath || urls[1] != DefaultCLIBaseURL+"/billing" {
		t.Fatalf("probe urls = %v", urls)
	}
	if got, ok := p.storedPeriodEnd(ctx, 51, now); !ok || !got.Equal(end) {
		t.Fatalf("stored period end = %v %v, want %v", got, ok, end)
	}
	// A used-up account is then held until that end even with a short Retry-After.
	cls, _ := p.ClassifyError(ctx, &pluginv1.ClassifyErrorRequest{Account: quotaAccount(51, TypeOAuth), Status: http.StatusPaymentRequired, Headers: map[string]string{"retry-after": "30"}, BodyPrefix: []byte(`{}`)})
	if cls.GetAutomaticState().GetUntilUnix() != end.Unix() {
		t.Fatalf("hold after probe = %+v", cls)
	}

	weeklyStatus = 500
	if resp, err := p.handleBillingProbe(ctx, &pluginv1.HTTPRequest{Body: []byte(`{"account_id":52}`)}); err != nil || resp.GetStatus() != http.StatusOK {
		t.Fatalf("probe = %+v, %v", resp, err)
	}
	if _, ok := p.storedPeriodEnd(ctx, 52, now); ok {
		t.Fatal("a failed credits answer stores nothing")
	}
}

// A query reports utilization_unknown for the window keys earlier queries of
// the account reported and this one does not, and only for those.
func TestParseQuotaResponseClearsStalePeriodWindows(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	p := quotaPlugin(t, now)
	ctx := context.Background()
	parse := func(body string) map[string]*pluginv1.QuotaWindow {
		t.Helper()
		res, err := p.ParseQuotaResponse(ctx, &pluginv1.ParseQuotaResponseRequest{Account: quotaAccount(61, TypeOAuth), Status: 200, Body: []byte(body)})
		if err != nil || res.GetErrorType() != pluginv1.QuotaResult_ERROR_TYPE_UNSPECIFIED {
			t.Fatalf("parse = %+v, %v", res, err)
		}
		out := map[string]*pluginv1.QuotaWindow{}
		for _, w := range res.GetWindows() {
			out[w.GetKey()] = w
		}
		return out
	}
	if w := parse(`{"config":{"creditUsagePercent":100,"currentPeriod":{"type":"weekly"}}}`); len(w) != 1 || w["weekly"].GetUtilization() != 100 {
		t.Fatalf("first query: %v", w)
	}
	w := parse(`{"config":{"creditUsagePercent":20,"currentPeriod":{"type":"monthly"}}}`)
	if len(w) != 2 || w["monthly"].GetUtilization() != 20 || !w["weekly"].GetUtilizationUnknown() || w["weekly"].GetUtilization() != 0 {
		t.Fatalf("period changed: %v", w)
	}
	w = parse(`{"config":{"creditUsagePercent":30,"currentPeriod":{"type":"weekly"}}}`)
	if len(w) != 2 || w["weekly"].GetUtilization() != 30 || !w["monthly"].GetUtilizationUnknown() {
		t.Fatalf("back to weekly: %v", w)
	}
	// A failed query reports nothing and keeps the remembered keys.
	if res, _ := p.ParseQuotaResponse(ctx, &pluginv1.ParseQuotaResponseRequest{Account: quotaAccount(61, TypeOAuth), Status: 500}); len(res.GetWindows()) != 0 {
		t.Fatalf("failed query: %+v", res)
	}
	if w := parse(`{"config":{"creditUsagePercent":1,"currentPeriod":{"type":"daily"}}}`); len(w) != 3 || !w["weekly"].GetUtilizationUnknown() || !w["monthly"].GetUtilizationUnknown() {
		t.Fatalf("daily: %v", w)
	}
}

func TestClassifyUsageLimitMatching(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	p := quotaPlugin(t, now)
	ctx := context.Background()
	cls := func(st int32, body string) *pluginv1.ClassifyErrorResponse {
		t.Helper()
		r, err := p.ClassifyError(ctx, &pluginv1.ClassifyErrorRequest{Account: quotaAccount(71, TypeOAuth), Status: st, BodyPrefix: []byte(body)})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	// A plain rate limit wording is not a used-up account.
	if r := cls(http.StatusTooManyRequests, `{"error":"You have exhausted your rate limit, slow down"}`); strings.HasPrefix(r.GetReason(), usageLimitReason) ||
		r.GetCooldownUntilUnix() != now.Add(time.Minute).Unix() {
		t.Fatalf("rate limit 429: %+v", r)
	}
	if r := cls(http.StatusTooManyRequests, `{"error":"You have exhausted your credits"}`); !strings.HasPrefix(r.GetReason(), usageLimitReason) {
		t.Fatalf("credits 429: %+v", r)
	}
	// The underscore spending_limit code is a spending limit, not a suspension.
	for _, code := range []string{"personal-team-blocked:spending_limit", "personal-team-blocked:spending-limit"} {
		if r := cls(http.StatusForbidden, `{"error":{"code":"`+code+`","message":"blocked"}}`); r.GetAccountEffect() == pluginv1.ClassifyErrorResponse_ACCOUNT_EFFECT_DISABLE ||
			!strings.HasPrefix(r.GetReason(), usageLimitReason) {
			t.Fatalf("403 %s: %+v", code, r)
		}
	}
	if r := cls(http.StatusForbidden, `{"error":{"code":"personal-team-blocked","message":"blocked"}}`); r.GetAccountEffect() != pluginv1.ClassifyErrorResponse_ACCOUNT_EFFECT_DISABLE {
		t.Fatalf("403 blocked team: %+v", r)
	}
}

// Reasons stay under 1000 bytes of valid UTF-8, the hold's reason included.
func TestClassifyReasonBoundedAndValid(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	p := quotaPlugin(t, now)
	ctx := context.Background()
	p.storePeriodEnd(ctx, 81, now.Add(time.Hour), now)
	long := strings.Repeat("x", 3000)
	for _, body := range []string{
		`{"error":{"code":"spending-limit-` + long + `","message":"blocked"}}`,
		"{\"error\":{\"code\":\"out_of_credits\",\"message\":\"out of credits \xff\xfe " + strings.Repeat("é", 800) + "\"}}",
	} {
		r, err := p.ClassifyError(ctx, &pluginv1.ClassifyErrorRequest{Account: quotaAccount(81, TypeOAuth), Status: http.StatusTooManyRequests, BodyPrefix: []byte(body)})
		if err != nil {
			t.Fatal(err)
		}
		if len(r.GetReason()) > maxReasonBytes || !utf8.ValidString(r.GetReason()) || !strings.HasPrefix(r.GetReason(), usageLimitReason+" until ") ||
			r.GetAutomaticState().GetReason() != r.GetReason() {
			t.Fatalf("reason (%d bytes, valid %v): %q", len(r.GetReason()), utf8.ValidString(r.GetReason()), r.GetReason())
		}
	}
}
