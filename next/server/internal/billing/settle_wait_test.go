package billing

import (
	"context"
	"testing"

	"github.com/shopspring/decimal"
	"gorm.io/gorm"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/testutil"
)

// The interleavings of applySQL with another transaction that commits
// while it waits for the user's balance lock, each forced: the other
// transaction holds the lock until the change queues behind it, then
// commits.

// begin opens a transaction the test commits; the cleanup rolls back one
// that is still open.
func (e *env) begin() *gorm.DB {
	e.t.Helper()
	tx, err := testutil.Begin(context.Background(), e.db)
	if err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(func() { tx.Rollback() })
	return tx
}

func (e *env) balanceEvents(uid int64) int {
	e.t.Helper()
	return e.count(`SELECT count(*) FROM events WHERE type = 'balance.changed' AND payload->>'user_id' = $1`, itoa(uid))
}

// ApplyTx takes the same path: a change whose key commits while it waits
// for the balance lock is that change, a duplicate.
func TestApplyWaitsBehindSameKey(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	uid := e.user("apply-same-key@test.invalid")
	e.seed(uid, "10")
	ch := core.LedgerChange{UserID: uid, Amount: decimal.RequireFromString("3"), Kind: core.LedgerKindAdminAdjust, IdempotencyKey: "adjust:once"}
	first := e.begin()
	applied, err := e.svc.ApplyTx(ctx, first, ch)
	if err != nil || applied == nil || applied.Duplicate {
		t.Fatalf("first: %+v %v", applied, err)
	}
	done := make(chan error, 1)
	var replay *core.LedgerResult
	go func() {
		var err error
		replay, err = e.svc.Apply(ctx, ch)
		done <- err
	}()
	e.waitForLockWaiters(1)
	if err := first.Commit().Error; err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil || replay == nil || !replay.Duplicate || replay.LedgerID != applied.LedgerID {
		t.Fatalf("replay: %+v %v, first %+v", replay, err, applied)
	}
	e.assertLedgerBalanced(uid, "7")
}
