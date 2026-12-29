package store

import (
	"context"
	"fmt"
	"maps"
	"strings"
	"time"

	"gorm.io/gorm"

	subhubstore "github.com/Sub2API-Devs/sup2api/next/subhub/store"
)

// PatchAccount updates mutable account fields (name, proxy) and replaces egress_json when the proxy changes.
func (s *Store) PatchAccount(ctx context.Context, id int64, patch AccountPatch) (*AccountView, bool, error) {
	if id <= 0 {
		return nil, false, ErrNotFound
	}
	proxy, err := subhubstore.PatchedProxy(patch.ProxyURL)
	if err != nil {
		return nil, false, err
	}
	var proxyChanged bool
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		existing, err := lockAccountTx(tx, id)
		if err != nil {
			return err
		}
		updates := map[string]any{"updated_at": time.Now().UTC()}
		if patch.Name != nil {
			updates["name"] = strings.TrimSpace(*patch.Name)
		}
		if proxyChanged, err = s.applyProxyPatch(existing, updates, proxy); err != nil {
			return err
		}
		if proxyChanged {
			updates["egress_json"] = normalizeJSONObjectString(patch.EgressJSON)
		}
		if err := tx.Model(&Account{}).Where("id = ?", id).Updates(updates).Error; err != nil {
			return fmt.Errorf("store: patch account %d: %w", id, err)
		}
		return nil
	})
	if err != nil {
		return nil, false, err
	}
	view, err := s.GetAccountViewByID(ctx, id)
	return view, proxyChanged, err
}

// applyProxyPatch adds change to updates and reports whether the account leaves through another proxy.
func (s *Store) applyProxyPatch(acc *Account, updates map[string]any, change subhubstore.ProxyChange) (bool, error) {
	if !change.Set {
		return false, nil
	}
	sealed, display, err := s.SealProxy(acc.ID, change)
	if err != nil {
		return false, err
	}
	updates["proxy_enc"], updates["proxy_display"] = sealed, display
	return s.changesProxy(acc, change), nil
}

// changesProxy reports whether change gives acc another proxy. One that cannot be decrypted counts as another.
func (s *Store) changesProxy(acc *Account, change subhubstore.ProxyChange) bool {
	if !change.Set {
		return false
	}
	if change.URL == "" {
		return len(acc.ProxyEnc) > 0
	}
	old, _ := s.DecryptAccountProxy(acc.ID, acc.ProxyEnc)
	return strings.TrimSpace(old) != change.URL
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
// It is for proof that the account works again (a probe, a new authorization). A ban disproved this way also frees
// the exits remembered for it.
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
	applyCallErrorUpdates(updates, "", recordCall, now)
	applyProfilePatchMap(updates, profile)
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		acc, err := lockAccountTx(tx, id)
		if err != nil {
			return err
		}
		if strings.TrimSpace(acc.BanCode) != "" {
			if err := tx.Where("source_account_id = ?", id).Delete(&TaintedEgress{}).Error; err != nil {
				return fmt.Errorf("store: free exits of account %d: %w", id, err)
			}
		}
		if err := tx.Model(&Account{}).Where("id = ?", id).Updates(updates).Error; err != nil {
			return fmt.Errorf("store: activate account %d: %w", id, err)
		}
		return nil
	})
}

// RecordDataPlaneSuccess counts a completed generation call and makes the account active, unless it is banned or
// waiting for verification: a call that started earlier must not undo what a parallel one has just found.
func (s *Store) RecordDataPlaneSuccess(ctx context.Context, id int64) error {
	now := time.Now().UTC()
	counted := map[string]any{"updated_at": now}
	applyCallErrorUpdates(counted, "", true, now)
	healthy := maps.Clone(counted)
	maps.Copy(healthy, map[string]any{"status": StatusActive, "status_reason": "", "last_error": "", "last_error_at": nil})
	res := s.db.WithContext(ctx).Model(&Account{}).
		Where("id = ? AND ban_code = ? AND verify_url = ? AND status_reason NOT LIKE ?", id, "", "", "verification_required%").
		Updates(healthy)
	if res.Error != nil {
		return fmt.Errorf("store: record success of account %d: %w", id, res.Error)
	}
	if res.RowsAffected > 0 {
		return nil
	}
	return s.execAccountUpdates(ctx, id, counted)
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
