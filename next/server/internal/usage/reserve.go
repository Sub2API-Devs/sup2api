package usage

import (
	"context"
	"log/slog"
	"time"

	"gorm.io/gorm"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/store"
)

// A plugin's estimate (core.UsageReservation) is priced and charged like any
// usage, under the same idempotency key "usage:{request_id}", so that a
// reservation and a later settlement of the same request can never both
// take the base amount. What differs is the row's status, reserved, and the
// pending_settlements entry the reconcile loop corrects it by: BillUsage
// writes both with the charge (CONTRACTS §25.4). The entry is decided when
// the row is inserted and kept in its billing_detail, so a retry registers
// the same one.

// reservationEntry is the reconcile entry of rec's estimate, nil for a record
// without one: its first check and deadline clamped by the reconcile
// settings, the check never after the deadline.
func (s *Service) reservationEntry(ctx context.Context, rec *core.UsageRecord) *core.ReservationEntry {
	rv := rec.Reservation
	if rv == nil {
		return nil
	}
	rs := s.reconcileSettingsIn(ctx, s.db.Gorm)
	now := time.Now()
	deadline := now.Add(rs.clampDeadline(rv.Deadline))
	next := now.Add(rs.clampDelay(rv.NextCheckAfter, 0))
	if next.After(deadline) {
		next = deadline
	}
	return &core.ReservationEntry{PluginKey: trunc(rv.PluginKey, 30), RefID: trunc(rv.RefID, 200), AccountID: rec.AccountID,
		NextCheck: next, Deadline: deadline, TaskPublicID: rv.TaskPublicID}
}

// closeUnreconcilable turns a reserved row into a final billed one: the
// estimate stands, and usage_logs.anomalies says why nobody will ever
// correct it. Same shape as the reconcile loop's abandon path, and for the
// same reason it writes 'billed' and never 'failed' - the money has already
// moved, and usage_logs_billing_pending_idx covers ('pending','failed').
func (s *Service) closeUnreconcilable(ctx context.Context, tx *gorm.DB, usageLogID int64, reason string) error {
	slog.ErrorContext(ctx, "usage: a reserved row cannot be reconciled, billing the estimate",
		"usage_log_id", usageLogID, "reason", reason)
	return markUsageRow(store.G(ctx, tx), usageLogID, StatusBilled, nil, map[string]string{
		core.AnomalyReconcile:      core.ReconcileAbandoned,
		core.AnomalyReconcileError: trunc(reason, 500),
	}).Error
}
