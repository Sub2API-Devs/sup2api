package store

import (
	"context"
	"fmt"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/crypto"
	"github.com/Sub2API-Devs/sup2api/next/runtime-contract/gormpg"
)

// GetAccountRuntimeByID loads an account together with decrypted tokens, proxy URL, and cxh_ak_... key.
func (s *Store) GetAccountRuntimeByID(ctx context.Context, id int64) (*AccountRuntime, error) {
	var acc GPTAccount
	err := s.db.WithContext(ctx).Where("id = ?", id).First(&acc).Error
	if err != nil {
		if gormpg.IsNoRows(err) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("store: get account %d: %w", id, err)
	}

	var keyRow APIKey
	var rawKey, keyPrefix string
	var activeKeyID int64
	kErr := s.db.WithContext(ctx).
		Where("kind = ? AND account_id = ? AND status = ?", crypto.KeyKindAccount, id, StatusActive).
		Order("id DESC").
		First(&keyRow).Error
	if kErr == nil {
		plainKey, dErr := s.decryptAccountAPIKey(keyRow.ID, id, keyRow.KeyEnc)
		if dErr != nil {
			return nil, dErr
		}
		rawKey = plainKey
		keyPrefix = keyRow.KeyPrefix
		activeKeyID = keyRow.ID
	} else if !gormpg.IsNoRows(kErr) {
		return nil, fmt.Errorf("store: get account key %d: %w", id, kErr)
	}

	return s.buildAccountRuntime(acc, rawKey, keyPrefix, activeKeyID)
}

// GetAccountRuntimeByKeyHash resolves an active cxh_ak_... key hash into its decrypted AccountRuntime and API key ID.
func (s *Store) GetAccountRuntimeByKeyHash(ctx context.Context, keyHash string) (*AccountRuntime, int64, error) {
	var keyRow APIKey
	err := s.db.WithContext(ctx).
		Where("key_hash = ? AND kind = ? AND status = ?", crypto.NormalizeKeyHash(keyHash), crypto.KeyKindAccount, StatusActive).
		First(&keyRow).Error
	if err != nil {
		if gormpg.IsNoRows(err) {
			return nil, 0, ErrNotFound
		}
		return nil, 0, fmt.Errorf("store: get account key by hash: %w", err)
	}
	if keyRow.AccountID == nil || *keyRow.AccountID <= 0 {
		return nil, 0, ErrNotFound
	}

	var acc GPTAccount
	err = s.db.WithContext(ctx).Where("id = ?", *keyRow.AccountID).First(&acc).Error
	if err != nil {
		if gormpg.IsNoRows(err) {
			return nil, 0, ErrNotFound
		}
		return nil, 0, fmt.Errorf("store: get account %d: %w", *keyRow.AccountID, err)
	}

	plainKey, err := s.decryptAccountAPIKey(keyRow.ID, *keyRow.AccountID, keyRow.KeyEnc)
	if err != nil {
		return nil, 0, err
	}
	rt, err := s.buildAccountRuntime(acc, plainKey, keyRow.KeyPrefix, keyRow.ID)
	if err != nil {
		return nil, 0, err
	}
	return rt, keyRow.ID, nil
}

// ListAccountRuntimes loads all GPT accounts ordered by ID together with their decrypted credentials, proxies, and active keys.
func (s *Store) ListAccountRuntimes(ctx context.Context) ([]AccountRuntime, error) {
	var rows []GPTAccount
	if err := s.db.WithContext(ctx).Order("id ASC").Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("store: list account runtimes: %w", err)
	}
	return s.buildAccountRuntimeSlice(ctx, rows)
}

// ListExpiringAccounts loads GPT accounts whose access token expires at or before the given timestamp for the
// background refresh timer, skipping auth_expired and error ones, which get no background work.
func (s *Store) ListExpiringAccounts(ctx context.Context, before time.Time) ([]AccountRuntime, error) {
	var rows []GPTAccount
	err := s.db.WithContext(ctx).
		Where("status NOT IN ? AND (token_expires_at IS NULL OR token_expires_at <= ?)", []string{StatusAuthExpired, StatusError}, before.UTC()).
		Order("id ASC").
		Find(&rows).Error
	if err != nil {
		return nil, fmt.Errorf("store: list expiring accounts: %w", err)
	}
	return s.buildAccountRuntimeSlice(ctx, rows)
}

func (s *Store) buildAccountRuntimeSlice(ctx context.Context, rows []GPTAccount) ([]AccountRuntime, error) {
	if len(rows) == 0 {
		return []AccountRuntime{}, nil
	}
	keyMap, err := s.loadActiveAccountKeys(ctx, rows)
	if err != nil {
		return nil, err
	}
	out := make([]AccountRuntime, 0, len(rows))
	for _, r := range rows {
		kp := keyMap[r.ID]
		rt, bErr := s.buildAccountRuntime(r, kp.raw, kp.prefix, kp.id)
		if bErr != nil {
			return nil, bErr
		}
		out = append(out, *rt)
	}
	return out, nil
}

func (s *Store) buildAccountRuntime(acc GPTAccount, rawKey, keyPrefix string, activeKeyID int64) (*AccountRuntime, error) {
	tok, err := s.decryptAccountTokens(acc.ID, acc.CredentialsEnc)
	if err != nil {
		return nil, err
	}
	proxyURL, err := s.decryptAccountProxy(acc.ID, acc.ProxyEnc)
	if err != nil {
		return nil, err
	}
	return &AccountRuntime{
		Account:        toAccountView(acc, rawKey, keyPrefix),
		Tokens:         tok,
		ProxyURL:       proxyURL,
		AccountAPIKey:  rawKey,
		ActiveAPIKeyID: activeKeyID,
	}, nil
}

type accountKeyPair struct {
	id     int64
	raw    string
	prefix string
}

func (s *Store) loadActiveAccountKeys(ctx context.Context, rows []GPTAccount) (map[int64]accountKeyPair, error) {
	if len(rows) == 0 {
		return nil, nil
	}
	ids := make([]int64, 0, len(rows))
	for _, r := range rows {
		ids = append(ids, r.ID)
	}
	var keys []APIKey
	err := s.db.WithContext(ctx).
		Where("kind = ? AND status = ? AND account_id IN ?", crypto.KeyKindAccount, StatusActive, ids).
		Order("id ASC").
		Find(&keys).Error
	if err != nil {
		return nil, fmt.Errorf("store: load account api keys: %w", err)
	}
	out := make(map[int64]accountKeyPair, len(keys))
	for _, k := range keys {
		if k.AccountID == nil {
			continue
		}
		plain, dErr := s.decryptAccountAPIKey(k.ID, *k.AccountID, k.KeyEnc)
		if dErr != nil {
			return nil, fmt.Errorf("store: decrypt account key %d: %w", k.ID, dErr)
		}
		out[*k.AccountID] = accountKeyPair{id: k.ID, raw: plain, prefix: k.KeyPrefix}
	}
	return out, nil
}
