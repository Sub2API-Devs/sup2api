// Package store persists grok-hub's state: subhub/store with the Grok columns of accounts and their queries.
package store

import (
	"context"
	"sync"

	"gorm.io/gorm"

	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/identity"
	"github.com/Sub2API-Devs/sup2api/next/hubs/grok/internal/migrations"
	"github.com/Sub2API-Devs/sup2api/next/subhub/crypto"
	subhubstore "github.com/Sub2API-Devs/sup2api/next/subhub/store"
)

// Options configures PostgreSQL connection pooling, schema binding, and encryption.
type Options struct {
	DatabaseURL      string
	Schema           string // empty means grok_hub
	MaxConns         int
	Cipher           *crypto.Cipher
	OnKeyInvalidated func(ctx context.Context, keyHashes ...string)
}

// Store adds the Grok account queries to the shared store.
type Store struct {
	*subhubstore.BaseStore
	db *gorm.DB
	// identityMu makes "find the account of this login, else create it" atomic. One process owns the schema.
	identityMu sync.Mutex
}

// Open parses the PostgreSQL DSN, pins search_path to opts.Schema, and opens a GORM pool.
func Open(opts Options) (*Store, error) {
	base, err := subhubstore.Open(subhubstore.Options{
		DatabaseURL:      opts.DatabaseURL,
		Schema:           opts.Schema,
		MaxConns:         opts.MaxConns,
		Cipher:           opts.Cipher,
		Identity:         identity.GrokIdentity,
		Migrations:       migrations.FS,
		ExtraResources:   []string{ResourceResponses, ResourceChat, ResourceImages, ResourceMedia, ResourceModels},
		OnKeyInvalidated: opts.OnKeyInvalidated,
	})
	if err != nil {
		return nil, err
	}
	return &Store{BaseStore: base, db: base.DB()}, nil
}
