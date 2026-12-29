package store

import (
	"context"
	"errors"
	"fmt"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/Sub2API-Devs/sup2api/next/runtime-contract/gormpg"
	"github.com/Sub2API-Devs/sup2api/next/subhub/crypto"
)

// accounts starts a query on this Hub's accounts table. Only the BaseAccount columns are known to it. Use Take, not
// First: GORM's implicit ordering would name a base_accounts table.
func (s *BaseStore) accounts(tx *gorm.DB) *gorm.DB {
	return tx.Model(&BaseAccount{}).Table("?", clause.Table{Name: s.accountTable})
}

// GetBaseAccount loads the shared columns of account id.
func (s *BaseStore) GetBaseAccount(ctx context.Context, id int64) (*BaseAccount, error) {
	var acc BaseAccount
	err := s.accounts(s.db.WithContext(ctx)).Where("id = ?", id).Take(&acc).Error
	if err != nil {
		if gormpg.IsNoRows(err) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("store: get account %d: %w", id, err)
	}
	return &acc, nil
}

// GetAccountStats aggregates the account and admin key counters every Hub overview shows.
func (s *BaseStore) GetAccountStats(ctx context.Context) (*AccountStats, error) {
	var rows []struct {
		Status   string
		Count    int64
		Requests int64
	}
	err := s.accounts(s.db.WithContext(ctx)).
		Select("status, COUNT(*) AS count, COALESCE(SUM(total_requests), 0) AS requests").
		Group("status").
		Scan(&rows).Error
	if err != nil {
		return nil, fmt.Errorf("store: aggregate account status: %w", err)
	}
	stats := &AccountStats{ByStatus: make(map[string]int64, len(rows))}
	for _, r := range rows {
		stats.TotalAccounts += r.Count
		stats.TotalRequests += r.Requests
		stats.ByStatus[r.Status] = r.Count
	}
	stats.AdminAPIKeys, err = s.CountActiveAdminKeys(ctx)
	if err != nil {
		return nil, err
	}
	return stats, nil
}

// CountActiveAdminKeys counts the active admin API keys.
func (s *BaseStore) CountActiveAdminKeys(ctx context.Context) (int64, error) {
	var n int64
	err := s.db.WithContext(ctx).
		Model(&APIKey{}).
		Where("kind = ? AND status = ?", crypto.KeyKindAdmin, StatusActive).
		Count(&n).Error
	if err != nil {
		return 0, fmt.Errorf("store: count admin keys: %w", err)
	}
	return n, nil
}

// DeleteAccount locks the target account FOR UPDATE, collects bound api_keys hashes,
// and cascades deletion cleanly while evicting cached Valkey hashes.
func (s *BaseStore) DeleteAccount(ctx context.Context, id int64) error {
	var hashes []string
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var acc BaseAccount
		lockErr := s.accounts(tx).Clauses(clause.Locking{Strength: "UPDATE"}).
			Select("id").
			Where("id = ?", id).
			Take(&acc).Error
		if lockErr != nil {
			if gormpg.IsNoRows(lockErr) {
				return ErrNotFound
			}
			return lockErr
		}
		if err := tx.Model(&APIKey{}).Where("account_id = ?", id).Pluck("key_hash", &hashes).Error; err != nil {
			return err
		}
		return s.accounts(tx).Where("id = ?", id).Delete(&BaseAccount{}).Error
	})
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return ErrNotFound
		}
		return fmt.Errorf("store: delete account %d: %w", id, err)
	}
	s.NotifyInvalidatedKeys(ctx, hashes...)
	return nil
}
