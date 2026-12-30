package store

import (
	"context"
	"fmt"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/runtime-contract/gormpg"
	"github.com/Sub2API-Devs/sup2api/next/subhub/crypto"
	subhubstore "github.com/Sub2API-Devs/sup2api/next/subhub/store"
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

	keys, err := s.ActiveAccountKeys(ctx, []int64{id})
	if err != nil {
		return nil, err
	}
	return s.buildAccountRuntime(acc, keys[id])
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

	plainKey, err := s.DecryptAccountAPIKey(keyRow.ID, *keyRow.AccountID, keyRow.KeyEnc)
	if err != nil {
		return nil, 0, err
	}
	rt, err := s.buildAccountRuntime(acc, subhubstore.AccountKey{ID: keyRow.ID, Raw: plainKey, Prefix: keyRow.KeyPrefix})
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
	keyMap, err := s.ActiveAccountKeys(ctx, accountIDs(rows))
	if err != nil {
		return nil, err
	}
	out := make([]AccountRuntime, 0, len(rows))
	for _, r := range rows {
		rt, bErr := s.buildAccountRuntime(r, keyMap[r.ID])
		if bErr != nil {
			return nil, bErr
		}
		out = append(out, *rt)
	}
	return out, nil
}

func (s *Store) buildAccountRuntime(acc GPTAccount, key subhubstore.AccountKey) (*AccountRuntime, error) {
	tok, err := s.openTokens(acc.ID, acc.CredentialsEnc)
	if err != nil {
		return nil, err
	}
	proxyURL, err := s.DecryptAccountProxy(acc.ID, acc.ProxyEnc)
	if err != nil {
		return nil, err
	}
	return &AccountRuntime{
		Account:        toAccountView(acc, key.Raw, key.Prefix),
		Tokens:         tok,
		ProxyURL:       proxyURL,
		AccountAPIKey:  key.Raw,
		ActiveAPIKeyID: key.ID,
	}, nil
}
