package store_test

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"testing"
	"testing/fstest"
	"time"

	"gorm.io/gorm"

	"github.com/Sub2API-Devs/sup2api/next/subhub/crypto"
	"github.com/Sub2API-Devs/sup2api/next/subhub/store"
)

// During a rolling upgrade the deployed Hub, which spells the lock name inside the statement, and this store, which
// binds it, must exclude each other.
func TestMigrationLockExcludesTheDeployedHub(t *testing.T) {
	st := openSchema(t, nil)
	ctx := context.Background()
	db := openPlainDB(t, "")

	var literal, bound int64
	if err := db.Raw("SELECT hashtext('codex_hub_migrate')::bigint").Scan(&literal).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Raw("SELECT hashtext(?)::bigint", codexIdentity().MigrateLock).Scan(&bound).Error; err != nil {
		t.Fatal(err)
	}
	if literal != bound || literal == 0 {
		t.Fatalf("hashtext literal = %d, bound = %d", literal, bound)
	}

	done := make(chan error, 1)
	err := db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec("SELECT pg_advisory_xact_lock(hashtext('codex_hub_migrate'))").Error; err != nil {
			return err
		}
		blocked, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
		defer cancel()
		if err := st.Migrate(blocked); err == nil || !errors.Is(blocked.Err(), context.DeadlineExceeded) {
			t.Errorf("Migrate ran while the deployed Hub held the lock (err = %v)", err)
		}
		go func() { done <- st.Migrate(ctx) }()
		select {
		case err := <-done:
			t.Errorf("Migrate finished while the lock was held: %v", err)
			done <- err
		case <-time.After(200 * time.Millisecond):
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Migrate after the lock was free: %v", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("Migrate still waits after the lock was released")
	}
}

func TestMigrateConcurrentlyAppliesEachFileOnce(t *testing.T) {
	st := openSchema(t, func(o *store.Options) {
		o.Migrations = fstest.MapFS{
			"0001_init.sql":  {Data: mustReadMigration(t, "0001_init.sql")},
			"0002_probe.sql": {Data: []byte("CREATE TABLE once_only (id INT)")},
		}
	})
	errs := make(chan error, 3)
	for range cap(errs) {
		go func() { errs <- st.Migrate(context.Background()) }()
	}
	for range cap(errs) {
		if err := <-errs; err != nil {
			t.Errorf("concurrent Migrate: %v", err)
		}
	}
	var versions []string
	if err := st.DB().Model(&store.SchemaMigration{}).Order("version").Pluck("version", &versions).Error; err != nil || len(versions) != 2 {
		t.Fatalf("versions = %v, %v", versions, err)
	}
}

func mustReadMigration(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := deployedMigrations.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestFailedMigrationLeavesNothingBehind(t *testing.T) {
	st := openSchema(t, func(o *store.Options) {
		o.Migrations = fstest.MapFS{"0001.sql": {Data: []byte("CREATE TABLE half (id INT); SELECT no_such_function();")}}
	})
	if err := st.Migrate(context.Background()); err == nil {
		t.Fatal("a broken migration succeeded")
	}
	db := openPlainDB(t, st.Schema())
	if db.Migrator().HasTable("half") {
		t.Error("the failed migration was not rolled back")
	}
}

// Rows sealed before ciphertexts were bound to their row are re-sealed by Migrate and readable before and after.
func TestLegacyCiphertextsAreUpgraded(t *testing.T) {
	st := openTestStore(t, nil)
	ctx := context.Background()
	id, raw := createAccount(t, st, "legacy")
	c := testCipher(t)
	legacy := func(plain, aad string) []byte {
		sealed, err := c.Encrypt([]byte(plain), []byte(aad))
		if err != nil {
			t.Fatal(err)
		}
		return sealed
	}
	if err := st.DB().Model(&codexAccount{}).Where("id = ?", id).Updates(map[string]any{
		"credentials_enc": legacy("creds", "codex_hub:gpt_accounts:credentials"),
		"proxy_enc":       legacy("http://p:1", "codex_hub:gpt_accounts:proxy"),
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := st.DB().Model(&store.APIKey{}).Where("account_id = ?", id).
		Update("key_enc", legacy(raw, "codex_hub:api_keys:key")).Error; err != nil {
		t.Fatal(err)
	}
	admin, _, err := st.CreateAdminAPIKey(ctx, "ops", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.DB().Model(&store.APIKey{}).Where("id = ?", admin.ID).Update("key_enc", []byte("old")).Error; err != nil {
		t.Fatal(err)
	}

	check := func(when string) {
		t.Helper()
		acc := getAccount(t, st, id)
		creds, err := st.DecryptAccountCredentials(id, acc.CredentialsEnc)
		if err != nil || string(creds) != "creds" {
			t.Errorf("%s: credentials = %q, %v", when, creds, err)
		}
		proxy, err := st.DecryptAccountProxy(id, acc.ProxyEnc)
		if err != nil || proxy != "http://p:1" {
			t.Errorf("%s: proxy = %q, %v", when, proxy, err)
		}
		if got, err := st.RevealAccountAPIKey(ctx, id); err != nil || got != raw {
			t.Errorf("%s: key = %q, %v", when, got, err)
		}
	}
	check("before")
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	check("after")

	acc := getAccount(t, st, id)
	aad := crypto.NewAADBuilder("codex_hub", "gpt_accounts")
	if _, err := c.Decrypt(acc.CredentialsEnc, aad.AccountCredentials(id)); err != nil {
		t.Errorf("credentials are not bound to the row: %v", err)
	}
	if _, err := st.DecryptAccountCredentials(id+1, acc.CredentialsEnc); err == nil {
		t.Error("credentials open for another account")
	}
	var adminRow store.APIKey
	if err := st.DB().Where("id = ?", admin.ID).First(&adminRow).Error; err != nil || len(adminRow.KeyEnc) != 0 {
		t.Errorf("admin key_enc = %x, %v; want it cleared", adminRow.KeyEnc, err)
	}
	// A second run rewrites nothing.
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if again := getAccount(t, st, id); !bytes.Equal(again.CredentialsEnc, acc.CredentialsEnc) {
		t.Errorf("credentials were sealed again: %s", hex.EncodeToString(again.CredentialsEnc[:4]))
	}
}
