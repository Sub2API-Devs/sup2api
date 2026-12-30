package store_test

import (
	"context"
	"crypto/rand"
	"embed"
	"encoding/hex"
	"io/fs"
	"testing"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/Sub2API-Devs/sup2api/next/runtime-contract/gormpg"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pgdb/pgdbtool"
	"github.com/Sub2API-Devs/sup2api/next/sdk/testpg"
	"github.com/Sub2API-Devs/sup2api/next/subhub/crypto"
	"github.com/Sub2API-Devs/sup2api/next/subhub/store"
)

// deployedMigrations are the migration files of the deployed Codex Hub: the store must work on its real tables.
//
//go:embed testdata/*.sql
var deployedMigrations embed.FS

func migrationFS(t *testing.T) fs.FS {
	t.Helper()
	sub, err := fs.Sub(deployedMigrations, "testdata")
	if err != nil {
		t.Fatal(err)
	}
	return sub
}

func testCipher(t *testing.T) *crypto.Cipher {
	t.Helper()
	c, err := crypto.NewCipher("synthetic-store-test-master-secret-key")
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func testSchema(t *testing.T) string {
	t.Helper()
	var suffix [6]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		t.Fatal(err)
	}
	return "hub_test_" + hex.EncodeToString(suffix[:])
}

// openSchema opens an unmigrated store that drops its schema with the test. edit may change the options.
func openSchema(t *testing.T, edit func(*store.Options)) *store.BaseStore {
	t.Helper()
	opts := store.Options{
		DatabaseURL: testpg.URL(t), Schema: testSchema(t), MaxConns: 4, Cipher: testCipher(t),
		Identity: codexIdentity(), Migrations: migrationFS(t), ExtraResources: []string{"responses", "images"},
	}
	if edit != nil {
		edit(&opts)
	}
	st, err := store.Open(opts)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() {
		_ = st.Close()
		db := openPlainDB(t, "")
		if err := pgdbtool.DropSchema(context.Background(), db, opts.Schema); err != nil {
			t.Errorf("drop schema: %v", err)
		}
	})
	return st
}

func openTestStore(t *testing.T, onInvalidated func(ctx context.Context, hashes ...string)) *store.BaseStore {
	t.Helper()
	st := openSchema(t, func(o *store.Options) { o.OnKeyInvalidated = onInvalidated })
	for range 2 { // Migrate is idempotent
		if err := st.Migrate(context.Background()); err != nil {
			t.Fatalf("Migrate: %v", err)
		}
	}
	return st
}

// openPlainDB opens a single connection to the test database outside any store.
func openPlainDB(t *testing.T, searchPath string) *gorm.DB {
	t.Helper()
	cfg, err := gormpg.ParseConfig(testpg.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	if searchPath != "" {
		cfg.RuntimeParams["search_path"] = searchPath
	}
	db, sqlDB, err := gormpg.Open(cfg, gormpg.Options{
		Pool: gormpg.Settings{MaxConns: 1},
		Gorm: &gorm.Config{SkipDefaultTransaction: true, DisableAutomaticPing: true, Logger: logger.Discard},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	return db
}

// codexAccount is a platform model as a Hub declares it: the shared columns plus its own.
type codexAccount struct {
	store.BaseAccount `gorm:"embedded"`
	PlanType          string `gorm:"column:plan_type"`
}

func (codexAccount) TableName() string { return "gpt_accounts" }

func createAccount(t *testing.T, st *store.BaseStore, name string) (int64, string) {
	t.Helper()
	now := time.Now().UTC()
	acc := codexAccount{PlanType: "plus", BaseAccount: store.BaseAccount{
		Name: name, AuthType: "codex", Status: store.StatusActive, CredentialsEnc: []byte{0}, CreatedAt: now, UpdatedAt: now,
	}}
	var raw string
	err := st.DB().Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(&acc).Error; err != nil {
			return err
		}
		sealed, err := st.EncryptAccountCredentials(acc.ID, []byte(`{"access_token":"at-`+name+`"}`))
		if err != nil {
			return err
		}
		if err := tx.Model(&acc).Updates(map[string]any{"credentials_enc": sealed}).Error; err != nil {
			return err
		}
		raw, _, err = st.EnsureActiveAccountKeyTx(tx, acc.ID, name, now)
		return err
	})
	if err != nil {
		t.Fatalf("create account: %v", err)
	}
	return acc.ID, raw
}

func getAccount(t *testing.T, st *store.BaseStore, id int64) *store.BaseAccount {
	t.Helper()
	acc, err := st.GetBaseAccount(context.Background(), id)
	if err != nil {
		t.Fatalf("GetBaseAccount(%d): %v", id, err)
	}
	return acc
}
