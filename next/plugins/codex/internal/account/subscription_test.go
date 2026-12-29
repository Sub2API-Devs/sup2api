package account

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/tidwall/gjson"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	subhubclient "github.com/Sub2API-Devs/sup2api/next/subhub-client"
)

const untilUTC = "2026-12-02T10:30:52Z"

func TestCredentialsValidationAndSubscription(t *testing.T) {
	validate := func(creds string) *pluginv1.ValidateCredentialsResponse {
		return ValidateCredentials(&pluginv1.ValidateCredentialsRequest{AccountType: TypeOAuth, CredentialsJson: creds})
	}

	// Validates plan_type, subscription_active_until, remote_account_id, and subscription_verified_at,
	// and strips local storage down to thin binding {"account_api_key","remote_account_id"}.
	r := validate(`{
		"account_api_key": "  cxh_ak_12345678  ",
		"remote_account_id": "42",
		"email": "  s@example.com ",
		"plan_type": "hc",
		"subscription_active_until": "2026-12-02T18:30:52+08:00",
		"subscription_verified_at": "2026-12-01T00:00:00Z",
		"chatgpt_account_id": " acct-s "
	}`)
	if len(r.GetErrors()) != 0 {
		t.Fatalf("unexpected validation errors: %v", r.GetErrors())
	}
	var m map[string]any
	mustJSON(t, []byte(r.GetNormalizedCredentialsJson()), &m)
	if len(m) != 2 || m["account_api_key"] != "cxh_ak_12345678" || m[remoteAccountIDField] != float64(42) {
		t.Fatalf("expected thin normalized credentials {account_api_key, remote_account_id}, got %v", m)
	}
	if rClean := validate(`{"account_api_key":"cxh_ak_12345678","remote_account_id":42}`); len(rClean.GetErrors()) != 0 || rClean.GetNormalizedCredentialsJson() != "" {
		t.Fatalf("expected already-thin credentials to need no rewrite, got %+v", rClean)
	}

	for _, bad := range []string{`"soon"`, `42`} {
		r = validate(`{"account_api_key":"cxh_ak_12345678","subscription_active_until":` + bad + `}`)
		if len(r.GetErrors()) == 0 || r.GetErrors()[0].GetField() != subscriptionUntilField {
			t.Errorf("until %s: %v", bad, r)
		}
	}
	for _, badKey := range []string{`""`, `"has space"`, `"ctrl\u0007"`} {
		r = validate(`{"account_api_key":` + badKey + `}`)
		if len(r.GetErrors()) == 0 || r.GetErrors()[0].GetField() != "account_api_key" {
			t.Errorf("account_api_key %s: %v", badKey, r)
		}
	}

	pc, err := ParseCredentials(`{"account_api_key":"cxh_ak_12345678","remote_account_id":9,"plan_type":"plus","subscription_active_until":"2026-12-02T10:30:52+00:00","subscription_verified_at":1800000000}`)
	if err != nil {
		t.Fatal(err)
	}
	if sub := pc.Subscription(); sub.Plan != "plus" || sub.ActiveUntil != untilUTC || sub.VerifiedAt != 1800000000 {
		t.Fatalf("stored subscription = %+v", sub)
	}
}

func TestSubscriptionSummaryRouteAndHubSummariesBackfill(t *testing.T) {
	h := startAccountHarness(t)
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

	// A usage answer caches the credentials' snapshot; plan == "free" clears stale ActiveUntil!
	creds := `{"account_api_key":"cxh_ak_78","plan_type":"plus","subscription_active_until":"` + untilUTC + `"}`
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
		out.Accounts["7"].Plan != "free" || out.Accounts["7"].ActiveUntil != "" ||
		out.Accounts["8"].Plan != "plus" || out.Accounts["8"].ActiveUntil != untilUTC || out.Accounts["8"].UpdatedAt != testNow.Unix() {
		t.Fatalf("summary = %d %+v", r.GetStatus(), out)
	}
	if len(h.fetches) != fetches {
		t.Fatal("cached summary must not reach codex-hub")
	}

	// Optional batched backfill via POST <hub>/api/v1/accounts/summaries when stored credentials have only account_api_key
	// AND hub_base_url + hub_api_key are configured: 3 cold misses issue ONE single HTTP request, and unknown accounts
	// are NOT persisted to KV with TTL=0 (retrying cleanly after 30s negative memo expires).
	spy := spyHost(t, h)
	rawKey99 := "cxh_ak_bare_99"
	rawKey100 := "cxh_ak_bare_100"
	rawKey101 := "cxh_ak_unknown_101"
	kh99 := subhubclient.NormalizeKeyHash(rawKey99)
	kh100 := subhubclient.NormalizeKeyHash(rawKey100)
	kh101 := subhubclient.NormalizeKeyHash(rawKey101)
	spy.addAccount(99, `{"account_api_key":"`+rawKey99+`"}`)
	spy.addAccount(100, `{"account_api_key":"`+rawKey100+`"}`)
	spy.addAccount(101, `{"account_api_key":"`+rawKey101+`"}`)
	h.settings.HubAPIKey = "cxh_adm_secret"

	summaryCalls := 0
	allow101 := false
	h.fetchFn = func(_ context.Context, in *pluginv1.ExecutionHTTPRequest) (*pluginv1.ExecutionHTTPResponse, error) {
		summaryCalls++
		if in.GetUrl() != "https://hub.codex.test/api/v1/accounts/summaries" ||
			in.GetHeaders()["Authorization"] != "Bearer cxh_adm_secret" {
			t.Fatalf("unexpected summaries request: %s %v", in.GetUrl(), in.GetHeaders())
		}
		if summaryCalls == 1 && len(gjson.GetBytes(in.GetBody(), "key_hashes").Array()) != 3 {
			t.Fatalf("expected 1 batched request with 3 key_hashes, got %s", in.GetBody())
		}
		byKey := map[string]any{
			kh99: map[string]any{
				"account_id":              99,
				"email":                   "bare@example.com",
				"plan":                    "team",
				"active_until":            untilUTC,
				"verified_at":             testNow.Unix(),
				"reset_credits_available": 2,
				"credits":                 map[string]any{"has_credits": true, "balance": "12.50"},
			},
			kh100: map[string]any{
				"account_id":               100,
				"plan":                     "pro",
				"reset_credits_available":  0,
				"reset_credits_updated_at": nil,
			},
		}
		if allow101 {
			byKey[kh101] = map[string]any{
				"account_id":               101,
				"plan":                     "plus",
				"reset_credits_available":  0,
				"reset_credits_updated_at": "2026-12-27T00:00:00Z",
			}
		}
		respBody, _ := json.Marshal(map[string]any{"data": map[string]any{"by_key": byKey}})
		return &pluginv1.ExecutionHTTPResponse{Status: 200, Body: respBody}, nil
	}
	rBatch, outBatch := summary(map[string]any{"account_ids": []int64{99, 100, 101}})
	if rBatch.GetStatus() != http.StatusOK || summaryCalls != 1 ||
		outBatch.Accounts["99"].Plan != "team" || outBatch.Accounts["100"].Plan != "pro" {
		t.Fatalf("hub batched summaries backfill failed: calls=%d status=%d %+v", summaryCalls, rBatch.GetStatus(), outBatch)
	}
	if _, foundKV, _ := spy.kv.KV.Get(ctx, KVSubscriptionNamespace, "101"); foundKV {
		t.Fatalf("unknown subscription 101 must never be persisted to KV with TTL=0")
	}
	// Null reset_credits_updated_at on 100 must NOT cache a fake 0 reset count.
	if counts, _ := h.svc.LoadResetCounts(ctx, []int64{99, 100}); counts["99"].AvailableCount != 2 || counts["100"].UpdatedAt != 0 {
		t.Fatalf("unexpected reset counts from batch summaries: %+v", counts)
	}
	// Within the 30s negative memo 101 does not hammer the hub; saving the plugin settings ends it.
	allow101 = true
	_, _ = summary(map[string]any{"account_ids": []int64{99, 100, 101}})
	if summaryCalls != 1 {
		t.Fatalf("expected 30s negative memo to suppress immediate re-fetch, calls=%d", summaryCalls)
	}
	h.svc.ClearSubscriptionNegativeMemos()
	if _, outRetry := summary(map[string]any{"account_ids": []int64{101}}); summaryCalls != 2 || outRetry.Accounts["101"].Plan != "plus" {
		t.Fatalf("expected 101 backfilled without its negative memo: calls=%d %+v", summaryCalls, outRetry)
	}
	if counts, _ := h.svc.LoadResetCounts(ctx, []int64{101}); counts["101"].UpdatedAt == 0 || counts["101"].AvailableCount != 0 {
		t.Fatalf("expected valid RFC3339 reset_credits_updated_at to cache 0 reset count: %+v", counts)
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
	if r := h.DoAs(0, http.MethodPost, "/subscription/summary", nil, map[string]any{"account_ids": []int64{7}}); r.GetStatus() != http.StatusUnauthorized {
		t.Errorf("no caller = %d", r.GetStatus())
	}
	h.svc.hostFn = func() pluginsdk.Host { return nil }
	if r, _ := summary(map[string]any{"account_ids": []int64{7}}); r.GetStatus() != http.StatusServiceUnavailable {
		t.Errorf("no host = %d", r.GetStatus())
	}
}
