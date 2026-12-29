package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"
)

// ErrCredentialsChanged is returned when the account was authorized again while its old token was being refreshed.
var ErrCredentialsChanged = errors.New("store: the account was authorized again meanwhile")

// seal encrypts the tokens and, when it changes, the proxy into acc.
func (s *Store) seal(acc *Account, tokens Tokens, proxy proxyChange) error {
	enc, err := s.encryptTokens(acc.ID, tokens)
	if err != nil {
		return err
	}
	acc.CredentialsEnc = enc
	if !proxy.set {
		return nil
	}
	acc.ProxyEnc, acc.ProxyDisplay = nil, proxy.maskedText
	if proxy.url != "" {
		acc.ProxyEnc, err = s.EncryptAccountProxy(acc.ID, proxy.url)
	}
	return err
}

func (s *Store) encryptTokens(accountID int64, tokens Tokens) ([]byte, error) {
	raw, err := json.Marshal(tokens)
	if err != nil {
		return nil, fmt.Errorf("store: marshal tokens: %w", err)
	}
	return s.EncryptAccountCredentials(accountID, raw)
}

func (s *Store) decryptTokens(accountID int64, sealed []byte) (Tokens, error) {
	var tokens Tokens
	plain, err := s.DecryptAccountCredentials(accountID, sealed)
	if err != nil {
		return tokens, err
	}
	if err := json.Unmarshal(plain, &tokens); err != nil {
		return tokens, fmt.Errorf("store: unmarshal tokens: %w", err)
	}
	return tokens, nil
}

// SaveRefreshedTokens stores the result of refreshing usedRefreshToken. When the account holds another refresh token by
// now, nothing is written and the error is ErrCredentialsChanged. An empty ID token keeps the old one, and so does every
// empty field of profile. An expired authorization becomes active again; a ban is not lifted by a refresh.
func (s *Store) SaveRefreshedTokens(ctx context.Context, id int64, usedRefreshToken string, tokens Tokens, email string, profile Profile) error {
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		acc, err := lockAccount(tx, id)
		if err != nil {
			return err
		}
		old, err := s.decryptTokens(id, acc.CredentialsEnc)
		if err != nil {
			return err
		}
		if old.RefreshToken != usedRefreshToken {
			return ErrCredentialsChanged
		}
		if tokens.IDToken == "" {
			tokens.IDToken = old.IDToken
		}
		tokens.ImportedRefreshHash, tokens.ImportedAccessHash = old.ImportedRefreshHash, old.ImportedAccessHash
		if err := s.seal(acc, tokens, proxyChange{}); err != nil {
			return err
		}
		if email != "" {
			acc.Email = email
		}
		acc.Profile = mergeProfile(acc.Profile, profile)
		acc.TokenExpiresAt = unixTime(tokens.ExpiresAt)
		if acc.Status == StatusAuthExpired {
			acc.Status, acc.StatusReason = StatusActive, ""
		}
		acc.UpdatedAt = time.Now().UTC()
		return tx.Save(acc).Error
	})
	if errors.Is(err, ErrCredentialsChanged) {
		return err
	}
	return storeError("save refreshed tokens", err)
}

// ListRefreshCandidates returns the accounts whose access token expires before the given time. Accounts whose login
// expired or that are banned get no background work.
func (s *Store) ListRefreshCandidates(ctx context.Context, before time.Time) ([]int64, error) {
	var ids []int64
	err := s.db.WithContext(ctx).Model(&Account{}).
		Where("status NOT IN ? AND token_expires_at <= ?", []string{StatusAuthExpired, StatusError}, before.UTC()).
		Order("token_expires_at ASC").
		Pluck("id", &ids).Error
	return ids, storeError("list expiring accounts", err)
}

// SaveBilling saves what a usage query found out. Without the credits of the current period it leaves the quota window
// alone: a used-up account is paused until that window ends.
func (s *Store) SaveBilling(ctx context.Context, id int64, b BillingUpdate) error {
	updates := map[string]any{
		"monthly_limit_cents": b.MonthlyLimitCents,
		"monthly_used_cents":  b.MonthlyUsedCents,
		"billing_updated_at":  b.BillingUpdatedAt,
		"updated_at":          time.Now().UTC(),
	}
	if b.CreditsReadable {
		updates["quota_window_key"] = b.QuotaWindowKey
		updates["quota_used_percent"] = b.QuotaUsedPercent
		updates["quota_reset_at"] = b.QuotaResetAt
		updates["period_start"] = b.PeriodStart
		updates["period_end"] = b.PeriodEnd
	}
	if b.CreditsReadable || b.PrepaidBalanceCents != nil {
		updates["prepaid_balance_cents"] = b.PrepaidBalanceCents
	}
	if plan := strings.TrimSpace(b.Plan); plan != "" {
		updates["plan_type"] = plan
	}
	return storeError("save billing", s.updateAccount(ctx, id, updates))
}

func (s *Store) updateAccount(ctx context.Context, id int64, updates map[string]any) error {
	res := s.db.WithContext(ctx).Model(&Account{}).Where("id = ?", id).Updates(updates)
	if res.Error == nil && res.RowsAffected == 0 {
		return ErrNotFound
	}
	return res.Error
}
