package billing

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/shopspring/decimal"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/store/model"
)

func (s *Service) PreConsumeTokens(ctx context.Context) (int64, error) {
	st, err := s.Settings(ctx)
	return st.PreConsumeTokens, err
}

func (s *Service) OutputReserveTokens(ctx context.Context) (int64, error) {
	st, err := s.Settings(ctx)
	return st.OutputReserveTokens, err
}

// ClientDisconnectPolicy implements the gateway's optional lookup of what a
// request pays when its client hangs up mid-answer (CONTRACTS §25.8).
func (s *Service) ClientDisconnectPolicy(ctx context.Context) (string, error) {
	st, err := s.Settings(ctx)
	return st.ClientDisconnectPolicy, err
}

// Precharge implements core.RequestPrecharger: it prices the request's
// estimate and admits the request when the cached balance covers it
// (admit). Nothing is reserved or written (CONTRACTS §63.7): the request is
// billed once, after it finished (BillUsage).
func (s *Service) Precharge(ctx context.Context, r *core.UsageRecord) error {
	amount, err := quoteRecord(ctx, s, r)
	if err != nil {
		return err
	}
	if amount.IsNegative() {
		return errors.New("invalid negative precharge")
	}
	if amount.IsZero() {
		return nil
	}
	return s.admit(ctx, r.UserID, r.OverdraftLimit, amount)
}

// CheckBalance implements core.BalanceGate: admit without an estimate.
func (s *Service) CheckBalance(ctx context.Context, userID int64, overdraft *decimal.Decimal) error {
	return s.admit(ctx, userID, overdraft, decimal.Zero)
}

// admit lets a request through when the cached balance minus its estimate
// stays above min_balance minus the user's overdraft limit: overdraft, else
// the settings' max_overdraft_per_user. Concurrent requests read the same
// balance, so a user may end below that line by what is in flight.
func (s *Service) admit(ctx context.Context, userID int64, overdraft *decimal.Decimal, estimate decimal.Decimal) error {
	bal, err := s.Balance(ctx, userID)
	if err != nil {
		return err
	}
	st, err := s.Settings(ctx)
	if err != nil {
		return err
	}
	limit := st.MaxOverdraftPerUser
	if overdraft != nil {
		limit = *overdraft
	}
	if meetsMin(bal.Sub(estimate), st.MinBalance.Sub(limit)) {
		return nil
	}
	return core.ErrInsufficientBalance.WithDetails(map[string]any{"balance": bal.String(),
		"min_balance": st.MinBalance.String(), "overdraft_limit": limit.String(), "estimate": estimate.String()})
}

// ensureBalanceRow inserts the user's balance row unless it exists.
func ensureBalanceRow(db *gorm.DB, userID int64) *gorm.DB {
	return db.Clauses(clause.OnConflict{DoNothing: true}).Create(&newBalance{UserID: userID})
}

// newBalance is a new user_balances row: the user alone, the balance and
// updated_at their defaults, and nothing read back.
type newBalance struct {
	UserID int64 `gorm:"column:user_id"`
}

func (newBalance) TableName() string { return model.UserBalance{}.TableName() }

// The precharge reservations below (request_precharges, releaseSQL) are
// what cores before thread #50 wrote; this one writes none. They stay for one
// release so that a rolling upgrade's old reservations are still refunded
// (ReleaseExpiredPrecharges, from RetryPending), and go with the table in
// the next one.

// ReleasePrechargeTx deletes the request's reservation and refunds it, in one
// statement under the user's balance lock (releaseSQL) plus the event. nil
// means the request had no reservation.
func (s *Service) ReleasePrechargeTx(ctx context.Context, tx *gorm.DB, userID int64, requestID string) (*core.LedgerResult, error) {
	res, amount, err := releasePrecharge(ctx, tx, userID, requestID)
	if err != nil || res == nil || res.Duplicate || s.events == nil {
		return res, err
	}
	if err := s.events.Emit(ctx, tx, balanceChanged(userID, res, amount, core.LedgerKindRefund)); err != nil {
		return nil, fmt.Errorf("emit balance.changed: %w", err)
	}
	return res, nil
}

func (s *Service) ReleaseExpiredPrecharges(ctx context.Context) error {
	var entries []model.RequestPrecharge
	// The oldest expired reservations, 100 at a time. Pending usage is
	// retried by settlement and keeps its reservation.
	if err := store.G(ctx, s.db.Gorm).Table("request_precharges p").Select("p.request_id, p.user_id").
		Where(`p.expires_at < now() AND NOT EXISTS (SELECT 1 FROM usage_logs u
			WHERE u.request_id = p.request_id AND u.billing_status IN ('pending', 'failed'))`).
		Order("p.expires_at").Limit(100).Scan(&entries).Error; err != nil {
		return err
	}
	var failedCount int
	for _, e := range entries {
		var lr *core.LedgerResult
		err := s.db.Tx(ctx, func(tx *gorm.DB) error {
			var err error
			lr, err = s.ReleasePrechargeTx(ctx, tx, e.UserID, e.RequestID)
			return err
		})
		if err != nil {
			slog.WarnContext(ctx, "billing: release expired precharge failed", "request_id", e.RequestID, "user_id", e.UserID, "err", err)
			failedCount++
			continue
		}
		if lr != nil {
			s.CacheBalance(ctx, e.UserID, lr.LedgerID, lr.BalanceAfter)
		}
	}
	if failedCount > 0 {
		slog.ErrorContext(ctx, "billing: some expired precharges failed to release", "failed", failedCount, "total", len(entries))
	}
	return nil
}
