package billing

import (
	"context"
	"slices"
	"testing"

	"github.com/shopspring/decimal"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/event"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/testutil"
)

func (e *env) seed(uid int64, amount string) {
	e.t.Helper()
	if _, err := e.svc.Apply(context.Background(), core.LedgerChange{UserID: uid, Amount: decimal.RequireFromString(amount), Credit: true, Kind: core.LedgerKindAdminAdjust, IdempotencyKey: "seed:" + itoa(uid)}); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) balance(uid int64) decimal.Decimal {
	e.t.Helper()
	var bal decimal.Decimal
	if err := e.db.SQL.QueryRowContext(context.Background(), `SELECT balance FROM user_balances WHERE user_id = $1`, uid).Scan(&bal); err != nil {
		e.t.Fatal(err)
	}
	return bal
}

func (e *env) count(sql string, args ...any) int {
	e.t.Helper()
	var n int
	if err := e.db.SQL.QueryRowContext(context.Background(), sql, args...).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

func usageRecord(uid int64, id, expr string) *core.UsageRecord {
	return &core.UsageRecord{RequestID: id, UserID: uid, Price: &core.PriceRule{Expression: expr}, RateMultiplier: decimal.NewFromInt(1)}
}

// ApplyTx on its own is BEGIN, the change (applySQL), the event, COMMIT.
func TestApplyRoundTrips(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	uid := e.user("apply-round-trips@test.invalid")
	e.seed(uid, "10")
	db, trace := testutil.Traced(e.db)
	svc := New(db, e.rdb, e.bus, event.NewPublisher(db), nil)
	trace.Take()
	if _, err := svc.Apply(ctx, core.LedgerChange{UserID: uid, Amount: decimal.NewFromInt(1), Credit: true, Kind: core.LedgerKindAdminAdjust, IdempotencyKey: "apply-measured"}); err != nil {
		t.Fatal(err)
	}
	oneTx(t, "one Apply", trace.Take(), 4)
}

// oneTx fails t unless statements, a testutil.Traced log, are one
// committed transaction of at most max round trips.
func oneTx(t *testing.T, what string, statements []string, max int) {
	t.Helper()
	if len(statements) > max {
		t.Fatalf("%d round trips for %s; want at most %d\n%q", len(statements), what, max, statements)
	}
	n := len(statements)
	if n < 2 || statements[0] != "begin" || statements[n-1] != "commit" ||
		slices.Contains(statements[1:n-1], "begin") || slices.Contains(statements[1:n-1], "commit") {
		t.Fatalf("%s is not one transaction: %q", what, statements)
	}
}
