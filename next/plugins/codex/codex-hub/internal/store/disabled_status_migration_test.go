package store_test

import (
	"context"
	"fmt"
	"testing"

	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/runtime-contract/gormpg"
	"github.com/Sub2API-Devs/sup2api/next/sdk/testpg"
)

// Migration 0003 brings accounts an older hub disabled back to active and leaves the others alone.
func TestMigration0003RestoresDisabledAccounts(t *testing.T) {
	st := openTestStore(t, nil)
	ctx := context.Background()

	cfg, err := gormpg.ParseConfig(testpg.URL(t))
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	cfg.RuntimeParams["search_path"] = st.Schema()
	db, sqlDB, err := gormpg.Open(cfg, gormpg.Options{
		Pool: gormpg.Settings{MaxConns: 1},
		Gorm: &gorm.Config{SkipDefaultTransaction: true, DisableAutomaticPing: true, Logger: logger.Discard},
	})
	if err != nil {
		t.Fatalf("gormpg.Open: %v", err)
	}
	defer sqlDB.Close()

	type row struct {
		id                     int64
		wantStatus, wantReason string
	}
	var rows []row
	for i, tc := range []struct{ status, wantStatus, wantReason string }{
		{"disabled", store.StatusActive, ""},
		{" Disabled ", store.StatusActive, ""},
		{store.StatusAuthExpired, store.StatusAuthExpired, "admin:disabled"},
		{store.StatusRateLimited, store.StatusRateLimited, "admin:disabled"},
	} {
		created, cErr := st.CreateOrUpdateOAuthAccount(ctx, store.UpsertAccountInput{
			Name:   fmt.Sprintf("legacy-%d", i),
			Email:  fmt.Sprintf("legacy-%d@example.com", i),
			Tokens: store.TokenPayload{AccessToken: fmt.Sprintf("at-%d", i)},
		})
		if cErr != nil {
			t.Fatalf("create account %d: %v", i, cErr)
		}
		id := created.Account.ID
		if uErr := db.Model(&store.GPTAccount{}).Where("id = ?", id).
			Updates(map[string]any{"status": tc.status, "status_reason": "admin:disabled"}).Error; uErr != nil {
			t.Fatalf("seed status %q: %v", tc.status, uErr)
		}
		rows = append(rows, row{id, tc.wantStatus, tc.wantReason})
	}
	if err := db.Where("version = ?", "0003_remove_disabled_account_status.sql").Delete(&store.SchemaMigration{}).Error; err != nil {
		t.Fatalf("forget migration 0003: %v", err)
	}
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	for _, r := range rows {
		view, err := st.GetAccountViewByID(ctx, r.id)
		if err != nil || view.Status != r.wantStatus || view.StatusReason != r.wantReason {
			t.Errorf("account %d = %+v, err %v; want status %q reason %q", r.id, view, err, r.wantStatus, r.wantReason)
		}
	}
}
