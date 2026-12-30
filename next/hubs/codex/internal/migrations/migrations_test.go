package migrations_test

import (
	"strings"
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/migrations"
	subhubstore "github.com/Sub2API-Devs/sup2api/next/subhub/store"
)

func TestEmbeddedMigrationsList(t *testing.T) {
	t.Parallel()

	files, err := subhubstore.LoadMigrations(migrations.FS)
	if err != nil {
		t.Fatalf("LoadMigrations: %v", err)
	}
	if len(files) < 3 || files[0].Version != "0001_init.sql" || files[1].Version != "0002_account_parity_fields.sql" ||
		files[2].Version != "0003_remove_disabled_account_status.sql" {
		t.Fatalf("unexpected migrations list: %+v", files)
	}
	sql := files[0].SQL
	for _, table := range []string{"users", "casbin_rule", "gpt_accounts", "api_keys", "hub_settings"} {
		if !strings.Contains(sql, "CREATE TABLE IF NOT EXISTS "+table) {
			t.Fatalf("0001_init.sql missing table %s", table)
		}
	}
	sql2 := files[1].SQL
	for _, col := range []string{"pin_user_agent_version", "token_expires_at"} {
		if !strings.Contains(sql2, col) {
			t.Fatalf("0002_account_parity_fields.sql missing column %s", col)
		}
	}
}
