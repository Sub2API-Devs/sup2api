package store_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/crypto"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/runtime-contract/gormpg"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pgdb/pgdbtool"
	"github.com/Sub2API-Devs/sup2api/next/sdk/testpg"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func openTestStore(t *testing.T, onInvalidated func(ctx context.Context, hashes ...string)) *store.Store {
	t.Helper()
	dsn := testpg.URL(t)

	var suffix [6]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		t.Fatalf("rand: %v", err)
	}
	schema := "cxhub_test_" + hex.EncodeToString(suffix[:])

	cipher, err := crypto.NewCipher("synthetic-store-test-master-secret-key")
	if err != nil {
		t.Fatalf("NewCipher: %v", err)
	}

	st, err := store.Open(store.Options{
		DatabaseURL:      dsn,
		Schema:           schema,
		MaxConns:         4,
		Cipher:           cipher,
		OnKeyInvalidated: onInvalidated,
	})
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}

	ctx := context.Background()
	if err := st.Migrate(ctx); err != nil {
		_ = st.Close()
		t.Fatalf("st.Migrate: %v", err)
	}
	// Verify Migrate is idempotent on subsequent calls.
	if err := st.Migrate(ctx); err != nil {
		_ = st.Close()
		t.Fatalf("st.Migrate (second run): %v", err)
	}

	t.Cleanup(func() {
		_ = st.Close()
		cfg, err := gormpg.ParseConfig(dsn)
		if err != nil {
			return
		}
		db, sqlDB, err := gormpg.Open(cfg, gormpg.Options{
			Pool: gormpg.Settings{MaxConns: 1},
			Gorm: &gorm.Config{SkipDefaultTransaction: true, DisableAutomaticPing: true, Logger: logger.Discard},
		})
		if err != nil {
			return
		}
		defer sqlDB.Close()
		_ = pgdbtool.DropSchema(context.Background(), db, schema)
	})
	return st
}

func TestStoreSchemaValidation(t *testing.T) {
	t.Parallel()

	cipher, err := crypto.NewCipher("synthetic-store-test-master-secret-key")
	if err != nil {
		t.Fatal(err)
	}
	for _, badSchema := range []string{"INVALID-SCHEMA!", "public", "pg_catalog", "information_schema", "pg_toast_1"} {
		_, err = store.Open(store.Options{
			DatabaseURL: "postgres://localhost:5432/unused",
			Schema:      badSchema,
			Cipher:      cipher,
		})
		if err == nil {
			t.Fatalf("expected invalid/forbidden schema error for %q", badSchema)
		}
	}
}

func TestStoreUsersAndCasbinPolicies(t *testing.T) {
	st := openTestStore(t, nil)
	ctx := context.Background()

	if err := st.EnsureBootstrapAdmin(ctx, "admin", ""); err == nil {
		t.Fatal("expected empty-DB bootstrap without password to fail")
	}
	if err := st.EnsureBootstrapAdmin(ctx, "admin", "synthetic-admin-pass-1"); err != nil {
		t.Fatalf("EnsureBootstrapAdmin: %v", err)
	}
	// Idempotent restart without password must succeed once a user exists.
	if err := st.EnsureBootstrapAdmin(ctx, "admin", ""); err != nil {
		t.Fatalf("EnsureBootstrapAdmin idempotent: %v", err)
	}

	u, err := st.AuthenticateUser(ctx, "admin", "synthetic-admin-pass-1")
	if err != nil {
		t.Fatalf("AuthenticateUser: %v", err)
	}
	if u.Username != "admin" || u.Role != store.RoleAdmin || u.Status != store.StatusActive {
		t.Fatalf("unexpected user: %+v", u)
	}

	if _, err := st.AuthenticateUser(ctx, "admin", "wrong-pass"); !errors.Is(err, store.ErrInvalidCredentials) {
		t.Fatalf("wrong password err = %v, want ErrInvalidCredentials", err)
	}

	fetched, err := st.GetUserByID(ctx, u.ID)
	if err != nil || fetched.Username != "admin" {
		t.Fatalf("GetUserByID = (%+v, %v)", fetched, err)
	}

	if err := st.EnsureDefaultCasbinPolicies(ctx); err != nil {
		t.Fatalf("EnsureDefaultCasbinPolicies: %v", err)
	}
	if err := st.EnsureDefaultCasbinPolicies(ctx); err != nil {
		t.Fatalf("EnsureDefaultCasbinPolicies idempotent: %v", err)
	}
	rules, err := st.ListCasbinRules(ctx)
	if err != nil || len(rules) < 10 {
		t.Fatalf("ListCasbinRules = (%d, %v)", len(rules), err)
	}
}

func TestStoreAccountLifecycleReauthAndAPIKeys(t *testing.T) {
	var mu sync.Mutex
	var invalidated []string
	st := openTestStore(t, func(_ context.Context, hashes ...string) {
		mu.Lock()
		defer mu.Unlock()
		invalidated = append(invalidated, hashes...)
	})
	ctx := context.Background()

	subUntil := time.Now().UTC().Add(30 * 24 * time.Hour).Truncate(time.Second)
	days := 2.5
	created, err := st.CreateOrUpdateOAuthAccount(ctx, store.UpsertAccountInput{
		Name:                    "Plus Team Alpha",
		AuthType:                "codex",
		Email:                   "alpha@example.test",
		ChatGPTAccountID:        "acct_alpha_01",
		PlanType:                "plus",
		SubscriptionActiveUntil: &subUntil,
		Originator:              "codex_cli_rs",
		UserAgent:               "codex_cli_rs/0.180.0",
		Tokens: store.TokenPayload{
			AccessToken:  "oa_access_initial",
			RefreshToken: "oa_refresh_initial",
			IDToken:      "oa_id_initial",
			ExpiresAt:    time.Now().Add(time.Hour).Unix(),
		},
		ProxyURL:              "https://proxyuser:secretProxyPass@198.51.100.10:8443/",
		AutoResetMode:         store.AutoModeOn,
		AutoResetThresholdDir: "lte",
		AutoResetDays:         &days,
		AutoCreditsMode:       store.AutoModeOff,
	})
	if err != nil {
		t.Fatalf("CreateOrUpdateOAuthAccount create: %v", err)
	}
	if !created.Created || !strings.HasPrefix(created.AccountAPIKey, "cxh_ak_") {
		t.Fatalf("unexpected created result: %+v", created)
	}
	if created.Account.ProxyDisplay != "https://p***@198.51.100.10:8443" {
		t.Fatalf("ProxyDisplay = %q", created.Account.ProxyDisplay)
	}
	origKey := created.AccountAPIKey
	origInstallID := created.Account.InstallationID
	if origInstallID == "" {
		t.Fatal("InstallationID should be auto-generated")
	}

	// Ensure ListAccounts exposes AccountAPIKey for admin copy, never leaks OpenAI tokens or proxy passwords.
	list, total, err := st.ListAccounts(ctx, store.ListAccountsFilter{Search: "alpha@example.test"})
	if err != nil || total != 1 || len(list) != 1 {
		t.Fatalf("ListAccounts = (%d, %d, %v)", len(list), total, err)
	}
	rawJSON, _ := json.Marshal(list[0])
	if strings.Contains(string(rawJSON), "oa_access_initial") || strings.Contains(string(rawJSON), "secretProxyPass") {
		t.Fatalf("AccountView leaked secret: %s", rawJSON)
	}
	if list[0].AccountAPIKey != origKey {
		t.Fatalf("ListAccounts AccountAPIKey = %q, want %q", list[0].AccountAPIKey, origKey)
	}

	// Verify runtime lookup by ID and by key hash.
	rt, keyID, err := st.GetAccountRuntimeByKeyHash(ctx, crypto.HashToken(origKey))
	if err != nil || keyID <= 0 {
		t.Fatalf("GetAccountRuntimeByKeyHash: (%+v, %d, %v)", rt, keyID, err)
	}
	if rt.Tokens.AccessToken != "oa_access_initial" || rt.ProxyURL != "https://proxyuser:secretProxyPass@198.51.100.10:8443" {
		t.Fatalf("unexpected decrypted runtime: %+v", rt)
	}

	// Re-authorize in place by AccountID without passing ProxyURL: must preserve cxh_ak_..., installation_id, proxy, and automation settings.
	errSt := store.StatusError
	errReason := "refresh token expired"
	if _, err := st.UpdateAccountFields(ctx, created.Account.ID, store.AccountPatch{Status: &errSt, StatusReason: &errReason}); err != nil {
		t.Fatalf("UpdateAccountFields status: %v", err)
	}
	reauthed, err := st.CreateOrUpdateOAuthAccount(ctx, store.UpsertAccountInput{
		AccountID: created.Account.ID,
		PlanType:  "pro",
		Tokens: store.TokenPayload{
			AccessToken:  "oa_access_reauthed",
			RefreshToken: "oa_refresh_reauthed",
			ExpiresAt:    time.Now().Add(2 * time.Hour).Unix(),
		},
	})
	if err != nil {
		t.Fatalf("CreateOrUpdateOAuthAccount reauth: %v", err)
	}
	if reauthed.Created || reauthed.AccountAPIKey != origKey {
		t.Fatalf("reauth must preserve cxh_ak_... key: got %q, want %q", reauthed.AccountAPIKey, origKey)
	}
	if reauthed.Account.InstallationID != origInstallID {
		t.Fatalf("reauth must preserve InstallationID: got %q, want %q", reauthed.Account.InstallationID, origInstallID)
	}
	if reauthed.Account.AutoResetMode != store.AutoModeOn || reauthed.Account.AutoCreditsMode != store.AutoModeOff ||
		reauthed.Account.AutoResetDays == nil || *reauthed.Account.AutoResetDays != 2.5 {
		t.Fatalf("reauth must preserve automation settings: %+v", reauthed.Account)
	}
	if reauthed.Account.Status != store.StatusActive || reauthed.Account.StatusReason != "" {
		t.Fatalf("reauth must restore active status: %+v", reauthed.Account)
	}

	rtAfter, err := st.GetAccountRuntimeByID(ctx, created.Account.ID)
	if err != nil {
		t.Fatalf("GetAccountRuntimeByID: %v", err)
	}
	if rtAfter.Tokens.AccessToken != "oa_access_reauthed" || rtAfter.ProxyURL != "https://proxyuser:secretProxyPass@198.51.100.10:8443" {
		t.Fatalf("reauth did not update tokens or lost proxy: %+v", rtAfter)
	}

	// Update quota, tokens, fields, and call stats.
	q5 := 42.5
	q7 := 88.0
	rc := 2
	hasCreds := true
	bal := "150.25"
	now := time.Now().UTC().Truncate(time.Second)
	if err := st.UpdateAccountQuota(ctx, created.Account.ID, store.QuotaSnapshotUpdate{
		Quota5hPercent:        &q5,
		Quota7dPercent:        &q7,
		ResetCreditsAvailable: &rc,
		ResetCreditsUpdatedAt: &now,
		CreditsHasCredits:     &hasCreds,
		CreditsBalance:        &bal,
	}); err != nil {
		t.Fatalf("UpdateAccountQuota: %v", err)
	}
	if err := st.RecordAccountCall(ctx, created.Account.ID, "", now); err != nil {
		t.Fatalf("RecordAccountCall ok: %v", err)
	}
	if err := st.RecordAccountCall(ctx, created.Account.ID, "upstream 429", now); err != nil {
		t.Fatalf("RecordAccountCall err: %v", err)
	}

	newName := "Pro Team Alpha Renamed"
	patched, err := st.UpdateAccountFields(ctx, created.Account.ID, store.AccountPatch{
		Name: &newName,
	})
	if err != nil || patched.Name != newName || patched.TotalRequests != 2 || patched.CreditsBalance != "150.25" {
		t.Fatalf("UpdateAccountFields = (%+v, %v)", patched, err)
	}

	// UpdateAccountTokens directly, then downgrade to free (subUntil == nil -> SQL NULL).
	if err := st.UpdateAccountTokens(ctx, created.Account.ID, store.TokenPayload{
		AccessToken:  "oa_access_refreshed_3",
		RefreshToken: "oa_refresh_refreshed_3",
		ExpiresAt:    now.Add(3 * time.Hour).Unix(),
	}, "pro", &subUntil, &now); err != nil {
		t.Fatalf("UpdateAccountTokens: %v", err)
	}
	if err := st.UpdateAccountTokens(ctx, created.Account.ID, store.TokenPayload{
		AccessToken:  "oa_access_refreshed_free",
		RefreshToken: "oa_refresh_refreshed_3",
		ExpiresAt:    now.Add(3 * time.Hour).Unix(),
	}, "free", nil, &now); err != nil {
		t.Fatalf("UpdateAccountTokens free downgrade: %v", err)
	}
	freeView, err := st.GetAccountViewByID(ctx, created.Account.ID)
	if err != nil || freeView.PlanType != "free" || freeView.SubscriptionActiveUntil != nil {
		t.Fatalf("expected free downgrade to clear SubscriptionActiveUntil to nil, got (%+v, %v)", freeView, err)
	}
	statusRows, err := st.ListAccountStatuses(ctx)
	if err != nil || len(statusRows) != 1 || statusRows[0].ID != created.Account.ID || statusRows[0].Status != store.StatusActive {
		t.Fatalf("ListAccountStatuses = (%+v, %v)", statusRows, err)
	}

	// Rotate cxh_ak_... key: old key must stop resolving immediately.
	rotatedKey, err := st.RotateAccountAPIKey(ctx, created.Account.ID)
	if err != nil {
		t.Fatalf("RotateAccountAPIKey: %v", err)
	}
	if rotatedKey == origKey || !strings.HasPrefix(rotatedKey, "cxh_ak_") {
		t.Fatalf("unexpected rotatedKey: %q", rotatedKey)
	}
	if _, err := st.ResolveAPIKey(ctx, origKey); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("old rotated key should not resolve, got err = %v", err)
	}
	resolvedRot, err := st.ResolveAPIKey(ctx, rotatedKey)
	if err != nil || resolvedRot.AccountID != created.Account.ID {
		t.Fatalf("ResolveAPIKey rotated = (%+v, %v)", resolvedRot, err)
	}
	if err := st.TouchAPIKey(ctx, resolvedRot.ID, now); err != nil {
		t.Fatalf("TouchAPIKey: %v", err)
	}

	// Admin API keys, overview stats, and hub settings.
	fixedAdm := "cxh_adm_11223344556677889900aabbccddeeff1122334455667788"
	admView1, admRaw1, err := st.CreateAdminAPIKey(ctx, "bootstrap", fixedAdm)
	if err != nil || admRaw1 != fixedAdm {
		t.Fatalf("CreateAdminAPIKey fixed: (%+v, %q, %v)", admView1, admRaw1, err)
	}
	admView1Dup, _, err := st.CreateAdminAPIKey(ctx, "bootstrap", fixedAdm)
	if err != nil || admView1Dup.ID != admView1.ID {
		t.Fatalf("CreateAdminAPIKey idempotent override failed: (%+v, %v)", admView1Dup, err)
	}
	admView2, admRaw2, err := st.CreateAdminAPIKey(ctx, "ops-cli", "")
	if err != nil || !strings.HasPrefix(admRaw2, "cxh_adm_") {
		t.Fatalf("CreateAdminAPIKey random: (%+v, %q, %v)", admView2, admRaw2, err)
	}
	admKeys, err := st.ListAdminAPIKeys(ctx)
	if err != nil || len(admKeys) != 2 {
		t.Fatalf("ListAdminAPIKeys = (%d, %v)", len(admKeys), err)
	}

	stats, err := st.GetOverviewStats(ctx)
	if err != nil {
		t.Fatalf("GetOverviewStats: %v", err)
	}
	if stats.TotalAccounts != 1 || stats.ActiveAccounts != 1 || stats.TotalRequests != 2 ||
		stats.TotalResetCredits != 2 || stats.AdminAPIKeys != 2 {
		t.Fatalf("unexpected OverviewStats: %+v", stats)
	}

	defaultSettings, err := st.GetHubSettings(ctx)
	if err != nil || string(defaultSettings) != "{}" {
		t.Fatalf("default GetHubSettings = (%s, %v)", defaultSettings, err)
	}
	if err := st.SaveHubSettings(ctx, []byte(`{"telemetry_enabled":true,"auto_reset_days":1.5}`)); err != nil {
		t.Fatalf("SaveHubSettings: %v", err)
	}
	savedSettings, err := st.GetHubSettings(ctx)
	if err != nil || !strings.Contains(string(savedSettings), `"telemetry_enabled"`) {
		t.Fatalf("GetHubSettings after save = (%s, %v)", savedSettings, err)
	}

	if err := st.DeleteAPIKey(ctx, admView2.ID); err != nil {
		t.Fatalf("DeleteAPIKey: %v", err)
	}
	if _, err := st.ResolveAPIKey(ctx, admRaw2); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("deleted admin key should not resolve: %v", err)
	}

	// DeleteAccount cascades to api_keys.
	if err := st.DeleteAccount(ctx, created.Account.ID); err != nil {
		t.Fatalf("DeleteAccount: %v", err)
	}
	if _, err := st.ResolveAPIKey(ctx, rotatedKey); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("cascaded account key should not resolve: %v", err)
	}

	mu.Lock()
	invCount := len(invalidated)
	mu.Unlock()
	if invCount < 3 {
		t.Fatalf("expected >= 3 key invalidation notifications (rotate, delete key, delete account), got %d", invCount)
	}
}
