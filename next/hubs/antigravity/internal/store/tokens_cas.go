package store

import (
	"context"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"

	subhubstore "github.com/Sub2API-Devs/sup2api/next/subhub/store"
)

// updateIfRefreshToken applies the updates built by change while the account row is locked and still holds usedRT.
func (s *Store) updateIfRefreshToken(ctx context.Context, id int64, usedRT string, change func(acc *Account, tok TokenPayload) (map[string]any, error)) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		acc, err := lockAccountTx(tx, id)
		if err != nil {
			return err
		}
		tok, err := s.openTokens(id, acc.CredentialsEnc)
		if err != nil {
			return err
		}
		if err := subhubstore.CheckRefreshToken(tok.RefreshToken, usedRT); err != nil {
			return err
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
// It fails with hubcore.ErrCredentialsChanged when the account holds another refresh token by now.
func (s *Store) SaveRefreshedTokens(ctx context.Context, id int64, usedRefreshToken string, next TokenPayload) error {
	return s.updateIfRefreshToken(ctx, id, usedRefreshToken, func(acc *Account, tok TokenPayload) (map[string]any, error) {
		tok.AccessToken = next.AccessToken
		if strings.TrimSpace(next.RefreshToken) != "" {
			tok.RefreshToken = next.RefreshToken
		}
		if next.ExpiresAt > 0 {
			tok.ExpiresAt = next.ExpiresAt
		}
		enc, err := s.sealTokens(id, tok)
		if err != nil {
			return nil, err
		}
		updates := map[string]any{"credentials_enc": enc, "token_expires_at": subhubstore.UnixTime(tok.ExpiresAt)}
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
			enc, err := s.sealTokens(id, tok)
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
