package store

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/Sub2API-Devs/sup2api/next/runtime-contract/gormpg"
	"github.com/Sub2API-Devs/sup2api/next/subhub/crypto"
	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

// LockAccountTx loads account id into the Hub's own model A and locks its row until tx ends.
func LockAccountTx[A any](tx *gorm.DB, id int64) (*A, error) {
	acc := new(A)
	err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", id).Take(acc).Error
	if gormpg.IsNoRows(err) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("store: lock account %d: %w", id, err)
	}
	return acc, nil
}

// ErrCredentialsChanged is hubcore.ErrCredentialsChanged: nothing was written, the account has other credentials by now.
var ErrCredentialsChanged = hubcore.ErrCredentialsChanged

// CheckRefreshToken returns ErrCredentialsChanged unless the account still holds the refresh token a write is
// based on. Call it with the token of a row locked by LockAccountTx, in the transaction that writes.
func CheckRefreshToken(stored, used string) error {
	if strings.TrimSpace(stored) != strings.TrimSpace(used) {
		return ErrCredentialsChanged
	}
	return nil
}

// MarkRefreshRejected sets auth_expired after the upstream refused usedRefreshToken, unless the account was given other
// credentials meanwhile: then the error is ErrCredentialsChanged.
func (s *BaseStore) MarkRefreshRejected(ctx context.Context, id int64, usedRefreshToken, reason string) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var acc BaseAccount
		err := s.accounts(tx).Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", id).Take(&acc).Error
		if gormpg.IsNoRows(err) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("store: lock account %d: %w", id, err)
		}
		tokens, err := OpenJSON[struct {
			RefreshToken string `json:"refresh_token"`
		}](s, id, acc.CredentialsEnc)
		if err != nil {
			return err
		}
		if err := CheckRefreshToken(tokens.RefreshToken, usedRefreshToken); err != nil {
			return err
		}
		return s.accounts(tx).Where("id = ?", id).Updates(map[string]any{
			"status": StatusAuthExpired, "status_reason": reason, "updated_at": time.Now().UTC(),
		}).Error
	})
}

// SealJSON encrypts tokens, the Hub's own credentials document, for account accountID.
func SealJSON[T any](s *BaseStore, accountID int64, tokens T) ([]byte, error) {
	raw, err := json.Marshal(tokens)
	if err != nil {
		return nil, fmt.Errorf("store: marshal account tokens: %w", err)
	}
	return s.EncryptAccountCredentials(accountID, raw)
}

// OpenJSON decrypts a value of SealJSON. An account without credentials has the zero value.
func OpenJSON[T any](s *BaseStore, accountID int64, sealed []byte) (T, error) {
	var tokens T
	if len(sealed) == 0 {
		return tokens, nil
	}
	plain, err := s.DecryptAccountCredentials(accountID, sealed)
	if err != nil {
		return tokens, err
	}
	if err := json.Unmarshal(plain, &tokens); err != nil {
		return tokens, fmt.Errorf("store: unmarshal tokens of account %d: %w", accountID, err)
	}
	return tokens, nil
}

// ProxyChange is a validated change of an account's proxy. The zero value leaves the proxy alone.
type ProxyChange struct {
	Set     bool
	URL     string // normalized; empty removes the proxy
	Display string // without credentials
}

// NewProxyChange validates raw. An empty raw changes nothing, clear removes the proxy whatever raw is.
func NewProxyChange(raw string, clear bool) (ProxyChange, error) {
	if clear {
		return ProxyChange{Set: true}, nil
	}
	if strings.TrimSpace(raw) == "" {
		return ProxyChange{}, nil
	}
	norm, masked, err := crypto.ValidateAndMaskProxyURL(raw)
	if err != nil {
		return ProxyChange{}, fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	return ProxyChange{Set: true, URL: norm, Display: masked}, nil
}

// PatchedProxy is NewProxyChange for a PATCH field: nil changes nothing, an empty text removes the proxy.
func PatchedProxy(raw *string) (ProxyChange, error) {
	if raw == nil {
		return ProxyChange{}, nil
	}
	return NewProxyChange(*raw, strings.TrimSpace(*raw) == "")
}

// SealProxy returns the columns proxy_enc and proxy_display after change.
func (s *BaseStore) SealProxy(accountID int64, change ProxyChange) (sealed []byte, display string, err error) {
	if change.URL == "" {
		return nil, "", nil
	}
	sealed, err = s.EncryptAccountProxy(accountID, change.URL)
	return sealed, change.Display, err
}

// AccountKey is the newest active key of an account.
type AccountKey struct {
	ID     int64
	Raw    string
	Prefix string
}

// ActiveAccountKeys returns the active keys of accounts, by account ID. A key that cannot be decrypted is an error:
// shown as missing, it would invite the operator to replace a key that still works.
func (s *BaseStore) ActiveAccountKeys(ctx context.Context, accountIDs []int64) (map[int64]AccountKey, error) {
	rows, err := s.activeAccountKeyRows(ctx, accountIDs)
	if err != nil {
		return nil, err
	}
	out := make(map[int64]AccountKey, len(rows))
	for accountID, row := range rows {
		raw, err := s.DecryptAccountAPIKey(row.ID, accountID, row.KeyEnc)
		if err != nil {
			return nil, fmt.Errorf("store: account key %d: %w", row.ID, err)
		}
		out[accountID] = AccountKey{ID: row.ID, Raw: raw, Prefix: row.KeyPrefix}
	}
	return out, nil
}

// ActiveAccountKeyRefs is ActiveAccountKeys without the raw keys.
func (s *BaseStore) ActiveAccountKeyRefs(ctx context.Context, accountIDs []int64) (map[int64]AccountKey, error) {
	rows, err := s.activeAccountKeyRows(ctx, accountIDs)
	if err != nil {
		return nil, err
	}
	out := make(map[int64]AccountKey, len(rows))
	for accountID, row := range rows {
		out[accountID] = AccountKey{ID: row.ID, Prefix: row.KeyPrefix}
	}
	return out, nil
}

func (s *BaseStore) activeAccountKeyRows(ctx context.Context, accountIDs []int64) (map[int64]APIKey, error) {
	out := make(map[int64]APIKey, len(accountIDs))
	if len(accountIDs) == 0 {
		return out, nil
	}
	var rows []APIKey
	err := s.db.WithContext(ctx).
		Where("kind = ? AND status = ? AND account_id IN ?", crypto.KeyKindAccount, StatusActive, accountIDs).
		Order("id ASC").
		Find(&rows).Error
	if err != nil {
		return nil, fmt.Errorf("store: load account keys: %w", err)
	}
	for _, row := range rows {
		if row.AccountID != nil {
			out[*row.AccountID] = row // the newest comes last
		}
	}
	return out, nil
}

// AccountKeysByHash finds the active account keys among keysOrHashes, raw keys or their SHA-256 hashes. A key is
// returned under its hash.
func (s *BaseStore) AccountKeysByHash(ctx context.Context, keysOrHashes []string) (map[string]APIKey, error) {
	hashes := make([]string, 0, len(keysOrHashes))
	for _, raw := range keysOrHashes {
		if h := crypto.NormalizeKeyHash(raw); h != "" {
			hashes = append(hashes, h)
		}
	}
	out := make(map[string]APIKey, len(hashes))
	if len(hashes) == 0 {
		return out, nil
	}
	var rows []APIKey
	err := s.db.WithContext(ctx).
		Where("kind = ? AND status = ? AND account_id > 0 AND key_hash IN ?", crypto.KeyKindAccount, StatusActive, hashes).
		Find(&rows).Error
	if err != nil {
		return nil, fmt.Errorf("store: load account keys by hash: %w", err)
	}
	for _, row := range rows {
		out[row.KeyHash] = row
	}
	return out, nil
}

// ErrAccountMismatch is returned when a request names two different accounts.
var ErrAccountMismatch = fmt.Errorf("%w: account_id does not match account_api_key", ErrInvalidInput)

// ErrUnknownAccountKey is returned for an account key that is invalid, revoked or no account key at all.
var ErrUnknownAccountKey = fmt.Errorf("%w: account_api_key is invalid or revoked", ErrNotFound)

// ResolveTargetTx returns the existing account a request names by ID, by its key or by both, and 0 when it names
// none. The key proves whose account it is, so an unknown one is refused even next to a valid ID.
func (s *BaseStore) ResolveTargetTx(tx *gorm.DB, accountID int64, rawAccountKey string) (int64, error) {
	rawAccountKey = strings.TrimSpace(rawAccountKey)
	if rawAccountKey == "" {
		return accountID, nil
	}
	var row APIKey
	err := tx.Where("key_hash = ? AND kind = ? AND status = ?", crypto.HashToken(rawAccountKey), crypto.KeyKindAccount, StatusActive).
		Take(&row).Error
	if err != nil && !gormpg.IsNoRows(err) {
		return 0, fmt.Errorf("store: resolve account key: %w", err)
	}
	if err != nil || row.AccountID == nil || *row.AccountID <= 0 {
		return 0, ErrUnknownAccountKey
	}
	if accountID > 0 && accountID != *row.AccountID {
		return 0, ErrAccountMismatch
	}
	return *row.AccountID, nil
}
