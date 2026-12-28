package store

import (
	"context"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"
)

// AllNonDisabledStatuses lists every operational account status eligible for automatic transitions.
var AllNonDisabledStatuses = []string{
	StatusActive,
	StatusRateLimited,
	StatusAuthExpired,
	StatusError,
}

// TransitionAccountStatus atomically transitions account id to nextStatus only when its
// current status is NOT "disabled" and matches allowedFrom (defaulting to AllNonDisabledStatuses).
// It returns (true, nil) when a row was updated, or (false, nil) when blocked by status guard or absent.
func (s *Store) TransitionAccountStatus(ctx context.Context, id int64, nextStatus, reason string, allowedFrom ...string) (bool, error) {
	nextStatus = strings.TrimSpace(nextStatus)
	if nextStatus == "" {
		return false, fmt.Errorf("%w: status is required", ErrInvalidInput)
	}
	from := allowedFrom
	if len(from) == 0 {
		from = AllNonDisabledStatuses
	}
	res := s.db.WithContext(ctx).
		Model(&GPTAccount{}).
		Where("id = ? AND status <> ? AND status IN ?", id, StatusDisabled, from).
		Updates(map[string]any{
			"status":        nextStatus,
			"status_reason": reason,
			"updated_at":    time.Now().UTC(),
		})
	if res.Error != nil {
		return false, fmt.Errorf("store: transition account status %d: %w", id, res.Error)
	}
	return res.RowsAffected > 0, nil
}

// RecordAccountCall atomically increments total_requests and records last_used_at
// (plus last_error when callErr != ""), preserving any prior last_error when callErr == "".
func (s *Store) RecordAccountCall(ctx context.Context, id int64, callErr string, at time.Time) error {
	return s.RecordAccountCallOutcome(ctx, id, callErr, false, at)
}

// RecordAccountCallOutcome atomically increments total_requests, updates last_used_at,
// records last_error when callErr != "", or clears last_error and last_error_at when
// callErr == "" and clearLastErr is true.
func (s *Store) RecordAccountCallOutcome(ctx context.Context, id int64, callErr string, clearLastErr bool, at time.Time) error {
	if at.IsZero() {
		at = time.Now().UTC()
	} else {
		at = at.UTC()
	}
	updates := map[string]any{
		"total_requests": gorm.Expr("total_requests + 1"),
		"last_used_at":   at,
		"updated_at":     at,
	}
	if callErr != "" {
		updates["last_error"] = callErr
		updates["last_error_at"] = at
	} else if clearLastErr {
		updates["last_error"] = ""
		updates["last_error_at"] = nil
	}
	res := s.db.WithContext(ctx).Model(&GPTAccount{}).Where("id = ?", id).Updates(updates)
	if res.Error != nil {
		return fmt.Errorf("store: record account call %d: %w", id, res.Error)
	}
	if res.RowsAffected == 0 {
		return ErrNotFound
	}
	return nil
}

// ClearAccountLastError clears any non-empty last_error and last_error_at on account id
// without issuing a row write when both columns are already clear.
func (s *Store) ClearAccountLastError(ctx context.Context, id int64) error {
	if id <= 0 {
		return nil
	}
	return s.db.WithContext(ctx).
		Model(&GPTAccount{}).
		Where("id = ? AND (last_error <> ? OR last_error_at IS NOT NULL)", id, "").
		Updates(map[string]any{
			"last_error":    "",
			"last_error_at": nil,
			"updated_at":    time.Now().UTC(),
		}).Error
}
