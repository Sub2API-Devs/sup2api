package usage

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// alertRecorder keeps the notices Service.Alerts is given.
type alertRecorder struct {
	mu   sync.Mutex
	sent []core.Notification
}

func (a *alertRecorder) RecordNotification(_ context.Context, source string, n core.Notification, _ string) (core.NotifyResult, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if source == core.NotificationSourceCore {
		a.sent = append(a.sent, n)
	}
	return core.NotifyResult{ID: int64(len(a.sent))}, nil
}

func (a *alertRecorder) kinds() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []string
	for _, n := range a.sent {
		out = append(out, n.Kind+" "+n.Severity)
	}
	return out
}

// billingState is a row's status, attempts, cost and billing anomaly.
func (f *fixture) billingState(requestID string) string {
	f.t.Helper()
	return f.scalar(`SELECT billing_status || ' ' || COALESCE(billing_detail->>'attempts', '-') || ' ' || total_cost::text
		|| ' ' || COALESCE(anomalies->>'billing', '-') FROM usage_logs WHERE request_id = $1`, requestID)
}

// The database's failures (a deadline, a lost connection) count no
// attempt: a row the pool and fifteen retries in a row could not bill -
// more than MaxAttempts - keeps its cost, is not given up and is billed by
// the next retry once the database bills again (CONTRACTS §63.7).
func TestTransientFailuresRetriedUntilBilled(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	const retries = 15
	require.Greater(t, retries, f.svc.opts.MaxAttempts)
	f.ledger.transient.Store(true)
	f.ledger.fail.Store(billTries + retries)
	f.svc.process(ctx, []*core.UsageRecord{f.record("down", true)})
	require.Equal(t, "failed 0 0.70800000 -", f.billingState("down"))
	time.Sleep(5 * time.Millisecond) // older than RetryAfter
	for range retries {
		n, err := f.svc.RetryPending(ctx)
		require.NoError(t, err)
		require.Equal(t, 1, n, "the row is retried every time")
	}
	require.Equal(t, "failed 0 0.70800000 -", f.billingState("down"))
	require.Equal(t, errDatabaseDown.Error(), f.scalar(`SELECT billing_detail->>'error' FROM usage_logs WHERE request_id = 'down'`))
	require.True(t, f.balance().Equal(decimal.NewFromInt(10)))

	n, err := f.svc.RetryPending(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, n)
	require.Equal(t, "billed 1 0.70800000 -", f.billingState("down"))
	f.assertBilledOnce(decimal.NewFromInt(10))
}

// A row's own failures count: the attempt that reaches MaxAttempts gives
// it up - failed at its cost, anomalies.billing gave_up, an ERROR and a
// critical notice - and the retry leaves it alone. An administrator bills
// it with POST /usage/:id/rebill once the cause is gone (the row is then
// marked rebilled, once); while the cause stays, the rebill is refused and
// moves nothing.
func TestOwnFailuresGiveUpThenRebill(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	alerts := &alertRecorder{}
	f.svc.Alerts = alerts
	f.svc.opts.MaxAttempts = 3
	// The pool's tries count one attempt, two retries the others.
	f.ledger.fail.Store(billTries + 2)
	f.svc.process(ctx, []*core.UsageRecord{f.record("lost", true)})
	// A row whose price cannot be found: its insert counts one attempt.
	f.holdBilling()
	_, err := f.svc.insert(ctx, []*core.UsageRecord{f.unpriceable("unpriced")})
	require.NoError(t, err)
	time.Sleep(5 * time.Millisecond)
	require.Equal(t, "failed 1 0.70800000 -", f.billingState("lost"))

	for range 2 {
		_, err := f.svc.RetryPending(ctx)
		require.NoError(t, err)
	}
	require.Equal(t, "failed 3 0.70800000 gave_up", f.billingState("lost"))
	require.Equal(t, "ledger unavailable", f.scalar(`SELECT anomalies->>'billing_error' FROM usage_logs WHERE request_id = 'lost'`))
	require.Equal(t, "failed 3 0.00000000 gave_up", f.billingState("unpriced"))
	require.Equal(t, []string{"billing_gave_up critical", "billing_gave_up critical"}, alerts.kinds())
	n, err := f.svc.RetryPending(ctx)
	require.NoError(t, err)
	require.Zero(t, n, "given up rows are left to an administrator")
	require.True(t, f.balance().Equal(decimal.NewFromInt(10)))

	id := func(req string) string { return f.scalar(`SELECT id::text FROM usage_logs WHERE request_id = $1`, req) }
	f.post(f.user, "/usage/"+id("unpriced")+"/rebill", 409)
	require.Equal(t, "failed 3 0.00000000 gave_up", f.billingState("unpriced"), "a refused rebill counts nothing")

	f.post(f.user, "/usage/"+id("lost")+"/rebill", 200)
	require.Equal(t, "billed 4 0.70800000 rebilled", f.billingState("lost"))
	require.Equal(t, "1", f.scalar(`SELECT count(*) FROM audit_logs WHERE action = 'usage.rebill' AND target_id = $1`, id("lost")))
	f.post(f.user, "/usage/"+id("lost")+"/rebill", 409)
	f.assertBilledOnce(decimal.NewFromInt(10))
}
