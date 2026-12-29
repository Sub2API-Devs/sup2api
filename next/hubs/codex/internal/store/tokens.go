package store

import (
	"encoding/json"
	"fmt"
)

func (s *Store) encryptAccountTokens(accountID int64, tok TokenPayload) ([]byte, error) {
	raw, err := json.Marshal(tok)
	if err != nil {
		return nil, fmt.Errorf("store: marshal tokens: %w", err)
	}
	return s.EncryptAccountCredentials(accountID, raw)
}

func (s *Store) decryptAccountTokens(accountID int64, sealed []byte) (TokenPayload, error) {
	plain, err := s.DecryptAccountCredentials(accountID, sealed)
	if err != nil {
		return TokenPayload{}, err
	}
	var tok TokenPayload
	if err := json.Unmarshal(plain, &tok); err != nil {
		return TokenPayload{}, fmt.Errorf("store: unmarshal tokens: %w", err)
	}
	return tok, nil
}
