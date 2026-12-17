package billing

import (
	"context"

	"github.com/shopspring/decimal"
	"gorm.io/gorm"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/store"
)

// The ledger's row lock on user_balances serialises every charge of one user,
// and the lock is held until COMMIT. Every client round trip made while it is
// held is paid by everyone else queueing for the same user at a distant
// PostgreSQL (CONTRACTS §63.7). The statements below therefore do a whole
// ledger change in one statement each and skip the balance row's creation
// for a user who has one: ApplyTx is one statement, then the event, then the
// caller's COMMIT. A request's usage is billed by billUsageSQL
// (bill_usage.go), one autocommitted statement.
//
// They run through GORM (store.G) on the caller's transaction. The CTE
// statements keep placeholders that name each parameter once however often
// the CTEs use it ($1 or $user); store.NewNumbered rewrites them for GORM
// once, at start-up.
//
// Creating the balance row on demand. A data-modifying CTE's rows are
// invisible to the rest of its statement, so the row a statement locks must
// exist before it starts, and ensureBalanceSQL used to run first, always.
// For a user whose row the statement's snapshot holds, that INSERT ... ON
// CONFLICT DO NOTHING finds the committed row and does nothing: no row, no
// foreign key check, no row lock. So the statements report whether they
// found the row (the column "present": they locked it, or wanted no lock and
// saw it) and the caller runs ensureBalanceSQL and the statement again only
// when they did not. A statement that did not find the row wrote nothing and
// holds no row lock (every write reads the locked row), so that path is the
// old sequence, ensureBalanceSQL then the statement, after a read.

// ensureBalance creates the balance row a later statement locks, when the
// statement reported the row missing. An unknown user fails here with the
// users foreign key (store.IsForeignKeyViolation → not found).
func ensureBalance(db *gorm.DB, userID int64) error {
	err := ensureBalanceRow(db, userID).Error
	if store.IsForeignKeyViolation(err) {
		return core.ErrNotFound.WithMessage("user not found").WithCause(err)
	}
	return err
}

// The ledger statement below (applySQL) is assembled from the fragments
// that follow. The fragments name their parameters ($user, $key ...), and each statement
// lists the names in the order of its arguments (store.NewNumbered).

// ledgerInsert starts the INSERT of a ledger row, ledgerInserted ends it: an
// idempotency key that exists by then (committed after the statement's
// snapshot) is no row, and the row reports its id and balance_after.
const (
	ledgerInsert = `INSERT INTO balance_ledger (user_id, delta, balance_after, kind, ref_type, ref_id,
        idempotency_key, operator_id, plugin_key, note)`
	ledgerInserted = `
    ON CONFLICT (idempotency_key) DO NOTHING
    RETURNING id, balance_after`
)

// existingCTE is the row of the charge's idempotency key, as the
// statement's snapshot holds it.
const existingCTE = `existing AS (
    SELECT id, balance_after, user_id, delta, kind FROM balance_ledger
    WHERE idempotency_key = $key::varchar
)`

// chargeWanted is the condition under which applySQL writes its charge and
// locks the balance row for it: the key is not taken.
const chargeWanted = `NOT EXISTS (SELECT 1 FROM existing)`

// chargeCTE writes the charge's ledger row when chargeWanted: delta added to
// the locked balance.
const chargeCTE = `charge AS (
    ` + ledgerInsert + `
    SELECT $user::bigint, $delta::numeric, l.balance + $delta::numeric, $kind::text, $ref_type::text,
        $ref_id::text, $key::varchar, $operator::bigint, NULLIF($plugin::text, ''), $note::text
    FROM locked l
    WHERE ` + chargeWanted + ledgerInserted + `
)`

// chargeColumns are what applySQL reports of the charge (applyRow): the
// charge's row as applied, whether its key existed before the statement
// and that row.
const chargeColumns = `COALESCE((SELECT charge_id FROM applied), 0),
       COALESCE((SELECT charge_after FROM applied), 0),
       EXISTS (SELECT 1 FROM existing),
       COALESCE((SELECT id FROM existing), 0),
       COALESCE((SELECT balance_after FROM existing), 0),
       COALESCE((SELECT user_id FROM existing), 0),
       COALESCE((SELECT delta FROM existing), 0),
       COALESCE((SELECT kind FROM existing), '')`

// lockedCTE locks the user's balance row FOR UPDATE when lock (an SQL
// condition) holds. Every write reads the locked row, so a statement that
// did not lock it writes nothing.
func lockedCTE(lock string) string {
	return `locked AS (
    SELECT balance FROM user_balances
    WHERE user_id = $user::bigint AND (` + lock + `)
    FOR UPDATE
)`
}

// presentColumn is whether the statement found the balance row (see
// ensureBalanceSQL): it locked the row, or it wanted no lock (lock, the
// condition of its lockedCTE, is false) and the row is there.
func presentColumn(lock string) string {
	return `EXISTS (SELECT 1 FROM locked)
           OR (NOT (` + lock + `) AND EXISTS (SELECT 1 FROM user_balances WHERE user_id = $user::bigint))`
}

// applySQL is ApplyTx in one statement: find an existing ledger row for the
// idempotency key; otherwise lock the balance row, insert the ledger row with
// the new balance and update the balance. Arguments: applyArgs (applyNames).
// Columns: chargeColumns (applyRow) and present. Nothing applied and no
// existing row means another transaction inserted the key after this
// statement's snapshot (ON CONFLICT DO NOTHING); the caller re-reads it.
var applySQL = `
WITH ` + existingCTE + `, ` + lockedCTE(chargeWanted) + `, ` + chargeCTE + `, applied AS (
    UPDATE user_balances SET balance = charge.balance_after, updated_at = now()
    FROM charge
    WHERE user_balances.user_id = $user::bigint
    RETURNING charge.id AS charge_id, charge.balance_after AS charge_after
)
SELECT ` + chargeColumns + `,
       ` + presentColumn(chargeWanted)

// applyNames name applySQL's arguments: the user, the signed delta, kind,
// ref_type, ref_id, idempotency key, operator id (NULL), plugin key ("" →
// NULL) and note.
var applyNames = []string{"user", "delta", "kind", "ref_type", "ref_id", "key", "operator", "plugin", "note"}

var applyStmt = store.NewNumbered(applySQL, applyNames...)

// runLedger runs a ledger statement whose last column is present on db
// with args, scanning the others into dest, and when the statement did not
// find the user's balance row, creates it (ensureBalanceSQL) and runs the
// statement again.
func runLedger(db *gorm.DB, st store.Numbered, userID int64, args []any, dest ...any) error {
	var present bool
	dest = append(dest, &present)
	run := func() error { return st.Raw(db, args...).Row().Scan(dest...) }
	if err := run(); err != nil || present {
		return err
	}
	if err := ensureBalance(db, userID); err != nil {
		return err
	}
	return run()
}

// applyRow is what applySQL reports of a change (chargeColumns).
type applyRow struct {
	applied core.LedgerResult // the new ledger row; LedgerID 0 when none was written
	existed bool              // the key's row was there before the statement
	dup     core.LedgerResult // that row, when existed
}

// dest is the row's scan destinations, in the statements' column order.
func (a *applyRow) dest() []any {
	return []any{&a.applied.LedgerID, &a.applied.BalanceAfter, &a.existed,
		&a.dup.LedgerID, &a.dup.BalanceAfter, &a.dup.UserID, &a.dup.Delta, &a.dup.Kind}
}

// resolve turns the row into ApplyTx's result for ch: the new row, or the
// existing one after the duplicate check, re-reading the key after a lost
// insert race.
func (a *applyRow) resolve(ctx context.Context, tx *gorm.DB, ch core.LedgerChange) (*core.LedgerResult, error) {
	switch {
	case a.applied.LedgerID != 0:
		return &a.applied, nil
	case a.existed:
		a.dup.Duplicate = true
		return checkDuplicate(&a.dup, ch)
	}
	// Neither a new nor an existing row: another transaction inserted the
	// key after this statement's snapshot (ON CONFLICT DO NOTHING).
	dup, err := findLedger(ctx, tx, ch.IdempotencyKey)
	if err != nil {
		return nil, err
	}
	if dup == nil {
		return nil, core.ErrInternal.WithMessage("idempotency key vanished during insert")
	}
	return checkDuplicate(dup, ch)
}

// applyArgs are applySQL's arguments (applyNames) for a validated, rounded
// change.
func applyArgs(ch core.LedgerChange) []any {
	delta := ch.Amount
	if !ch.Credit {
		delta = delta.Neg()
	}
	return []any{ch.UserID, delta, ch.Kind, ch.RefType, ch.RefID, ch.IdempotencyKey, ch.OperatorID, ch.PluginKey, ch.Note}
}

// applyChange runs applySQL for a validated, rounded change on db, creating
// the balance row when the statement reports it missing.
func applyChange(db *gorm.DB, ch core.LedgerChange) (applyRow, error) {
	var a applyRow
	err := runLedger(db, applyStmt, ch.UserID, applyArgs(ch), a.dest()...)
	return a, err
}

// checkDuplicate is the idempotency contract: the same key must carry the
// same user, amount and kind.
func checkDuplicate(dup *core.LedgerResult, ch core.LedgerChange) (*core.LedgerResult, error) {
	delta := ch.Amount
	if !ch.Credit {
		delta = delta.Neg()
	}
	if dup.UserID != ch.UserID || !dup.Delta.Equal(delta) || dup.Kind != ch.Kind {
		return nil, core.ErrConflict.WithMessage("idempotency key reused with different user, amount or kind")
	}
	return dup, nil
}

func balanceChanged(userID int64, res *core.LedgerResult, delta decimal.Decimal, kind string) core.Event {
	return core.Event{Type: core.EventBalanceChanged, Payload: map[string]any{
		"user_id": userID, "ledger_id": res.LedgerID, "delta": delta, "balance_after": res.BalanceAfter, "kind": kind,
	}}
}
