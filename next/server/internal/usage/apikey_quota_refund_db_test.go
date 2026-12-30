package usage

import (
	"context"
	"testing"

	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/store/model"
)

// quotaFixture is a reconcileFixture whose requests are made with one stored
// API key.
type quotaFixture struct {
	*recFixture
	key int64
}

func newQuotaFixture(t *testing.T) *quotaFixture {
	t.Helper()
	f := &quotaFixture{recFixture: reconcileFixture(t)}
	require.NoError(t, f.db.SQL.QueryRowContext(t.Context(), `INSERT INTO api_keys (user_id, group_id, name, key_prefix, key_hash)
		VALUES ($1, $2, 'capped', 'sk-q', 'hash-quota') RETURNING id`, f.user, f.group).Scan(&f.key))
	return f
}

// charge bills a reservation of id to the key and returns its amount.
func (f *quotaFixture) charge(ctx context.Context, id string) decimal.Decimal {
	f.t.Helper()
	rec := f.reserved(id, "task-"+id, core.UsageTokens{Input: 4000, Output: 400})
	rec.APIKeyID = f.key
	f.svc.process(ctx, []*core.UsageRecord{rec})
	cost := f.cost(id)
	require.True(f.t, cost.IsPositive())
	return cost
}

func (f *quotaFixture) used() decimal.Decimal {
	return dec(f.scalar(`SELECT quota_used::text FROM api_keys WHERE id = $1`, f.key))
}

// setUsed is what the owner's reset_quota writes, with 0.
func (f *quotaFixture) setUsed(ctx context.Context, v decimal.Decimal) {
	f.t.Helper()
	require.NoError(f.t, store.G(ctx, f.db.Gorm).Model(&model.APIKey{}).Where("id = ?", f.key).Update("quota_used", v).Error)
}

// reconcile answers the due entry with res.
func (f *quotaFixture) reconcile(ctx context.Context, res *pluginv1.ReconcileResult) {
	f.t.Helper()
	f.plugin.parse = func(*monitorCall) (*pluginv1.ReconcileResult, error) { return res, nil }
	f.due()
	require.Equal(f.t, 1, f.svc.ReconcileDue(ctx))
}

// Money given back for a request charged before the owner reset the key's
// quota_used leaves it at 0, never below; without a reset, and for a charge
// after it, exactly the amount given back is taken off.
func TestGivingBackNeverMakesQuotaUsedNegative(t *testing.T) {
	giveBack := map[string]func(context.Context, *quotaFixture, string){
		"manual refund": func(ctx context.Context, f *quotaFixture, id string) {
			f.reconcile(ctx, &pluginv1.ReconcileResult{State: pluginv1.ReconcileResult_SETTLED_ESTIMATE})
			f.post(f.user, "/usage/"+f.scalar(`SELECT id::text FROM usage_logs WHERE request_id = $1`, id)+"/refund", 200)
		},
		"reconciled below the reservation": func(ctx context.Context, f *quotaFixture, _ string) {
			f.reconcile(ctx, &pluginv1.ReconcileResult{State: pluginv1.ReconcileResult_SETTLED,
				Tokens: &pluginv1.UsageTokens{InputTokens: 1000, OutputTokens: 100}})
		},
		"upstream work failed": func(ctx context.Context, f *quotaFixture, _ string) {
			f.reconcile(ctx, &pluginv1.ReconcileResult{State: pluginv1.ReconcileResult_FAILED, Reason: "no output"})
		},
	}
	for name, give := range giveBack {
		t.Run(name, func(t *testing.T) {
			f, ctx := newQuotaFixture(t), t.Context()

			// Not reset: the amount given back is taken off, no more.
			first := f.charge(ctx, "req-kept")
			requireDec(t, first.String(), f.used(), "charged")
			give(ctx, f, "req-kept")
			left := f.cost("req-kept")
			require.True(t, left.LessThan(first), "something was given back")
			requireDec(t, left.String(), f.used(), "given back without a reset")

			// Reset between the charge and the refund.
			f.charge(ctx, "req-reset")
			f.setUsed(ctx, decimal.Zero)
			before := f.balance()
			give(ctx, f, "req-reset")
			require.True(t, f.balance().GreaterThan(before), "the user got the money")
			requireDec(t, "0", f.used(), "given back after a reset")

			// The next charge counts from 0.
			next := f.charge(ctx, "req-next")
			requireDec(t, next.String(), f.used(), "charged after the refund")
		})
	}
}

// Settling above the reservation still adds the difference after a reset.
func TestSettlingAboveTheReservationAddsToAResetQuota(t *testing.T) {
	f, ctx := newQuotaFixture(t), t.Context()
	reserved := f.charge(ctx, "req-up")
	f.setUsed(ctx, decimal.Zero)
	f.reconcile(ctx, &pluginv1.ReconcileResult{State: pluginv1.ReconcileResult_SETTLED,
		Tokens: &pluginv1.UsageTokens{InputTokens: 8000, OutputTokens: 800}})
	requireDec(t, f.cost("req-up").Sub(reserved).String(), f.used(), "the difference")
}
