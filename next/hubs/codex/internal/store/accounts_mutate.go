package store

import (
	"context"
	"fmt"
	"maps"
	"strings"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"

	subhubstore "github.com/Sub2API-Devs/sup2api/next/subhub/store"
)

// PatchAccount aliases UpdateAccountFields for partial account metadata updates.
func (s *Store) PatchAccount(ctx context.Context, id int64, patch AccountPatch) (*AccountView, error) {
	return s.UpdateAccountFields(ctx, id, patch)
}

// UpdateAccountFields applies partial console edits (name, proxy, persona, automation) to an account.
// Account status is observation-only and is never editable through a patch.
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
	if err := applyAutomationPatch(updates, patch); err != nil {
		return nil, err
	}
	if patch.Timezone != nil {
		updates["timezone"] = *patch.Timezone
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
	change, err := subhubstore.PatchedProxy(proxyURL)
	if err != nil || !change.Set {
		return err
	}
	columns, err := s.proxyColumns(accountID, change)
	if err != nil {
		return err
	}
	maps.Copy(updates, columns)
	return nil
}

// proxyColumns returns what change writes. Removing the proxy forgets its time zone, or the next proxy would start with
// it; replacing the proxy keeps the zone until the new one is known.
func (s *Store) proxyColumns(accountID int64, change subhubstore.ProxyChange) (map[string]any, error) {
	sealed, display, err := s.SealProxy(accountID, change)
	if err != nil {
		return nil, err
	}
	columns := map[string]any{"proxy_enc": sealed, "proxy_display": display}
	if change.URL == "" {
		columns["proxy_timezone"], columns["proxy_timezone_fp"] = "", ""
	}
	return columns, nil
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
	if patch.TelemetryMode != nil {
		mode, err := normalizeAutoMode(*patch.TelemetryMode)
		if err != nil {
			return err
		}
		updates["telemetry_mode"] = mode
	}
	return nil
}

// SaveRefreshedTokens stores the result of refreshing usedRefreshToken with the subscription it revealed, always
// writing subscription_active_until (NULL on a downgrade to free), and lifts auth_expired and error. When the account
// holds another refresh token by now, nothing is written and the error is hubcore.ErrCredentialsChanged.
func (s *Store) SaveRefreshedTokens(
	ctx context.Context, id int64, usedRefreshToken string, tok TokenPayload, planType string, subUntil, verifiedAt *time.Time,
) error {
	if strings.TrimSpace(tok.AccessToken) == "" {
		return fmt.Errorf("%w: access_token is required", ErrInvalidInput)
	}
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		acc, err := subhubstore.LockAccountTx[GPTAccount](tx, id)
		if err != nil {
			return err
		}
		old, err := s.openTokens(id, acc.CredentialsEnc)
		if err != nil {
			return err
		}
		if err := subhubstore.CheckRefreshToken(old.RefreshToken, usedRefreshToken); err != nil {
			return err
		}
		enc, err := s.sealTokens(id, tok)
		if err != nil {
			return err
		}
		updates := map[string]any{
			"credentials_enc":           enc,
			"token_expires_at":          subhubstore.UnixTime(tok.ExpiresAt),
			"subscription_active_until": subUntil,
			"updated_at":                time.Now().UTC(),
		}
		if plan := strings.TrimSpace(planType); plan != "" {
			updates["plan_type"] = plan
		}
		if verifiedAt != nil {
			updates["subscription_verified_at"] = *verifiedAt
		}
		if acc.Status == StatusAuthExpired || acc.Status == StatusError {
			updates["status"], updates["status_reason"] = StatusActive, ""
		}
		if err := tx.Model(&GPTAccount{}).Where("id = ?", id).Updates(updates).Error; err != nil {
			return fmt.Errorf("store: save refreshed tokens of account %d: %w", id, err)
		}
		return nil
	})
}

// SaveProxyTimezone stores the time zone found for the proxy with the fingerprint proxyFP, and nothing else: updated_at
// keeps telling when the account was edited. An account whose proxy was removed during the lookup is not found.
func (s *Store) SaveProxyTimezone(ctx context.Context, id int64, timezone, proxyFP string) error {
	res := s.db.WithContext(ctx).Model(&GPTAccount{}).Where("id = ? AND length(proxy_enc) > 0", id).
		UpdateColumns(map[string]any{"proxy_timezone": timezone, "proxy_timezone_fp": proxyFP})
	if res.Error != nil {
		return fmt.Errorf("store: save proxy time zone of account %d: %w", id, res.Error)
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
