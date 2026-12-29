// Package store persists what every Hub shares in PostgreSQL: console users, RBAC rules, settings, API keys and the
// common account columns. A Hub embeds BaseStore and adds its own account columns and queries.
package store

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/Sub2API-Devs/sup2api/next/runtime-contract/gormpg"
	"github.com/Sub2API-Devs/sup2api/next/subhub/config"
	"github.com/Sub2API-Devs/sup2api/next/subhub/crypto"
	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

// Options configures PostgreSQL connection pooling, schema binding, and encryption.
type Options struct {
	DatabaseURL string
	Schema      string // empty means Identity.DefaultSchema
	MaxConns    int
	Cipher      *crypto.Cipher
	Identity    hubcore.HubIdentity
	// Migrations holds the Hub's own *.sql files at its root. They create the shared tables too.
	Migrations fs.FS
	// ExtraResources are the data-plane RBAC resources account keys may use; see DefaultCasbinRules.
	ExtraResources   []string
	OnKeyInvalidated func(ctx context.Context, keyHashes ...string)
}

// BaseStore manages the shared PostgreSQL state of one Hub in its own schema.
type BaseStore struct {
	db               *gorm.DB
	sqlDB            *sql.DB
	schema           string
	accountTable     string
	migrateLock      string
	migrations       fs.FS
	cipher           *crypto.Cipher
	aad              *crypto.AADBuilder
	prefixes         crypto.KeyPrefixes
	extraResources   []string
	onKeyInvalidated func(ctx context.Context, keyHashes ...string)
}

// ValidateSchema validates a PostgreSQL schema identifier against ^[a-z_][a-z0-9_]{0,62}$
// and forbids shared or system schemas.
func ValidateSchema(schema string) error {
	return config.ValidateSchema(schema)
}

// Open parses the PostgreSQL DSN, pins search_path to opts.Schema, and opens a GORM pool.
func Open(opts Options) (*BaseStore, error) {
	if strings.TrimSpace(opts.DatabaseURL) == "" {
		return nil, errors.New("store: DatabaseURL is required")
	}
	if opts.Cipher == nil {
		return nil, errors.New("store: Cipher is required")
	}
	id := opts.Identity
	if err := id.Validate(); err != nil {
		return nil, err
	}
	// The table name has the same identifier rules as the schema, minus the reserved names.
	if err := ValidateSchema(id.AccountTable); err != nil {
		return nil, fmt.Errorf("store: account table: %w", err)
	}
	schema := cmp.Or(strings.TrimSpace(opts.Schema), id.DefaultSchema)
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
	return &BaseStore{
		db:               db,
		sqlDB:            sqlDB,
		schema:           schema,
		accountTable:     id.AccountTable,
		migrateLock:      id.MigrateLock,
		migrations:       opts.Migrations,
		cipher:           opts.Cipher,
		aad:              crypto.AADBuilderFor(id),
		prefixes:         crypto.KeyPrefixesFor(id),
		extraResources:   opts.ExtraResources,
		onKeyInvalidated: opts.OnKeyInvalidated,
	}, nil
}

// Schema returns the bound PostgreSQL schema name.
func (s *BaseStore) Schema() string { return s.schema }

// DB returns the connection pool for the Hub's own queries. Its search_path is fixed to Schema.
func (s *BaseStore) DB() *gorm.DB { return s.db }

// AAD returns the AAD builder of this Hub.
func (s *BaseStore) AAD() *crypto.AADBuilder { return s.aad }

// OAuthSessions returns the sealer for authorization sessions kept outside PostgreSQL.
func (s *BaseStore) OAuthSessions() *crypto.OAuthSessionSealer {
	return crypto.NewOAuthSessionSealer(s.cipher, s.aad)
}

// Cipher returns the AEAD cipher configured on this BaseStore.
func (s *BaseStore) Cipher() *crypto.Cipher { return s.cipher }

// Ping verifies database connectivity on the underlying connection pool.
func (s *BaseStore) Ping(ctx context.Context) error {
	if s == nil || s.sqlDB == nil {
		return errors.New("store: database not open")
	}
	return s.sqlDB.PingContext(ctx)
}

// Close closes the underlying database connection pool.
func (s *BaseStore) Close() error {
	if s == nil || s.sqlDB == nil {
		return nil
	}
	return s.sqlDB.Close()
}

// NotifyInvalidatedKeys tells OnKeyInvalidated that keys stopped working.
func (s *BaseStore) NotifyInvalidatedKeys(ctx context.Context, hashes ...string) {
	if s.onKeyInvalidated == nil || len(hashes) == 0 {
		return
	}
	s.onKeyInvalidated(ctx, hashes...)
}
