package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/logger"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/config"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/crypto"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/migrations"
	"github.com/Sub2API-Devs/sup2api/next/runtime-contract/gormpg"
)

var (
	aadAccountCredentials = []byte("codex_hub:gpt_accounts:credentials")
	aadAccountProxy       = []byte("codex_hub:gpt_accounts:proxy")
	aadAPIKey             = []byte("codex_hub:api_keys:key")
)

// Options configures PostgreSQL connection pooling, schema binding, and encryption.
type Options struct {
	DatabaseURL      string
	Schema           string
	MaxConns         int
	Cipher           *crypto.Cipher
	OnKeyInvalidated func(ctx context.Context, keyHashes ...string)
}

// Store manages all persistent PostgreSQL operations in the codex_hub schema.
type Store struct {
	db               *gorm.DB
	sqlDB            *sql.DB
	schema           string
	cipher           *crypto.Cipher
	onKeyInvalidated func(ctx context.Context, keyHashes ...string)
}

// ValidateSchema validates a PostgreSQL schema identifier against ^[a-z_][a-z0-9_]{0,62}$
// and forbids shared or system schemas.
func ValidateSchema(schema string) error {
	return config.ValidateSchema(schema)
}

// Open parses the PostgreSQL DSN, pins search_path to opts.Schema, and opens a GORM pool.
func Open(opts Options) (*Store, error) {
	if strings.TrimSpace(opts.DatabaseURL) == "" {
		return nil, errors.New("store: DatabaseURL is required")
	}
	if opts.Cipher == nil {
		return nil, errors.New("store: Cipher is required")
	}
	schema := strings.TrimSpace(opts.Schema)
	if schema == "" {
		schema = config.DefaultDBSchema
	}
	if err := ValidateSchema(schema); err != nil {
		return nil, err
	}
	maxConns := opts.MaxConns
	if maxConns <= 0 {
		maxConns = config.DefaultPGMaxConns
	}

	cfg, err := gormpg.ParseConfig(opts.DatabaseURL)
	if err != nil {
		if strings.HasPrefix(err.Error(), "database DSN:") {
			return nil, fmt.Errorf("store: %s", err.Error())
		}
		return nil, errors.New("store: invalid DATABASE_URL")
	}
	for k := range cfg.RuntimeParams {
		if strings.EqualFold(k, "search_path") {
			delete(cfg.RuntimeParams, k)
		}
	}
	cfg.RuntimeParams["search_path"] = schema

	db, sqlDB, err := gormpg.Open(cfg, gormpg.Options{
		Pool: gormpg.Settings{
			MaxConns:        maxConns,
			MaxConnLifetime: time.Hour,
			MaxConnIdleTime: 30 * time.Minute,
		},
		Gorm: &gorm.Config{
			SkipDefaultTransaction: true,
			DisableAutomaticPing:   true,
			Logger:                 logger.Discard,
		},
	})
	if err != nil {
		return nil, err
	}
	return &Store{
		db:               db,
		sqlDB:            sqlDB,
		schema:           schema,
		cipher:           opts.Cipher,
		onKeyInvalidated: opts.OnKeyInvalidated,
	}, nil
}

// Schema returns the bound PostgreSQL schema name.
func (s *Store) Schema() string { return s.schema }

// Cipher returns the AEAD cipher configured on this Store.
func (s *Store) Cipher() *crypto.Cipher { return s.cipher }

// Ping verifies database connectivity on the underlying connection pool.
func (s *Store) Ping(ctx context.Context) error {
	if s == nil || s.sqlDB == nil {
		return errors.New("store: database not open")
	}
	return s.sqlDB.PingContext(ctx)
}

// Close closes the underlying database connection pool.
func (s *Store) Close() error {
	if s == nil || s.sqlDB == nil {
		return nil
	}
	return s.sqlDB.Close()
}

func (s *Store) notifyInvalidatedKeys(ctx context.Context, hashes ...string) {
	if s.onKeyInvalidated == nil || len(hashes) == 0 {
		return
	}
	s.onKeyInvalidated(ctx, hashes...)
}

// Migrate creates the target schema and schema_migrations table if needed,
// and applies each unapplied SQL migration file inside its own transaction.
func (s *Store) Migrate(ctx context.Context) error {
	files, err := migrations.List()
	if err != nil {
		return err
	}
	appliedList, err := s.ensureMigrationSchema(ctx)
	if err != nil {
		return err
	}

	applied := make(map[string]bool, len(appliedList))
	for _, v := range appliedList {
		applied[v] = true
	}
	for _, f := range files {
		if applied[f.Version] {
			continue
		}
		if err := s.applyMigrationFile(ctx, f); err != nil {
			return fmt.Errorf("store: apply migration %s: %w", f.Version, err)
		}
	}
	return s.migrateLegacyCiphertexts(ctx)
}

func (s *Store) ensureMigrationSchema(ctx context.Context) ([]string, error) {
	var appliedList []string
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec("SELECT pg_advisory_xact_lock(hashtext('codex_hub_migrate'))").Error; err != nil {
			return fmt.Errorf("store: acquire migration lock: %w", err)
		}
		if err := tx.Exec("CREATE SCHEMA IF NOT EXISTS ?", clause.Table{Name: s.schema}).Error; err != nil {
			return fmt.Errorf("store: create schema %s: %w", s.schema, err)
		}
		if err := tx.Exec("SET LOCAL search_path TO ?", clause.Table{Name: s.schema}).Error; err != nil {
			return fmt.Errorf("store: set search_path %s: %w", s.schema, err)
		}
		if err := tx.Exec(`CREATE TABLE IF NOT EXISTS schema_migrations (
			version VARCHAR(128) PRIMARY KEY,
			applied_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
		)`).Error; err != nil {
			return fmt.Errorf("store: create schema_migrations: %w", err)
		}
		return tx.Model(&SchemaMigration{}).Pluck("version", &appliedList).Error
	})
	return appliedList, err
}

func (s *Store) applyMigrationFile(ctx context.Context, f migrations.File) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec("SELECT pg_advisory_xact_lock(hashtext('codex_hub_migrate'))").Error; err != nil {
			return err
		}
		if err := tx.Exec("SET LOCAL search_path TO ?", clause.Table{Name: s.schema}).Error; err != nil {
			return err
		}
		var count int64
		if err := tx.Model(&SchemaMigration{}).Where("version = ?", f.Version).Count(&count).Error; err != nil {
			return err
		}
		if count > 0 {
			return nil
		}
		if err := tx.Exec(f.SQL).Error; err != nil {
			return err
		}
		return tx.Create(&SchemaMigration{
			Version:   f.Version,
			AppliedAt: time.Now().UTC(),
		}).Error
	})
}
