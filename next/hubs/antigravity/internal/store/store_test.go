package store_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm/logger"

	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/runtime-contract/gormpg"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pgdb/pgdbtool"
	"github.com/Sub2API-Devs/sup2api/next/sdk/testpg"
	"github.com/Sub2API-Devs/sup2api/next/subhub/crypto"
	"gorm.io/gorm"
)

func openTestStore(t *testing.T) *store.Store {
	t.Helper()
	var suffix [6]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		t.Fatal(err)
	}
	schema := "aghub_test_" + hex.EncodeToString(suffix[:])
	cipher, err := crypto.NewCipher("synthetic-antigravity-store-master-key")
	if err != nil {
		t.Fatal(err)
	}
	dsn := testpg.URL(t)
	st, err := store.Open(store.Options{
		DatabaseURL: dsn,
		Schema:      schema,
		MaxConns:    4,
		Cipher:      cipher,
	})
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() {
		_ = st.Close()
		cfg, pErr := gormpg.ParseConfig(dsn)
		if pErr == nil {
			db, sqlDB, oErr := gormpg.Open(cfg, gormpg.Options{
				Pool: gormpg.Settings{MaxConns: 1},
				Gorm: &gorm.Config{SkipDefaultTransaction: true, DisableAutomaticPing: true, Logger: logger.Discard},
			})
			if oErr == nil {
				_ = pgdbtool.DropSchema(context.Background(), db, schema)
				_ = sqlDB.Close()
			}
		}
	})
	for range 2 {
		if err := st.Migrate(context.Background()); err != nil {
			t.Fatalf("Migrate: %v", err)
		}
	}
	if err := st.EnsureDefaultCasbinPolicies(context.Background()); err != nil {
		t.Fatalf("EnsureDefaultCasbinPolicies: %v", err)
	}
	return st
}

func TestAccountLifecyclePlanFilterAndCascadeDelete(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	acc1, err := st.CreateOrUpdateOAuthAccount(ctx, store.UpsertAccountInput{
		Name:  "ultra-1",
		Email: "ultra1@example.com",
		AccountProfile: store.AccountProfile{
			SubjectID: "sub-101",
			PlanType:  "g1-ultra-lite-tier",
			PlanLabel: "Google AI Ultra Lite",
			ProjectID: "proj-ultra-1",
		},
		Tokens: store.TokenPayload{
			AccessToken:  "test_at_synth_101",
			RefreshToken: "test_rt_synth_101",
			ExpiresAt:    time.Now().Add(time.Hour).Unix(),
		},
		ProxyURL: "socks5h://u:p@198.51.100.10:1080",
	})
	if err != nil {
		t.Fatalf("create acc1: %v", err)
	}
	if !strings.HasPrefix(acc1.AccountAPIKey, "agh_ak_") {
		t.Fatalf("unexpected account key prefix: %q", acc1.AccountAPIKey)
	}

	_, err = st.CreateOrUpdateOAuthAccount(ctx, store.UpsertAccountInput{
		Name:  "pro-acp",
		Email: "pro@example.com",
		AccountProfile: store.AccountProfile{
			SubjectID: "sub-102",
			PlanType:  "acp-paid-tier",
			PlanLabel: "Antigravity Paid (ACP)",
		},
		Tokens:    store.TokenPayload{RefreshToken: "test_rt_synth_102"},
		VerifyURL: "https://accounts.google.com/signin/continue?flow=verify",
	})
	if err != nil {
		t.Fatalf("create acc2: %v", err)
	}

	_, err = st.CreateOrUpdateOAuthAccount(ctx, store.UpsertAccountInput{
		Name:           "free-std",
		Email:          "free@example.com",
		AccountProfile: store.AccountProfile{SubjectID: "sub-103", PlanType: "standard-tier"},
		Tokens:         store.TokenPayload{AccessToken: "test_at_synth_103"},
	})
	if err != nil {
		t.Fatalf("create acc3: %v", err)
	}

	// Verify §2.4 normalized plan_type filters.
	ultraViews, total, err := st.ListAccounts(ctx, store.ListAccountsFilter{PlanType: "g1-ultra-tier"})
	if err != nil || total != 1 || len(ultraViews) != 1 || ultraViews[0].ID != acc1.Account.ID {
		t.Fatalf("g1-ultra-tier filter mismatch: total=%d views=%v err=%v", total, ultraViews, err)
	}
	proViews, total, err := st.ListAccounts(ctx, store.ListAccountsFilter{PlanType: "g1-pro-tier"})
	if err != nil || total != 1 || len(proViews) != 1 || proViews[0].Email != "pro@example.com" {
		t.Fatalf("g1-pro-tier filter mismatch: total=%d views=%v err=%v", total, proViews, err)
	}
	freeViews, total, err := st.ListAccounts(ctx, store.ListAccountsFilter{PlanType: "free-tier"})
	if err != nil || total != 1 || len(freeViews) != 1 || freeViews[0].Email != "free@example.com" {
		t.Fatalf("free-tier filter mismatch: total=%d views=%v err=%v", total, freeViews, err)
	}

	// Verify proxy change clears egress_json.
	if err := st.UpdateAccountEgressJSON(ctx, acc1.Account.ID, `{"ip":"198.51.100.25","verdict":"clean"}`); err != nil {
		t.Fatal(err)
	}
	newProxy := "http://u:p@198.51.100.11:8080"
	patched, proxyChanged, err := st.PatchAccount(ctx, acc1.Account.ID, store.AccountPatch{ProxyURL: &newProxy})
	if err != nil || !proxyChanged || patched.EgressJSON != "{}" {
		t.Fatalf("PatchAccount proxyChanged=%v egress=%q err=%v", proxyChanged, patched.EgressJSON, err)
	}

	// Verify ban & verification counters and ClearAccountIssuesAndActivate.
	if err := st.RecordAccountBanned(ctx, acc1.Account.ID, "TOS_VIOLATION", "https://support.google.com/appeal", "banned", "403 TOS_VIOLATION", true); err != nil {
		t.Fatalf("RecordAccountBanned: %v", err)
	}
	stats, err := st.GetOverviewStats(ctx)
	if err != nil {
		t.Fatalf("GetOverviewStats: %v", err)
	}
	if stats.TotalAccounts != 3 || stats.ActiveAccounts != 1 || stats.BannedAccounts != 1 || stats.VerificationRequired != 1 || stats.ErrorAccounts != 0 {
		t.Fatalf("unexpected overview stats (banned/verification accounts must not double-count in error): %+v", stats)
	}
	sumBuckets := stats.ActiveAccounts + stats.VerificationRequired + stats.BannedAccounts + stats.RateLimitedAccounts + stats.AuthExpiredAccounts + stats.ErrorAccounts
	if sumBuckets != stats.TotalAccounts {
		t.Fatalf("overview bucket sum %d != total_accounts %d: %+v", sumBuckets, stats.TotalAccounts, stats)
	}

	// Plain error status (neither banned nor verification_required) increments ErrorAccounts.
	acc4, err := st.CreateOrUpdateOAuthAccount(ctx, store.UpsertAccountInput{
		Name:         "plain-err",
		Email:        "err@example.com",
		Tokens:       store.TokenPayload{AccessToken: "test_at_synth_104"},
		Status:       store.StatusError,
		StatusReason: "upstream_502: transient failure",
	})
	if err != nil {
		t.Fatalf("create acc4: %v", err)
	}
	statsWithPlainErr, err := st.GetOverviewStats(ctx)
	if err != nil {
		t.Fatalf("GetOverviewStats after plain error account: %v", err)
	}
	if statsWithPlainErr.TotalAccounts != 4 || statsWithPlainErr.ErrorAccounts != 1 || statsWithPlainErr.BannedAccounts != 1 || statsWithPlainErr.VerificationRequired != 1 || statsWithPlainErr.ActiveAccounts != 1 {
		t.Fatalf("unexpected overview stats with plain error account: %+v", statsWithPlainErr)
	}

	// Verify mutually exclusive status filters align 1:1 with GetOverviewStats buckets ([IS-1]).
	for _, tc := range []struct {
		filter   string
		wantLen  int64
		wantName string
	}{
		{"banned", 1, "ultra-1"},
		{"verification_required", 1, "pro-acp"},
		{store.StatusError, 1, "plain-err"},
		{store.StatusActive, 1, "free-std"},
		{store.StatusRateLimited, 0, ""},
		{store.StatusAuthExpired, 0, ""},
	} {
		items, cnt, lErr := st.ListAccounts(ctx, store.ListAccountsFilter{Status: tc.filter})
		if lErr != nil || cnt != tc.wantLen || int64(len(items)) != tc.wantLen {
			t.Fatalf("ListAccounts(status=%q): got cnt=%d len=%d err=%v, want %d", tc.filter, cnt, len(items), lErr, tc.wantLen)
		}
		if tc.wantName != "" && items[0].Name != tc.wantName {
			t.Fatalf("ListAccounts(status=%q): got account %q, want %q", tc.filter, items[0].Name, tc.wantName)
		}
	}

	if err := st.DeleteAccount(ctx, acc4.Account.ID); err != nil {
		t.Fatalf("DeleteAccount acc4: %v", err)
	}

	if err := st.ClearAccountIssuesAndActivate(ctx, acc1.Account.ID, true); err != nil {
		t.Fatalf("ClearAccountIssuesAndActivate: %v", err)
	}
	rt, err := st.GetAccountRuntime(ctx, acc1.Account.ID)
	if err != nil {
		t.Fatalf("GetAccountRuntime: %v", err)
	}
	if rt.Account.Status != store.StatusActive || rt.Account.BanCode != "" || rt.Account.AppealURL != "" || rt.Account.LastError != "" {
		t.Fatalf("account issues not cleared: %+v", rt.Account)
	}

	// Verify ON DELETE CASCADE removes bound api_keys row.
	if err := st.DeleteAccount(ctx, acc1.Account.ID); err != nil {
		t.Fatalf("DeleteAccount: %v", err)
	}
	if _, err := st.ResolveAPIKey(ctx, acc1.AccountAPIKey); err == nil {
		t.Fatal("expected bound account API key to be cascade-deleted")
	}
}
