package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/crypto"
	"github.com/Sub2API-Devs/sup2api/next/runtime-contract/gormpg"
)

// PatchAccount aliases UpdateAccountFields for partial account metadata updates.
func (s *Store) PatchAccount(ctx context.Context, id int64, patch AccountPatch) (*AccountView, error) {
	return s.UpdateAccountFields(ctx, id, patch)
}

// UpdateAccountFields applies partial console edits (name, proxy, persona, status, automation) to an account.
// When patch.Status is non-nil, bound API key hashes are evicted from Valkey cache immediately.
func (s *Store) UpdateAccountFields(ctx context.Context, id int64, patch AccountPatch) (*AccountView, error) {
	if id <= 0 {
		return nil, ErrNotFound
	}
	updates, err := s.buildAccountPatchUpdates(id, patch)
	if err != nil {
		return nil, err
	}

	res := s.db.WithContext(ctx).Model(&GPTAccount{}).Where("id = ?", id).Updates(updates)
	if res.Error != nil {
		return nil, fmt.Errorf("store: update account %d: %w", id, res.Error)
	}
	if res.RowsAffected == 0 {
		return nil, ErrNotFound
	}
	if patch.Status != nil {
		s.invalidateBoundAccountKeys(ctx, id)
	}
	return s.GetAccountViewByID(ctx, id)
}

func (s *Store) buildAccountPatchUpdates(accountID int64, patch AccountPatch) (map[string]any, error) {
	updates := map[string]any{
		"updated_at": time.Now().UTC(),
	}
	if patch.Name != nil {
		updates["name"] = strings.TrimSpace(*patch.Name)
	}
	if err := s.applyProxyPatch(accountID, updates, patch.ProxyURL); err != nil {
		return nil, err
	}
	if err := applyClientIdentityPatch(updates, patch); err != nil {
		return nil, err
	}
	if patch.Status != nil {
		updates["status"] = strings.TrimSpace(*patch.Status)
	}
	if patch.StatusReason != nil {
		updates["status_reason"] = *patch.StatusReason
	}
	if err := applyAutomationPatch(updates, patch); err != nil {
		return nil, err
	}
	return updates, nil
}

func applyClientIdentityPatch(updates map[string]any, patch AccountPatch) error {
	if patch.InstallationID != nil {
		inst := strings.TrimSpace(*patch.InstallationID)
		if inst != "" {
			u, err := uuid.Parse(inst)
			if err != nil || u.Version() != 4 {
				return fmt.Errorf("%w: installation_id must be a valid UUID v4", ErrInvalidInput)
			}
		}
		updates["installation_id"] = inst
	}
	if patch.ClearClientIdentity {
		updates["originator"] = ""
		updates["user_agent"] = ""
		updates["pin_user_agent_version"] = false
		return nil
	}
	if patch.Originator != nil {
		updates["originator"] = strings.TrimSpace(*patch.Originator)
	}
	if patch.UserAgent != nil {
		updates["user_agent"] = strings.TrimSpace(*patch.UserAgent)
	}
	if patch.PinUserAgentVersion != nil {
		updates["pin_user_agent_version"] = *patch.PinUserAgentVersion
	}
	return nil
}

func (s *Store) applyProxyPatch(accountID int64, updates map[string]any, proxyURL *string) error {
	if proxyURL == nil {
		return nil
	}
	norm, masked, err := crypto.ValidateAndMaskProxyURL(*proxyURL)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	if norm == "" {
		updates["proxy_enc"] = nil
		updates["proxy_display"] = ""
		return nil
	}
	enc, err := s.encryptAccountProxy(accountID, norm)
	if err != nil {
		return err
	}
	updates["proxy_enc"] = enc
	updates["proxy_display"] = masked
	return nil
}

func applyAutomationPatch(updates map[string]any, patch AccountPatch) error {
	if patch.AutoResetMode != nil {
		mode, err := normalizeAutoMode(*patch.AutoResetMode)
		if err != nil {
			return err
		}
		updates["auto_reset_mode"] = mode
	}
	if patch.AutoResetThresholdDir != nil {
		dir, err := normalizeThresholdDir(*patch.AutoResetThresholdDir)
		if err != nil {
			return err
		}
		updates["auto_reset_threshold_dir"] = dir
	}
	if patch.ClearAutoResetDays {
		updates["auto_reset_days"] = nil
	} else if patch.AutoResetDays != nil {
		updates["auto_reset_days"] = *patch.AutoResetDays
	}
	if patch.AutoCreditsMode != nil {
		mode, err := normalizeAutoMode(*patch.AutoCreditsMode)
		if err != nil {
			return err
		}
		updates["auto_credits_mode"] = mode
	}
	return nil
}

func (s *Store) invalidateBoundAccountKeys(ctx context.Context, accountID int64) {
	var hashes []string
	err := s.db.WithContext(ctx).
		Model(&APIKey{}).
		Where("account_id = ?", accountID).
		Pluck("key_hash", &hashes).Error
	if err == nil && len(hashes) > 0 {
		s.notifyInvalidatedKeys(ctx, hashes...)
	}
}

// UpdateAccountTokens persists refreshed OAuth tokens and discovered subscription metadata,
// always writing subscription_active_until (including NULL on downgrade to free).
func (s *Store) UpdateAccountTokens(ctx context.Context, id int64, tok TokenPayload, planType string, subUntil, verifiedAt *time.Time) error {
	if id <= 0 {
		return ErrNotFound
	}
	if strings.TrimSpace(tok.AccessToken) == "" {
		return fmt.Errorf("%w: access_token is required", ErrInvalidInput)
	}
	enc, err := s.encryptAccountTokens(id, tok)
	if err != nil {
		return err
	}
	var subVal any
	if subUntil != nil {
		subVal = *subUntil
	}
	updates := map[string]any{
		"credentials_enc":           enc,
		"token_expires_at":          tokenExpiryTime(tok.ExpiresAt),
		"subscription_active_until": subVal,
		"updated_at":                time.Now().UTC(),
	}
	if strings.TrimSpace(planType) != "" {
		updates["plan_type"] = strings.TrimSpace(planType)
	}
	if verifiedAt != nil {
		updates["subscription_verified_at"] = *verifiedAt
	}

	res := s.db.WithContext(ctx).Model(&GPTAccount{}).Where("id = ?", id).Updates(updates)
	if res.Error != nil {
		return fmt.Errorf("store: update account tokens %d: %w", id, res.Error)
	}
	if res.RowsAffected == 0 {
		return ErrNotFound
	}
	return nil
}

// UpdateAccountQuota updates rate-limit window snapshots, reset-credit counts, and Credits balances.
func (s *Store) UpdateAccountQuota(ctx context.Context, id int64, q QuotaSnapshotUpdate) error {
	updates := map[string]any{
		"updated_at": time.Now().UTC(),
	}
	if q.PlanType != nil && strings.TrimSpace(*q.PlanType) != "" {
		pt := strings.TrimSpace(*q.PlanType)
		updates["plan_type"] = pt
		if strings.EqualFold(pt, "free") && q.SubscriptionUntil == nil {
			updates["subscription_active_until"] = nil
		}
	}
	if q.SubscriptionUntil != nil {
		updates["subscription_active_until"] = *q.SubscriptionUntil
	}
	if q.SubscriptionVerified != nil {
		updates["subscription_verified_at"] = *q.SubscriptionVerified
	}
	if q.Quota5hPercent != nil {
		updates["quota_5h_percent"] = *q.Quota5hPercent
	}
	if q.ClearQuota5hResetAt {
		updates["quota_5h_reset_at"] = nil
	} else if q.Quota5hResetAt != nil {
		updates["quota_5h_reset_at"] = *q.Quota5hResetAt
	}
	if q.Quota7dPercent != nil {
		updates["quota_7d_percent"] = *q.Quota7dPercent
	}
	if q.ClearQuota7dResetAt {
		updates["quota_7d_reset_at"] = nil
	} else if q.Quota7dResetAt != nil {
		updates["quota_7d_reset_at"] = *q.Quota7dResetAt
	}
	if q.ResetCreditsAvailable != nil {
		updates["reset_credits_available"] = *q.ResetCreditsAvailable
	}
	if q.ResetCreditsUpdatedAt != nil {
		updates["reset_credits_updated_at"] = *q.ResetCreditsUpdatedAt
	}
	if q.CreditsHasCredits != nil {
		updates["credits_has_credits"] = *q.CreditsHasCredits
	}
	if q.CreditsUnlimited != nil {
		updates["credits_unlimited"] = *q.CreditsUnlimited
	}
	if q.CreditsBalance != nil {
		updates["credits_balance"] = *q.CreditsBalance
	}

	res := s.db.WithContext(ctx).Model(&GPTAccount{}).Where("id = ?", id).Updates(updates)
	if res.Error != nil {
		return fmt.Errorf("store: update account quota %d: %w", id, res.Error)
	}
	if res.RowsAffected == 0 {
		return ErrNotFound
	}
	return nil
}

// DeleteAccount locks the target gpt_account FOR UPDATE, collects bound api_keys hashes,
// and cascades deletion cleanly while evicting cached Valkey hashes.
func (s *Store) DeleteAccount(ctx context.Context, id int64) error {
	var hashes []string
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var acc GPTAccount
		lockErr := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Select("id").
			Where("id = ?", id).
			First(&acc).Error
		if lockErr != nil {
			if gormpg.IsNoRows(lockErr) {
				return ErrNotFound
			}
			return lockErr
		}
		if err := tx.Model(&APIKey{}).Where("account_id = ?", id).Pluck("key_hash", &hashes).Error; err != nil {
			return err
		}
		return tx.Where("id = ?", id).Delete(&GPTAccount{}).Error
	})
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return ErrNotFound
		}
		return fmt.Errorf("store: delete account %d: %w", id, err)
	}
	s.notifyInvalidatedKeys(ctx, hashes...)
	return nil
}
