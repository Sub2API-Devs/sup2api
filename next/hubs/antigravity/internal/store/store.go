// Package store persists antigravity-hub state on PostgreSQL 16 via GORM and subhub/store.
package store

import (
	"context"

	"gorm.io/gorm"

	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/identity"
	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/migrations"
	"github.com/Sub2API-Devs/sup2api/next/subhub/crypto"
	subhubstore "github.com/Sub2API-Devs/sup2api/next/subhub/store"
)

// Options configures PostgreSQL connection pooling, schema binding, and encryption.
type Options struct {
	DatabaseURL      string
	Schema           string // empty defaults to antigravity_hub
	MaxConns         int
	Cipher           *crypto.Cipher
	OnKeyInvalidated func(ctx context.Context, keyHashes ...string)
}

// Store adds Antigravity account persistence and health queries on top of subhub/store.
type Store struct {
	*subhubstore.BaseStore
	db *gorm.DB
}

// Open parses the PostgreSQL DSN, pins search_path to opts.Schema, and opens a GORM pool.
func Open(opts Options) (*Store, error) {
	base, err := subhubstore.Open(subhubstore.Options{
		DatabaseURL:      opts.DatabaseURL,
		Schema:           opts.Schema,
		MaxConns:         opts.MaxConns,
		Cipher:           opts.Cipher,
		Identity:         identity.Identity,
		Migrations:       migrations.FS,
		ExtraResources:   []string{ResourceModels},
		OnKeyInvalidated: opts.OnKeyInvalidated,
	})
	if err != nil {
		return nil, err
	}
	return &Store{BaseStore: base, db: base.DB()}, nil
}
