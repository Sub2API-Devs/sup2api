package store_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"slices"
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

func TestStoreOpenScrubsDSNSecretsAndCaseInsensitiveSearchPath(t *testing.T) {
	cipher, err := crypto.NewCipher("synthetic-store-test-master-secret-key")
	if err != nil {
		t.Fatal(err)
	}

	// 1. Malformed DSN with embedded secret password must NEVER leak in error text.
	_, err = store.Open(store.Options{
		DatabaseURL: "postgres://postgres:top-secret-db-pass-7788@[malformed-host/db",
		Schema:      "codex_hub",
		Cipher:      cipher,
	})
	if err == nil {
		t.Fatal("expected invalid DATABASE_URL error")
	}
	if strings.Contains(err.Error(), "top-secret-db-pass-7788") {
		t.Fatalf("DATABASE_URL password leaked in error: %v", err)
	}
	if !strings.Contains(err.Error(), "invalid DATABASE_URL") {
		t.Fatalf("unexpected scrubbed error: %v", err)
	}

	// 2. Pool param hint from gormpg ("database DSN: ...") is preserved without password leak.
	_, err = store.Open(store.Options{
		DatabaseURL: "postgres://postgres:top-secret-db-pass-7788@localhost:5432/db?pool_max_conns=10",
		Schema:      "codex_hub",
		Cipher:      cipher,
	})
	if err == nil || !strings.Contains(err.Error(), "database DSN:") || strings.Contains(err.Error(), "top-secret-db-pass-7788") {
		t.Fatalf("expected clean database DSN pool param hint, got: %v", err)
	}

	// 3. Uppercase SEARCH_PATH query param must be replaced cleanly by Schema.
	baseDSN := testpg.URL(t)
	sep := "?"
	if strings.Contains(baseDSN, "?") {
		sep = "&"
	}
	dsnWithUpperSearchPath := baseDSN + sep + "SEARCH_PATH=public"

	var suffix [6]byte
	_, _ = rand.Read(suffix[:])
	schema := "cxhub_sp_" + hex.EncodeToString(suffix[:])

	st, err := store.Open(store.Options{
		DatabaseURL: dsnWithUpperSearchPath,
		Schema:      schema,
		MaxConns:    2,
		Cipher:      cipher,
	})
	if err != nil {
		t.Fatalf("store.Open with uppercase SEARCH_PATH failed: %v", err)
	}
	t.Cleanup(func() {
		_ = st.Close()
		cfg, pErr := gormpg.ParseConfig(baseDSN)
		if pErr == nil {
			if db, sqlDB, oErr := gormpg.Open(cfg, gormpg.Options{
				Pool: gormpg.Settings{MaxConns: 1},
				Gorm: &gorm.Config{SkipDefaultTransaction: true, DisableAutomaticPing: true, Logger: logger.Discard},
			}); oErr == nil {
				_ = pgdbtool.DropSchema(context.Background(), db, schema)
				_ = sqlDB.Close()
			}
		}
	})
	if err := st.Migrate(context.Background()); err != nil {
		t.Fatalf("Migrate with uppercase SEARCH_PATH failed: %v", err)
	}
}

func TestBootstrapAdminEmptyPasswordFailsFastOnEmptyDB(t *testing.T) {
	st := openTestStore(t, nil)
	ctx := context.Background()

	err := st.EnsureBootstrapAdmin(ctx, "admin", "")
	if err == nil || !strings.Contains(err.Error(), "admin password is required") {
		t.Fatalf("EnsureBootstrapAdmin with empty password on empty DB: err = %v, want admin password required error", err)
	}
}

func TestTransitionStatusNeverOverwritesDisabledAndEvictsKeys(t *testing.T) {
	var mu sync.Mutex
	var evicted []string
	st := openTestStore(t, func(_ context.Context, hashes ...string) {
		mu.Lock()
		evicted = append(evicted, hashes...)
		mu.Unlock()
	})
	ctx := context.Background()

	created, err := st.CreateOrUpdateOAuthAccount(ctx, store.UpsertAccountInput{
		Name:     "atomic-acc",
		AuthType: "codex_oauth",
		Email:    "atomic@example.com",
		ProxyURL: "http://puser:ppass@10.20.30.40:8080",
		Tokens: store.TokenPayload{
			AccessToken:  "at-init",
			RefreshToken: "rt-must-survive",
			IDToken:      "id-init",
			ExpiresAt:    1_900_000_000,
		},
	})
	if err != nil {
		t.Fatalf("CreateOrUpdateOAuthAccount: %v", err)
	}
	accID := created.Account.ID
	keyHash := crypto.HashToken(created.AccountAPIKey)

	// 1. DeleteAPIKey MUST refuse to delete an account's cxh_ak_... key!
	resolved, err := st.ResolveAPIKey(ctx, created.AccountAPIKey)
	if err != nil {
		t.Fatalf("ResolveAPIKey: %v", err)
	}
	if err := st.DeleteAPIKey(ctx, resolved.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("DeleteAPIKey(account key %d) = %v, want ErrNotFound", resolved.ID, err)
	}
	if _, err := st.ResolveAPIKey(ctx, created.AccountAPIKey); err != nil {
		t.Fatalf("account key must survive DeleteAPIKey: %v", err)
	}

	// 2. Auto-degrade active -> rate_limited works.
	changed, err := st.TransitionAccountStatus(ctx, accID, store.StatusRateLimited, "5h exhausted")
	if err != nil || !changed {
		t.Fatalf("TransitionAccountStatus active->rate_limited: changed=%v err=%v", changed, err)
	}

	// 3. Admin manually disables account via UpdateAccountFields -> evicts bound key hash!
	disabled := store.StatusDisabled
	if _, err := st.UpdateAccountFields(ctx, accID, store.AccountPatch{Status: &disabled}); err != nil {
		t.Fatalf("UpdateAccountFields(disabled): %v", err)
	}
	mu.Lock()
	hasEvicted := slices.Contains(evicted, keyHash)
	mu.Unlock()
	if !hasEvicted {
		t.Fatalf("expected UpdateAccountFields status patch to evict bound key hash %s, got %v", keyHash, evicted)
	}

	// 4. In-flight automatic transitions (to active, rate_limited, auth_expired, error) MUST NEVER overwrite disabled!
	for _, target := range []string{store.StatusActive, store.StatusRateLimited, store.StatusAuthExpired, store.StatusError} {
		ok, tErr := st.TransitionAccountStatus(ctx, accID, target, "concurrent outcome")
		if tErr != nil || ok {
			t.Fatalf("TransitionAccountStatus(disabled -> %s) = (%v, %v), want (false, nil)", target, ok, tErr)
		}
	}
	view, err := st.GetAccountViewByID(ctx, accID)
	if err != nil || view.Status != store.StatusDisabled {
		t.Fatalf("status after attempted automatic transitions = %q, err=%v; want disabled", view.Status, err)
	}

	// 5. Explicit same-account re-auth without refresh_token preserves existing RefreshToken & IDToken, leaves disabled -> active, and ClearProxy works!
	reauthed, err := st.CreateOrUpdateOAuthAccount(ctx, store.UpsertAccountInput{
		AccountID: accID,
		AuthType:  "codex_oauth",
		Email:     "ATOMIC@example.com",
		Tokens: store.TokenPayload{
			AccessToken:  "at-reauthed",
			RefreshToken: "", // omitted!
			IDToken:      "", // omitted!
			ExpiresAt:    1_900_000_999,
		},
	})
	if err != nil {
		t.Fatalf("reauth without refresh_token: %v", err)
	}
	if reauthed.Account.Status != store.StatusActive || reauthed.Account.ProxyDisplay == "" {
		t.Fatalf("expected active status and preserved proxy after reauth, got %+v", reauthed.Account)
	}
	rt, err := st.GetAccountRuntimeByID(ctx, accID)
	if err != nil {
		t.Fatalf("GetAccountRuntimeByID: %v", err)
	}
	if rt.Tokens.RefreshToken != "rt-must-survive" || rt.Tokens.IDToken != "id-init" {
		t.Fatalf("tokens = %+v, want preserved rt-must-survive and id-init", rt.Tokens)
	}

	// ClearProxy: true & ClearClientIdentity: true explicitly clear saved proxy and persona on reauth.
	orig := "codex_vscode"
	ua := "codex_vscode/0.180.0"
	if _, err := st.UpdateAccountFields(ctx, accID, store.AccountPatch{Originator: &orig, UserAgent: &ua}); err != nil {
		t.Fatalf("set persona: %v", err)
	}
	q5 := 75.0
	rc := 2
	hasCred := true
	bal := "50.00"
	now := time.Now().UTC()
	if err := st.UpdateAccountQuota(ctx, accID, store.QuotaSnapshotUpdate{
		Quota5hPercent:        &q5,
		Quota5hResetAt:        &now,
		ResetCreditsAvailable: &rc,
		ResetCreditsUpdatedAt: &now,
		CreditsHasCredits:     &hasCred,
		CreditsBalance:        &bal,
	}); err != nil {
		t.Fatalf("UpdateAccountQuota: %v", err)
	}
	if err := st.RecordAccountCall(ctx, accID, "boom", now); err != nil {
		t.Fatalf("RecordAccountCall: %v", err)
	}

	// Rotate key, then re-auth passing the OLD rotated key + valid AccountID (BIZ-11),
	// ClearClientIdentity (BIZ-13), and a DIFFERENT ChatGPTAccountID (BIZ-10)!
	newKey, err := st.RotateAccountAPIKey(ctx, accID)
	if err != nil {
		t.Fatalf("RotateAccountAPIKey: %v", err)
	}
	switched, err := st.CreateOrUpdateOAuthAccount(ctx, store.UpsertAccountInput{
		AccountID:           accID,
		AccountAPIKey:       created.AccountAPIKey, // stale rotated key!
		Email:               "other@example.com",
		ChatGPTAccountID:    "org-switched-99",
		PlanType:            "plus",
		ClearProxy:          true,
		ClearClientIdentity: true,
		Tokens:              store.TokenPayload{AccessToken: "at-switched"},
	})
	if err != nil {
		t.Fatalf("reauth with stale key + AccountID + switched identity: %v", err)
	}
	if switched.AccountAPIKey != newKey {
		t.Fatalf("expected active rotated key %q, got %q", newKey, switched.AccountAPIKey)
	}
	if switched.Account.ProxyDisplay != "" || switched.Account.Originator != "" || switched.Account.UserAgent != "" {
		t.Fatalf("expected cleared proxy & client identity, got %+v", switched.Account)
	}
	if switched.Account.Quota5hPercent != nil || switched.Account.Quota5hResetAt != nil ||
		switched.Account.ResetCreditsAvailable != 0 || switched.Account.CreditsHasCredits ||
		switched.Account.CreditsBalance != "" || switched.Account.LastError != "" || switched.Account.LastErrorAt != nil {
		t.Fatalf("expected stale quota/credits/errors cleared on ChatGPT account switch, got %+v", switched.Account)
	}
	rtSwitched, err := st.GetAccountRuntimeByID(ctx, accID)
	if err != nil {
		t.Fatalf("GetAccountRuntimeByID switched: %v", err)
	}
	if rtSwitched.Tokens.RefreshToken != "" || rtSwitched.Tokens.IDToken != "" {
		t.Fatalf("different ChatGPT account must NOT inherit old RefreshToken/IDToken, got %+v", rtSwitched.Tokens)
	}
}
