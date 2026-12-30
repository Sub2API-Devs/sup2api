// Package store persists codex-hub's state: subhub/store with the Codex columns of gpt_accounts and their queries.
package store

import (
	"context"

	"gorm.io/gorm"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/identity"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/migrations"
	"github.com/Sub2API-Devs/sup2api/next/subhub/crypto"
	subhubstore "github.com/Sub2API-Devs/sup2api/next/subhub/store"
)

// Options configures PostgreSQL connection pooling, schema binding, and encryption.
type Options struct {
	DatabaseURL      string
	Schema           string // empty means codex_hub
	MaxConns         int
	Cipher           *crypto.Cipher
	OnKeyInvalidated func(ctx context.Context, keyHashes ...string)
}

// Store adds the Codex account queries to the shared store. Its Migrate also moves ciphertexts from before row-bound
// AADs, those of gpt_accounts included, to their row.
type Store struct {
	*subhubstore.BaseStore
	db *gorm.DB
	// newIdentity chooses the client identity of a new account that names none; see SetNewAccountIdentity.
	newIdentity func(installationID string) (originator, userAgent string)
}

// SetNewAccountIdentity sets what a new account without a client identity is stored with. Call it before the store is
// shared.
func (s *Store) SetNewAccountIdentity(choose func(installationID string) (originator, userAgent string)) {
	s.newIdentity = choose
}

// Open parses the PostgreSQL DSN, pins search_path to opts.Schema, and opens a GORM pool.
func Open(opts Options) (*Store, error) {
	base, err := subhubstore.Open(subhubstore.Options{
		DatabaseURL:      opts.DatabaseURL,
		Schema:           opts.Schema,
		MaxConns:         opts.MaxConns,
		Cipher:           opts.Cipher,
		Identity:         identity.CodexIdentity,
		Migrations:       migrations.FS,
		ExtraResources:   []string{ResourceResponses, ResourceImages},
		OnKeyInvalidated: opts.OnKeyInvalidated,
	})
	if err != nil {
		return nil, err
	}
	return &Store{BaseStore: base, db: base.DB()}, nil
}
