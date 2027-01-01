package store_test

import (
	"context"
	"errors"
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/store"
)

func saveTimezoneAccount(t *testing.T, st *store.Store, in store.UpsertAccountInput) store.AccountView {
	t.Helper()
	in.Tokens = store.TokenPayload{AccessToken: "at"}
	saved, err := st.CreateOrUpdateOAuthAccount(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	return saved.Account
}

// Migration 0005 keeps the accounts that exist in Etc/UTC, which is what they send, and lets new ones follow their proxy.
func TestMigration0005KeepsExistingAccountsInUTC(t *testing.T) {
	st := openTestStore(t, nil)
	ctx, db := context.Background(), st.DB()
	old := saveTimezoneAccount(t, st, store.UpsertAccountInput{Name: "old", ProxyURL: "http://198.51.100.9:8080"})
	direct := saveTimezoneAccount(t, st, store.UpsertAccountInput{Name: "old without a proxy"})

	again := func() {
		t.Helper()
		if err := db.Where("version = ?", "0005_account_timezone.sql").Delete(&store.SchemaMigration{}).Error; err != nil {
			t.Fatal(err)
		}
		if err := st.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
	}
	zoneOf := func(id int64) store.AccountTimezoneState {
		t.Helper()
		view, err := st.GetAccountViewByID(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return view.AccountTimezoneState
	}
	if err := db.Exec("ALTER TABLE gpt_accounts DROP COLUMN timezone, DROP COLUMN proxy_timezone, DROP COLUMN proxy_timezone_fp").Error; err != nil {
		t.Fatal(err)
	}
	again()
	for _, id := range []int64{old.ID, direct.ID} {
		if got := zoneOf(id); got != (store.AccountTimezoneState{Timezone: "Etc/UTC"}) {
			t.Errorf("existing account = %+v", got)
		}
	}

	fresh := saveTimezoneAccount(t, st, store.UpsertAccountInput{Name: "new"})
	// An older version, after a rollback, does not name the column.
	if err := db.Exec("INSERT INTO gpt_accounts (name, credentials_enc) VALUES ('older version', '')").Error; err != nil {
		t.Fatal(err)
	}
	var byDefault string
	if err := db.Table("gpt_accounts").Where("name = ?", "older version").Select("timezone").Scan(&byDefault).Error; err != nil {
		t.Fatal(err)
	}
	if fresh.Timezone != "proxy" || byDefault != "proxy" {
		t.Errorf("new accounts = %q, %q", fresh.Timezone, byDefault)
	}

	berlin := "Europe/Berlin"
	if _, err := st.UpdateAccountFields(ctx, direct.ID, store.AccountPatch{Timezone: &berlin}); err != nil {
		t.Fatal(err)
	}
	again() // a second run changes nothing
	if a, b, c := zoneOf(old.ID), zoneOf(fresh.ID), zoneOf(direct.ID); a.Timezone != "Etc/UTC" || b.Timezone != "proxy" || c.Timezone != berlin {
		t.Errorf("after a second run: %+v, %+v, %+v", a, b, c)
	}
}

func TestAccountTimezoneIsStored(t *testing.T) {
	st := openTestStore(t, nil)
	ctx := context.Background()
	acc := saveTimezoneAccount(t, st, store.UpsertAccountInput{Name: "a", ProxyURL: "http://198.51.100.9:8080"})

	if err := st.SaveProxyTimezone(ctx, acc.ID, "Asia/Shanghai", "0123456789abcdef"); err != nil {
		t.Fatal(err)
	}
	rt, err := st.GetAccountRuntimeByID(ctx, acc.ID)
	if err != nil {
		t.Fatal(err)
	}
	want := store.AccountTimezoneState{Timezone: "proxy", ProxyTimezone: "Asia/Shanghai", ProxyTimezoneFP: "0123456789abcdef"}
	if rt.Account.AccountTimezoneState != want {
		t.Errorf("stored %+v", rt.Account.AccountTimezoneState)
	}
	stored, err := st.GetAccountViewByID(ctx, acc.ID)
	if err != nil {
		t.Fatal(err)
	}
	if d := stored.UpdatedAt.Sub(acc.UpdatedAt).Abs().Microseconds(); d > 1 { // PostgreSQL rounds to microseconds
		t.Errorf("updated_at moved from %s to %s", acc.UpdatedAt, stored.UpdatedAt)
	}

	utc := "UTC" // kept as written
	patched, err := st.UpdateAccountFields(ctx, acc.ID, store.AccountPatch{Timezone: &utc})
	if err != nil || patched.Timezone != "UTC" || patched.ProxyTimezone != "Asia/Shanghai" {
		t.Errorf("patched %+v, %v", patched, err)
	}
	again := saveTimezoneAccount(t, st, store.UpsertAccountInput{AccountID: acc.ID})
	if again.Timezone != "UTC" || again.ProxyTimezone != "Asia/Shanghai" {
		t.Errorf("after another login %+v", again.AccountTimezoneState)
	}
	if err := st.SaveProxyTimezone(ctx, acc.ID+1000, "", ""); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("unknown account: %v", err)
	}
}
