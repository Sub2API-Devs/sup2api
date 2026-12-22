package account

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

const (
	untilClaim = "chatgpt_subscription_active_until"
	untilUTC   = "2026-12-02T10:30:52Z"
)

// subIDToken is an id_token whose auth claim carries plan and, when until is
// not nil, chatgpt_subscription_active_until.
func subIDToken(plan string, until any) string {
	auth := map[string]any{"chatgpt_plan_type": plan, "chatgpt_account_id": "acct-s"}
	if until != nil {
		auth[untilClaim] = until
	}
	return fakeJWT(map[string]any{"email": "s@example.com", openAIAuthClaim: auth})
}

func TestParseJWTSubscriptionUntil(t *testing.T) {
	for _, tc := range []struct {
		name  string
		until any
		want  string
	}{
		{"offset", "2026-12-02T10:30:52+00:00", untilUTC},
		{"other zone", "2026-12-02T18:30:52+08:00", untilUTC},
		{"absent", nil, ""},
		{"malformed", "next week", ""},
		{"not a string", 1764671452, ""},
	} {
		if got := ParseJWTIdentity(subIDToken("plus", tc.until), "").SubscriptionActiveUntil; got != tc.want {
			t.Errorf("%s: until = %q, want %q", tc.name, got, tc.want)
		}
	}
	// Both id_token and access_token auth claims are checked; when both carry
	// valid timestamps, the newer one wins.
	at := fakeJWT(map[string]any{openAIAuthClaim: map[string]any{untilClaim: untilUTC}})
	if got := ParseJWTIdentity("", at).SubscriptionActiveUntil; got != untilUTC {
		t.Errorf("until from the access token = %q, want %q", got, untilUTC)
	}
	newerUTC := "2027-01-02T10:30:52Z"
	atNewer := fakeJWT(map[string]any{openAIAuthClaim: map[string]any{untilClaim: newerUTC}})
	if got := ParseJWTIdentity(subIDToken("pro", untilUTC), atNewer).SubscriptionActiveUntil; got != newerUTC {
		t.Errorf("newer until across id_token and access_token = %q, want %q", got, newerUTC)
	}
}

func TestLoginAndValidateWriteSubscription(t *testing.T) {
	s := NewService(ServiceConfig{Now: func() time.Time { return testNow }})
	c := s.credentialsFromToken(TokenResponse{AccessToken: "at", IDToken: subIDToken("pro", "2026-12-02T10:30:52+00:00")}, RouteCall{})
	if c.PlanType != "pro" || c.SubscriptionActiveUntil != untilUTC {
		t.Fatalf("login credentials plan/until = %q %q", c.PlanType, c.SubscriptionActiveUntil)
	}
	if sub := c.Subscription(); sub.Plan != "pro" || sub.ActiveUntil != untilUTC {
		t.Fatalf("subscription = %+v", sub)
	}

	validate := func(creds string) *pluginv1.ValidateCredentialsResponse {
		return ValidateCredentials(&pluginv1.ValidateCredentialsRequest{AccountType: TypeOAuth, CredentialsJson: creds})
	}
	// A pasted id_token fills the period, replacing a stale stored one.
	r := validate(`{"access_token":"at","id_token":"` + subIDToken("plus", untilUTC) + `","subscription_active_until":"2020-01-01T00:00:00Z"}`)
	var m map[string]any
	mustJSON(t, []byte(r.GetNormalizedCredentialsJson()), &m)
	if m[subscriptionUntilField] != untilUTC {
		t.Fatalf("validated until = %v", m[subscriptionUntilField])
	}
	// A masked id_token keeps the stored value, canonicalized to UTC.
	r = validate(`{"access_token":"at","id_token":"******","installation_id":"5f0c3b6e-1c1a-4b8e-9d2f-0a1b2c3d4e5f","subscription_active_until":"2026-12-02T18:30:52+08:00"}`)
	m = nil
	mustJSON(t, []byte(r.GetNormalizedCredentialsJson()), &m)
	if m[subscriptionUntilField] != untilUTC {
		t.Fatalf("normalized until = %v", m[subscriptionUntilField])
	}
	for _, bad := range []string{`"soon"`, `42`} {
		r = validate(`{"access_token":"at","subscription_active_until":` + bad + `}`)
		if len(r.GetErrors()) == 0 || r.GetErrors()[0].GetField() != subscriptionUntilField {
			t.Errorf("until %s: %v", bad, r)
		}
	}
	// Stored credentials parse it; a masked id_token falls back to the stored fields.
	pc, _ := ParseCredentials(`{"access_token":"at","id_token":"******","plan_type":"plus","subscription_active_until":"2026-12-02T10:30:52+00:00"}`)
	if sub := pc.Subscription(); sub.Plan != "plus" || sub.ActiveUntil != untilUTC {
		t.Fatalf("stored subscription = %+v", sub)
	}
}

func TestRefreshWritesOrKeepsSubscription(t *testing.T) {
	old := `{"access_token":"at-old","refresh_token":"rt","id_token":"` + subIDToken("plus", "2026-11-02T10:30:52Z") +
		`","plan_type":"plus","subscription_active_until":"2026-11-02T10:30:52Z","installation_id":"5f0c3b6e-1c1a-4b8e-9d2f-0a1b2c3d4e5f"}`
	refresh := func(body string) (RefreshOutcome, map[string]any) {
		t.Helper()
		out, err := ParseRefreshResponse(&pluginv1.ParseRefreshResponseRequest{Account: testAccount(TypeOAuth, old), Status: 200, Body: []byte(body)}, testNow)
		if err != nil || out.Result.GetErrorType() != pluginv1.RefreshResult_ERROR_TYPE_UNSPECIFIED {
			t.Fatalf("refresh = %+v %v", out.Result, err)
		}
		var patch map[string]any
		mustJSON(t, []byte(out.Result.GetCredentialsPatchJson()), &patch)
		return out, patch
	}
	// A new id_token: plan and period both from it, and VerifiedAt is updated.
	out, patch := refresh(`{"access_token":"at-new","id_token":"` + subIDToken("pro", untilUTC) + `"}`)
	if patch[subscriptionUntilField] != untilUTC || patch["plan_type"] != "pro" || out.Subscription != (Subscription{Plan: "pro", ActiveUntil: untilUTC, VerifiedAt: testNow.Unix()}) {
		t.Fatalf("new id_token: patch %v, subscription %+v", patch, out.Subscription)
	}
	// No id_token: the stored period stays (not in the patch), VerifiedAt is updated.
	out, patch = refresh(`{"access_token":"at-new"}`)
	if _, ok := patch[subscriptionUntilField]; ok || out.Subscription != (Subscription{Plan: "plus", ActiveUntil: "2026-11-02T10:30:52Z", VerifiedAt: testNow.Unix()}) {
		t.Fatalf("no id_token: patch %v, subscription %+v", patch, out.Subscription)
	}
	// A failed refresh reports no snapshot.
	fail, _ := ParseRefreshResponse(&pluginv1.ParseRefreshResponseRequest{Account: testAccount(TypeOAuth, old), Status: 401, Body: []byte(`{"error":"invalid_grant"}`)}, testNow)
	if fail.Subscription.known() {
		t.Fatalf("failed refresh subscription = %+v", fail.Subscription)
	}
}

func TestSubscriptionSummaryRoute(t *testing.T) {
	h := startAccountHarness(t, DefaultEndpoints, nil)
	ctx := context.Background()
	summary := func(body any) (*pluginv1.HTTPResponse, SubscriptionSummaryResponse) {
		t.Helper()
		r := h.Do(http.MethodPost, "/subscription/summary", nil, body)
		var out SubscriptionSummaryResponse
		if r.GetStatus() == http.StatusOK {
			mustData(t, r.GetBody(), &out)
		}
		return r, out
	}

	// Nothing cached yet: an empty answer, not an error.
	if r, out := summary(map[string]any{"account_ids": []int64{7}}); r.GetStatus() != http.StatusOK || len(out.Accounts) != 0 {
		t.Fatalf("empty summary = %d %s", r.GetStatus(), r.GetBody())
	}

	// A usage answer caches the credentials' snapshot; its own plan_type wins.
	creds := `{"access_token":"at","id_token":"` + subIDToken("plus", untilUTC) + `"}`
	quota := func(id int64, body string) {
		t.Helper()
		acc := testAccount(TypeOAuth, creds)
		acc.Id = id
		if _, err := h.svc.ParseAndCacheQuotaResponse(ctx, &pluginv1.ParseQuotaResponseRequest{Account: acc, Status: 200, Body: []byte(body)}); err != nil {
			t.Fatal(err)
		}
	}
	quota(7, `{"plan_type":"free"}`)
	quota(8, `{}`)
	fetches := len(h.fetches)
	r, out := summary(map[string]any{"account_ids": []int64{7, 8, 8, 9, -1}})
	if r.GetStatus() != http.StatusOK || len(out.Accounts) != 2 ||
		out.Accounts["7"].Plan != "free" || out.Accounts["7"].ActiveUntil != untilUTC ||
		out.Accounts["8"].Plan != "plus" || out.Accounts["8"].ActiveUntil != untilUTC || out.Accounts["8"].UpdatedAt != testNow.Unix() {
		t.Fatalf("summary = %d %+v", r.GetStatus(), out)
	}
	if len(h.fetches) != fetches {
		t.Fatal("the summary must not reach the upstream")
	}

	// A refresh snapshot replaces the cached one.
	h.svc.StoreSubscription(ctx, 7, Subscription{Plan: "pro", ActiveUntil: "2027-01-02T00:00:00Z"})
	if _, out := summary(map[string]any{"account_ids": []int64{7}}); out.Accounts["7"].Plan != "pro" || out.Accounts["7"].ActiveUntil != "2027-01-02T00:00:00Z" {
		t.Fatalf("after refresh = %+v", out)
	}

	// Malformed and oversized requests are refused.
	if r := h.Do(http.MethodPost, "/subscription/summary", nil, "x"); r.GetStatus() != http.StatusBadRequest {
		t.Errorf("non-object body = %d", r.GetStatus())
	}
	many := make([]int64, manifest.MaxAccountBatch+1)
	for i := range many {
		many[i] = int64(i + 1)
	}
	if r, _ := summary(map[string]any{"account_ids": many}); r.GetStatus() != http.StatusBadRequest || !strings.Contains(string(r.GetBody()), "account_ids") {
		t.Errorf("oversized batch = %d %s", r.GetStatus(), r.GetBody())
	}

	// The core forwards only console callers; anything else is refused.
	if r := h.DoAs(0, http.MethodPost, "/subscription/summary", nil, map[string]any{"account_ids": []int64{7}}); r.GetStatus() != http.StatusUnauthorized {
		t.Errorf("no caller = %d", r.GetStatus())
	}

	// Without a host the route answers 503 instead of reading anything.
	h.svc.hostFn = func() pluginsdk.Host { return nil }
	if r, _ := summary(map[string]any{"account_ids": []int64{7}}); r.GetStatus() != http.StatusServiceUnavailable {
		t.Errorf("no host = %d", r.GetStatus())
	}
}
