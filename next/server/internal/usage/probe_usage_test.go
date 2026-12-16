package usage

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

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

// A probe's record is no user's usage: the operator overview (its totals
// and today's active users) and the summary by user leave it out, and the
// export names its source in the user column instead of an empty user.
func TestProbeRecordOutOfUserStats(t *testing.T) {
	f := newFixture(t)
	now := time.Now().Add(-time.Minute)
	gateway := f.record("ov-gw", false)
	probe := f.record("ov-probe", false)
	probe.UserID, probe.APIKeyID, probe.GroupID, probe.SourcePlugin = 0, 0, 0, "modelcheck"
	probe.Success, probe.ErrorType, probe.ErrorMessage = false, "probe_timeout", "the probe did not finish within 5m0s"
	gateway.CreatedAt, probe.CreatedAt = now, now
	f.svc.process(t.Context(), []*core.UsageRecord{gateway, probe})

	ov := f.get(f.user, "/usage/overview?tz=UTC", 200)["data"].(map[string]any)
	require.Equal(t, float64(1), ov["last_5m"].(map[string]any)["requests"])
	require.Equal(t, float64(1), ov["today"].(map[string]any)["requests"])
	require.Equal(t, float64(1), ov["users"].(map[string]any)["active_today"])

	rows := f.get(f.user, "/usage/summary?group_by=user&from="+now.Add(-time.Hour).UTC().Format(time.RFC3339), 200)["data"].([]any)
	require.Len(t, rows, 1)
	require.Equal(t, strconv.FormatInt(f.user, 10), rows[0].(map[string]any)["key"])

	export := func(lang string) map[string][]string {
		req := httptest.NewRequest("GET", "/api/v1/usage/export?lang="+lang, nil)
		req.Header.Set("Authorization", "Bearer "+strconv.FormatInt(f.user, 10))
		w := httptest.NewRecorder()
		f.h.ServeHTTP(w, req)
		require.Equal(t, 200, w.Code, w.Body.String())
		recs, err := csv.NewReader(strings.NewReader(strings.TrimPrefix(w.Body.String(), "\uFEFF"))).ReadAll()
		require.NoError(t, err)
		byID := map[string][]string{}
		for _, r := range recs[1:] {
			byID[r[1]] = r
		}
		return byID
	}
	require.Equal(t, "模型检测", export("zh")["ov-probe"][3])
	en := export("en")
	require.Equal(t, "Model check", en["ov-probe"][3])
	require.Equal(t, "u@example.com", en["ov-gw"][3])
	require.Equal(t, "plugin:other", sourceName("other", true))
}

// A probe that ran out of time is recorded like any other: failed, its
// error type probe_timeout, free.
func TestProbeTimeoutRecord(t *testing.T) {
	f := newFixture(t)
	probe := f.record("probe-timeout", false)
	probe.UserID, probe.APIKeyID, probe.GroupID, probe.SourcePlugin = 0, 0, 0, "modelcheck"
	probe.Success, probe.StatusCode, probe.ErrorType, probe.ErrorMessage = false, 200, "probe_timeout", "the probe did not finish within 5m0s"
	probe.Price, probe.PriceHeaders, probe.Tokens = f.price, nil, core.UsageTokens{Input: 1000}
	f.svc.process(t.Context(), []*core.UsageRecord{probe})
	row := f.scalar(`SELECT success::text || ' ' || error_type || ' ' || billing_status || ' ' || total_cost::text || ' ' || source_plugin FROM usage_logs WHERE request_id = 'probe-timeout'`)
	require.Equal(t, "false probe_timeout free 0.00000000 modelcheck", row)
	rows := f.get(f.user, "/usage?error_type=probe_timeout&source=plugin", 200)["data"].([]any)
	require.Len(t, rows, 1)
}
