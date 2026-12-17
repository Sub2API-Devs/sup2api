package billing

import (
	"context"
	"errors"

	"github.com/shopspring/decimal"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/store"
)

var _ core.UsageBiller = (*Service)(nil)

// billUsageSQL bills one usage row in one statement, run on its own
// (autocommitted, no transaction around it: CONTRACTS §63.7):
//
//   - billed moves the row from pending or failed to billed (reserved for a
//     plugin's estimate), with a retry's new price. That is the idempotency
//     gate: a second run, here or on another node, waits for the row lock,
//     re-reads the row, finds it billed and every other CTE has no row.
//   - bal charges the balance, creating the row when there is none (an
//     unknown user fails the users foreign key and the whole statement).
//     It reads billed, so the usage row is locked before the balance row,
//     the order of the reconcile and refund paths; api_keys comes last
//     (apikey_quota_track, an AFTER trigger at the statement's end).
//   - led writes the ledger row "usage:{request_id}". It reads bal, so its
//     id is taken under the balance lock and ids ascend with the balance.
//     No ON CONFLICT: a taken key fails the statement, which writes nothing.
//   - ps registers a reserved row for the reconcile loop; no row when the
//     ref_id is registered already.
//   - ev writes usage.recorded (the caller's payload) and balance.changed
//     (the payload balanceChanged builds: trim_scale(numeric)::text is the
//     JSON of a decimal.Decimal).
//
// A zero cost bills the row and records it without a ledger row. Arguments:
// billUsageArgs. Columns: applied, ledger id, balance_after, registered.
const billUsageSQL = `
WITH billed AS (
    UPDATE usage_logs u
    SET billing_status = CASE WHEN $reserve::boolean THEN 'reserved' ELSE 'billed' END,
        total_cost     = COALESCE($cost::numeric, u.total_cost),
        base_cost      = COALESCE($base::numeric, u.base_cost),
        billing_detail = COALESCE($detail::jsonb, u.billing_detail),
        matched_tier   = COALESCE($tier::varchar, u.matched_tier),
        expr_hash      = COALESCE($expr::varchar, u.expr_hash)
    WHERE u.id = $id::bigint AND u.billing_status IN ('pending', 'failed')
    RETURNING u.id, u.request_id, u.user_id, u.total_cost, u.billing_status
), bal AS (
    INSERT INTO user_balances AS b (user_id, balance)
    SELECT r.user_id, -r.total_cost FROM billed r WHERE r.total_cost > 0
    ON CONFLICT (user_id) DO UPDATE SET balance = b.balance + EXCLUDED.balance, updated_at = now()
    RETURNING b.user_id, b.balance
), led AS (
    ` + ledgerInsert + `
    SELECT r.user_id, -r.total_cost, b.balance, 'usage', 'usage', r.request_id,
        'usage:' || r.request_id, NULL, NULL, ''
    FROM billed r JOIN bal b ON b.user_id = r.user_id
    RETURNING id, user_id, delta, balance_after
), ps AS (
    INSERT INTO pending_settlements (plugin_key, ref_id, usage_log_id, account_id, next_check_at, deadline_at, task_public_id)
    SELECT $plugin::varchar, $ref::varchar, r.id, $account::bigint, $next::timestamptz, $deadline::timestamptz, NULLIF($task::text, '')
    FROM billed r WHERE r.billing_status = 'reserved'
    ON CONFLICT (plugin_key, ref_id) DO NOTHING
    RETURNING id
), ev AS (
    INSERT INTO events (type, payload)
    SELECT 'usage.recorded', $recorded::jsonb FROM billed
    UNION ALL
    SELECT 'balance.changed', jsonb_build_object('user_id', l.user_id, 'ledger_id', l.id,
        'delta', trim_scale(l.delta)::text, 'balance_after', trim_scale(l.balance_after)::text, 'kind', 'usage')
    FROM led l
)
SELECT EXISTS (SELECT 1 FROM billed), COALESCE((SELECT id FROM led), 0),
       COALESCE((SELECT balance_after FROM led), 0), EXISTS (SELECT 1 FROM ps)`

// billUsageArgs are billUsageSQL's arguments, each named with how it is
// read from a BillInput: NULL (nil) for what the row keeps, an inert value
// for the reconcile entry of an ordinary row.
var billUsageArgs = []struct {
	name string
	of   func(core.BillInput) any
}{
	{"id", func(in core.BillInput) any { return in.UsageID }},
	{"reserve", func(in core.BillInput) any { return in.Reserve != nil }},
	{"cost", repriced(func(p *core.BillPrice) any { return p.Total.Round(8) })},
	{"base", repriced(func(p *core.BillPrice) any { return p.Base })},
	{"detail", repriced(func(p *core.BillPrice) any {
		if len(p.Detail) == 0 {
			return nil
		}
		return string(p.Detail)
	})},
	{"tier", repriced(func(p *core.BillPrice) any { return p.Tier })},
	{"expr", repriced(func(p *core.BillPrice) any { return p.Expr })},
	{"plugin", reserved("", func(r *core.ReservationEntry) any { return r.PluginKey })},
	{"ref", reserved("", func(r *core.ReservationEntry) any { return r.RefID })},
	{"account", reserved(nil, func(r *core.ReservationEntry) any { return r.AccountID })},
	{"next", reserved(nil, func(r *core.ReservationEntry) any { return r.NextCheck })},
	{"deadline", reserved(nil, func(r *core.ReservationEntry) any { return r.Deadline })},
	{"task", reserved("", func(r *core.ReservationEntry) any { return r.TaskPublicID })},
	{"recorded", func(in core.BillInput) any { return string(in.Recorded) }},
}

// repriced reads an argument of the input's Reprice, NULL without one.
func repriced(of func(*core.BillPrice) any) func(core.BillInput) any {
	return func(in core.BillInput) any {
		if in.Reprice == nil {
			return nil
		}
		return of(in.Reprice)
	}
}

// reserved reads an argument of the input's Reserve, none without one.
func reserved(none any, of func(*core.ReservationEntry) any) func(core.BillInput) any {
	return func(in core.BillInput) any {
		if in.Reserve == nil {
			return none
		}
		return of(in.Reserve)
	}
}

var billUsageStmt = store.NewNumbered(billUsageSQL, func() []string {
	names := make([]string, len(billUsageArgs))
	for i, a := range billUsageArgs {
		names[i] = a.name
	}
	return names
}()...)

// billArgs are billUsageSQL's arguments for in.
func billArgs(in core.BillInput) []any {
	args := make([]any, len(billUsageArgs))
	for i, a := range billUsageArgs {
		args[i] = a.of(in)
	}
	return args
}

// BillUsage implements core.UsageBiller: billUsageSQL on the pool, one round
// trip. The caller refreshes the balance cache with the result.
func (s *Service) BillUsage(ctx context.Context, in core.BillInput) (core.BillResult, error) {
	if in.UsageID <= 0 || len(in.Recorded) == 0 {
		return core.BillResult{}, errors.New("bill usage: usage id and usage.recorded payload are required")
	}
	if p := in.Reprice; p != nil && p.Total.IsNegative() {
		return core.BillResult{}, errors.New("bill usage: negative cost")
	}
	var r core.BillResult
	var balance decimal.Decimal
	err := billUsageStmt.Raw(store.G(ctx, s.db.Gorm), billArgs(in)...).Row().
		Scan(&r.Applied, &r.LedgerID, &balance, &r.Registered)
	r.Balance = balance
	s.breaker.observe(ctx, err)
	return r, err
}
