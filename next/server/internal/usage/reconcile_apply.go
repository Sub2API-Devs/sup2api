package usage

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/shopspring/decimal"
	"gorm.io/gorm"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/store/model"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/usagerules"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/x"
)

// ---------------------------------------------------------------- outcomes

// bookkeeping returns the context the outcome writes run under: a fresh one
// with its own short deadline, NOT the entry budget.
//
// The entry budget bounds the plugin calls and the upstream request, and a
// plugin that used all of it would otherwise take the bookkeeping down with
// it - losing an abandon (the entry sits leased and is reconsidered later,
// which is harmless) or, worse, losing the record of a settle whose ledger
// row the same transaction would have rolled back anyway. Writing the outcome
// is not the part that is allowed to be slow.
func bookkeeping(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
}

// reschedule counts the attempt and puts the entry back in the queue. want is
// the plugin's own suggestion, 0 when it made none.
func (s *Service) reschedule(ctx context.Context, e *settleEntry, cfg resolved, want time.Duration, lastErr string) {
	s.rescheduleAttempt(ctx, e, cfg, want, lastErr, true)
}

func (s *Service) rescheduleAttempt(ctx context.Context, e *settleEntry, cfg resolved, want time.Duration, lastErr string, count bool) {
	if e.task != nil {
		s.rescheduleTask(ctx, e, cfg, want, lastErr, count)
		return
	}
	ctx, cancel := bookkeeping(ctx)
	defer cancel()
	increment := 0
	if count {
		increment = 1
	}
	next := time.Now().Add(cfg.clampDelay(want, e.attempts+increment))
	if next.After(e.deadlineAt) {
		// One last attempt exactly at the deadline rather than one fewer.
		next = e.deadlineAt
	}
	err := s.db.Tx(ctx, func(tx *gorm.DB) error {
		status, err := lockUsageRow(ctx, tx, e.usageLogID)
		if err != nil {
			return err
		}
		if status != StatusReserved {
			return errNotPending
		}
		res := entryRow(store.G(ctx, tx), e.id).Where("state = 'pending' AND task_public_id IS NULL").Updates(map[string]any{
			"attempts": gorm.Expr("attempts + ?", increment), "next_check_at": next, "last_error": trunc(lastErr, 2000),
			"poll_failures": pollFailures(e),
		})
		if res.Error == nil && res.RowsAffected != 1 {
			return errNotPending
		}
		return res.Error
	})
	if err != nil {
		s.rec.log.Error("reconcile: reschedule", "entry", e.id, "err", err)
		return
	}
	if lastErr != "" {
		s.rec.log.Warn("reconcile: check failed, will retry", "entry", e.id, "plugin", e.pluginKey,
			"ref_id", e.refID, "attempts", e.attempts+increment, "next_check_at", next, "err", lastErr)
	}
}

// closeEntry marks an entry done without touching money.
func (s *Service) closeEntry(ctx context.Context, e *settleEntry, state, note string) {
	ctx, cancel := bookkeeping(ctx)
	defer cancel()
	// An entry a task owns is the task's to close.
	if err := store.G(ctx, s.db.Gorm).Model(&model.PendingSettlement{}).Where("id = ? AND task_public_id IS NULL", e.id).
		Updates(map[string]any{"state": state, "last_error": trunc(note, 2000)}).Error; err != nil {
		s.rec.log.Error("reconcile: close entry", "entry", e.id, "err", err)
	}
}

// settleReconciled replaces the estimate with the real usage: the row is
// repriced, the difference is charged or refunded, and the row becomes an
// ordinary billed one.
func (s *Service) settleReconciled(ctx context.Context, e *settleEntry, row *reservedRowState, res *pluginv1.ReconcileResult) {
	p := row.p
	t := res.GetTokens()
	p.Tokens = usagerules.Tokens(t.GetInputTokens(), t.GetOutputTokens(), t.GetCacheReadTokens(),
		t.GetCacheCreationTokens(), t.GetCacheCreation_1HTokens())
	if m := s.reconciledFacts(e, row, res.GetFacts()); m != nil {
		p.Metrics = m
	}
	cost, detail, exprHash, err := s.priceOf(ctx, p)
	if err != nil {
		s.rec.log.Error("reconcile: price the real usage", "entry", e.id, "err", err)
		s.reschedule(ctx, e, s.reconcileSettings(ctx), 0, "pricing failed: "+err.Error())
		return
	}
	total := cost.total
	diff := total.Sub(row.totalCost)
	var ledgerRes *core.LedgerResult
	ctx, cancel := bookkeeping(ctx)
	defer cancel()
	err = s.db.Tx(ctx, func(tx *gorm.DB) error {
		if err := s.lockTaskOutcome(ctx, tx, e, "closed"); err != nil {
			return err
		}
		status, err := lockUsageRow(ctx, tx, e.usageLogID)
		if err != nil {
			return err
		}
		if status != StatusReserved {
			return errNotPending
		}
		switch {
		case diff.Sign() > 0:
			// The estimate was short. The base amount already went through
			// "usage:{request_id}"; this is its own key so the two can never
			// cancel each other out.
			ledgerRes, err = s.ledger.ApplyTx(ctx, tx, core.LedgerChange{
				UserID: p.UserID, Amount: diff, Credit: false, Kind: "usage",
				RefType: "usage", RefID: p.RequestID, IdempotencyKey: "usage:" + p.RequestID + ":reconcile",
				Note: "reconciled: real usage exceeded the reservation",
			})
		case diff.Sign() < 0:
			ledgerRes, err = s.ledger.ApplyTx(ctx, tx, core.LedgerChange{
				UserID: p.UserID, Amount: diff.Neg(), Credit: true, Kind: "refund",
				RefType: "usage", RefID: p.RequestID, IdempotencyKey: "refund:" + p.RequestID + ":reconcile",
				Note: "reconciled: real usage was below the reservation",
			})
		}
		if err != nil {
			return fmt.Errorf("ledger: %w", err)
		}
		if ledgerRes != nil {
			detail.LedgerID = &ledgerRes.LedgerID
		}
		// The real usage and its price make the row an ordinary billed one.
		g, tk := store.G(ctx, tx), p.Tokens
		if err := g.Model(&model.UsageLog{}).Where("id = ?", e.usageLogID).Updates(map[string]any{
			"input_tokens": tk.Input, "output_tokens": tk.Output, "cache_read_tokens": tk.CacheRead,
			"cache_creation_tokens": tk.CacheCreation, "cache_creation_1h_tokens": tk.CacheCreation1h,
			"metrics": store.Bytes(jsonOr(p.Metrics, "{}")), "total_cost": cost.total, "billing_status": StatusBilled,
			"billing_detail": store.Bytes(jsonOr(detail, "{}")), "matched_tier": trunc(detail.Tier, 100), "expr_hash": exprHash,
			"base_cost": cost.base,
		}).Error; err != nil {
			return err
		}
		if diff.Sign() < 0 {
			if err := floorAPIKeyQuota(g, p.APIKeyID); err != nil {
				return err
			}
		}
		if err := entryRow(g, e.id).Updates(map[string]any{
			"state": SettleStateSettled, "attempts": gorm.Expr("attempts + 1"), "last_error": "",
		}).Error; err != nil {
			return err
		}
		if s.events != nil {
			return s.events.Emit(ctx, tx, recordedEvent(p, total, StatusBilled))
		}
		return nil
	})
	if errors.Is(err, errNotPending) {
		return
	}
	if err != nil {
		s.rec.log.Error("reconcile: settle", "entry", e.id, "request_id", p.RequestID, "err", err)
		return
	}
	s.cacheBalance(ctx, p.UserID, ledgerRes)
	s.rec.log.Info("reconcile: settled", "entry", e.id, "request_id", p.RequestID, "plugin", e.pluginKey,
		"ref_id", e.refID, "reserved", row.totalCost.String(), "final", total.String())
}

// refundFailed gives the whole reservation back: the upstream says the work
// produced nothing, so there is nothing to bill for.
func (s *Service) refundFailed(ctx context.Context, e *settleEntry, row *reservedRowState, reason string) {
	p := row.p
	var ledgerRes *core.LedgerResult
	ctx, cancel := bookkeeping(ctx)
	defer cancel()
	err := s.db.Tx(ctx, func(tx *gorm.DB) error {
		if err := s.lockTaskOutcome(ctx, tx, e, "closed"); err != nil {
			return err
		}
		status, err := lockUsageRow(ctx, tx, e.usageLogID)
		if err != nil {
			return err
		}
		if status != StatusReserved {
			return errNotPending
		}
		if row.totalCost.Sign() > 0 {
			var err error
			ledgerRes, err = s.ledger.ApplyTx(ctx, tx, core.LedgerChange{
				UserID: p.UserID, Amount: row.totalCost, Credit: true, Kind: "refund",
				RefType: "usage", RefID: p.RequestID, IdempotencyKey: "refund:" + p.RequestID + ":reconcile",
				Note: "reconciled: the upstream work failed",
			})
			if err != nil {
				return fmt.Errorf("ledger: %w", err)
			}
		}
		// 'free' is the honest status: nothing was delivered, nothing is
		// owed. It is also not in usage_logs_billing_pending_idx, so the
		// settlement retry loop will not pick the row up and bill it again.
		g := store.G(ctx, tx)
		if err := g.Model(&model.UsageLog{}).Where("id = ?", e.usageLogID).Updates(map[string]any{
			"total_cost": 0, "base_cost": 0, "billing_status": StatusFree, "success": false,
			"error_type": trunc(reason, 50), "error_message": trunc(reason, 1000),
		}).Error; err != nil {
			return err
		}
		if err := floorAPIKeyQuota(g, p.APIKeyID); err != nil {
			return err
		}
		if err := entryRow(g, e.id).Updates(map[string]any{
			"state": SettleStateFailed, "attempts": gorm.Expr("attempts + 1"), "last_error": trunc(reason, 2000),
			"poll_failures": pollFailures(e),
		}).Error; err != nil {
			return err
		}
		p.Success, p.ErrorType = false, trunc(reason, 50)
		if s.events != nil {
			return s.events.Emit(ctx, tx, recordedEvent(p, decimal.Zero, StatusFree))
		}
		return nil
	})
	if errors.Is(err, errNotPending) {
		return
	}
	if err != nil {
		s.rec.log.Error("reconcile: refund a failed entry", "entry", e.id, "request_id", p.RequestID, "err", err)
		return
	}
	s.cacheBalance(ctx, p.UserID, ledgerRes)
	s.rec.log.Info("reconcile: upstream work failed, reservation refunded", "entry", e.id,
		"request_id", p.RequestID, "refunded", row.totalCost.String(), "reason", reason)
}

// abandon stops asking. The reservation becomes the final charge: the call
// really was made, the upstream really started the work, and making the
// platform eat a cost that was genuinely incurred because the upstream never
// answered a status query is the wrong default. A human can still reverse it
// (POST /usage/:id/refund). The write itself, and why it must say 'billed',
// is keepEstimate.
func (s *Service) abandon(ctx context.Context, e *settleEntry, row *reservedRowState, reason string) {
	marker := map[string]string{
		core.AnomalyReconcile:         core.ReconcileAbandoned,
		core.AnomalyReconcileAttempts: x.Itoa64(int64(e.attempts)),
		core.AnomalyReconcileError:    trunc(reason, 500),
	}
	if !s.keepEstimate(ctx, e, row, SettleStateAbandoned, marker, reason, false) {
		return
	}
	s.rec.log.Error("reconcile: gave up on a pre-charged entry; the estimate is now the final charge",
		"entry", e.id, "request_id", row.p.RequestID, "plugin", e.pluginKey, "ref_id", e.refID,
		"attempts", e.attempts, "charged", row.totalCost.String(), "reason", reason)
}

// settleEstimate closes an entry the plugin answered SETTLED_ESTIMATE to: the
// work finished, the upstream reported no usage for it, the estimate is the
// final charge (CONTRACTS §25.5 gap 2).
//
// It is the same ledger outcome as abandon - nothing moves, the row becomes
// 'billed' at the reservation - reached for the opposite reason: not "nobody
// could confirm the work" but "the work is confirmed and there is no figure
// to replace the estimate with". The row says which. usage_logs.anomalies
// carries reconcile=estimated rather than abandoned, and the entry closes as
// 'estimated' rather than 'abandoned', so a revenue summary counts both as
// estimates while an operator reading either row is not told the wrong story.
//
// Before this state existed a plugin in this position had two answers, both
// wrong: SETTLED with zero tokens refunded the whole reservation for a job
// that was delivered, and keeping its own table of estimates to answer
// SETTLED from meant every reserving plugin rebuilding what the core already
// holds on the row.
func (s *Service) settleEstimate(ctx context.Context, e *settleEntry, row *reservedRowState, res *pluginv1.ReconcileResult) {
	if t := res.GetTokens(); t.GetInputTokens() != 0 || t.GetOutputTokens() != 0 || t.GetCacheReadTokens() != 0 ||
		t.GetCacheCreationTokens() != 0 || t.GetCacheCreation_1HTokens() != 0 || len(res.GetFacts()) > 0 {
		// Not an error, but a plugin that has real figures should answer
		// SETTLED with them; ignoring what it sent is the contract, saying so
		// is what keeps the contract from being a surprise.
		s.rec.log.Warn("reconcile: SETTLED_ESTIMATE carried tokens or facts; they are ignored, the estimate stands",
			"entry", e.id, "plugin", e.pluginKey, "ref_id", e.refID)
	}
	reason := res.GetReason()
	marker := map[string]string{
		core.AnomalyReconcile:         core.ReconcileEstimated,
		core.AnomalyReconcileAttempts: x.Itoa64(int64(e.attempts + 1)),
	}
	if reason != "" {
		marker[core.AnomalyReconcileError] = trunc(reason, 500)
	}
	if !s.keepEstimate(ctx, e, row, SettleStateEstimated, marker, reason, true) {
		return
	}
	s.rec.log.Info("reconcile: upstream confirmed the work without a usage figure; the estimate is the final charge",
		"entry", e.id, "request_id", row.p.RequestID, "plugin", e.pluginKey, "ref_id", e.refID,
		"charged", row.totalCost.String(), "note", reason)
}

// keepEstimate is the one write that turns a reserved row into a final billed
// one WITHOUT moving money: the reservation is the charge. abandon and
// settleEstimate both end here; marker is what they disagree about. It
// reports whether the row was closed by this call (false when another actor
// got there first, or on a database error, both already logged as needed).
//
// THE STATUS MUST BE 'billed'. Not 'failed', which reads more naturally and
// is a duplicate charge:
//
//	CREATE INDEX usage_logs_billing_pending_idx ON usage_logs (id)
//	  WHERE billing_status IN ('pending', 'failed');
//
// That index is how the settlement retry loop finds work. The money for this
// row already left the balance when the reservation was charged; putting the
// row back into that index would have the retry loop price it again and take
// the amount a second time - silently, minutes later, on a row nobody is
// looking at. 'billed' is not a euphemism here, it is the truth: an amount
// was computed, charged, and is final.
func (s *Service) keepEstimate(ctx context.Context, e *settleEntry, row *reservedRowState, entryState string,
	marker map[string]string, note string, countAttempt bool) bool {
	p := row.p
	ctx, cancel := bookkeeping(ctx)
	defer cancel()
	err := s.db.Tx(ctx, func(tx *gorm.DB) error {
		observation := "closed"
		if entryState == SettleStateAbandoned {
			observation = "abandoned"
		}
		if err := s.lockTaskOutcome(ctx, tx, e, observation); err != nil {
			return err
		}
		status, err := lockUsageRow(ctx, tx, e.usageLogID)
		if err != nil {
			return err
		}
		if status != StatusReserved {
			return errNotPending
		}
		g := store.G(ctx, tx)
		if err := markUsageRow(g, e.usageLogID, StatusBilled, nil, marker).Error; err != nil {
			return err
		}
		attempts := 0
		if countAttempt {
			attempts = 1
		}
		if err := entryRow(g, e.id).Updates(map[string]any{
			"state": entryState, "last_error": trunc(note, 2000), "attempts": gorm.Expr("attempts + ?", attempts),
		}).Error; err != nil {
			return err
		}
		if s.events != nil {
			return s.events.Emit(ctx, tx, recordedEvent(p, row.totalCost, StatusBilled))
		}
		return nil
	})
	if errors.Is(err, errNotPending) {
		return false
	}
	if err != nil {
		s.rec.log.Error("reconcile: close at the estimate", "entry", e.id, "request_id", p.RequestID,
			"state", entryState, "err", err)
		return false
	}
	return true
}
