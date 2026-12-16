package usage

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// An account probe's record (CONTRACTS §163) is free: no user, key or group,
// nothing charged, announced or counted, its source the calling plugin, and
// what its price would charge kept for reference in billing_detail. The
// console lists it and filters by its source.
func TestProbeRecordIsFree(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	probe := f.record("probe-1", false)
	probe.UserID, probe.APIKeyID, probe.GroupID, probe.SourcePlugin = 0, 0, 0, "modelcheck"
	probe.Price, probe.PriceHeaders = f.price, nil
	probe.Tokens = core.UsageTokens{Input: 1204, Output: 812}
	gateway := f.record("req-gw", true)
	f.svc.process(ctx, []*core.UsageRecord{probe, gateway})

	row := f.scalar(`SELECT billing_status || ' ' || total_cost::text || ' ' || COALESCE(base_cost::text, 'null') || ' ' || source_plugin || ' ' ||
		user_id || ' ' || api_key_id || ' ' || group_id || ' ' || input_tokens || ' ' || output_tokens FROM usage_logs WHERE request_id = 'probe-1'`)
	if row != "free 0.00000000 null modelcheck 0 0 0 1204 812" {
		t.Fatalf("probe row: %s", row)
	}
	var detail BillingDetail
	if err := json.Unmarshal([]byte(f.scalar(`SELECT billing_detail::text FROM usage_logs WHERE request_id = 'probe-1'`)), &detail); err != nil {
		t.Fatal(err)
	}
	// 1204*3 + 812*15 = 15792 micro-dollars at the global price.
	if detail.ReferenceCost == nil || !detail.ReferenceCost.Equal(dec("0.015792")) || !detail.TotalCost.IsZero() || detail.Tier != "standard" {
		t.Fatalf("probe detail: %+v", detail)
	}
	if s := f.scalar(`SELECT source_plugin FROM usage_logs WHERE request_id = 'req-gw'`); s != "" {
		t.Fatalf("gateway row source: %q", s)
	}
	// Nothing charged or announced: only the gateway request's ledger row and event.
	if n := f.scalar(`SELECT count(*) FROM balance_ledger WHERE kind = 'usage' AND idempotency_key = 'usage:probe-1'`); n != "0" {
		t.Fatalf("probe ledger rows = %s", n)
	}
	if n := f.scalar(`SELECT count(*) FROM events WHERE type = 'usage.recorded' AND payload->>'request_id' = 'probe-1'`); n != "0" {
		t.Fatalf("probe events = %s", n)
	}

	plugins := f.get(f.user, "/usage?source=plugin", 200)["data"].([]any)
	if len(plugins) != 1 || plugins[0].(map[string]any)["request_id"] != "probe-1" || plugins[0].(map[string]any)["source_plugin"] != "modelcheck" ||
		plugins[0].(map[string]any)["billing_status"] != "free" {
		t.Fatalf("source=plugin: %v", plugins)
	}
	gw := f.get(f.user, "/usage?source=gateway", 200)["data"].([]any)
	if len(gw) != 1 || gw[0].(map[string]any)["request_id"] != "req-gw" || gw[0].(map[string]any)["source_plugin"] != "" {
		t.Fatalf("source=gateway: %v", gw)
	}
	if n := len(f.get(f.user, "/usage?source_plugin=modelcheck", 200)["data"].([]any)); n != 1 {
		t.Fatalf("source_plugin filter: %d", n)
	}
	f.get(f.user, "/usage?source=other", 400)
	// The user's own records never hold it.
	if n := len(f.get(f.user, "/me/usage", 200)["data"].([]any)); n != 1 {
		t.Fatalf("me/usage: %d", n)
	}
}
