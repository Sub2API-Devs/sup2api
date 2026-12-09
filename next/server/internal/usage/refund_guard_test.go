package usage

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/authz"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/testutil"
)

// A refund (POST /usage/:id/refund) is a credit to the row's user, so
// usage:settle alone is not enough (security audit L-2): the caller must
// manage that user's balance (core.ActOnBalance, as a balance adjustment).
// An admin cannot refund its own row but refunds a plain user's; the super
// admin refunds its own. Each refund leaves one audit row; a refused one
// moves nothing and leaves none.
func TestRefundNeedsBalanceRightsOnTheRowsUser(t *testing.T) {
	rf := reconcileFixture(t)
	ctx := context.Background()
	az := authz.New(authz.Deps{DB: rf.db})
	require.NoError(t, az.SyncCore(ctx))
	rf.svc.Users = az
	admin := testutil.InsertUser(t, rf.db, "refund-admin@example.com")
	super := testutil.InsertUser(t, rf.db, "refund-super@example.com")
	testutil.AssignRoles(t, rf.db, admin, authz.RoleUser, authz.RoleAdmin)
	testutil.AssignRoles(t, rf.db, super, authz.RoleSuperAdmin)
	testutil.AssignRoles(t, rf.db, rf.user, authz.RoleUser)

	owners := map[string]int64{"req-r-admin": admin, "req-r-user": rf.user, "req-r-super": super}
	var recs []*core.UsageRecord
	for req, owner := range owners {
		if owner != rf.user {
			_, err := rf.bill.Apply(ctx, core.LedgerChange{UserID: owner, Amount: decimal.NewFromInt(10), Credit: true,
				Kind: core.LedgerKindAdminAdjust, IdempotencyKey: "seed:" + req})
			require.NoError(t, err)
		}
		rec := rf.reserved(req, "task-"+req, core.UsageTokens{Input: 2000, Output: 200})
		rec.UserID = owner
		recs = append(recs, rec)
	}
	rf.svc.process(ctx, recs)
	rf.plugin.parse = func(*monitorCall) (*pluginv1.ReconcileResult, error) {
		return &pluginv1.ReconcileResult{State: pluginv1.ReconcileResult_SETTLED_ESTIMATE}, nil
	}
	rf.due()
	require.Equal(t, 3, rf.svc.ReconcileDue(ctx))

	balance := func(user int64) decimal.Decimal {
		d, err := decimal.NewFromString(rf.scalar(`SELECT balance::text FROM user_balances WHERE user_id = $1`, user))
		require.NoError(t, err)
		return d
	}
	rowID := func(req string) string {
		return rf.scalar(`SELECT id::text FROM usage_logs WHERE request_id = $1`, req)
	}

	// The admin's own row: 403, nothing moves.
	before := balance(admin)
	out := rf.post(admin, "/usage/"+rowID("req-r-admin")+"/refund", 403)
	require.Equal(t, "not_manageable", out["error"].(map[string]any)["details"].(map[string]any)["reason"])
	require.True(t, balance(admin).Equal(before))
	require.Equal(t, "billed", rf.scalar(`SELECT billing_status FROM usage_logs WHERE request_id = 'req-r-admin'`))
	require.Equal(t, "0", rf.scalar(`SELECT count(*)::text FROM audit_logs WHERE action = 'usage.refund'`))

	// A plain user's row: refunded, and audited.
	cost := rf.cost("req-r-user")
	before = balance(rf.user)
	rf.post(admin, "/usage/"+rowID("req-r-user")+"/refund", 200)
	require.True(t, balance(rf.user).Equal(before.Add(cost)))
	var actor int64
	var target string
	var raw []byte
	require.NoError(t, rf.db.SQL.QueryRowContext(ctx, `SELECT user_id, target_id, detail FROM audit_logs WHERE action = 'usage.refund' AND target_type = 'usage_log'`).
		Scan(&actor, &target, &raw))
	require.Equal(t, admin, actor)
	require.Equal(t, rowID("req-r-user"), target)
	var d map[string]any
	require.NoError(t, json.Unmarshal(raw, &d))
	require.Equal(t, float64(rf.user), d["user_id"])
	require.Equal(t, cost.String(), d["amount"])
	require.Equal(t, "req-r-user", d["request_id"])

	// The super admin refunds its own row.
	cost = rf.cost("req-r-super")
	before = balance(super)
	rf.post(super, "/usage/"+rowID("req-r-super")+"/refund", 200)
	require.True(t, balance(super).Equal(before.Add(cost)))
	require.Equal(t, "2", rf.scalar(`SELECT count(*)::text FROM audit_logs WHERE action = 'usage.refund'`))

	// Not wired, nobody refunds anything.
	rf.svc.Users = nil
	rf.post(super, "/usage/"+rowID("req-r-admin")+"/refund", 500)
}
