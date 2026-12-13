package billing

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/event"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/testutil"
)

// billUsageStmt against a real PostgreSQL (CONTRACTS §63.7).

// pendingUsage inserts a pending usage row of uid priced at cost and
// returns its id.
func (e *env) pendingUsage(uid int64, requestID, cost string) int64 {
	e.t.Helper()
	var id int64
	err := e.db.SQL.QueryRowContext(context.Background(), `INSERT INTO usage_logs (request_id, user_id, api_key_id, group_id,
		protocol, endpoint, status_code, success, billing_status, total_cost)
		VALUES ($1, $2, 0, 0, 'openai.chat', '/v1/chat/completions', 200, true, 'pending', $3) RETURNING id`,
		requestID, uid, cost).Scan(&id)
	if err != nil {
		e.t.Fatal(err)
	}
	return id
}

// billOf is the BillInput of the row id.
func billOf(id, uid int64, requestID string) core.BillInput {
	return core.BillInput{UsageID: id, RequestID: requestID, UserID: uid,
		Recorded: json.RawMessage(fmt.Sprintf(`{"request_id":%q,"billing_status":"billed"}`, requestID))}
}

func (e *env) status(id int64) string {
	e.t.Helper()
	var s string
	if err := e.db.SQL.QueryRowContext(context.Background(), `SELECT billing_status FROM usage_logs WHERE id = $1`, id).Scan(&s); err != nil {
		e.t.Fatal(err)
	}
	return s
}

// (1) A row billed twice, in turn and at once, is charged once; every other
// run reports Applied=false and writes nothing.
func TestBillUsageOnce(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	uid := e.user("bill-once@test.invalid")
	e.seed(uid, "10")
	id := e.pendingUsage(uid, "once", "1.5")
	first, err := e.svc.BillUsage(ctx, billOf(id, uid, "once"))
	require.NoError(t, err)
	require.True(t, first.Applied)
	require.NotZero(t, first.LedgerID)
	require.Equal(t, "8.5", first.Balance.String())
	again, err := e.svc.BillUsage(ctx, billOf(id, uid, "once"))
	require.NoError(t, err)
	require.False(t, again.Applied)
	require.Zero(t, again.LedgerID)

	racer := e.pendingUsage(uid, "racer", "2")
	results := make([]core.BillResult, 8)
	for i, err := range concurrently(8, func(i int) error {
		var err error
		results[i], err = e.svc.BillUsage(ctx, billOf(racer, uid, "racer"))
		return err
	}) {
		require.NoError(t, err, "run %d", i)
	}
	applied := 0
	for _, r := range results {
		if r.Applied {
			applied++
		}
	}
	require.Equal(t, 1, applied)
	e.assertLedgerBalanced(uid, "6.5")
	require.Equal(t, "billed", e.status(racer))
	require.Equal(t, 2, e.count(`SELECT count(*) FROM events WHERE type = 'usage.recorded'`))
	require.Equal(t, 3, e.count(`SELECT count(*) FROM events WHERE type = 'balance.changed' AND payload->>'user_id' = $1`, itoa(uid)))
}

// (2) Many rows of one user billed at once: the balance is the start minus
// the costs, and the ledger rows chain in id order (each balance_after is
// the one before plus its delta, so ids ascend with the balance).
func TestBillUsageConcurrentRowsOfOneUser(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	uid := e.user("bill-many@test.invalid")
	e.seed(uid, "100")
	const n = 1000
	ids := make([]int64, n)
	for i := range n {
		ids[i] = e.pendingUsage(uid, fmt.Sprintf("many-%d", i), "0.01")
	}
	for i, err := range concurrently(n, func(i int) error {
		r, err := e.svc.BillUsage(ctx, billOf(ids[i], uid, fmt.Sprintf("many-%d", i)))
		if err == nil && !r.Applied {
			err = fmt.Errorf("row %d not applied", i)
		}
		return err
	}) {
		require.NoError(t, err, "row %d", i)
	}
	e.assertLedgerBalanced(uid, "90")
	require.Equal(t, n, e.count(`SELECT count(*) FROM balance_ledger WHERE user_id = $1 AND kind = 'usage'`, uid))
	require.Equal(t, 0, e.count(`SELECT count(*) FROM usage_logs WHERE user_id = $1 AND billing_status <> 'billed'`, uid))
}

// (3) Billing interleaved with credits (Apply) loses no update.
func TestBillUsageInterleavedWithApply(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	uid := e.user("bill-apply@test.invalid")
	e.seed(uid, "1")
	const n = 1000
	ids := make([]int64, n)
	for i := range n {
		ids[i] = e.pendingUsage(uid, fmt.Sprintf("mixed-%d", i), "0.03")
	}
	for i, err := range concurrently(2*n, func(i int) error {
		if i%2 == 0 {
			_, err := e.svc.BillUsage(ctx, billOf(ids[i/2], uid, fmt.Sprintf("mixed-%d", i/2)))
			return err
		}
		_, err := e.svc.Apply(ctx, core.LedgerChange{UserID: uid, Amount: decimal.RequireFromString("0.02"), Credit: true,
			Kind: core.LedgerKindAdminAdjust, IdempotencyKey: fmt.Sprintf("credit-%d", i)})
		return err
	}) {
		require.NoError(t, err, "call %d", i)
	}
	// 1 - 1000 × 0.03 + 1000 × 0.02
	e.assertLedgerBalanced(uid, "-9")
}

// (4) A user without a balance row gets one (the charge makes it negative);
// a row of an unknown user fails the statement and writes nothing.
func TestBillUsageBalanceRow(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	uid := e.user("bill-new@test.invalid")
	id := e.pendingUsage(uid, "first", "0.25")
	r, err := e.svc.BillUsage(ctx, billOf(id, uid, "first"))
	require.NoError(t, err)
	require.True(t, r.Applied)
	require.Equal(t, "-0.25", r.Balance.String())
	e.assertLedgerBalanced(uid, "-0.25")

	ghost := e.pendingUsage(999999999, "ghost", "1")
	_, err = e.svc.BillUsage(ctx, billOf(ghost, 999999999, "ghost"))
	require.Error(t, err)
	require.Equal(t, "pending", e.status(ghost))
	require.Equal(t, 0, e.count(`SELECT count(*) FROM balance_ledger WHERE idempotency_key = 'usage:ghost'`))
	require.Equal(t, 0, e.count(`SELECT count(*) FROM events WHERE payload->>'request_id' = 'ghost'`))

	// A zero cost bills the row and records it, without a ledger row.
	free := e.pendingUsage(uid, "zero", "0")
	r, err = e.svc.BillUsage(ctx, billOf(free, uid, "zero"))
	require.NoError(t, err)
	require.True(t, r.Applied)
	require.Zero(t, r.LedgerID)
	require.Equal(t, "billed", e.status(free))
	require.Equal(t, 0, e.count(`SELECT count(*) FROM balance_ledger WHERE idempotency_key = 'usage:zero'`))
	require.Equal(t, 1, e.count(`SELECT count(*) FROM events WHERE type = 'usage.recorded' AND payload->>'request_id' = 'zero'`))

	// A ledger key that exists already (bad data) fails the statement.
	e.exec(`INSERT INTO balance_ledger(user_id,delta,balance_after,kind,idempotency_key)
		SELECT $1,0,balance,'usage','usage:taken' FROM user_balances WHERE user_id = $1`, uid)
	taken := e.pendingUsage(uid, "taken", "1")
	_, err = e.svc.BillUsage(ctx, billOf(taken, uid, "taken"))
	require.Error(t, err)
	require.Equal(t, "pending", e.status(taken))
	e.assertLedgerBalanced(uid, "-0.25")
}

// (5) A plugin's estimate is billed reserved with its reconcile entry; a
// second row under the same ref_id is billed but not registered. A retry's
// price replaces the inserted one.
func TestBillUsageReserved(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	uid := e.user("bill-reserved@test.invalid")
	e.seed(uid, "10")
	next, deadline := time.Now().Add(time.Minute).Truncate(time.Microsecond), time.Now().Add(time.Hour).Truncate(time.Microsecond)
	reserve := &core.ReservationEntry{PluginKey: "video", RefID: "task-1", NextCheck: next, Deadline: deadline}
	in := billOf(e.pendingUsage(uid, "estimate", "2"), uid, "estimate")
	in.Reserve = reserve
	r, err := e.svc.BillUsage(ctx, in)
	require.NoError(t, err)
	require.True(t, r.Applied && r.Registered)
	require.Equal(t, "reserved", e.status(in.UsageID))
	var usageID int64
	var gotNext, gotDeadline time.Time
	require.NoError(t, e.db.SQL.QueryRowContext(ctx, `SELECT usage_log_id, next_check_at, deadline_at FROM pending_settlements
		WHERE plugin_key = 'video' AND ref_id = 'task-1' AND state = 'pending' AND task_public_id IS NULL`).Scan(&usageID, &gotNext, &gotDeadline))
	require.Equal(t, in.UsageID, usageID)
	require.True(t, gotNext.Equal(next) && gotDeadline.Equal(deadline))

	dup := billOf(e.pendingUsage(uid, "estimate-2", "1"), uid, "estimate-2")
	dup.Reserve = reserve
	dup.Reprice = &core.BillPrice{Total: decimal.RequireFromString("1.25"), Base: decimal.NewFromInt(1), Detail: json.RawMessage(`{"tier":"t"}`), Tier: "t", Expr: "h"}
	r, err = e.svc.BillUsage(ctx, dup)
	require.NoError(t, err)
	require.True(t, r.Applied)
	require.False(t, r.Registered)
	var total, base decimal.Decimal
	var tier, hash, detail string
	require.NoError(t, e.db.SQL.QueryRowContext(ctx, `SELECT total_cost, base_cost, matched_tier, expr_hash, billing_detail::text
		FROM usage_logs WHERE id = $1`, dup.UsageID).Scan(&total, &base, &tier, &hash, &detail))
	require.Equal(t, []string{"1.25", "1", "t", "h", `{"tier": "t"}`}, []string{total.String(), base.String(), tier, hash, detail})
	e.assertLedgerBalanced(uid, "6.75")
	require.Equal(t, 1, e.count(`SELECT count(*) FROM pending_settlements`))
}

// (6) The balance.changed SQL writes is the one balanceChanged builds in Go
// (a JSON decimal is its shortest string).
func TestBillUsageBalanceEventPayload(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	uid := e.user("bill-payload@test.invalid")
	e.seed(uid, "10.5")
	id := e.pendingUsage(uid, "payload", "0.12345000")
	r, err := e.svc.BillUsage(ctx, billOf(id, uid, "payload"))
	require.NoError(t, err)
	var stored []byte
	require.NoError(t, e.db.SQL.QueryRowContext(ctx, `SELECT payload FROM events WHERE type = 'balance.changed'
		AND (payload->>'ledger_id')::bigint = $1`, r.LedgerID).Scan(&stored))
	goEvent, err := json.Marshal(balanceChanged(uid, &core.LedgerResult{LedgerID: r.LedgerID, BalanceAfter: r.Balance},
		decimal.RequireFromString("-0.12345"), core.LedgerKindUsage).Payload)
	require.NoError(t, err)
	var fromSQL, fromGo map[string]any
	require.NoError(t, json.Unmarshal(stored, &fromSQL))
	require.NoError(t, json.Unmarshal(goEvent, &fromGo))
	require.Equal(t, fromGo, fromSQL)
	require.Equal(t, "10.37655", fromSQL["balance_after"])
	// The usage.recorded payload is the caller's, as given.
	require.Equal(t, 1, e.count(`SELECT count(*) FROM events WHERE type = 'usage.recorded'
		AND payload = '{"request_id":"payload","billing_status":"billed"}'::jsonb`))
}

// (7) BillUsage is one round trip: one statement, no transaction.
func TestBillUsageRoundTrip(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	uid := e.user("bill-trip@test.invalid")
	e.seed(uid, "10")
	db, trace := testutil.Traced(e.db)
	svc := New(db, e.rdb, e.bus, event.NewPublisher(db), nil)
	t.Cleanup(svc.Close)
	id := e.pendingUsage(uid, "trip", "1")
	trace.Take()
	r, err := svc.BillUsage(ctx, billOf(id, uid, "trip"))
	require.NoError(t, err)
	require.True(t, r.Applied)
	statements := trace.Take()
	require.Len(t, statements, 1, "%q", statements)
	require.NotContains(t, []string{"begin", "commit"}, statements[0])
}
