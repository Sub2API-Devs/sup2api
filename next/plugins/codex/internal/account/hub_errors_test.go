package account

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	subhubclient "github.com/Sub2API-Devs/sup2api/next/subhub-client"
)

const day = 24 * time.Hour

func hubFailureRequest(status int32, headers map[string]string, body string) *pluginv1.ClassifyErrorRequest {
	return &pluginv1.ClassifyErrorRequest{
		Account: &pluginv1.Account{Id: 42, Type: TypeOAuth}, Meta: &pluginv1.RequestMeta{Model: "gpt-6.3-astra"},
		Status: status, Headers: headers, BodyPrefix: []byte(body),
	}
}

// The standard errors every hub answers with, as the codex plugin judges them.
func TestStandardHubErrors(t *testing.T) {
	now := testNow.Unix()
	for _, tc := range []struct {
		name     string
		status   int32
		headers  map[string]string
		body     string
		toClient bool
		cooldown int64         // seconds from now; 0: none
		disabled time.Duration // for this long
		until    int64         // or until then
		reason   string        // its start
		local    bool
		issue    subhubclient.AccountIssue
	}{
		{name: "content policy", status: 400, body: `{"error":{"code":"content_policy_violation","type":"invalid_request_error","message":"not allowed"}}`,
			toClient: true},
		{name: "authorization rejected", status: 401, body: `{"error":{"code":"upstream_auth_rejected","message":"refresh token revoked"}}`,
			cooldown: 300, disabled: 30 * day, reason: AuthRejectedReason},
		{name: "authorization rejected while the account changed", status: 409, body: `{"error":{"code":"auth_rejected","message":"refresh token revoked"}}`,
			cooldown: 300, disabled: 30 * day, reason: AuthRejectedReason},
		{name: "token revoked", status: 401, body: `{"error":{"code":"token_revoked","message":"revoked"}}`,
			cooldown: 300, disabled: 30 * day, reason: AuthRejectedReason},
		{name: "banned", status: 403, body: `{"error":{"code":"account_banned","message":"deactivated","appeal_url":"https://openai.example/appeal"}}`,
			cooldown: 300, disabled: 365 * day, reason: subhubclient.ReasonAccountBanned,
			issue: subhubclient.AccountIssue{Code: "account_banned", Message: "deactivated", AppealURL: "https://openai.example/appeal", DetectedAtUnix: now}},
		{name: "verification", status: 403, body: `{"error":{"code":"verification_required","message":"verify","verify_url":"https://openai.example/verify"}}`,
			cooldown: 300, disabled: 30 * day, reason: subhubclient.ReasonVerificationRequired,
			issue: subhubclient.AccountIssue{Code: "verification_required", Message: "verify", VerifyURL: "https://openai.example/verify", DetectedAtUnix: now}},
		{name: "no free connection", status: 426, body: `{"error":{"code":"local_capacity","message":"busy"}}`, local: true},
		{name: "account quota", status: 429, headers: map[string]string{"Retry-After": "7200"},
			body: `{"error":{"code":"account_quota_exhausted","message":"used up"}}`, cooldown: 7200, until: now + 7200, reason: AccountQuotaReason},
		{name: "model quota", status: 429, headers: map[string]string{"Retry-After": "600"},
			body: `{"error":{"code":"model_quota_exhausted","message":"used up"}}`, local: true},
		{name: "rate limited", status: 429, headers: map[string]string{"retry-after": "42"}, body: `{"error":{"code":"rate_limited","message":"slow down"}}`, cooldown: 42},
		{name: "proxy", status: 502, body: `{"error":{"code":"proxy_error","message":"proxy refused"}}`, cooldown: 60, local: true},
		{name: "unavailable", status: 503, body: `{"error":{"code":"upstream_unavailable","message":"down"}}`, cooldown: 10},
		{name: "unavailable with a time", status: 503, headers: map[string]string{"Retry-After": "309"}, body: `{"error":{"message":"down"}}`, cooldown: 309},
		{name: "overloaded", status: 529, body: `{"error":{"code":"server_is_overloaded","message":"overloaded"}}`, cooldown: 10},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := startAccountHarness(t)
			resp, err := h.svc.ClassifyError(context.Background(), hubFailureRequest(tc.status, tc.headers, tc.body))
			if err != nil {
				t.Fatal(err)
			}
			if got := resp.GetAction() == pluginv1.ClassifyErrorResponse_ACTION_RETURN_TO_CLIENT; got != tc.toClient || resp.GetLocalFailure() != tc.local {
				t.Errorf("returned to the client = %v, local failure = %v (%s)", got, resp.GetLocalFailure(), resp)
			}
			if tc.toClient && (resp.GetClientStatus() != tc.status || resp.GetClientErrorCode() != "content_policy_violation" || resp.GetClientMessage() != "not allowed") {
				t.Errorf("the client reads %s", resp)
			}
			wantCooldown := int64(0)
			if tc.cooldown > 0 {
				wantCooldown = now + tc.cooldown
			}
			if resp.GetCooldownUntilUnix() != wantCooldown || resp.GetAccountEffect() == pluginv1.ClassifyErrorResponse_ACCOUNT_EFFECT_DISABLE {
				t.Errorf("cooldown until %d (%v), want %d", resp.GetCooldownUntilUnix(), resp.GetAccountEffect(), wantCooldown)
			}
			st := resp.GetAutomaticState()
			if (st != nil) != (tc.reason != "") || st.GetDurationSeconds() != int64(tc.disabled/time.Second) || st.GetUntilUnix() != tc.until ||
				!strings.HasPrefix(st.GetReason(), tc.reason) || st != nil && st.GetReason() != resp.GetReason() {
				t.Errorf("automatic state = %v", st)
			}
			issue, _, err := h.svc.hub.Issues.GetIssue(context.Background(), 42)
			if err != nil || issue != tc.issue {
				t.Errorf("issue = %+v, %v, want %+v", issue, err, tc.issue)
			}
		})
	}
}

// A usage query that works proves the authorization and the quota, not the end of a ban.
func TestUsageRecoveryLiftsOnlyWhatItProves(t *testing.T) {
	for body, lifted := range map[string]bool{
		`{"error":{"code":"upstream_auth_rejected"}}`: true,
		`{"error":{"code":"invalid_api_key"}}`:        true,
	} {
		resp, _ := ClassifyError(hubFailureRequest(401, nil, body), nil, testNow)
		if strings.HasPrefix(resp.GetAutomaticState().GetReason(), LiftUsageLimit().GetClearReasonPrefix()) != lifted {
			t.Errorf("%s: reason %q", body, resp.GetReason())
		}
	}
	for _, code := range []string{"account_banned", "verification_required"} {
		resp, _ := ClassifyError(hubFailureRequest(403, nil, `{"error":{"code":"`+code+`"}}`), nil, testNow)
		if strings.HasPrefix(resp.GetAutomaticState().GetReason(), LiftUsageLimit().GetClearReasonPrefix()) {
			t.Errorf("%s is lifted by a usage query: %q", code, resp.GetReason())
		}
	}
}

// One model's used-up quota takes only that model of the account out.
func TestModelQuotaBlocksOneModel(t *testing.T) {
	h := startAccountHarness(t)
	ctx := context.Background()
	// The gate keeps real time.
	until := time.Now().Add(10 * time.Minute)
	h.now = time.Now()
	if _, err := h.svc.ClassifyError(ctx, hubFailureRequest(429, map[string]string{"Retry-After": "600"},
		`{"error":{"code":"model_quota_exhausted","message":"used up"}}`)); err != nil {
		t.Fatal(err)
	}
	check := func(svc *Service) []bool {
		t.Helper()
		out, err := svc.CheckModelAvailability(ctx, &pluginv1.CheckModelAvailabilityRequest{NowUnix: h.now.Unix(), Candidates: []*pluginv1.ModelAvailabilityCandidate{
			{AccountId: 42, Model: "gpt-6.3-astra"}, {AccountId: 42, Model: "gpt-6-sol"}, {AccountId: 43, Model: "gpt-6.3-astra"},
		}})
		if err != nil || len(out.GetResults()) != 3 {
			t.Fatalf("availability = %v, %v", out, err)
		}
		blocked := make([]bool, 3)
		for i, r := range out.GetResults() {
			blocked[i] = r.GetState() == pluginv1.ModelAvailability_UNAVAILABLE
			if blocked[i] && (r.GetRetryAtUnix() < until.Unix()-2 || r.GetRetryAtUnix() > until.Unix()+5) {
				t.Errorf("retry at %d, want about %d", r.GetRetryAtUnix(), until.Unix())
			}
		}
		return blocked
	}
	want := []bool{true, false, false}
	if got := check(h.svc); !slices.Equal(got, want) {
		t.Errorf("blocked = %v, want %v", got, want)
	}
	other := NewService(ServiceConfig{Now: h.svc.now})
	other.SetHost(h.svc.host())
	if got := check(other); !slices.Equal(got, want) {
		t.Errorf("blocked on another node = %v, want %v", got, want)
	}

	// New credentials may be another upstream account.
	h.sdk.Host.Accounts = map[int64]*pluginv1.Account{42: {Id: 42, Type: TypeOAuth, CredentialsJson: `{"account_api_key":"cxh_ak_new"}`}}
	h.handleEvents(AccountEvent{Type: EventAccountUpdated, AccountID: 42, ChangedFields: []string{"credentials"}})
	if got := check(h.svc); got[0] {
		t.Error("the model is still blocked after new credentials")
	}
}

// stateRecorder records which reasons of an automatic disable are lifted.
type stateRecorder struct {
	pluginv1.HostServiceClient
	prefixes []string
}

type stateRecorderHost struct {
	pluginsdk.Host
	client *stateRecorder
}

func (h stateRecorderHost) Client() pluginv1.HostServiceClient { return h.client }

func (r *stateRecorder) SetAccountAutomaticState(_ context.Context, in *pluginv1.SetAccountAutomaticStateRequest, _ ...grpc.CallOption) (*pluginv1.SetAccountAutomaticStateResponse, error) {
	r.prefixes = append(r.prefixes, in.GetState().GetClearReasonPrefix())
	return &pluginv1.SetAccountAutomaticStateResponse{Status: "active"}, nil
}

// New credentials end what the former ones ran into, but not a used-up quota.
func TestNewCredentialsEnableTheAccount(t *testing.T) {
	for _, tc := range []struct {
		status  string
		changed string
		lifts   bool
	}{
		{"auto_disabled", "credentials", true},
		{"auto_disabled", "name", false},
		{"disabled", "credentials", false},
		{"active", "credentials", false},
	} {
		h := startAccountHarness(t)
		ctx := context.Background()
		h.sdk.Host.Accounts = map[int64]*pluginv1.Account{42: {
			Id: 42, Type: TypeOAuth, CredentialsJson: `{"account_api_key":"cxh_ak_new"}`,
			Properties: &pluginv1.AccountProperties{Status: tc.status},
		}}
		inner := h.svc.host()
		rec := &stateRecorder{HostServiceClient: inner.Client()}
		h.svc.SetHost(stateRecorderHost{Host: inner, client: rec})
		if err := h.svc.hub.Issues.SaveIssue(ctx, 42, subhubclient.AccountIssue{Code: subhubclient.CodeAccountBanned}); err != nil {
			t.Fatal(err)
		}
		h.handleEvents(AccountEvent{Type: EventAccountUpdated, AccountID: 42, ChangedFields: []string{tc.changed}})
		if (len(rec.prefixes) > 0) != tc.lifts || slices.ContainsFunc(rec.prefixes, func(p string) bool {
			return strings.HasPrefix(AccountQuotaReason, p) || strings.HasPrefix(UsageLimitReason, p)
		}) {
			t.Errorf("%+v: lifted %q", tc, rec.prefixes)
		}
		if _, kept, _ := h.svc.hub.Issues.GetIssue(ctx, 42); kept != (tc.changed == "name") {
			t.Errorf("%+v: issue kept = %v", tc, kept)
		}
	}
}

// A 403 may carry its error in x-error-json alone.
func TestStandardErrorInTheHeader(t *testing.T) {
	h := startAccountHarness(t)
	resp, err := h.svc.ClassifyError(context.Background(), hubFailureRequest(http.StatusForbidden,
		map[string]string{"X-Error-Json": "eyJlcnJvciI6eyJjb2RlIjoiYWNjb3VudF9iYW5uZWQifX0="}, `{"message":"forbidden"}`))
	if err != nil || resp.GetAutomaticState().GetDurationSeconds() != int64(365*day/time.Second) {
		t.Fatalf("verdict = %v, %v, want a ban", resp, err)
	}
}

// An error frame is judged alike whether the stream was passed on (0) or read by the core to convert (500) or collect (502) it.
func TestErrorFramesReadByTheCore(t *testing.T) {
	for _, body := range []string{
		`{"error":{"type":"usage_limit_reached","message":"m","resets_in_seconds":60}}`,
		`{"error":{"code":"spend_limit_reached","message":"m"}}`,
		`{"error":{"code":"previous_response_not_found","message":"m"}}`,
		`{"error":{"code":"daybreak_red_strong_session_required","message":"m"}}`,
		`{"error":{"code":"account_banned","message":"m"}}`,
		`{"error":{"code":"upstream_auth_rejected","message":"m"}}`,
	} {
		judge := func(status int32) *pluginv1.ClassifyErrorResponse {
			h := startAccountHarness(t)
			resp, err := h.svc.ClassifyError(t.Context(), hubFailureRequest(status, nil, body))
			if err != nil {
				t.Fatal(err)
			}
			resp.CooldownUntilUnix = min(resp.CooldownUntilUnix, 1) // each harness has a clock of its own
			if st := resp.GetAutomaticState(); st.GetUntilUnix() > 0 {
				st.Release = &pluginv1.AccountAutomaticState_UntilUnix{UntilUnix: 1}
			}
			return resp
		}
		want := judge(0)
		for _, status := range []int32{500, 502} {
			if got := judge(status); !proto.Equal(got, want) {
				t.Errorf("%s with %d\ngot  %v\nwant %v", body, status, got, want)
			}
		}
	}
}
