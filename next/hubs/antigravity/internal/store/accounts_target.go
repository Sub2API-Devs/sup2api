package store

import (
	"context"
	"fmt"
	"strings"

	"gorm.io/gorm"

	"github.com/Sub2API-Devs/sup2api/next/runtime-contract/gormpg"
	"github.com/Sub2API-Devs/sup2api/next/subhub/crypto"
)

// ResolveAccountTarget returns the existing account a request names by ID, by its account key or by both, and 0 when
// it names none. A key must be active and belong to the ID given with it: ErrInvalidInput otherwise.
func (s *Store) ResolveAccountTarget(ctx context.Context, accountID int64, rawAccountKey string) (int64, error) {
	return s.resolveTargetID(s.db.WithContext(ctx), accountID, rawAccountKey)
}

func (s *Store) resolveTargetID(tx *gorm.DB, accountID int64, rawAccountKey string) (int64, error) {
	rawAccountKey = strings.TrimSpace(rawAccountKey)
	if rawAccountKey == "" {
		return accountID, nil
	}
	var keyRow APIKey
	err := tx.Where("key_hash = ? AND kind = ? AND status = ?", crypto.HashToken(rawAccountKey), crypto.KeyKindAccount, StatusActive).
		First(&keyRow).Error
	if err != nil && !gormpg.IsNoRows(err) {
		return 0, fmt.Errorf("store: resolve account key: %w", err)
	}
	if err != nil || keyRow.AccountID == nil || *keyRow.AccountID <= 0 {
		return 0, fmt.Errorf("%w: account_api_key is invalid or revoked", ErrInvalidInput)
	}
	if accountID > 0 && accountID != *keyRow.AccountID {
		return 0, fmt.Errorf("%w: account_id does not match account_api_key", ErrInvalidInput)
	}
	return *keyRow.AccountID, nil
}

// FindAccountBySubject returns the only account of a Google subject_id, or 0 when there is none or more than one.
func (s *Store) FindAccountBySubject(ctx context.Context, subjectID string) (int64, error) {
	subjectID = strings.TrimSpace(subjectID)
	if subjectID == "" {
		return 0, nil
	}
	var ids []int64
	err := s.db.WithContext(ctx).Model(&Account{}).Where("subject_id = ?", subjectID).Limit(2).Pluck("id", &ids).Error
	if err != nil {
		return 0, fmt.Errorf("store: find account by subject: %w", err)
	}
	if len(ids) != 1 {
		return 0, nil
	}
	return ids[0], nil
}
