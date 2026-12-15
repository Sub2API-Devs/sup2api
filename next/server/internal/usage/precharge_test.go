package usage

import (
	"context"
	"testing"

	"github.com/shopspring/decimal"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// A rolling upgrade: a core before thread #50 precharged the request (its
// reservation and ledger row), this one bills it. Once the reservation
// expires, RetryPending refunds it once; until then the user carries both,
// as the old core's own settlement would have refunded it.
func TestLegacyPrechargeRefundedAfterBilling(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	rec := f.record("legacy", true)
	if _, err := f.db.SQL.ExecContext(ctx, `WITH b AS (UPDATE user_balances SET balance = balance - 2 WHERE user_id = $1 RETURNING balance)
		INSERT INTO balance_ledger(user_id,delta,balance_after,kind,ref_type,ref_id,idempotency_key,note)
		SELECT $1,-2,balance,'usage','precharge','legacy','precharge:legacy','request precharge' FROM b`, f.user); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.SQL.ExecContext(ctx, `INSERT INTO request_precharges(request_id,user_id,amount) VALUES('legacy',$1,2)`, f.user); err != nil {
		t.Fatal(err)
	}
	f.svc.process(ctx, []*core.UsageRecord{rec})
	cost := f.cost("legacy")
	if !f.balance().Equal(decimal.NewFromInt(8).Sub(cost)) {
		t.Fatalf("balance %s", f.balance())
	}
	for range 2 {
		if _, err := f.svc.RetryPending(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if f.scalar(`SELECT count(*) FROM request_precharges`) != "1" {
		t.Fatal("refunded before it expired")
	}
	if _, err := f.db.SQL.ExecContext(ctx, `UPDATE request_precharges SET expires_at = now() - interval '1 second'`); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := f.svc.RetryPending(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if f.scalar(`SELECT count(*) FROM request_precharges`) != "0" ||
		f.scalar(`SELECT count(*) FROM balance_ledger WHERE idempotency_key = 'precharge_release:legacy'`) != "1" {
		t.Fatal("legacy precharge not refunded once")
	}
	if !f.balance().Equal(decimal.NewFromInt(10).Sub(cost)) {
		t.Fatalf("balance %s", f.balance())
	}
}
