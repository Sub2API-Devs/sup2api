package store

import (
	"cmp"
	"context"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/Sub2API-Devs/sup2api/next/runtime-contract/gormpg"
	"github.com/Sub2API-Devs/sup2api/next/subhub/crypto"
)

// BootstrapAdminKeyName names the admin key taken from the environment. Changing the variable replaces the old key.
const BootstrapAdminKeyName = "bootstrap-admin"

// RotateAccountAPIKey revokes previous bound keys for accountID and
// issues a fresh active one, returning the new plaintext key.
func (s *BaseStore) RotateAccountAPIKey(ctx context.Context, accountID int64) (string, error) {
	var newRaw string
	var oldHashes []string
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var acc BaseAccount
		err := s.accounts(tx).Clauses(clause.Locking{Strength: "UPDATE"}).
			Select("id, name").
			Where("id = ?", accountID).
			Take(&acc).Error
		if err != nil {
			if gormpg.IsNoRows(err) {
				return ErrNotFound
			}
			return err
		}

		err = tx.Model(&APIKey{}).
			Where("kind = ? AND account_id = ? AND status = ?", crypto.KeyKindAccount, accountID, StatusActive).
			Pluck("key_hash", &oldHashes).Error
		if err != nil {
			return err
		}

		now := time.Now().UTC()
		if len(oldHashes) > 0 {
			err = tx.Model(&APIKey{}).
				Where("kind = ? AND account_id = ? AND status = ?", crypto.KeyKindAccount, accountID, StatusActive).
				Updates(map[string]any{
					"status":     StatusRevoked,
					"updated_at": now,
				}).Error
			if err != nil {
				return err
			}
		}

		_, raw, err := s.InsertAccountKeyTx(tx, acc.ID, acc.Name, now)
		if err != nil {
			return err
		}
		newRaw = raw
		return nil
	})
	if err != nil {
		return "", err
	}
	s.NotifyInvalidatedKeys(ctx, oldHashes...)
	return newRaw, nil
}

// CreateAdminAPIKey creates an active global admin API key.
// When rawOverride is non-empty and an active admin key with the same hash
// already exists (e.g. bootstrap restart), it returns the existing key idempotently.
func (s *BaseStore) CreateAdminAPIKey(ctx context.Context, name string, rawOverride string) (*APIKeyView, string, error) {
	name = cmp.Or(strings.TrimSpace(name), "admin-key")
	rawOverride = strings.TrimSpace(rawOverride)

	var raw, prefix, hash string
	if rawOverride != "" {
		if !strings.HasPrefix(rawOverride, s.prefixes.Admin) || len(rawOverride) < len(s.prefixes.Admin)+16 {
			return nil, "", fmt.Errorf("%w: admin key override must start with %s and have >= 16 key characters", ErrInvalidInput, s.prefixes.Admin)
		}
		raw = rawOverride
		prefix = crypto.FormatKeyPrefix(raw)
		hash = crypto.HashToken(raw)

		var existing APIKey
		err := s.db.WithContext(ctx).
			Where("key_hash = ? AND kind = ? AND status = ?", hash, crypto.KeyKindAdmin, StatusActive).
			First(&existing).Error
		if err == nil {
			if name == BootstrapAdminKeyName {
				_ = s.revokeOtherBootstrapAdminKeys(ctx, hash)
			}
			v := toAPIKeyView(existing)
			return &v, raw, nil
		}
		if !gormpg.IsNoRows(err) {
			return nil, "", fmt.Errorf("store: check existing admin key: %w", err)
		}
	} else {
		var err error
		raw, prefix, hash, err = crypto.GenerateAPIKey(s.prefixes, crypto.KeyKindAdmin)
		if err != nil {
			return nil, "", err
		}
	}

	now := time.Now().UTC()
	row := APIKey{
		Name:      name,
		Kind:      crypto.KeyKindAdmin,
		KeyPrefix: prefix,
		KeyHash:   hash,
		KeyEnc:    []byte{},
		Status:    StatusActive,
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := s.db.WithContext(ctx).Create(&row).Error; err != nil {
		if gormpg.IsUniqueViolation(err, "") {
			return nil, "", ErrDuplicate
		}
		return nil, "", fmt.Errorf("store: create admin api key: %w", err)
	}
	if name == BootstrapAdminKeyName && rawOverride != "" {
		if err := s.revokeOtherBootstrapAdminKeys(ctx, hash); err != nil {
			return nil, "", err
		}
	}
	view := toAPIKeyView(row)
	return &view, raw, nil
}

func (s *BaseStore) revokeOtherBootstrapAdminKeys(ctx context.Context, keepHash string) error {
	var deleted []APIKey
	res := s.db.WithContext(ctx).
		Clauses(clause.Returning{Columns: []clause.Column{{Name: "key_hash"}}}).
		Where("name = ? AND kind = ? AND key_hash <> ?", BootstrapAdminKeyName, crypto.KeyKindAdmin, keepHash).
		Delete(&deleted)
	if res.Error != nil {
		return fmt.Errorf("store: clean rotated bootstrap admin keys: %w", res.Error)
	}
	if len(deleted) > 0 {
		hashes := make([]string, 0, len(deleted))
		for _, d := range deleted {
			if h := strings.TrimSpace(d.KeyHash); h != "" {
				hashes = append(hashes, h)
			}
		}
		s.NotifyInvalidatedKeys(ctx, hashes...)
	}
	return nil
}

// ListActiveAdminKeyHashes returns lowercase SHA-256 key hashes for all active global admin API keys.
func (s *BaseStore) ListActiveAdminKeyHashes(ctx context.Context) ([]string, error) {
	var hashes []string
	err := s.db.WithContext(ctx).
		Model(&APIKey{}).
		Where("kind = ? AND status = ?", crypto.KeyKindAdmin, StatusActive).
		Order("id ASC").
		Pluck("key_hash", &hashes).Error
	if err != nil {
		return nil, fmt.Errorf("store: list active admin key hashes: %w", err)
	}
	out := make([]string, 0, len(hashes))
	for _, h := range hashes {
		if clean := strings.ToLower(strings.TrimSpace(h)); clean != "" {
			out = append(out, clean)
		}
	}
	return out, nil
}

// RevealAccountAPIKey decrypts and returns the active bound key for accountID.
func (s *BaseStore) RevealAccountAPIKey(ctx context.Context, accountID int64) (string, error) {
	if accountID <= 0 {
		return "", ErrNotFound
	}
	var keyRow APIKey
	err := s.db.WithContext(ctx).
		Where("kind = ? AND account_id = ? AND status = ?", crypto.KeyKindAccount, accountID, StatusActive).
		Order("id DESC").
		First(&keyRow).Error
	if err != nil {
		if gormpg.IsNoRows(err) {
			return "", ErrNotFound
		}
		return "", fmt.Errorf("store: load account api key %d: %w", accountID, err)
	}
	return s.DecryptAccountAPIKey(keyRow.ID, accountID, keyRow.KeyEnc)
}

// IsActiveAccountKey reports whether keyID is currently an active account key bound to accountID.
func (s *BaseStore) IsActiveAccountKey(ctx context.Context, accountID, keyID int64) (bool, error) {
	if accountID <= 0 || keyID <= 0 {
		return false, nil
	}
	var count int64
	err := s.db.WithContext(ctx).
		Model(&APIKey{}).
		Where("id = ? AND account_id = ? AND kind = ? AND status = ?", keyID, accountID, crypto.KeyKindAccount, StatusActive).
		Count(&count).Error
	if err != nil {
		return false, fmt.Errorf("store: check active account key %d: %w", keyID, err)
	}
	return count > 0, nil
}

// ListAdminAPIKeys lists all global admin API keys ordered newest-first.
func (s *BaseStore) ListAdminAPIKeys(ctx context.Context) ([]APIKeyView, error) {
	var rows []APIKey
	err := s.db.WithContext(ctx).
		Where("kind = ?", crypto.KeyKindAdmin).
		Order("id DESC").
		Find(&rows).Error
	if err != nil {
		return nil, fmt.Errorf("store: list admin api keys: %w", err)
	}
	out := make([]APIKeyView, 0, len(rows))
	for _, r := range rows {
		out = append(out, toAPIKeyView(r))
	}
	return out, nil
}

// DeleteAPIKey deletes a global admin API key row by ID and triggers cache invalidation.
// Bound per-account keys are never deleted by this method.
func (s *BaseStore) DeleteAPIKey(ctx context.Context, id int64) error {
	var deleted []APIKey
	res := s.db.WithContext(ctx).
		Clauses(clause.Returning{Columns: []clause.Column{{Name: "key_hash"}}}).
		Where("id = ? AND kind = ?", id, crypto.KeyKindAdmin).
		Delete(&deleted)
	if res.Error != nil {
		return fmt.Errorf("store: delete api key %d: %w", id, res.Error)
	}
	if res.RowsAffected == 0 || len(deleted) == 0 {
		return ErrNotFound
	}
	s.NotifyInvalidatedKeys(ctx, deleted[0].KeyHash)
	return nil
}

// ResolveAPIKey hashes rawKey with SHA-256 and resolves an active API key.
func (s *BaseStore) ResolveAPIKey(ctx context.Context, rawKey string) (*ResolvedAPIKey, error) {
	rawKey = strings.TrimSpace(rawKey)
	if rawKey == "" {
		return nil, ErrNotFound
	}
	return s.ResolveAPIKeyByHash(ctx, crypto.HashToken(rawKey))
}

// ResolveAPIKeyByHash resolves an active API key by its 64-char SHA-256 hex digest.
func (s *BaseStore) ResolveAPIKeyByHash(ctx context.Context, keyHash string) (*ResolvedAPIKey, error) {
	var row APIKey
	err := s.db.WithContext(ctx).
		Where("key_hash = ? AND status = ?", keyHash, StatusActive).
		First(&row).Error
	if err != nil {
		if gormpg.IsNoRows(err) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("store: resolve api key: %w", err)
	}

	var accID int64
	if row.Kind == crypto.KeyKindAccount {
		if row.AccountID == nil || *row.AccountID <= 0 {
			return nil, ErrNotFound
		}
		accID = *row.AccountID
	}
	return &ResolvedAPIKey{
		ID:        row.ID,
		Name:      row.Name,
		Kind:      row.Kind,
		AccountID: accID,
		KeyPrefix: row.KeyPrefix,
		KeyHash:   row.KeyHash,
		Status:    row.Status,
	}, nil
}

// TouchAPIKey records the latest usage timestamp for an API key.
func (s *BaseStore) TouchAPIKey(ctx context.Context, keyID int64, at time.Time) error {
	if at.IsZero() {
		at = time.Now().UTC()
	} else {
		at = at.UTC()
	}
	res := s.db.WithContext(ctx).
		Model(&APIKey{}).
		Where("id = ?", keyID).
		Updates(map[string]any{
			"last_used_at": at,
			"updated_at":   at,
		})
	if res.Error != nil {
		return fmt.Errorf("store: touch api key %d: %w", keyID, res.Error)
	}
	if res.RowsAffected == 0 {
		return ErrNotFound
	}
	return nil
}

func toAPIKeyView(r APIKey) APIKeyView {
	return APIKeyView{
		ID:         r.ID,
		Name:       r.Name,
		Kind:       r.Kind,
		AccountID:  r.AccountID,
		KeyPrefix:  r.KeyPrefix,
		Status:     r.Status,
		LastUsedAt: r.LastUsedAt,
		CreatedAt:  r.CreatedAt,
		UpdatedAt:  r.UpdatedAt,
	}
}
