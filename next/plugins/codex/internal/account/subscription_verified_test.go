package account

import (
	"context"
	"net/http"
	"testing"
	"time"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
)

func TestDualJWTIssuedAtAndVerifiedAtLifecycle(t *testing.T) {
	const (
		oldUntil = "2026-12-20T09:04:31Z"
		newUntil = "2027-01-20T09:04:31Z"
		iatID    = int64(1_799_900_000)
		iatAT    = int64(1_799_950_000)
		expAT    = int64(1_800_814_000)
	)

	// 1. Dual JWT picks newer active_until and larger iat, while FedRAMP stays id_token-only.
	idt := fakeJWT(map[string]any{
		"iat": iatID,
		openAIAuthClaim: map[string]any{
			"chatgpt_plan_type":                 "pro",
			"chatgpt_subscription_active_until": oldUntil,
			"chatgpt_account_is_fedramp":        false,
		},
	})
	at := fakeJWT(map[string]any{
		"iat": iatAT,
		"exp": expAT,
		openAIAuthClaim: map[string]any{
			"chatgpt_plan_type":                 "pro",
			"chatgpt_subscription_active_until": newUntil,
			"chatgpt_account_is_fedramp":        true,
		},
	})
	parsed := ParseJWTIdentity(idt, at)
	if parsed.SubscriptionActiveUntil != newUntil || parsed.IssuedAt != iatAT || parsed.ExpiresAt != expAT || parsed.FedRAMP {
		t.Fatalf("dual JWT parse mismatch: %+v", parsed)
	}

	// Reverse: id_token newer than access_token.
	parsedRev := ParseJWTIdentity(
		fakeJWT(map[string]any{"iat": iatAT, openAIAuthClaim: map[string]any{"chatgpt_subscription_active_until": newUntil}}),
		fakeJWT(map[string]any{"iat": iatID, openAIAuthClaim: map[string]any{"chatgpt_subscription_active_until": oldUntil}}),
	)
	if parsedRev.SubscriptionActiveUntil != newUntil || parsedRev.IssuedAt != iatAT {
		t.Fatalf("reverse dual JWT parse mismatch: %+v", parsedRev)
	}

	// Fallback IssuedAt from exp - 10*86400 when iat is absent.
	atNoIat := fakeJWT(map[string]any{"exp": expAT})
	if got := ParseJWTIdentity("", atNoIat).IssuedAt; got != expAT-10*86400 {
		t.Fatalf("IssuedAt fallback = %d, want %d", got, expAT-10*86400)
	}

	// 2. Stored legacy account backfill (like #69): already-refreshed access_token or masked tokens with expires_at.
	h := startAccountHarness(t, DefaultEndpoints, nil)
	spy := spyHost(t, h)
	ctx := context.Background()

	// Account 69: id_token has oldUntil (2026-12-20), refreshed access_token has iat > oldUntil.
	refreshedAT := fakeJWT(map[string]any{
		"iat": testNow.Unix() - 60,
		"exp": testNow.Unix() + 10*86400 - 60,
		openAIAuthClaim: map[string]any{
			"chatgpt_plan_type": "pro",
		},
	})
	spy.addAccount(69, `{"access_token":"`+refreshedAT+`","id_token":"`+subIDToken("pro", oldUntil)+`"}`)
	// Account 70: both tokens masked, expires_at = testNow + 10d -> VerifiedAt = testNow.
	spy.addAccount(70, `{"access_token":"******","id_token":"******","plan_type":"pro","subscription_active_until":"`+oldUntil+`","expires_at":1800864000}`)

	st, subs := subSummary(t, h, 69, 70)
	if st != http.StatusOK {
		t.Fatalf("subscription summary status = %d", st)
	}
	oldUnix, _ := time.Parse(time.RFC3339, oldUntil)
	if subs["69"].Plan != "pro" || subs["69"].ActiveUntil != oldUntil || subs["69"].VerifiedAt != testNow.Unix()-60 || subs["69"].VerifiedAt <= oldUnix.Unix() {
		t.Fatalf("account 69 backfilled subscription mismatch: %+v", subs["69"])
	}
	if subs["70"].Plan != "pro" || subs["70"].VerifiedAt != testNow.Unix() {
		t.Fatalf("account 70 masked fallback VerifiedAt mismatch: %+v", subs["70"])
	}

	// 3. ParseRefreshResponse without id_token updates subscription_active_until when access_token carries a newer date.
	oldAcc := testAccount(TypeOAuth, `{"access_token":"at-old","refresh_token":"rt","plan_type":"pro","subscription_active_until":"`+oldUntil+`","installation_id":"5f0c3b6e-1c1a-4b8e-9d2f-0a1b2c3d4e5f"}`)
	newATWithPeriod := fakeJWT(map[string]any{
		"iat": testNow.Unix(),
		openAIAuthClaim: map[string]any{
			"chatgpt_plan_type":                 "pro",
			"chatgpt_subscription_active_until": newUntil,
		},
	})
	refOut, err := ParseRefreshResponse(&pluginv1.ParseRefreshResponseRequest{
		Account: oldAcc,
		Status:  200,
		Body:    []byte(`{"access_token":"` + newATWithPeriod + `"}`),
	}, testNow)
	if err != nil {
		t.Fatalf("ParseRefreshResponse: %v", err)
	}
	var patch map[string]any
	mustJSON(t, []byte(refOut.Result.GetCredentialsPatchJson()), &patch)
	if patch[subscriptionUntilField] != newUntil || refOut.Subscription.ActiveUntil != newUntil || refOut.Subscription.VerifiedAt != testNow.Unix() {
		t.Fatalf("refresh from access_token active_until failed: patch=%v sub=%+v", patch, refOut.Subscription)
	}

	// 4. ParseAndCacheQuotaResponse preserves cached newer ActiveUntil, updates Plan & VerifiedAt, and caches Credits (string & numeric).
	h.svc.StoreSubscription(ctx, 71, Subscription{Plan: "plus", ActiveUntil: newUntil, VerifiedAt: testNow.Unix() - 100})
	laterNow := testNow.Add(5 * time.Minute)
	h.now = laterNow
	acc71 := testAccount(TypeOAuth, `{"access_token":"at","plan_type":"plus","subscription_active_until":"`+oldUntil+`"}`)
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

	// 5. RecordVerifiedPlan (wham/accounts/check callback) preserves ActiveUntil and bumps VerifiedAt.
	checkNow := laterNow.Add(10 * time.Minute)
	h.now = checkNow
	h.svc.RecordVerifiedPlan(ctx, 71, "team")
	_, subsAfterCheck := subSummary(t, h, 71)
	if subsAfterCheck["71"].Plan != "team" || subsAfterCheck["71"].ActiveUntil != newUntil || subsAfterCheck["71"].VerifiedAt != checkNow.Unix() {
		t.Fatalf("RecordVerifiedPlan mismatch: %+v", subsAfterCheck["71"])
	}
}
