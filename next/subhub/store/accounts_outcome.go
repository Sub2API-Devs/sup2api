package store

import (
	"context"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"

	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

// AllAccountStatuses lists every observed upstream account status. None of them blocks calls.
var AllAccountStatuses = []string{
	StatusActive,
	StatusRateLimited,
	StatusAuthExpired,
	StatusError,
}

// TransitionAccountStatus atomically transitions account id to nextStatus only when its
// current status matches allowedFrom (defaulting to AllAccountStatuses).
// It returns (true, nil) when a row was updated, or (false, nil) when blocked by status guard or absent.
func (s *BaseStore) TransitionAccountStatus(ctx context.Context, id int64, nextStatus, reason string, allowedFrom ...string) (bool, error) {
	nextStatus = strings.TrimSpace(nextStatus)
	if nextStatus == "" {
		return false, fmt.Errorf("%w: status is required", ErrInvalidInput)
	}
	from := allowedFrom
	if len(from) == 0 {
		from = AllAccountStatuses
	}
	res := s.accounts(s.db.WithContext(ctx)).
		Where("id = ? AND status IN ?", id, from).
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

// RecordCallOutcome is RecordAccountCallOutcome with the standard classification: a client fault status (see
// hubcore.IsClientFaultStatus) only counts the call and never becomes the account's last_error; a completed 2xx
// clears the previous error; anything else with a message is recorded.
func (s *BaseStore) RecordCallOutcome(ctx context.Context, id int64, status int, callErr string, completed bool, at time.Time) error {
	if hubcore.IsClientFaultStatus(status) {
		callErr = ""
	}
	succeeded := completed && status >= 200 && status < 300
	return s.RecordAccountCallOutcome(ctx, id, callErr, succeeded, at)
}

// RecordAccountCall atomically increments total_requests and records last_used_at
// (plus last_error when callErr != ""), preserving any prior last_error when callErr == "".
func (s *BaseStore) RecordAccountCall(ctx context.Context, id int64, callErr string, at time.Time) error {
	return s.RecordAccountCallOutcome(ctx, id, callErr, false, at)
}

// RecordAccountCallOutcome atomically increments total_requests, updates last_used_at,
// records last_error when callErr != "", or clears last_error and last_error_at when
// callErr == "" and clearLastErr is true.
func (s *BaseStore) RecordAccountCallOutcome(ctx context.Context, id int64, callErr string, clearLastErr bool, at time.Time) error {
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
	res := s.accounts(s.db.WithContext(ctx)).Where("id = ?", id).Updates(updates)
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
func (s *BaseStore) ClearAccountLastError(ctx context.Context, id int64) error {
	if id <= 0 {
		return nil
	}
	return s.accounts(s.db.WithContext(ctx)).
		Where("id = ? AND (last_error <> ? OR last_error_at IS NOT NULL)", id, "").
		Updates(map[string]any{
			"last_error":    "",
			"last_error_at": nil,
			"updated_at":    time.Now().UTC(),
		}).Error
}
