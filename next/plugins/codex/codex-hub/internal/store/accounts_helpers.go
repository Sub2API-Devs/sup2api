package store

import (
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/crypto"
	"github.com/Sub2API-Devs/sup2api/next/runtime-contract/gormpg"
)

func (s *Store) ensureActiveAccountKeyTx(tx *gorm.DB, accountID int64, name string, now time.Time) (string, string, error) {
	var keyRow APIKey
	err := tx.Where("kind = ? AND account_id = ? AND status = ?", crypto.KeyKindAccount, accountID, StatusActive).
		Order("id DESC").
		First(&keyRow).Error
	if err == nil {
		rawKey, dErr := s.decryptAccountAPIKey(keyRow.ID, accountID, keyRow.KeyEnc)
		if dErr != nil {
			return "", "", dErr
		}
		return rawKey, keyRow.KeyPrefix, nil
	}
	if !gormpg.IsNoRows(err) {
		return "", "", err
	}
	createdRow, rawKey, cErr := s.insertAccountKeyTx(tx, accountID, name, now)
	if cErr != nil {
		return "", "", cErr
	}
	return rawKey, createdRow.KeyPrefix, nil
}

func (s *Store) insertAccountKeyTx(tx *gorm.DB, accountID int64, name string, now time.Time) (*APIKey, string, error) {
	rawKey, prefix, hash, err := crypto.GenerateAPIKey(crypto.KeyKindAccount)
	if err != nil {
		return nil, "", err
	}
	accID := accountID
	row := APIKey{
		Name:      name,
		Kind:      crypto.KeyKindAccount,
		AccountID: &accID,
		KeyPrefix: prefix,
		KeyHash:   hash,
		KeyEnc:    []byte{},
		Status:    StatusActive,
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := tx.Create(&row).Error; err != nil {
		return nil, "", fmt.Errorf("store: create account api key: %w", err)
	}
	keyEnc, err := s.encryptAccountAPIKey(row.ID, accountID, rawKey)
	if err != nil {
		return nil, "", err
	}
	if err := tx.Model(&row).Updates(map[string]any{"key_enc": keyEnc}).Error; err != nil {
		return nil, "", fmt.Errorf("store: seal account api key %d: %w", row.ID, err)
	}
	row.KeyEnc = keyEnc
	return &row, rawKey, nil
}

func tokenExpiryTime(unixSec int64) *time.Time {
	if unixSec <= 0 {
		return nil
	}
	t := time.Unix(unixSec, 0).UTC()
	return &t
}

func normalizeAutoMode(raw string) (string, error) {
	v := strings.ToLower(strings.TrimSpace(raw))
	switch v {
	case "", AutoModeInherit:
		return AutoModeInherit, nil
	case AutoModeOn, AutoModeOff:
		return v, nil
	default:
		return "", fmt.Errorf("%w: automation mode must be inherit, on, or off", ErrInvalidInput)
	}
}

func normalizeThresholdDir(raw string) (string, error) {
	v := strings.ToLower(strings.TrimSpace(raw))
	switch v {
	case "", "gte", "lte":
		return v, nil
	default:
		return "", fmt.Errorf("%w: auto_reset_threshold_dir must be empty, gte, or lte", ErrInvalidInput)
	}
}
