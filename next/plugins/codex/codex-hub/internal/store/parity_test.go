package store_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/store"
)

func TestAccountParityFieldsPinUAInstallationIDAndSummaries(t *testing.T) {
	t.Parallel()
	st := openTestStore(t, nil)
	ctx := context.Background()

	exp1 := time.Date(2027, 4, 1, 12, 0, 0, 0, time.UTC)
	created, err := st.CreateOrUpdateOAuthAccount(ctx, store.UpsertAccountInput{
		Name:                "Parity Acc",
		Email:               "parity@example.com",
		ChatGPTAccountID:    "org-parity-1",
		PlanType:            "plus",
		InstallationID:      "550e8400-e29b-41d4-a716-446655440000",
		Originator:          "codex-tui",
		UserAgent:           "codex-tui/0.175.0 (Ubuntu 24.04; x86_64) xterm-256color",
		PinUserAgentVersion: true,
		Tokens: store.TokenPayload{
			AccessToken:  "at_parity_1",
			RefreshToken: "rt_parity_1",
			ExpiresAt:    exp1.Unix(),
		},
	})
	if err != nil {
		t.Fatalf("CreateOrUpdateOAuthAccount: %v", err)
	}
	if !created.Account.PinUserAgentVersion {
		t.Fatal("expected PinUserAgentVersion=true on created account")
	}
	if created.Account.TokenExpiresAt == nil || !created.Account.TokenExpiresAt.Equal(exp1) {
		t.Fatalf("TokenExpiresAt = %v, want %v", created.Account.TokenExpiresAt, exp1)
	}

	// Re-auth without explicit PinUserAgentVersion override must preserve PinUserAgentVersion=true.
	exp2 := exp1.Add(2 * time.Hour)
	reauthed, err := st.CreateOrUpdateOAuthAccount(ctx, store.UpsertAccountInput{
		AccountID:        created.Account.ID,
		Email:            "parity@example.com",
		ChatGPTAccountID: "org-parity-1",
		PlanType:         "plus",
		Tokens: store.TokenPayload{
			AccessToken: "at_parity_2",
			ExpiresAt:   exp2.Unix(),
		},
	})
	if err != nil {
		t.Fatalf("reauth preserve pin: %v", err)
	}
	if !reauthed.Account.PinUserAgentVersion || reauthed.Account.TokenExpiresAt == nil || !reauthed.Account.TokenExpiresAt.Equal(exp2) {
		t.Fatalf("reauth lost PinUserAgentVersion or TokenExpiresAt: %+v", reauthed.Account)
	}

	// PatchAccount: invalid installation_id rejected; valid UUIDv4 + PinUserAgentVersion updated; ClearClientIdentity resets PinUserAgentVersion=false.
	badInst := "not-a-uuid"
	if _, err := st.PatchAccount(ctx, created.Account.ID, store.AccountPatch{InstallationID: &badInst}); !errors.Is(err, store.ErrInvalidInput) {
		t.Fatalf("expected ErrInvalidInput for invalid installation_id, got %v", err)
	}
	newInst := "123e4567-e89b-42d3-a456-426614174000"
	patched, err := st.PatchAccount(ctx, created.Account.ID, store.AccountPatch{
		InstallationID: &newInst,
	})
	if err != nil || patched.InstallationID != newInst || !patched.PinUserAgentVersion {
		t.Fatalf("PatchAccount installation_id = (%+v, %v)", patched, err)
	}

	cleared, err := st.PatchAccount(ctx, created.Account.ID, store.AccountPatch{
		ClearClientIdentity: true,
	})
	if err != nil || cleared.PinUserAgentVersion || cleared.Originator != "" || cleared.UserAgent != "" {
		t.Fatalf("ClearClientIdentity did not clear PinUserAgentVersion/Originator/UserAgent: (%+v, %v)", cleared, err)
	}

	pinTrue := true
	rePinned, err := st.PatchAccount(ctx, created.Account.ID, store.AccountPatch{
		PinUserAgentVersion: &pinTrue,
	})
	if err != nil || !rePinned.PinUserAgentVersion {
		t.Fatalf("re-pin failed: (%+v, %v)", rePinned, err)
	}

	// Non-decrypting ListAccountStatuses & ListAccountSummariesByIDs must report TokenExpiresAt and PinUserAgentVersion.
	statuses, err := st.ListAccountStatuses(ctx)
	if err != nil || len(statuses) != 1 || statuses[0].TokenExpiresAt == nil || !statuses[0].TokenExpiresAt.Equal(exp2) {
		t.Fatalf("ListAccountStatuses = (%+v, %v)", statuses, err)
	}
	summaries, err := st.ListAccountSummariesByIDs(ctx, []int64{created.Account.ID})
	if err != nil || len(summaries) != 1 || !summaries[0].PinUserAgentVersion ||
		summaries[0].TokenExpiresAt == nil || !summaries[0].TokenExpiresAt.Equal(exp2) ||
		summaries[0].InstallationID != newInst {
		t.Fatalf("ListAccountSummariesByIDs = (%+v, %v)", summaries, err)
	}
}
