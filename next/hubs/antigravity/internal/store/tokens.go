package store

import (
	"context"
	"encoding/json"
	"fmt"
	"time"
)

func (s *Store) encryptAccountTokens(accountID int64, tok TokenPayload) ([]byte, error) {
	raw, err := json.Marshal(tok)
	if err != nil {
		return nil, fmt.Errorf("store: marshal account tokens: %w", err)
	}
	return s.EncryptAccountCredentials(accountID, raw)
}

func (s *Store) decryptAccountTokens(accountID int64, enc []byte) (TokenPayload, error) {
	var tok TokenPayload
	if len(enc) == 0 {
		return tok, nil
	}
	raw, err := s.DecryptAccountCredentials(accountID, enc)
	if err != nil {
		return tok, err
	}
	if err := json.Unmarshal(raw, &tok); err != nil {
		return tok, fmt.Errorf("store: unmarshal account tokens %d: %w", accountID, err)
	}
	return tok, nil
}

func tokenExpiryTime(unixSec int64) *time.Time {
	if unixSec <= 0 {
		return nil
	}
	t := time.Unix(unixSec, 0).UTC()
	return &t
}

type activeKeyInfo struct {
	id     int64
	raw    string
	prefix string
}

func (s *Store) loadActiveAccountKeys(ctx context.Context, rows []Account) (map[int64]activeKeyInfo, error) {
	out := make(map[int64]activeKeyInfo, len(rows))
	if len(rows) == 0 {
		return out, nil
	}
	ids := make([]int64, 0, len(rows))
	for _, r := range rows {
		ids = append(ids, r.ID)
	}
	var keyRows []APIKey
	err := s.db.WithContext(ctx).
		Where("kind = ? AND status = ? AND account_id IN ?", "account", StatusActive, ids).
		Order("id DESC").
		Find(&keyRows).Error
	if err != nil {
		return nil, fmt.Errorf("store: load account keys: %w", err)
	}
	for _, kr := range keyRows {
		if kr.AccountID == nil {
			continue
		}
		aid := *kr.AccountID
		if _, exists := out[aid]; exists {
			continue
		}
		raw, decErr := s.DecryptAccountAPIKey(kr.ID, aid, kr.KeyEnc)
		if decErr != nil {
			raw = ""
		}
		out[aid] = activeKeyInfo{id: kr.ID, raw: raw, prefix: kr.KeyPrefix}
	}
	return out, nil
}

func normalizeJSONObjectString(raw string) string {
	if raw == "" {
		return "{}"
	}
	return raw
}
