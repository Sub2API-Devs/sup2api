package httpapi_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/engine"
	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/subhub/crypto"
)

func TestStickyResidentialProxyEgressCheckAndReadRemainsClean(t *testing.T) {
	env := setupTestHub(t)
	ctx := context.Background()

	stickyAcc, err := env.st.CreateOrUpdateOAuthAccount(ctx, store.UpsertAccountInput{
		Name:           "sticky-oxylabs-acc",
		Email:          "sticky@example.com",
		AccountProfile: store.AccountProfile{PlanType: "g1-ultra-tier", ProjectID: "proj-sticky"},
		Tokens:         store.TokenPayload{AccessToken: "at_sticky_1", RefreshToken: "rt_sticky_1", ExpiresAt: time.Now().Add(time.Hour).Unix()},
		ProxyURL:       "socks5h://customer-cc-us-sessid-9f8a1b:secret@pr.oxylabs.io:7777",
	})
	if err != nil {
		t.Fatalf("create sticky account: %v", err)
	}
	if stickyAcc.Account.ProxyDisplay != "socks5h://c***@pr.oxylabs.io:7777" {
		t.Fatalf("expected redacted proxy_display socks5h://c***@pr.oxylabs.io:7777, got %q", stickyAcc.Account.ProxyDisplay)
	}

	// 1. POST /api/v1/accounts/:id/check-egress -> both data.egress and data.account.egress must be clean with 0 warnings!
	st, _, raw := doJSON(t, http.MethodPost, fmt.Sprintf("%s/api/v1/accounts/%d/check-egress", env.srv.URL, stickyAcc.Account.ID), env.adminKey, nil, nil)
	if st != http.StatusOK {
		t.Fatalf("POST /check-egress failed: %d %s", st, raw)
	}
	var checkDoc struct {
		Data struct {
			Egress  engine.EgressReport `json:"egress"`
			Account struct {
				Egress engine.EgressReport `json:"egress"`
			} `json:"account"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &checkDoc); err != nil {
		t.Fatalf("unmarshal check-egress response: %v", err)
	}
	if checkDoc.Data.Egress.Verdict != "clean" || len(checkDoc.Data.Egress.Warnings) != 0 {
		t.Fatalf("expected data.egress verdict=clean warnings=[], got verdict=%q warnings=%v", checkDoc.Data.Egress.Verdict, checkDoc.Data.Egress.Warnings)
	}
	if checkDoc.Data.Account.Egress.Verdict != "clean" || len(checkDoc.Data.Account.Egress.Warnings) != 0 {
		t.Fatalf("expected data.account.egress verdict=clean warnings=[], got verdict=%q warnings=%v", checkDoc.Data.Account.Egress.Verdict, checkDoc.Data.Account.Egress.Warnings)
	}

	// 2. GET /api/v1/accounts/:id & GET /api/v1/account/self -> must NOT re-evaluate masked ProxyDisplay as rotating!
	st, _, raw = doJSON(t, http.MethodGet, fmt.Sprintf("%s/api/v1/accounts/%d", env.srv.URL, stickyAcc.Account.ID), env.adminKey, nil, nil)
	if st != http.StatusOK {
		t.Fatalf("GET /accounts/:id failed: %d %s", st, raw)
	}
	var getDoc struct {
		Data struct {
			ProxyDisplay string              `json:"proxy_display"`
			Egress       engine.EgressReport `json:"egress"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &getDoc); err != nil {
		t.Fatal(err)
	}
	if getDoc.Data.Egress.Verdict != "clean" || len(getDoc.Data.Egress.Warnings) != 0 {
		t.Fatalf("GET /accounts/:id degraded sticky residential proxy: verdict=%q warnings=%v", getDoc.Data.Egress.Verdict, getDoc.Data.Egress.Warnings)
	}

	// 3. Contrast: non-sticky rotating gateway MUST still persist and display warn / lacks sticky session.
	rotAcc, err := env.st.CreateOrUpdateOAuthAccount(ctx, store.UpsertAccountInput{
		Name:     "nonsticky-oxylabs-acc",
		Email:    "rot@example.com",
		Tokens:   store.TokenPayload{AccessToken: "at_rot_1", RefreshToken: "rt_rot_1", ExpiresAt: time.Now().Add(time.Hour).Unix()},
		ProxyURL: "socks5h://customer:secret@pr.oxylabs.io:7777",
	})
	if err != nil {
		t.Fatal(err)
	}
	st, _, _ = doJSON(t, http.MethodPost, fmt.Sprintf("%s/api/v1/accounts/%d/check-egress", env.srv.URL, rotAcc.Account.ID), env.adminKey, nil, nil)
	if st != http.StatusOK {
		t.Fatalf("check-egress non-sticky failed: %d", st)
	}
	st, _, raw = doJSON(t, http.MethodGet, fmt.Sprintf("%s/api/v1/accounts/%d", env.srv.URL, rotAcc.Account.ID), env.adminKey, nil, nil)
	if st != http.StatusOK || !strings.Contains(string(raw), `"verdict":"warn"`) || !strings.Contains(string(raw), "lacks sticky session") {
		t.Fatalf("non-sticky rotating proxy must remain warn on GET: %d %s", st, raw)
	}
}

func TestOAuthGoogleExchangeSessionAccountIDVerifyKeyHash(t *testing.T) {
	env := setupTestHub(t)
	ctx := context.Background()

	acc1, err := env.st.CreateOrUpdateOAuthAccount(ctx, store.UpsertAccountInput{
		Name:   "oauth-target-1",
		Email:  "target1@example.com",
		Tokens: store.TokenPayload{RefreshToken: "1//0gOriginalAccountOneToken"},
	})
	if err != nil {
		t.Fatal(err)
	}
	acc2, err := env.st.CreateOrUpdateOAuthAccount(ctx, store.UpsertAccountInput{
		Name:   "oauth-other-2",
		Email:  "other2@example.com",
		Tokens: store.TokenPayload{RefreshToken: "1//0gOtherAccountTwoToken"},
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Start OAuth with account_id sealed inside session, then exchange WITHOUT account_id in body
	// while sending acc2's mismatched Verify-Key-Hash header -> MUST reject with 409 account_key_mismatch!
	st, _, raw := doJSON(t, http.MethodPost, env.srv.URL+"/api/v1/oauth/google/start", env.adminKey, nil, map[string]any{
		"account_id": acc1.Account.ID,
	})
	if st != http.StatusOK {
		t.Fatalf("oauth start failed: %d %s", st, raw)
	}
	var start1 struct {
		Data engine.OAuthStartResult `json:"data"`
	}
	_ = json.Unmarshal(raw, &start1)
	u1, _ := url.Parse(start1.Data.AuthorizeURL)

	st, _, raw = doJSON(t, http.MethodPost, env.srv.URL+"/api/v1/oauth/google/exchange", env.adminKey, map[string]string{
		"X-Antigravity-Hub-Verify-Key-Hash": crypto.HashToken(acc2.AccountAPIKey),
	}, map[string]any{
		"session_id":   start1.Data.SessionID,
		"callback_url": "http://localhost:8085/callback?code=synth_code_bad&state=" + u1.Query().Get("state"),
	})
	if st != http.StatusConflict || !strings.Contains(string(raw), `"account_key_mismatch"`) {
		t.Fatalf("expected 409 account_key_mismatch when session account_id mismatches Verify-Key-Hash, got %d %s", st, raw)
	}
	rt1, err := env.st.GetAccountRuntime(ctx, acc1.Account.ID)
	if err != nil || rt1.Tokens.RefreshToken != "1//0gOriginalAccountOneToken" {
		t.Fatalf("acc1 credentials must remain untouched after 409 rejection, got %q", rt1.Tokens.RefreshToken)
	}

	// 2. Start OAuth again with account_id in session, and exchange WITHOUT account_id in body
	// while sending acc1's matching Verify-Key-Hash header -> MUST succeed (200 OK) and preserve acc1's key!
	st, _, raw = doJSON(t, http.MethodPost, env.srv.URL+"/api/v1/oauth/google/start", env.adminKey, nil, map[string]any{
		"account_id": acc1.Account.ID,
	})
	if st != http.StatusOK {
		t.Fatalf("second oauth start failed: %d %s", st, raw)
	}
	var start2 struct {
		Data engine.OAuthStartResult `json:"data"`
	}
	_ = json.Unmarshal(raw, &start2)
	u2, _ := url.Parse(start2.Data.AuthorizeURL)

	st, _, raw = doJSON(t, http.MethodPost, env.srv.URL+"/api/v1/oauth/google/exchange", env.adminKey, map[string]string{
		"X-Antigravity-Hub-Verify-Key-Hash": crypto.HashToken(acc1.AccountAPIKey),
	}, map[string]any{
		"session_id":   start2.Data.SessionID,
		"callback_url": "http://localhost:8085/callback?code=synth_code_ok&state=" + u2.Query().Get("state"),
	})
	if st != http.StatusOK || !strings.Contains(string(raw), acc1.AccountAPIKey) {
		t.Fatalf("expected 200 OK re-authorization with matching Verify-Key-Hash, got %d %s", st, raw)
	}
}

func TestListAccountsMutuallyExclusiveStatusFiltersMatchOverview(t *testing.T) {
	env := setupTestHub(t)
	ctx := context.Background()

	_, _ = env.st.CreateOrUpdateOAuthAccount(ctx, store.UpsertAccountInput{
		Name:   "active-1",
		Email:  "act@example.com",
		Tokens: store.TokenPayload{RefreshToken: "1//0gActiveAcc"},
	})
	_, _ = env.st.CreateOrUpdateOAuthAccount(ctx, store.UpsertAccountInput{
		Name:      "verify-1",
		Email:     "ver@example.com",
		Tokens:    store.TokenPayload{RefreshToken: "1//0gVerifyAcc"},
		VerifyURL: "https://accounts.google.com/signin/continue?flow=v1",
	})
	banAcc, _ := env.st.CreateOrUpdateOAuthAccount(ctx, store.UpsertAccountInput{
		Name:   "banned-1",
		Email:  "ban@example.com",
		Tokens: store.TokenPayload{RefreshToken: "1//0gBannedAcc"},
	})
	_ = env.st.RecordAccountBanned(ctx, banAcc.Account.ID, "TOS_VIOLATION", "https://support.google.com/appeal", "banned", "403", false)
	_, _ = env.st.CreateOrUpdateOAuthAccount(ctx, store.UpsertAccountInput{
		Name:         "error-1",
		Email:        "err@example.com",
		Tokens:       store.TokenPayload{RefreshToken: "1//0gPlainErrAcc"},
		Status:       store.StatusError,
		StatusReason: "upstream_502: gateway error",
	})

	for _, tc := range []struct {
		status   string
		wantName string
	}{
		{"active", "active-1"},
		{"verification_required", "verify-1"},
		{"banned", "banned-1"},
		{"error", "error-1"},
	} {
		st, _, raw := doJSON(t, http.MethodGet, env.srv.URL+"/api/v1/accounts?status="+tc.status, env.adminKey, nil, nil)
		if st != http.StatusOK {
			t.Fatalf("GET /accounts?status=%s failed: %d %s", tc.status, st, raw)
		}
		var page struct {
			Data struct {
				Total int `json:"total"`
				Items []struct {
					Name string `json:"name"`
				} `json:"items"`
			} `json:"data"`
		}
		_ = json.Unmarshal(raw, &page)
		if page.Data.Total != 1 || len(page.Data.Items) != 1 || page.Data.Items[0].Name != tc.wantName {
			t.Fatalf("GET /accounts?status=%s got total=%d items=%+v, want 1 (%s)", tc.status, page.Data.Total, page.Data.Items, tc.wantName)
		}
	}
}
