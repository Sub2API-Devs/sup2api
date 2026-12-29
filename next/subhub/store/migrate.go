package store

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Migration is one versioned SQL script. Version is its file name.
type Migration struct {
	Version string
	SQL     string
}

// LoadMigrations returns the *.sql files at the root of fsys, ordered by name.
func LoadMigrations(fsys fs.FS) ([]Migration, error) {
	if fsys == nil {
		return nil, errors.New("store: no migrations configured")
	}
	names, err := fs.Glob(fsys, "*.sql")
	if err != nil {
		return nil, fmt.Errorf("store: list migrations: %w", err)
	}
	if len(names) == 0 {
		return nil, errors.New("store: the migrations directory has no .sql file")
	}
	slices.Sort(names)
	out := make([]Migration, 0, len(names))
	for _, name := range names {
		raw, err := fs.ReadFile(fsys, name)
		if err != nil {
			return nil, fmt.Errorf("store: read migration %s: %w", name, err)
		}
		out = append(out, Migration{Version: name, SQL: string(raw)})
	}
	return out, nil
}

// Migrate creates the target schema and schema_migrations table if needed,
// and applies each unapplied SQL migration file inside its own transaction.
func (s *BaseStore) Migrate(ctx context.Context) error {
	files, err := LoadMigrations(s.migrations)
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

func (s *BaseStore) ensureMigrationSchema(ctx context.Context) ([]string, error) {
	var appliedList []string
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec("SELECT pg_advisory_xact_lock(hashtext(?))", s.migrateLock).Error; err != nil {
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

func (s *BaseStore) applyMigrationFile(ctx context.Context, f Migration) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec("SELECT pg_advisory_xact_lock(hashtext(?))", s.migrateLock).Error; err != nil {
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
