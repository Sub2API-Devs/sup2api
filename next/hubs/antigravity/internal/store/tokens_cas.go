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

// AccountStateUpdate is what agy brought back about an account. Empty fields stay as they are.
type AccountStateUpdate struct {
	RefreshToken string
	AccessToken  string
	ExpiresAt    int64 // of AccessToken
	Email        string
	AccountProfile
}

// SaveAccountState stores what agy brought back from a run with usedRefreshToken, all of it or nothing. New tokens
// lift auth_expired. It fails with hubcore.ErrCredentialsChanged when the account holds another refresh token by
// now. An older access token never replaces a newer one.
func (s *Store) SaveAccountState(ctx context.Context, id int64, usedRefreshToken string, up AccountStateUpdate) error {
	return s.updateIfRefreshToken(ctx, id, usedRefreshToken, func(acc *Account, tok TokenPayload) (map[string]any, error) {
		updates := map[string]any{}
		if mergeNewTokens(&tok, up) {
			enc, err := s.sealTokens(id, tok)
			if err != nil {
				return nil, err
			}
			updates["credentials_enc"], updates["token_expires_at"] = enc, subhubstore.UnixTime(tok.ExpiresAt)
			if acc.Status == StatusAuthExpired {
				updates["status"], updates["status_reason"] = StatusActive, ""
			}
		}
		for column, value := range map[string]string{"email": up.Email, "project_id": up.ProjectID, "plan_type": up.PlanType, "plan_label": up.PlanLabel} {
			if value = strings.TrimSpace(value); value != "" {
				updates[column] = value
			}
		}
		return updates, nil
	})
}

// mergeNewTokens puts what is newer in up into tok and reports whether there was anything.
func mergeNewTokens(tok *TokenPayload, up AccountStateUpdate) (changed bool) {
	if rotated := strings.TrimSpace(up.RefreshToken); rotated != "" && rotated != tok.RefreshToken {
		tok.RefreshToken, changed = rotated, true
	}
	if up.AccessToken != "" && (changed || up.ExpiresAt > tok.ExpiresAt) {
		tok.AccessToken, tok.ExpiresAt, changed = up.AccessToken, up.ExpiresAt, true
	}
	return changed
}
