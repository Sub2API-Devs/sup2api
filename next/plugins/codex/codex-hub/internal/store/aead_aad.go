package store

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/crypto"
)

func accountCredentialsAAD(accountID int64) []byte {
	return []byte(fmt.Sprintf("codex_hub:gpt_accounts:%d:credentials", accountID))
}

func accountProxyAAD(accountID int64) []byte {
	return []byte(fmt.Sprintf("codex_hub:gpt_accounts:%d:proxy", accountID))
}

func accountAPIKeyAAD(keyID, accountID int64) []byte {
	return []byte(fmt.Sprintf("codex_hub:api_keys:%d:account:%d:key", keyID, accountID))
}

func (s *Store) encryptAccountTokens(accountID int64, tok TokenPayload) ([]byte, error) {
	if accountID <= 0 {
		return nil, fmt.Errorf("store: invalid account id %d for credentials AAD", accountID)
	}
	raw, err := json.Marshal(tok)
	if err != nil {
		return nil, fmt.Errorf("store: marshal tokens: %w", err)
	}
	return s.cipher.Encrypt(raw, accountCredentialsAAD(accountID))
}

func (s *Store) decryptAccountTokens(accountID int64, sealed []byte) (TokenPayload, error) {
	plain, err := s.decryptWithFallbackAAD(sealed, accountCredentialsAAD(accountID), aadAccountCredentials)
	if err != nil {
		return TokenPayload{}, fmt.Errorf("store: decrypt tokens: %w", err)
	}
	var tok TokenPayload
	if err := json.Unmarshal(plain, &tok); err != nil {
		return TokenPayload{}, fmt.Errorf("store: unmarshal tokens: %w", err)
	}
	return tok, nil
}

func (s *Store) encryptAccountProxy(accountID int64, normProxy string) ([]byte, error) {
	if normProxy == "" {
		return nil, nil
	}
	if accountID <= 0 {
		return nil, fmt.Errorf("store: invalid account id %d for proxy AAD", accountID)
	}
	return s.cipher.Encrypt([]byte(normProxy), accountProxyAAD(accountID))
}

func (s *Store) decryptAccountProxy(accountID int64, sealed []byte) (string, error) {
	if len(sealed) == 0 {
		return "", nil
	}
	plain, err := s.decryptWithFallbackAAD(sealed, accountProxyAAD(accountID), aadAccountProxy)
	if err != nil {
		return "", fmt.Errorf("store: decrypt account proxy: %w", err)
	}
	return string(plain), nil
}

func (s *Store) encryptAccountAPIKey(keyID, accountID int64, rawKey string) ([]byte, error) {
	if keyID <= 0 || accountID <= 0 {
		return nil, fmt.Errorf("store: invalid api_key/account id (%d/%d) for key AAD", keyID, accountID)
	}
	return s.cipher.Encrypt([]byte(rawKey), accountAPIKeyAAD(keyID, accountID))
}

func (s *Store) decryptAccountAPIKey(keyID, accountID int64, sealed []byte) (string, error) {
	plain, err := s.decryptWithFallbackAAD(sealed, accountAPIKeyAAD(keyID, accountID), aadAPIKey)
	if err != nil {
		return "", fmt.Errorf("store: decrypt account key: %w", err)
	}
	return string(plain), nil
}

func (s *Store) decryptWithFallbackAAD(sealed, rowAAD, legacyAAD []byte) ([]byte, error) {
	plain, err := s.cipher.Decrypt(sealed, rowAAD)
	if err == nil {
		return plain, nil
	}
	return s.cipher.Decrypt(sealed, legacyAAD)
}

func (s *Store) migrateLegacyCiphertexts(ctx context.Context) error {
	if err := s.clearAdminKeyCiphertexts(ctx); err != nil {
		return err
	}
	if err := s.upgradeLegacyAccountCiphertexts(ctx); err != nil {
		return err
	}
	return s.upgradeLegacyAccountKeyCiphertexts(ctx)
}

func (s *Store) clearAdminKeyCiphertexts(ctx context.Context) error {
	var rows []APIKey
	err := s.db.WithContext(ctx).
		Select("id, key_enc").
		Where("kind = ?", crypto.KeyKindAdmin).
		Find(&rows).Error
	if err != nil {
		return fmt.Errorf("store: scan admin keys for key_enc cleanup: %w", err)
	}
	for _, r := range rows {
		if len(r.KeyEnc) == 0 {
			continue
		}
		err := s.db.WithContext(ctx).
			Model(&APIKey{}).
			Where("id = ?", r.ID).
			Updates(map[string]any{"key_enc": []byte{}}).Error
		if err != nil {
			return fmt.Errorf("store: clear admin key_enc %d: %w", r.ID, err)
		}
	}
	return nil
}

func (s *Store) upgradeLegacyAccountCiphertexts(ctx context.Context) error {
	var rows []GPTAccount
	err := s.db.WithContext(ctx).
		Select("id, credentials_enc, proxy_enc").
		Find(&rows).Error
	if err != nil {
		return fmt.Errorf("store: scan accounts for AAD upgrade: %w", err)
	}
	for _, acc := range rows {
		if err := s.upgradeSingleAccountCiphertexts(ctx, acc); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) upgradeSingleAccountCiphertexts(ctx context.Context, acc GPTAccount) error {
	updates := make(map[string]any, 2)
	if len(acc.CredentialsEnc) > 0 {
		reEnc, upgraded, err := s.reencryptIfLegacy(acc.CredentialsEnc, accountCredentialsAAD(acc.ID), aadAccountCredentials)
		if err != nil {
			return fmt.Errorf("store: upgrade credentials_enc for account %d: %w", acc.ID, err)
		}
		if upgraded {
			updates["credentials_enc"] = reEnc
		}
	}
	if len(acc.ProxyEnc) > 0 {
		reEnc, upgraded, err := s.reencryptIfLegacy(acc.ProxyEnc, accountProxyAAD(acc.ID), aadAccountProxy)
		if err != nil {
			return fmt.Errorf("store: upgrade proxy_enc for account %d: %w", acc.ID, err)
		}
		if upgraded {
			updates["proxy_enc"] = reEnc
		}
	}
	if len(updates) == 0 {
		return nil
	}
	return s.db.WithContext(ctx).Model(&GPTAccount{}).Where("id = ?", acc.ID).Updates(updates).Error
}

func (s *Store) upgradeLegacyAccountKeyCiphertexts(ctx context.Context) error {
	var rows []APIKey
	err := s.db.WithContext(ctx).
		Select("id, account_id, key_enc").
		Where("kind = ?", crypto.KeyKindAccount).
		Find(&rows).Error
	if err != nil {
		return fmt.Errorf("store: scan account keys for AAD upgrade: %w", err)
	}
	for _, k := range rows {
		if err := s.upgradeSingleAccountKeyCiphertext(ctx, k); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) upgradeSingleAccountKeyCiphertext(ctx context.Context, k APIKey) error {
	if k.AccountID == nil || *k.AccountID <= 0 || len(k.KeyEnc) == 0 {
		return nil
	}
	reEnc, upgraded, err := s.reencryptIfLegacy(k.KeyEnc, accountAPIKeyAAD(k.ID, *k.AccountID), aadAPIKey)
	if err != nil {
		return fmt.Errorf("store: upgrade key_enc for api_key %d: %w", k.ID, err)
	}
	if !upgraded {
		return nil
	}
	return s.db.WithContext(ctx).Model(&APIKey{}).Where("id = ?", k.ID).Updates(map[string]any{"key_enc": reEnc}).Error
}

func (s *Store) reencryptIfLegacy(sealed, rowAAD, legacyAAD []byte) ([]byte, bool, error) {
	if _, err := s.cipher.Decrypt(sealed, rowAAD); err == nil {
		return nil, false, nil
	}
	plain, err := s.cipher.Decrypt(sealed, legacyAAD)
	if err != nil {
		return nil, false, err
	}
	reEnc, err := s.cipher.Encrypt(plain, rowAAD)
	if err != nil {
		return nil, false, err
	}
	return reEnc, true, nil
}
