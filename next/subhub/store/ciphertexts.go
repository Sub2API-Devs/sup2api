package store

import (
	"context"
	"fmt"

	"github.com/Sub2API-Devs/sup2api/next/subhub/crypto"
)

// EncryptAccountCredentials seals the platform's credentials document for account accountID.
func (s *BaseStore) EncryptAccountCredentials(accountID int64, plain []byte) ([]byte, error) {
	if accountID <= 0 {
		return nil, fmt.Errorf("store: invalid account id %d for credentials AAD", accountID)
	}
	return s.cipher.Encrypt(plain, s.aad.AccountCredentials(accountID))
}

// DecryptAccountCredentials opens a value of EncryptAccountCredentials, or one written before row-bound AADs.
func (s *BaseStore) DecryptAccountCredentials(accountID int64, sealed []byte) ([]byte, error) {
	plain, err := s.decryptWithFallbackAAD(sealed, s.aad.AccountCredentials(accountID), s.aad.LegacyAccountCredentials())
	if err != nil {
		return nil, fmt.Errorf("store: decrypt credentials: %w", err)
	}
	return plain, nil
}

// EncryptAccountProxy seals a normalized proxy URL; an empty one stays nil.
func (s *BaseStore) EncryptAccountProxy(accountID int64, normProxy string) ([]byte, error) {
	if normProxy == "" {
		return nil, nil
	}
	if accountID <= 0 {
		return nil, fmt.Errorf("store: invalid account id %d for proxy AAD", accountID)
	}
	return s.cipher.Encrypt([]byte(normProxy), s.aad.AccountProxy(accountID))
}

// DecryptAccountProxy opens a value of EncryptAccountProxy.
func (s *BaseStore) DecryptAccountProxy(accountID int64, sealed []byte) (string, error) {
	if len(sealed) == 0 {
		return "", nil
	}
	plain, err := s.decryptWithFallbackAAD(sealed, s.aad.AccountProxy(accountID), s.aad.LegacyAccountProxy())
	if err != nil {
		return "", fmt.Errorf("store: decrypt account proxy: %w", err)
	}
	return string(plain), nil
}

// EncryptAccountAPIKey seals the raw account key of api_keys row keyID.
func (s *BaseStore) EncryptAccountAPIKey(keyID, accountID int64, rawKey string) ([]byte, error) {
	if keyID <= 0 || accountID <= 0 {
		return nil, fmt.Errorf("store: invalid api_key/account id (%d/%d) for key AAD", keyID, accountID)
	}
	return s.cipher.Encrypt([]byte(rawKey), s.aad.AccountAPIKey(keyID, accountID))
}

// DecryptAccountAPIKey opens a value of EncryptAccountAPIKey.
func (s *BaseStore) DecryptAccountAPIKey(keyID, accountID int64, sealed []byte) (string, error) {
	plain, err := s.decryptWithFallbackAAD(sealed, s.aad.AccountAPIKey(keyID, accountID), s.aad.LegacyAPIKey())
	if err != nil {
		return "", fmt.Errorf("store: decrypt account key: %w", err)
	}
	return string(plain), nil
}

func (s *BaseStore) decryptWithFallbackAAD(sealed, rowAAD, legacyAAD []byte) ([]byte, error) {
	plain, err := s.cipher.Decrypt(sealed, rowAAD)
	if err == nil {
		return plain, nil
	}
	return s.cipher.Decrypt(sealed, legacyAAD)
}

func (s *BaseStore) migrateLegacyCiphertexts(ctx context.Context) error {
	if err := s.clearAdminKeyCiphertexts(ctx); err != nil {
		return err
	}
	if err := s.upgradeLegacyAccountCiphertexts(ctx); err != nil {
		return err
	}
	return s.upgradeLegacyAccountKeyCiphertexts(ctx)
}

func (s *BaseStore) clearAdminKeyCiphertexts(ctx context.Context) error {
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

func (s *BaseStore) upgradeLegacyAccountCiphertexts(ctx context.Context) error {
	var rows []BaseAccount
	err := s.accounts(s.db.WithContext(ctx)).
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

func (s *BaseStore) upgradeSingleAccountCiphertexts(ctx context.Context, acc BaseAccount) error {
	updates := make(map[string]any, 2)
	if len(acc.CredentialsEnc) > 0 {
		reEnc, upgraded, err := s.reencryptIfLegacy(acc.CredentialsEnc, s.aad.AccountCredentials(acc.ID), s.aad.LegacyAccountCredentials())
		if err != nil {
			return fmt.Errorf("store: upgrade credentials_enc for account %d: %w", acc.ID, err)
		}
		if upgraded {
			updates["credentials_enc"] = reEnc
		}
	}
	if len(acc.ProxyEnc) > 0 {
		reEnc, upgraded, err := s.reencryptIfLegacy(acc.ProxyEnc, s.aad.AccountProxy(acc.ID), s.aad.LegacyAccountProxy())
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
	return s.accounts(s.db.WithContext(ctx)).Where("id = ?", acc.ID).Updates(updates).Error
}

func (s *BaseStore) upgradeLegacyAccountKeyCiphertexts(ctx context.Context) error {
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

func (s *BaseStore) upgradeSingleAccountKeyCiphertext(ctx context.Context, k APIKey) error {
	if k.AccountID == nil || *k.AccountID <= 0 || len(k.KeyEnc) == 0 {
		return nil
	}
	reEnc, upgraded, err := s.reencryptIfLegacy(k.KeyEnc, s.aad.AccountAPIKey(k.ID, *k.AccountID), s.aad.LegacyAPIKey())
	if err != nil {
		return fmt.Errorf("store: upgrade key_enc for api_key %d: %w", k.ID, err)
	}
	if !upgraded {
		return nil
	}
	return s.db.WithContext(ctx).Model(&APIKey{}).Where("id = ?", k.ID).Updates(map[string]any{"key_enc": reEnc}).Error
}

func (s *BaseStore) reencryptIfLegacy(sealed, rowAAD, legacyAAD []byte) ([]byte, bool, error) {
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
