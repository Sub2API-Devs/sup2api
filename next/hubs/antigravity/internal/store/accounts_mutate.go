package store

import (
	"context"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"

	"github.com/Sub2API-Devs/sup2api/next/runtime-contract/gormpg"
	"github.com/Sub2API-Devs/sup2api/next/subhub/crypto"
)

// PatchAccount updates mutable account fields (name, proxy) and clears persisted egress_json when proxy changes.
func (s *Store) PatchAccount(ctx context.Context, id int64, patch AccountPatch) (*AccountView, bool, error) {
	if id <= 0 {
		return nil, false, ErrNotFound
	}
	var existing Account
	if err := s.db.WithContext(ctx).Where("id = ?", id).First(&existing).Error; err != nil {
		if gormpg.IsNoRows(err) {
			return nil, false, ErrNotFound
		}
		return nil, false, fmt.Errorf("store: load account %d: %w", id, err)
	}

	updates := map[string]any{"updated_at": time.Now().UTC()}
	if patch.Name != nil {
		updates["name"] = strings.TrimSpace(*patch.Name)
	}
	proxyChanged, err := s.applyProxyPatch(id, existing.ProxyEnc, updates, patch.ProxyURL)
	if err != nil {
		return nil, false, err
	}
	if proxyChanged {
		updates["egress_json"] = "{}"
	}

	res := s.db.WithContext(ctx).Model(&Account{}).Where("id = ?", id).Updates(updates)
	if res.Error != nil {
		return nil, false, fmt.Errorf("store: patch account %d: %w", id, res.Error)
	}
	if res.RowsAffected == 0 {
		return nil, false, ErrNotFound
	}
	view, err := s.GetAccountViewByID(ctx, id)
	return view, proxyChanged, err
}

func (s *Store) applyProxyPatch(accountID int64, prevEnc []byte, updates map[string]any, proxyURL *string) (bool, error) {
	if proxyURL == nil {
		return false, nil
	}
	prevRaw, _ := s.DecryptAccountProxy(accountID, prevEnc)
	prevRaw = strings.TrimSpace(prevRaw)

	if strings.TrimSpace(*proxyURL) == "" {
		updates["proxy_enc"] = nil
		updates["proxy_display"] = ""
		return len(prevEnc) > 0 || prevRaw != "", nil
	}
	norm, masked, err := crypto.ValidateAndMaskProxyURL(*proxyURL)
	if err != nil {
		return false, fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	enc, err := s.EncryptAccountProxy(accountID, norm)
	if err != nil {
		return false, err
	}
	updates["proxy_enc"] = enc
	updates["proxy_display"] = masked
	return prevRaw != norm, nil
}

// UpdateAccountTokens persists refreshed OAuth tokens and any discovered profile metadata.
func (s *Store) UpdateAccountTokens(ctx context.Context, id int64, tok TokenPayload, profile *AccountProfilePatch) error {
	if id <= 0 {
		return ErrNotFound
	}
	if strings.TrimSpace(tok.AccessToken) == "" && strings.TrimSpace(tok.RefreshToken) == "" {
		return fmt.Errorf("%w: token payload is empty", ErrInvalidInput)
	}
	enc, err := s.encryptAccountTokens(id, tok)
	if err != nil {
		return err
	}
	updates := map[string]any{
		"credentials_enc":  enc,
		"token_expires_at": tokenExpiryTime(tok.ExpiresAt),
		"updated_at":       time.Now().UTC(),
	}
	applyProfilePatchMap(updates, profile)
	return s.execAccountUpdates(ctx, id, updates)
}

// RecordVerificationRequired persists verification_required state and https:// verify_url on an account.
func (s *Store) RecordVerificationRequired(ctx context.Context, id int64, verifyURL, reason, callErr string, recordCall bool) error {
	now := time.Now().UTC()
	updates := map[string]any{
		"status":        StatusError,
		"status_reason": reason,
		"verify_url":    strings.TrimSpace(verifyURL),
		"ban_code":      "",
		"appeal_url":    "",
		"updated_at":    now,
	}
	applyCallErrorUpdates(updates, callErr, recordCall, now)
	return s.execAccountUpdates(ctx, id, updates)
}

// RecordAccountBanned persists account_banned state, ban_code, and https:// appeal_url on an account.
func (s *Store) RecordAccountBanned(ctx context.Context, id int64, banCode, appealURL, reason, callErr string, recordCall bool) error {
	now := time.Now().UTC()
	updates := map[string]any{
		"status":        StatusError,
		"status_reason": reason,
		"ban_code":      strings.TrimSpace(banCode),
		"appeal_url":    strings.TrimSpace(appealURL),
		"verify_url":    "",
		"updated_at":    now,
	}
	applyCallErrorUpdates(updates, callErr, recordCall, now)
	return s.execAccountUpdates(ctx, id, updates)
}

// ClearAccountIssuesAndActivate clears verify_url, appeal_url, ban_code, and last_error, restoring active status.
func (s *Store) ClearAccountIssuesAndActivate(ctx context.Context, id int64, profile *AccountProfilePatch, recordCall bool) error {
	now := time.Now().UTC()
	updates := map[string]any{
		"status":        StatusActive,
		"status_reason": "",
		"ban_code":      "",
		"verify_url":    "",
		"appeal_url":    "",
		"last_error":    "",
		"last_error_at": nil,
		"updated_at":    now,
	}
	if recordCall {
		updates["total_requests"] = gorm.Expr("total_requests + 1")
		updates["last_used_at"] = now
	}
	applyProfilePatchMap(updates, profile)
	return s.execAccountUpdates(ctx, id, updates)
}

// UpdateAccountQuotaJSON updates quota_json, weekly_reset_unix, and optional discovered profile fields.
func (s *Store) UpdateAccountQuotaJSON(ctx context.Context, id int64, quotaJSON string, weeklyResetUnix int64, profile *AccountProfilePatch) error {
	updates := map[string]any{
		"quota_json":        normalizeJSONObjectString(quotaJSON),
		"weekly_reset_unix": max(weeklyResetUnix, 0),
		"updated_at":        time.Now().UTC(),
	}
	applyProfilePatchMap(updates, profile)
	return s.execAccountUpdates(ctx, id, updates)
}

// UpdateAccountEgressJSON persists the latest egress inspection snapshot JSON.
func (s *Store) UpdateAccountEgressJSON(ctx context.Context, id int64, egressJSON string) error {
	updates := map[string]any{
		"egress_json": normalizeJSONObjectString(egressJSON),
		"updated_at":  time.Now().UTC(),
	}
	return s.execAccountUpdates(ctx, id, updates)
}

func (s *Store) execAccountUpdates(ctx context.Context, id int64, updates map[string]any) error {
	if id <= 0 {
		return ErrNotFound
	}
	res := s.db.WithContext(ctx).Model(&Account{}).Where("id = ?", id).Updates(updates)
	if res.Error != nil {
		return fmt.Errorf("store: update account %d: %w", id, res.Error)
	}
	if res.RowsAffected == 0 {
		return ErrNotFound
	}
	return nil
}

func applyCallErrorUpdates(updates map[string]any, callErr string, recordCall bool, now time.Time) {
	if recordCall {
		updates["total_requests"] = gorm.Expr("total_requests + 1")
		updates["last_used_at"] = now
	}
	if strings.TrimSpace(callErr) != "" {
		updates["last_error"] = callErr
		updates["last_error_at"] = now
	}
}

func applyProfilePatchMap(updates map[string]any, p *AccountProfilePatch) {
	if p == nil {
		return
	}
	if p.Email != nil && strings.TrimSpace(*p.Email) != "" {
		updates["email"] = strings.TrimSpace(*p.Email)
	}
	if p.SubjectID != nil && strings.TrimSpace(*p.SubjectID) != "" {
		updates["subject_id"] = strings.TrimSpace(*p.SubjectID)
	}
	if p.PlanType != nil && strings.TrimSpace(*p.PlanType) != "" {
		updates["plan_type"] = strings.TrimSpace(*p.PlanType)
	}
	if p.PlanLabel != nil && strings.TrimSpace(*p.PlanLabel) != "" {
		updates["plan_label"] = strings.TrimSpace(*p.PlanLabel)
	}
	if p.ProjectID != nil && strings.TrimSpace(*p.ProjectID) != "" {
		updates["project_id"] = strings.TrimSpace(*p.ProjectID)
	}
}
