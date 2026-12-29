package store

import (
	"fmt"
	"time"

	"gorm.io/gorm"

	"github.com/Sub2API-Devs/sup2api/next/runtime-contract/gormpg"
	"github.com/Sub2API-Devs/sup2api/next/subhub/crypto"
)

// EnsureActiveAccountKeyTx returns the raw active key of accountID and its display prefix, issuing one when there is none.
func (s *BaseStore) EnsureActiveAccountKeyTx(tx *gorm.DB, accountID int64, name string, now time.Time) (string, string, error) {
	var keyRow APIKey
	err := tx.Where("kind = ? AND account_id = ? AND status = ?", crypto.KeyKindAccount, accountID, StatusActive).
		Order("id DESC").
		First(&keyRow).Error
	if err == nil {
		rawKey, dErr := s.DecryptAccountAPIKey(keyRow.ID, accountID, keyRow.KeyEnc)
		if dErr != nil {
			return "", "", dErr
		}
		return rawKey, keyRow.KeyPrefix, nil
	}
	if !gormpg.IsNoRows(err) {
		return "", "", err
	}
	createdRow, rawKey, cErr := s.InsertAccountKeyTx(tx, accountID, name, now)
	if cErr != nil {
		return "", "", cErr
	}
	return rawKey, createdRow.KeyPrefix, nil
}

// InsertAccountKeyTx issues an active key for accountID inside tx and returns its row and raw value.
func (s *BaseStore) InsertAccountKeyTx(tx *gorm.DB, accountID int64, name string, now time.Time) (*APIKey, string, error) {
	rawKey, prefix, hash, err := crypto.GenerateAPIKey(s.prefixes, crypto.KeyKindAccount)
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
	keyEnc, err := s.EncryptAccountAPIKey(row.ID, accountID, rawKey)
	if err != nil {
		return nil, "", err
	}
	if err := tx.Model(&row).Updates(map[string]any{"key_enc": keyEnc}).Error; err != nil {
		return nil, "", fmt.Errorf("store: seal account api key %d: %w", row.ID, err)
	}
	row.KeyEnc = keyEnc
	return &row, rawKey, nil
}
