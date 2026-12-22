package codex

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
)

// deviceQuota is the codex_device quota declaration of the manifest.
func deviceQuota(t *testing.T) *manifest.AccountQuota {
	t.Helper()
	var m manifest.Manifest
	mustJSON(t, testManifest, &m)
	for _, at := range m.AccountTypes {
		if at.ID == TypeDevice && at.Quota != nil {
			return at.Quota
		}
	}
	t.Fatal("no codex_device quota in manifest.json")
	return nil
}

// slotHeaders are x-codex-* headers putting a window of minutes in slot
// ("primary" or "secondary").
func slotHeaders(h map[string]string, slot, minutes, used, resetAt string) map[string]string {
	p := "x-codex-" + slot + "-"
	for k, v := range map[string]string{p + "window-minutes": minutes, p + "used-percent": used, p + "reset-at": resetAt} {
		if v != "" {
			h[k] = v
		}
	}
	return h
}

// The manifest's declarations, as the core reads them on every response,
// name the windows by their length whichever slot carries them.
func TestManifestQuotaHeaders(t *testing.T) {
	decls := deviceQuota(t).Headers
	for _, order := range [][2]string{{"primary", "secondary"}, {"secondary", "primary"}} {
		h := slotHeaders(map[string]string{}, order[0], "300", "42.5", "1800003600")
		slotHeaders(h, order[1], "10080", "7", "1800500000")
		got := manifest.ReadQuotaHeaders(decls, func(name string) string { return h[name] }, testNow)
		want := map[string]float64{"5h": 42.5, "7d": 7}
		if len(got) != 2 {
			t.Fatalf("%v: windows = %+v", order, got)
		}
		for _, w := range got {
			if w.Utilization != want[w.Key] || w.ResetsAt == nil {
				t.Errorf("%v: window %+v, want %v", order, w, want)
			}
		}
	}
}

func TestUsedUpUntil(t *testing.T) {
	p := newTestPlugin(DefaultEndpoints)
	future, later, past := "1800003600", "1800500000", "1799990000"
	for _, tc := range []struct {
		name    string
		headers map[string]string
		want    int64 // 0 = not used up
	}{
		{"5h full", slotHeaders(slotHeaders(map[string]string{}, "primary", "300", "100", future), "secondary", "10080", "30", later), 1800003600},
		{"weekly full in the primary slot", slotHeaders(slotHeaders(map[string]string{}, "primary", "10080", "100.0", later), "secondary", "300", "12", future), 1800500000},
		{"both full: the latest reset", slotHeaders(slotHeaders(map[string]string{}, "primary", "300", "100", future), "secondary", "10080", "101", later), 1800500000},
		{"another length counts", slotHeaders(map[string]string{}, "primary", "1440", "100", future), 1800003600},
		{"full without reset", slotHeaders(map[string]string{}, "primary", "300", "100", ""), 0},
		{"full with a past reset", slotHeaders(map[string]string{}, "primary", "300", "100", past), 0},
		{"below 100", slotHeaders(map[string]string{}, "primary", "300", "99.9", future), 0},
		{"no window length", slotHeaders(map[string]string{}, "primary", "", "100", future), 0},
		{"no headers", map[string]string{}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			until, ok := p.usedUpUntil(&pluginv1.ClassifyErrorRequest{Status: http.StatusTooManyRequests, Headers: tc.headers}, testNow)
			if ok != (tc.want != 0) || (ok && until.Unix() != tc.want) {
				t.Fatalf("usedUpUntil = %s %v, want %s", until, ok, time.Unix(tc.want, 0).UTC())
			}
		})
	}
	// Only a 429 counts.
	full := slotHeaders(map[string]string{}, "primary", "300", "100", future)
	if _, ok := p.usedUpUntil(&pluginv1.ClassifyErrorRequest{Status: http.StatusOK, Headers: full}, testNow); ok {
		t.Fatal("a 200 showed a used-up window")
	}
}

func TestNewWithEndpointsReadsTheQuotaHeaders(t *testing.T) {
	p, err := NewWithEndpoints(DefaultEndpoints, testManifest)
	if err != nil || len(p.quota) != len(deviceQuota(t).Headers) {
		t.Fatalf("manifest.json: %v %+v", err, p)
	}
	noQuota, _ := json.Marshal(manifest.Manifest{AccountTypes: []manifest.AccountType{{ID: TypeDevice}}})
	for name, raw := range map[string][]byte{"not json": []byte("{"), "no quota headers": noQuota} {
		if _, err := NewWithEndpoints(DefaultEndpoints, raw); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// usageAccount is a codex_device account with token and ChatGPT account.
func usageAccount(creds string) *pluginv1.Account {
	if creds == "" {
		creds = `{"access_token":"tok-usage","chatgpt_account_id":"acct-u"}`
	}
	return account(TypeDevice, creds)
}

// The usage query has the official TUI's headers (golden-0.174.0
// codex-tui/ws-limit: user-agent, authorization, chatgpt-account-id,
// x-openai-codex-luna-reserve, accept; the bridge adds accept-encoding) and
// nothing the plugin's other requests add (originator, x-codex-*).
func TestBuildQuotaRequest(t *testing.T) {
	p := newTestPlugin(testEndpoints("https://chatgpt.test"))
	for _, typ := range []string{TypeDevice, TypeOAuth} {
		r, err := p.BuildQuotaRequest(context.Background(), &pluginv1.BuildQuotaRequestRequest{
			Account: account(typ, `{"access_token":"tok-usage","chatgpt_account_id":"acct-u"}`)})
		if err != nil {
			t.Fatalf("%s: %v", typ, err)
		}
		want := map[string]string{
			"user-agent": UserAgent, "authorization": "Bearer tok-usage", "chatgpt-account-id": "acct-u",
			"x-openai-codex-luna-reserve": "1", "accept": "*/*",
		}
		if r.GetMethod() != http.MethodGet || r.GetUrl() != "https://chatgpt.test/backend-api/wham/usage" || r.GetBodyJson() != "" ||
			!maps.Equal(r.GetHeaders(), want) {
			t.Errorf("%s: request = %s %s %v", typ, r.GetMethod(), r.GetUrl(), r.GetHeaders())
		}
	}
	// The account's own User-Agent; a FedRAMP account's marker; no
	// chatgpt-account-id without one.
	fed := fakeJWT(map[string]any{authClaim: map[string]any{"chatgpt_account_is_fedramp": true}})
	r, err := p.BuildQuotaRequest(context.Background(), &pluginv1.BuildQuotaRequestRequest{
		Account: usageAccount(`{"access_token":"t","id_token":"` + fed + `","user_agent":"my-agent/1.0"}`)})
	if err != nil {
		t.Fatal(err)
	}
	h := r.GetHeaders()
	if h["user-agent"] != "my-agent/1.0" || h["x-openai-fedramp"] != "true" || h["x-openai-codex-luna-reserve"] != "" || h["chatgpt-account-id"] != "" || h["originator"] != "" {
		t.Errorf("headers = %v", h)
	}
	for _, tc := range []struct {
		creds, typ string
		code       codes.Code
	}{
		{`{"refresh_token":"r"}`, TypeDevice, codes.FailedPrecondition},
		{`not json`, TypeDevice, codes.InvalidArgument},
		{`{"access_token":"t"}`, "other", codes.InvalidArgument},
	} {
		_, err := p.BuildQuotaRequest(context.Background(), &pluginv1.BuildQuotaRequestRequest{Account: account(tc.typ, tc.creds)})
		if status.Code(err) != tc.code {
			t.Errorf("%s %s: err = %v, want %v", tc.typ, tc.creds, err, tc.code)
		}
	}
}

// parseUsage runs ParseQuotaResponse on a 200 answer with body.
func parseUsage(t *testing.T, p *Plugin, body string) *pluginv1.QuotaResult {
	t.Helper()
	res, err := p.ParseQuotaResponse(context.Background(), &pluginv1.ParseQuotaResponseRequest{Account: usageAccount(""), Status: 200, Body: []byte(body)})
	if err != nil {
		t.Fatal(err)
	}
	if res.GetErrorType() != pluginv1.QuotaResult_ERROR_TYPE_UNSPECIFIED {
		t.Fatalf("%s: error %v %s", body, res.GetErrorType(), res.GetErrorMessage())
	}
	return res
}

// windowsByKey are the result's windows by key.
func windowsByKey(t *testing.T, res *pluginv1.QuotaResult) map[string]*pluginv1.QuotaWindow {
	t.Helper()
	out := map[string]*pluginv1.QuotaWindow{}
	for _, w := range res.GetWindows() {
		if _, dup := out[w.GetKey()]; dup {
			t.Fatalf("duplicate window %s in %v", w.GetKey(), res.GetWindows())
		}
		out[w.GetKey()] = w
	}
	return out
}

// Windows are named by their length whichever slot carries them, with the
// keys the response headers give (5h, 7d).
func TestParseQuotaResponseWindowOrder(t *testing.T) {
	p := newTestPlugin(DefaultEndpoints)
	five := `{"used_percent":42.5,"limit_window_seconds":18000,"reset_after_seconds":100,"reset_at":1800003600}`
	week := `{"used_percent":100,"limit_window_seconds":604800,"reset_after_seconds":5000,"reset_at":1800500000}`
	for _, order := range [][2]string{{five, week}, {week, five}} {
		ws := windowsByKey(t, parseUsage(t, p, `{"plan_type":"plus","rate_limit":{"allowed":true,"limit_reached":false,"primary_window":`+order[0]+`,"secondary_window":`+order[1]+`}}`))
		if len(ws) != 2 || ws["5h"].GetUtilization() != 42.5 || ws["5h"].GetResetsAtUnix() != 1800003600 ||
			ws["7d"].GetUtilization() != 100 || ws["7d"].GetResetsAtUnix() != 1800500000 || ws["7d"].GetStatus() != "" ||
			ws["5h"].GetUtilizationUnknown() || ws["7d"].GetUtilizationUnknown() {
			t.Errorf("windows = %v", ws)
		}
	}
	// The same keys as the passive headers of the same windows.
	h := slotHeaders(map[string]string{}, "primary", "300", "42.5", "1800003600")
	slotHeaders(h, "secondary", "10080", "100", "1800500000")
	for _, w := range manifest.ReadQuotaHeaders(deviceQuota(t).Headers, func(name string) string { return h[name] }, testNow) {
		if w.Key != "5h" && w.Key != "7d" {
			t.Errorf("header window key %s", w.Key)
		}
	}
}

// reset_at wins (milliseconds are read as such); without it
// reset_after_seconds counts from now; without both the reset is unknown.
func TestParseQuotaResponseResets(t *testing.T) {
	p := newTestPlugin(DefaultEndpoints)
	for _, tc := range []struct {
		window string
		want   int64
	}{
		{`{"used_percent":1,"limit_window_seconds":18000,"reset_at":1800003600,"reset_after_seconds":5}`, 1800003600},
		{`{"used_percent":1,"limit_window_seconds":18000,"reset_at":1800003600000}`, 1800003600},
		{`{"used_percent":1,"limit_window_seconds":18000,"reset_at":null,"reset_after_seconds":3600}`, testNow.Unix() + 3600},
		{`{"used_percent":1,"limit_window_seconds":18000,"reset_after_seconds":0}`, testNow.Unix()},
		{`{"used_percent":1,"limit_window_seconds":18000}`, 0},
		{`{"used_percent":1,"limit_window_seconds":18000,"reset_after_seconds":-5}`, 0},
	} {
		ws := windowsByKey(t, parseUsage(t, p, `{"rate_limit":{"primary_window":`+tc.window+`,"secondary_window":null}}`))
		if got := ws["5h"].GetResetsAtUnix(); got != tc.want {
			t.Errorf("%s: resets_at = %d, want %d", tc.window, got, tc.want)
		}
	}
}

// A slot the backend leaves null (or a null rate_limit) does not keep an old
// value: the 5h / 7d windows it would have carried come back unknown, so the
// force refresh replaces a stale 100 %.
func TestParseQuotaResponseNullWindows(t *testing.T) {
	p := newTestPlugin(DefaultEndpoints)
	unknown := func(w *pluginv1.QuotaWindow) bool {
		return w != nil && w.GetUtilizationUnknown() && w.GetUtilization() == 0 && w.GetResetsAtUnix() == 0
	}
	ws := windowsByKey(t, parseUsage(t, p, `{"rate_limit":{"primary_window":{"used_percent":0,"limit_window_seconds":18000,"reset_at":1800018000},"secondary_window":null}}`))
	if len(ws) != 2 || ws["5h"].GetUtilization() != 0 || ws["5h"].GetUtilizationUnknown() || !unknown(ws["7d"]) {
		t.Errorf("secondary null: %v", ws)
	}
	for _, body := range []string{`{"rate_limit":null}`, `{}`, `{"rate_limit":{"primary_window":null,"secondary_window":null}}`,
		// No usable length: nothing to name it by.
		`{"rate_limit":{"primary_window":{"used_percent":100,"limit_window_seconds":0},"secondary_window":{"used_percent":100}}}`} {
		ws := windowsByKey(t, parseUsage(t, p, body))
		if len(ws) != 2 || !unknown(ws["5h"]) || !unknown(ws["7d"]) {
			t.Errorf("%s: %v", body, ws)
		}
	}
	// Another length gets its own key; 5h and 7d are still reported unknown.
	ws = windowsByKey(t, parseUsage(t, p, `{"rate_limit":{"primary_window":{"used_percent":5,"limit_window_seconds":86400},"secondary_window":{"limit_window_seconds":604800}}}`))
	if len(ws) != 3 || ws["1d"].GetUtilization() != 5 || !unknown(ws["5h"]) || !ws["7d"].GetUtilizationUnknown() {
		t.Errorf("other length: %v", ws)
	}
	// Two slots of one length keep the more used one.
	ws = windowsByKey(t, parseUsage(t, p, `{"rate_limit":{"primary_window":{"used_percent":20,"limit_window_seconds":18000},"secondary_window":{"used_percent":70,"limit_window_seconds":18000}}}`))
	if ws["5h"].GetUtilization() != 70 || !unknown(ws["7d"]) {
		t.Errorf("same length: %v", ws)
	}
}

// Failures are recorded on the snapshot only: 401/403 AUTH_REJECTED, the
// rest TRANSIENT, never quoting the account's token.
func TestParseQuotaResponseErrors(t *testing.T) {
	p := newTestPlugin(DefaultEndpoints)
	for _, tc := range []struct {
		in   *pluginv1.ParseQuotaResponseRequest
		want pluginv1.QuotaResult_ErrorType
		text string
	}{
		{&pluginv1.ParseQuotaResponseRequest{TransportError: "dial tcp: connection refused"}, pluginv1.QuotaResult_ERROR_TYPE_TRANSIENT, "connection refused"},
		{&pluginv1.ParseQuotaResponseRequest{Status: 401, Body: []byte(`{"detail":"bad token tok-usage"}`)}, pluginv1.QuotaResult_ERROR_TYPE_AUTH_REJECTED, "status 401"},
		{&pluginv1.ParseQuotaResponseRequest{Status: 403, Body: []byte(`forbidden`)}, pluginv1.QuotaResult_ERROR_TYPE_AUTH_REJECTED, "status 403"},
		{&pluginv1.ParseQuotaResponseRequest{Status: 500, Body: []byte(`boom`)}, pluginv1.QuotaResult_ERROR_TYPE_TRANSIENT, "status 500"},
		{&pluginv1.ParseQuotaResponseRequest{Status: 429, Body: []byte(`slow down`)}, pluginv1.QuotaResult_ERROR_TYPE_TRANSIENT, "status 429"},
		{&pluginv1.ParseQuotaResponseRequest{Status: 200, Body: []byte(`<html>`)}, pluginv1.QuotaResult_ERROR_TYPE_TRANSIENT, "unreadable usage response"},
	} {
		tc.in.Account = usageAccount("")
		res, err := p.ParseQuotaResponse(context.Background(), tc.in)
		if err != nil {
			t.Fatal(err)
		}
		if res.GetErrorType() != tc.want || !strings.Contains(res.GetErrorMessage(), tc.text) || strings.Contains(res.GetErrorMessage(), "tok-usage") ||
			len(res.GetWindows()) != 0 {
			t.Errorf("%+v: %v %q %v", tc.in, res.GetErrorType(), res.GetErrorMessage(), res.GetWindows())
		}
	}
}

// The usage answer's reset count refreshes the account list's cached count.
func TestParseQuotaResponseCachesResetCount(t *testing.T) {
	p := newTestPlugin(DefaultEndpoints)
	startPlugin(t, p)
	parseUsage(t, p, `{"rate_limit":null,"rate_limit_reset_credits":{"available_count":3}}`)
	counts := p.loadResetCounts(context.Background(), []int64{7})
	if counts["7"].AvailableCount != 3 || counts["7"].UpdatedAt != testNow.Unix() {
		t.Errorf("cached = %+v", counts)
	}
	// Absent or null: the cache is left alone.
	parseUsage(t, p, `{"rate_limit":null,"rate_limit_reset_credits":{"available_count":null}}`)
	parseUsage(t, p, `{"rate_limit":null}`)
	if counts := p.loadResetCounts(context.Background(), []int64{7}); counts["7"].AvailableCount != 3 {
		t.Errorf("cached = %+v", counts)
	}
}

// The core reaches the query through the SDK's PlatformService.
func TestQuotaQueryThroughSDK(t *testing.T) {
	p := newTestPlugin(testEndpoints("https://chatgpt.test"))
	h := startPlugin(t, p)
	built, err := h.Platform.BuildQuotaRequest(context.Background(), &pluginv1.BuildQuotaRequestRequest{Account: usageAccount("")})
	if err != nil || built.GetUrl() != "https://chatgpt.test"+usagePath || built.GetHeaders()["x-openai-codex-luna-reserve"] != "1" {
		t.Fatalf("build = %v %v", built, err)
	}
	res, err := h.Platform.ParseQuotaResponse(context.Background(), &pluginv1.ParseQuotaResponseRequest{Account: usageAccount(""), Status: 200,
		Body: []byte(`{"rate_limit":{"primary_window":{"used_percent":12,"limit_window_seconds":18000,"reset_at":1800018000},"secondary_window":{"used_percent":34,"limit_window_seconds":604800,"reset_at":1800600000}}}`)})
	if err != nil {
		t.Fatal(err)
	}
	ws := windowsByKey(t, res)
	if ws["5h"].GetUtilization() != 12 || ws["7d"].GetUtilization() != 34 {
		t.Errorf("windows = %v", ws)
	}
}

// A usage query that shows the usage back under its limits asks the core
// to lift the account's used-up-window block, and only that one
// (QuotaResult.automatic_state with clear_reason_prefix); anything less
// certain, or a failed query, asks nothing.
func TestParseQuotaResponseLiftsUsageLimit(t *testing.T) {
	p := newTestPlugin(DefaultEndpoints)
	win := func(used string) string {
		return `{"used_percent":` + used + `,"limit_window_seconds":18000,"reset_at":1800018000}`
	}
	week := func(used string) string {
		return `{"used_percent":` + used + `,"limit_window_seconds":604800,"reset_at":1800600000}`
	}
	for _, tc := range []struct {
		name, body string
		lift       bool
	}{
		{"both under", `{"rate_limit":{"allowed":true,"limit_reached":false,"primary_window":` + win("0") + `,"secondary_window":` + week("99.9") + `}}`, true},
		{"one slot null", `{"rate_limit":{"allowed":true,"limit_reached":false,"primary_window":` + win("3") + `,"secondary_window":null}}`, true},
		{"week full", `{"rate_limit":{"allowed":true,"limit_reached":false,"primary_window":` + win("0") + `,"secondary_window":` + week("100") + `}}`, false},
		{"limit reached", `{"rate_limit":{"allowed":false,"limit_reached":true,"primary_window":` + win("0") + `,"secondary_window":` + week("10") + `}}`, false},
		{"not allowed", `{"rate_limit":{"allowed":false,"limit_reached":false,"primary_window":` + win("0") + `,"secondary_window":null}}`, false},
		{"no limit_reached", `{"rate_limit":{"primary_window":` + win("0") + `,"secondary_window":null}}`, false},
		{"no used_percent", `{"rate_limit":{"limit_reached":false,"primary_window":{"limit_window_seconds":18000},"secondary_window":null}}`, false},
		{"no windows", `{"rate_limit":{"limit_reached":false,"primary_window":null,"secondary_window":null}}`, false},
		{"null rate_limit", `{"rate_limit":null}`, false},
	} {
		st := parseUsage(t, p, tc.body).GetAutomaticState()
		if !tc.lift {
			if st != nil {
				t.Errorf("%s: automatic state %v", tc.name, st)
			}
			continue
		}
		if st.GetAction() != pluginv1.AccountAutomaticState_ACTION_CLEAR || st.GetClearReasonPrefix() != AutoLimitClearPrefix || st.GetRelease() != nil {
			t.Errorf("%s: automatic state %v", tc.name, st)
		}
	}
	// A failed query asks nothing.
	for _, code := range []int32{0, 401, 403, 500} {
		res, err := p.ParseQuotaResponse(context.Background(), &pluginv1.ParseQuotaResponseRequest{Account: usageAccount(""), Status: code,
			Body: []byte(`{"rate_limit":{"limit_reached":false,"primary_window":` + win("0") + `}}`)})
		if err != nil || res.GetAutomaticState() != nil {
			t.Errorf("status %d: %v %v", code, res.GetAutomaticState(), err)
		}
	}
	// The disable and cooldown the plugin lifts are the ones ClassifyError sets.
	res, _ := p.ClassifyError(context.Background(), &pluginv1.ClassifyErrorRequest{Status: 429, Headers: slotHeaders(map[string]string{}, "primary", "300", "100", "1800003600")})
	if !strings.HasPrefix(res.GetAutomaticState().GetReason(), usageLimitReason) || !strings.HasPrefix(res.GetReason(), usageLimitReason) {
		t.Errorf("usage-limit reason = %q / %q", res.GetAutomaticState().GetReason(), res.GetReason())
	}
}
