package store_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/store"
)

func TestRecordAccountCallOutcomeAndClearLastError(t *testing.T) {
	st := openTestStore(t, nil)
	ctx := context.Background()

	created, err := st.CreateOrUpdateOAuthAccount(ctx, store.UpsertAccountInput{
		Name:     "outcome-hygiene-acc",
		AuthType: "codex_oauth",
		Email:    "hygiene@example.com",
		PlanType: "pro",
		Tokens: store.TokenPayload{
			AccessToken:  "at-hygiene-01",
			RefreshToken: "rt-hygiene-01",
			IDToken:      "id-hygiene-01",
			ExpiresAt:    1_950_000_000,
		},
	})
	if err != nil {
		t.Fatalf("CreateOrUpdateOAuthAccount: %v", err)
	}
	accID := created.Account.ID

	base := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)

	// 1. Neutral outcome (callErr == "", clearLastErr == false) on a clean account increments total_requests without setting last_error.
	t1 := base.Add(1 * time.Minute)
	if err := st.RecordAccountCallOutcome(ctx, accID, "", false, t1); err != nil {
		t.Fatalf("RecordAccountCallOutcome neutral on clean account: %v", err)
	}
	v1, err := st.GetAccountViewByID(ctx, accID)
	if err != nil {
		t.Fatalf("GetAccountViewByID v1: %v", err)
	}
	if v1.TotalRequests != 1 || v1.LastUsedAt == nil || !v1.LastUsedAt.Equal(t1) || v1.LastError != "" || v1.LastErrorAt != nil {
		t.Fatalf("unexpected v1 state: %+v", v1)
	}

	// 2. Account-relevant failure writes last_error and last_error_at.
	t2 := base.Add(2 * time.Minute)
	if err := st.RecordAccountCallOutcome(ctx, accID, "upstream server error (502): bad gateway", false, t2); err != nil {
		t.Fatalf("RecordAccountCallOutcome 502 error: %v", err)
	}
	v2, err := st.GetAccountViewByID(ctx, accID)
	if err != nil {
		t.Fatalf("GetAccountViewByID v2: %v", err)
	}
	if v2.TotalRequests != 2 || v2.LastError != "upstream server error (502): bad gateway" || v2.LastErrorAt == nil || !v2.LastErrorAt.Equal(t2) {
		t.Fatalf("unexpected v2 state: %+v", v2)
	}

	// 3. Subsequent caller 400 / handshake-only / mid-stream fail (callErr == "", clearLastErr == false)
	// increments total_requests and last_used_at while preserving prior last_error and last_error_at.
	t3 := base.Add(3 * time.Minute)
	if err := st.RecordAccountCallOutcome(ctx, accID, "", false, t3); err != nil {
		t.Fatalf("RecordAccountCallOutcome preserve prior error: %v", err)
	}
	t4 := base.Add(4 * time.Minute)
	if err := st.RecordAccountCall(ctx, accID, "", t4); err != nil {
		t.Fatalf("RecordAccountCall legacy compat: %v", err)
	}
	v4, err := st.GetAccountViewByID(ctx, accID)
	if err != nil {
		t.Fatalf("GetAccountViewByID v4: %v", err)
	}
	if v4.TotalRequests != 4 || v4.LastUsedAt == nil || !v4.LastUsedAt.Equal(t4) {
		t.Fatalf("expected TotalRequests=4 and LastUsedAt=%v, got %+v", t4, v4)
	}
	if v4.LastError != "upstream server error (502): bad gateway" || v4.LastErrorAt == nil || !v4.LastErrorAt.Equal(t2) {
		t.Fatalf("expected prior LastError and LastErrorAt=%v preserved, got %+v", t2, v4)
	}

	// 4. Genuine completed 2xx (callErr == "", clearLastErr == true) atomically clears last_error and last_error_at.
	t5 := base.Add(5 * time.Minute)
	if err := st.RecordAccountCallOutcome(ctx, accID, "", true, t5); err != nil {
		t.Fatalf("RecordAccountCallOutcome clear on 2xx: %v", err)
	}
	v5, err := st.GetAccountViewByID(ctx, accID)
	if err != nil {
		t.Fatalf("GetAccountViewByID v5: %v", err)
	}
	if v5.TotalRequests != 5 || v5.LastUsedAt == nil || !v5.LastUsedAt.Equal(t5) || v5.LastError != "" || v5.LastErrorAt != nil {
		t.Fatalf("expected LastError cleared to empty and LastErrorAt=nil on v5, got %+v", v5)
	}

	// 5. Defensive precedence: non-empty callErr always writes error even if clearLastErr is true;
	// ClearAccountLastError then clears without incrementing total_requests.
	t6 := base.Add(6 * time.Minute)
	if err := st.RecordAccountCallOutcome(ctx, accID, "HTTP 503", true, t6); err != nil {
		t.Fatalf("RecordAccountCallOutcome non-empty callErr precedence: %v", err)
	}
	v6, err := st.GetAccountViewByID(ctx, accID)
	if err != nil || v6.LastError != "HTTP 503" || v6.LastErrorAt == nil || !v6.LastErrorAt.Equal(t6) {
		t.Fatalf("expected HTTP 503 recorded, got (%+v, %v)", v6, err)
	}
	if err := st.ClearAccountLastError(ctx, accID); err != nil {
		t.Fatalf("ClearAccountLastError: %v", err)
	}
	if err := st.ClearAccountLastError(ctx, accID); err != nil {
		t.Fatalf("ClearAccountLastError idempotent second call: %v", err)
	}
	v7, err := st.GetAccountViewByID(ctx, accID)
	if err != nil || v7.TotalRequests != 6 || v7.LastError != "" || v7.LastErrorAt != nil {
		t.Fatalf("expected LastError cleared without extra TotalRequests increment, got (%+v, %v)", v7, err)
	}

	// 6. Missing account ID returns store.ErrNotFound.
	if err := st.RecordAccountCallOutcome(ctx, accID+99999, "", true, t6); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("RecordAccountCallOutcome(missing) = %v, want ErrNotFound", err)
	}
}
