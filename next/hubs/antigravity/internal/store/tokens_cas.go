package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/Sub2API-Devs/sup2api/next/runtime-contract/gormpg"
)

// ErrCredentialsChanged reports that the account no longer holds the refresh token a write was based on: it was
// authorized again, or another refresh rotated the token. Nothing was written.
var ErrCredentialsChanged = errors.New("store: account credentials changed meanwhile")

func lockAccountTx(tx *gorm.DB, id int64) (*Account, error) {
	var acc Account
	err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", id).First(&acc).Error
	if gormpg.IsNoRows(err) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("store: lock account %d: %w", id, err)
	}
	return &acc, nil
}

// updateIfRefreshToken applies the updates built by change while the account row is locked and still holds usedRT.
func (s *Store) updateIfRefreshToken(ctx context.Context, id int64, usedRT string, change func(acc *Account, tok TokenPayload) (map[string]any, error)) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		acc, err := lockAccountTx(tx, id)
		if err != nil {
			return err
		}
		tok, err := s.decryptAccountTokens(id, acc.CredentialsEnc)
		if err != nil {
			return err
		}
		if strings.TrimSpace(tok.RefreshToken) != strings.TrimSpace(usedRT) {
			return ErrCredentialsChanged
		}
		updates, err := change(acc, tok)
		if err != nil || len(updates) == 0 {
			return err
		}
		updates["updated_at"] = time.Now().UTC()
		if err := tx.Model(&Account{}).Where("id = ?", id).Updates(updates).Error; err != nil {
			return fmt.Errorf("store: update account %d: %w", id, err)
		}
		return nil
	})
}

// SaveRefreshedTokens stores the outcome of a refresh made with usedRefreshToken and lifts auth_expired.
// It fails with ErrCredentialsChanged when the account holds another refresh token by now.
func (s *Store) SaveRefreshedTokens(ctx context.Context, id int64, usedRefreshToken string, next TokenPayload) error {
	return s.updateIfRefreshToken(ctx, id, usedRefreshToken, func(acc *Account, tok TokenPayload) (map[string]any, error) {
		tok.AccessToken = next.AccessToken
		if strings.TrimSpace(next.RefreshToken) != "" {
			tok.RefreshToken = next.RefreshToken
		}
		if next.ExpiresAt > 0 {
			tok.ExpiresAt = next.ExpiresAt
		}
		enc, err := s.encryptAccountTokens(id, tok)
		if err != nil {
			return nil, err
		}
		updates := map[string]any{"credentials_enc": enc, "token_expires_at": tokenExpiryTime(tok.ExpiresAt)}
		if acc.Status == StatusAuthExpired {
			updates["status"], updates["status_reason"] = StatusActive, ""
		}
		return updates, nil
	})
}

// SaveRotatedRefreshTokenCAS stores the refresh token agy rotated from baselineRT, and the account's email when it
// was still unknown. An empty newRT only stores the email.
func (s *Store) SaveRotatedRefreshTokenCAS(ctx context.Context, id int64, baselineRT, newRT, email string) error {
	newRT, email = strings.TrimSpace(newRT), strings.TrimSpace(email)
	return s.updateIfRefreshToken(ctx, id, baselineRT, func(acc *Account, tok TokenPayload) (map[string]any, error) {
		updates := map[string]any{}
		if newRT != "" {
			tok.RefreshToken = newRT
			enc, err := s.encryptAccountTokens(id, tok)
			if err != nil {
				return nil, err
			}
			updates["credentials_enc"] = enc
		}
		if email != "" && strings.TrimSpace(acc.Email) == "" {
			updates["email"] = email
		}
		return updates, nil
	})
}

// MarkRefreshRejected sets auth_expired after the upstream refused usedRefreshToken, unless the account was given
// other credentials meanwhile (ErrCredentialsChanged).
func (s *Store) MarkRefreshRejected(ctx context.Context, id int64, usedRefreshToken, reason string) error {
	return s.updateIfRefreshToken(ctx, id, usedRefreshToken, func(*Account, TokenPayload) (map[string]any, error) {
		return map[string]any{"status": StatusAuthExpired, "status_reason": reason}, nil
	})
}
