package account

import (
	"context"
	"net/http"
	"testing"
	"time"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
)

func TestSubscriptionVerifiedAtQuotaAndRecordVerifiedPlan(t *testing.T) {
	const (
		oldUntil = "2026-12-20T09:04:31Z"
		newUntil = "2027-01-20T09:04:31Z"
	)
	h := startAccountHarness(t)
	spy := spyHost(t, h)
	ctx := context.Background()

	spy.addAccount(69, `{"account_api_key":"cxh_ak_69","plan_type":"pro","subscription_active_until":"`+oldUntil+`","subscription_verified_at":1799999940}`)
	spy.addAccount(70, `{"account_api_key":"******","plan_type":"pro","subscription_active_until":"`+oldUntil+`","subscription_verified_at":1800000000}`)

	st, subs := subSummary(t, h, 69, 70)
	if st != http.StatusOK {
		t.Fatalf("subscription summary status = %d", st)
	}
	if subs["69"].Plan != "pro" || subs["69"].ActiveUntil != oldUntil || subs["69"].VerifiedAt != 1799999940 {
		t.Fatalf("account 69 backfilled subscription mismatch: %+v", subs["69"])
	}
	if subs["70"].Plan != "pro" || subs["70"].VerifiedAt != testNow.Unix() {
		t.Fatalf("account 70 masked VerifiedAt mismatch: %+v", subs["70"])
	}

	// ParseAndCacheQuotaResponse preserves cached newer ActiveUntil, updates Plan & VerifiedAt, and caches Credits.
	h.svc.StoreSubscription(ctx, 71, Subscription{Plan: "plus", ActiveUntil: newUntil, VerifiedAt: testNow.Unix() - 100})
	laterNow := testNow.Add(5 * time.Minute)
	h.now = laterNow
	acc71 := testAccount(TypeOAuth, `{"account_api_key":"cxh_ak_71","plan_type":"plus","subscription_active_until":"`+oldUntil+`"}`)
	acc71.Id = 71
	qOut, err := h.svc.ParseAndCacheQuotaResponse(ctx, &pluginv1.ParseQuotaResponseRequest{
		Account: acc71,
		Status:  200,
		Body:    []byte(`{"plan_type":"pro","credits":{"has_credits":true,"unlimited":false,"balance":15.75}}`),
	})
	if err != nil {
		t.Fatalf("ParseAndCacheQuotaResponse: %v", err)
	}
	if qOut.Credits == nil || !qOut.Credits.HasCredits || qOut.Credits.Balance != "15.75" {
		t.Fatalf("numeric credits balance parse mismatch: %+v", qOut.Credits)
	}
	_, subsAfterQuota := subSummary(t, h, 71)
	if subsAfterQuota["71"].Plan != "pro" || subsAfterQuota["71"].ActiveUntil != newUntil || subsAfterQuota["71"].VerifiedAt != laterNow.Unix() {
		t.Fatalf("quota subscription merge mismatch: %+v", subsAfterQuota["71"])
	}
}
