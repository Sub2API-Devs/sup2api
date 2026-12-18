package billing

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/shopspring/decimal"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// The ledger's concurrency and idempotency contracts against a real
// PostgreSQL: whatever interleaving the balance lock and the unique
// idempotency keys allow, each key moves money once, every replay reports
// the row that moved it, and the balance is the sum of the ledger.

// concurrently runs fn(i) for i in [0, n) at once and returns the errors.
func concurrently(n int, fn func(i int) error) []error {
	errs := make([]error, n)
	var start, done sync.WaitGroup
	start.Add(1)
	for i := range n {
		done.Add(1)
		go func() {
			defer done.Done()
			start.Wait()
			errs[i] = fn(i)
		}()
	}
	start.Done()
	done.Wait()
	return errs
}

// assertLedgerBalanced checks that the user's balance is the sum of the
// user's ledger rows and equals want, and that the rows chain in id order:
// each balance_after is the previous one plus the row's delta (a refund is
// written before the charge of its settlement).
func (e *env) assertLedgerBalanced(uid int64, want string) {
	e.t.Helper()
	var sum decimal.Decimal
	if err := e.db.SQL.QueryRowContext(context.Background(), `SELECT COALESCE(sum(delta), 0) FROM balance_ledger WHERE user_id = $1`, uid).Scan(&sum); err != nil {
		e.t.Fatal(err)
	}
	bal := e.balance(uid)
	if !bal.Equal(sum) || !bal.Equal(decimal.RequireFromString(want)) {
		e.t.Fatalf("balance %s, ledger sum %s, want %s", bal, sum, want)
	}
	if n := e.count(`SELECT count(*) FROM (
		SELECT balance_after, delta, lag(balance_after, 1, 0::numeric) OVER (ORDER BY id) AS before
		FROM balance_ledger WHERE user_id = $1) l
		WHERE balance_after <> before + delta`, uid); n != 0 {
		e.t.Fatalf("%d ledger rows do not follow the row before them", n)
	}
}

// waitForLockWaiters returns once n backends of the test database wait for
// a lock.
func (e *env) waitForLockWaiters(n int) {
	e.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for e.count(`SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'`) < n {
		if time.Now().After(deadline) {
			e.t.Fatalf("fewer than %d backends wait for a lock", n)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// One idempotency key applied by many callers at once moves the balance
// once; the others get that row back as a duplicate, and a different
// amount under the key is a conflict.
func TestApplyConcurrentSameKey(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	uid := e.user("apply-race@test.invalid")
	ch := core.LedgerChange{UserID: uid, Amount: decimal.RequireFromString("3.5"), Credit: true, Kind: core.LedgerKindAdminAdjust, IdempotencyKey: "race:apply"}
	const callers = 8
	results := make([]*core.LedgerResult, callers)
	errs := concurrently(callers, func(i int) error {
		var err error
		results[i], err = e.svc.Apply(ctx, ch)
		return err
	})
	fresh := 0
	for i, err := range errs {
		if err != nil {
			t.Fatalf("caller %d: %v", i, err)
		}
		if results[i].LedgerID != results[0].LedgerID || !results[i].BalanceAfter.Equal(decimal.RequireFromString("3.5")) {
			t.Fatalf("caller %d: %+v, caller 0: %+v", i, results[i], results[0])
		}
		if !results[i].Duplicate {
			fresh++
		}
	}
	if fresh != 1 {
		t.Fatalf("applied %d times", fresh)
	}
	e.assertLedgerBalanced(uid, "3.5")
	ch.Amount = decimal.NewFromInt(4)
	if _, err := e.svc.Apply(ctx, ch); core.AsError(err).Code != core.ErrConflict.Code {
		t.Fatalf("reused key: %v", err)
	}
}
