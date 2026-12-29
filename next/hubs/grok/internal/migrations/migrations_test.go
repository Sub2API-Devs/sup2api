package migrations_test

import (
	"strings"
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/migrations"
	subhubstore "github.com/Sub2API-Devs/sup2api/next/subhub/store"
)

func TestEmbeddedMigrations(t *testing.T) {
	files, err := subhubstore.LoadMigrations(migrations.FS)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 || files[0].Version != "0001_init.sql" {
		t.Fatalf("migrations = %+v", files)
	}
	for _, table := range []string{"users", "casbin_rule", "accounts", "api_keys", "hub_settings"} {
		if !strings.Contains(files[0].SQL, "CREATE TABLE "+table+" (") {
			t.Errorf("0001_init.sql does not create %s", table)
		}
	}
}
