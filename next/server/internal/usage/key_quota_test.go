package usage

import (
	"context"
	"slices"
	"testing"

	"github.com/shopspring/decimal"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// appliedLedger answers every BillUsage with res.
type appliedLedger struct {
	TxLedger
	res core.BillResult
}

func (l appliedLedger) BillUsage(context.Context, core.BillInput) (core.BillResult, error) {
	return l.res, nil
}

type watchedKeys struct{ ids []int64 }

func (w *watchedKeys) DropIfExhausted(_ context.Context, id int64) { w.ids = append(w.ids, id) }

// A billed row of a key with a spend cap asks the watcher whether the cap
// is reached; rows of uncapped keys, and a run that billed nothing (the row
// was billed already), do not.
func TestBillAsksAboutCappedKeys(t *testing.T) {
	rec := &core.UsageRecord{RequestID: "r", UserID: 1, APIKeyID: 7, KeyCapped: true, RateMultiplier: decimal.NewFromInt(1)}
	capped := billInput(1, fromRecord(rec), decimal.NewFromInt(1), nil, nil)
	if capped.CappedKeyID != 7 {
		t.Fatalf("CappedKeyID = %d, want 7", capped.CappedKeyID)
	}
	rec.KeyCapped = false
	uncapped := billInput(2, fromRecord(rec), decimal.NewFromInt(1), nil, nil)
	if uncapped.CappedKeyID != 0 {
		t.Fatalf("uncapped CappedKeyID = %d", uncapped.CappedKeyID)
	}

	w := &watchedKeys{}
	s := &Service{ledger: appliedLedger{res: core.BillResult{Applied: true}}}
	ctx := context.Background()
	if err := s.bill(ctx, capped); err != nil {
		t.Fatal(err)
	}
	s.SetKeyQuotas(w)
	for _, in := range []core.BillInput{capped, uncapped} {
		if err := s.bill(ctx, in); err != nil {
			t.Fatal(err)
		}
	}
	s.ledger = appliedLedger{}
	if err := s.bill(ctx, capped); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(w.ids, []int64{7}) {
		t.Fatalf("watched %v, want [7]", w.ids)
	}
}
