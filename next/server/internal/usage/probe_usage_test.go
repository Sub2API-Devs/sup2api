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

// probeRecord is an account probe's record (CONTRACTS §163): no user, key or
// group, priced for reference only.
func (f *fixture) probeRecord(id string) *core.UsageRecord {
	probe := f.record(id, false)
	probe.UserID, probe.APIKeyID, probe.GroupID, probe.SourcePlugin = 0, 0, 0, "modelcheck"
	probe.Price, probe.PriceHeaders = f.price, nil
	return probe
}

// An operator's statistics leave the probes out unless ?source asks for
// them: the realtime figures, and the summary in total and by group and API
// key. The account side keeps them (CONTRACTS §66.7, §163).
func TestProbeOutOfOperatorStats(t *testing.T) {
	f := newFixture(t)
	now := time.Now().Add(-10 * time.Second)
	gateway, probe := f.record("st-gw", false), f.probeRecord("st-probe")
	probe.Success, probe.StatusCode, probe.ErrorType = false, 502, "upstream_error"
	served := f.probeRecord("st-probe-ok")
	account := int64(77)
	for _, r := range []*core.UsageRecord{gateway, probe, served} {
		r.CreatedAt, r.AccountID = now, &account
	}
	f.svc.process(t.Context(), []*core.UsageRecord{gateway, probe, served})

	realtime := func(path string) map[string]any { return f.get(f.user, path, 200)["data"].(map[string]any) }
	require.Equal(t, float64(1), realtime("/usage/realtime")["rpm"])
	require.Equal(t, float64(0), realtime("/usage/realtime")["recent_failures"])
	require.Equal(t, float64(1), realtime("/usage/realtime?source=plugin")["rpm"])
	require.Equal(t, float64(1), realtime("/usage/realtime?source=plugin")["recent_failures"])
	require.Equal(t, float64(2), realtime("/usage/realtime?source=all")["rpm"])
	require.Equal(t, float64(1), realtime("/account-usage/realtime")["recent_failures"])

	from := "&from=" + now.Add(-time.Hour).UTC().Format(time.RFC3339)
	keys := func(path string) map[string]float64 {
		out := map[string]float64{}
		for _, r := range f.get(f.user, path+from, 200)["data"].([]any) {
			out[r.(map[string]any)["key"].(string)] = r.(map[string]any)["requests"].(float64)
		}
		return out
	}
	require.Equal(t, map[string]float64{"": 1}, keys("/usage/summary?group_by=none"))
	require.Equal(t, map[string]float64{"default": 1}, keys("/usage/summary?group_by=group"))
	require.Equal(t, map[string]float64{"1": 1}, keys("/usage/summary?group_by=api_key"))
	require.Equal(t, map[string]float64{"": 2}, keys("/usage/summary?group_by=none&source=plugin"))
	require.Equal(t, map[string]float64{"0": 2}, keys("/usage/summary?group_by=group&source=plugin"))
	require.Equal(t, map[string]float64{"default": 1, "0": 2}, keys("/usage/summary?group_by=group&source=all"))
	require.Equal(t, map[string]float64{"1": 1, "0": 2}, keys("/usage/summary?group_by=api_key&source=all"))
	// By user, a probe is never a user's, even when asked for.
	require.Equal(t, map[string]float64{strconv.FormatInt(f.user, 10): 1}, keys("/usage/summary?group_by=user&source=all"))
	require.Equal(t, map[string]float64{"": 3}, keys("/account-usage/summary?group_by=none"))
	f.get(f.user, "/usage/summary?source=other", 400)
}

// Read from the hourly rollup, the overview and the summaries still leave
// the probes out: the rollup keeps user_id, which they filter by.
func TestProbeOutOfRolledUpStats(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	at := time.Now().Add(-3 * time.Hour)
	gateway, probe := f.record("ru-gw", false), f.probeRecord("ru-probe")
	gateway.CreatedAt, probe.CreatedAt = at, at
	f.svc.process(ctx, []*core.UsageRecord{gateway, probe})
	for {
		hours, err := f.svc.refreshRollup(ctx)
		require.NoError(t, err)
		if hours == 0 {
			break
		}
	}
	require.Equal(t, "1", f.scalar(`SELECT sum(requests) FROM usage_hourly WHERE user_id = 0`)) // the probe is rolled up
	// Skewing the rollup shows the answers come from it.
	_, err := f.db.SQL.ExecContext(ctx, `UPDATE usage_hourly SET requests = requests + 100`)
	require.NoError(t, err)

	ov := f.get(f.user, "/usage/overview?tz=UTC", 200)["data"].(map[string]any)
	require.Equal(t, float64(101), ov["last_30d"].(map[string]any)["requests"])
	from := "&from=" + at.Add(-2*time.Hour).UTC().Format(time.RFC3339)
	for _, g := range []string{"none", "user", "group", "api_key"} {
		rows := f.get(f.user, "/usage/summary?group_by="+g+from, 200)["data"].([]any)
		require.Len(t, rows, 1, g)
		require.Equal(t, float64(101), rows[0].(map[string]any)["requests"], g)
	}
}

// A probe's record charges nothing: the API keys' spend (quota_used) and
// the account's cost stay as the gateway's request left them; the account
// counts the request it served.
func TestProbeChargesNoKeyOrAccount(t *testing.T) {
	f := newFixture(t)
	var key int64
	require.NoError(t, f.db.SQL.QueryRowContext(t.Context(), `INSERT INTO api_keys (user_id, group_id, name, key_prefix, key_hash)
		VALUES ($1, $2, 'k', 'sk-probe', 'hash-probe') RETURNING id`, f.user, f.group).Scan(&key))
	account := int64(77)
	gateway, probe := f.record("q-gw", true), f.probeRecord("q-probe")
	gateway.APIKeyID, gateway.AccountID, probe.AccountID = key, &account, &account
	f.svc.process(t.Context(), []*core.UsageRecord{gateway})
	f.scalar(`SELECT account_usage_fold(1000)`)
	keyUsed := f.scalar(`SELECT quota_used::text FROM api_keys WHERE id = $1`, key)
	cost := f.scalar(`SELECT cost::text FROM account_usage_totals WHERE account_id = $1`, account)
	require.NotEqual(t, "0.00000000", cost)

	f.svc.process(t.Context(), []*core.UsageRecord{probe})
	f.scalar(`SELECT account_usage_fold(1000)`)
	require.Equal(t, "free", f.scalar(`SELECT billing_status FROM usage_logs WHERE request_id = 'q-probe'`))
	require.Equal(t, keyUsed, f.scalar(`SELECT quota_used::text FROM api_keys WHERE id = $1`, key))
	require.Equal(t, "0", f.scalar(`SELECT count(*) FROM api_keys WHERE quota_used <> 0 AND id <> $1`, key))
	require.Equal(t, cost+" 2", f.scalar(`SELECT cost::text || ' ' || requests FROM account_usage_totals WHERE account_id = $1`, account))
}
