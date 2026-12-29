package account

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/persona"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	subhubclient "github.com/Sub2API-Devs/sup2api/next/subhub-client"
)

type listPolicyHost struct {
	pluginsdk.Host
	pages        [][]pluginsdk.AccountSummary
	listCalls    int
	accountReads int
}

func (h *listPolicyHost) ListAccounts(_ context.Context, q pluginsdk.AccountQuery) ([]pluginsdk.AccountSummary, string, error) {
	h.listCalls++
	if len(h.pages) == 0 {
		return nil, "", nil
	}
	switch q.Cursor {
	case "":
		next := ""
		if len(h.pages) > 1 {
			next = "page-2"
		}
		return h.pages[0], next, nil
	case "page-2":
		return h.pages[1], "", nil
	default:
		return nil, "", nil
	}
}

func (h *listPolicyHost) Account(ctx context.Context, id int64) (*pluginv1.Account, error) {
	h.accountReads++
	return h.Host.Account(ctx, id)
}

func TestValidateAccountSettingsAndNormalization(t *testing.T) {
	cleanCreds := `{"account_api_key":"cxh_ak_12345678"}`
	validate := func(settings string) *pluginv1.ValidateCredentialsResponse {
		return ValidateCredentials(&pluginv1.ValidateCredentialsRequest{
			AccountType:     TypeOAuth,
			CredentialsJson: cleanCreds,
			SettingsJson:    settings,
		})
	}

	// Empty or "{}" settings yield empty NormalizedSettingsJson.
	for _, raw := range []string{"", `{}`} {
		r := validate(raw)
		if len(r.GetErrors()) != 0 || r.GetNormalizedSettingsJson() != "" || r.GetNormalizedCredentialsJson() != "" {
			t.Fatalf("clean empty settings %q changed unexpectedly: %+v", raw, r)
		}
	}

	// Valid non-empty account settings pass validation and strip local storage down to "{}".
	for _, raw := range []string{
		`{"auto_reset_mode":"inherit","auto_credits_mode":"on"}`,
		`{"auto_reset_mode":"  on  ","auto_reset_threshold_dir":" lte ","auto_reset_days":2.5,"auto_credits_mode":"   "}`,
		`{"auto_reset_days": null, "auto_reset_threshold_dir": ""}`,
	} {
		r := validate(raw)
		if len(r.GetErrors()) != 0 || r.GetNormalizedSettingsJson() != "{}" {
			t.Fatalf("expected valid settings %q to normalize to {}, got %+v", raw, r)
		}
	}

	// Reject malformed JSON, unknown keys, bad enums, and out-of-range days.
	for _, tc := range []struct {
		name, raw, wantField string
	}{
		{"non-object", `[]`, ""},
		{"malformed", `{bad`, ""},
		{"unknown key", `{"extra_key":true}`, "extra_key"},
		{"per-account base_url rejected", `{"base_url":"51.81.184.226:18900"}`, "base_url"},
		{"bad reset mode", `{"auto_reset_mode":"always"}`, "auto_reset_mode"},
		{"reset mode non-string", `{"auto_reset_mode":true}`, "auto_reset_mode"},
		{"bad credits mode", `{"auto_credits_mode":"never"}`, "auto_credits_mode"},
		{"bad threshold dir", `{"auto_reset_threshold_dir":"gt"}`, "auto_reset_threshold_dir"},
		{"days negative", `{"auto_reset_days":-1}`, "auto_reset_days"},
		{"days over 7", `{"auto_reset_days":7.5}`, "auto_reset_days"},
		{"days bad string", `{"auto_reset_days":"3.5"}`, "auto_reset_days"},
		{"days bool", `{"auto_reset_days":false}`, "auto_reset_days"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := validate(tc.raw)
			if len(res.GetErrors()) == 0 || res.GetErrors()[0].GetField() != tc.wantField {
				t.Fatalf("input %s: got errors=%v, want field %q", tc.raw, res.GetErrors(), tc.wantField)
			}
		})
	}
}

func TestPolicySyncZeroAuditAndAutomationRoutes(t *testing.T) {
	h := startAccountHarness(t)
	ctx := context.Background()

	globalSettings := persona.DefaultSettings()
	globalSettings.HubBaseURL = "https://hub.codex.test"
	globalSettings.HubAPIKey = "cxh_adm_policy"
	h.svc.settingsFn = func() *persona.Settings { return globalSettings }

	lh := &listPolicyHost{
		Host: h.svc.host(),
		pages: [][]pluginsdk.AccountSummary{
			{
				{ID: 11, SettingsJSON: `{}`},
				{ID: 12, SettingsJSON: `{}`},
			},
			{
				{ID: 13, SettingsJSON: `{}`},
			},
		},
	}
	h.svc.hostFn = func() pluginsdk.Host { return lh }

	// Pre-bind hub_binding entries in KV so SyncAccountPolicies resolves remote summaries with 0 Host.Account calls!
	h.svc.StoreHubBinding(ctx, 11, 1011, "cxh_ak_11")
	h.svc.StoreHubBinding(ctx, 12, 1012, "cxh_ak_12")
	h.svc.StoreHubBinding(ctx, 13, 1013, "cxh_ak_13")

	mode11Reset := "inherit"
	mode11Credits := "on"
	h.fetchFn = func(_ context.Context, in *pluginv1.ExecutionHTTPRequest) (*pluginv1.ExecutionHTTPResponse, error) {
		switch {
		case strings.HasSuffix(in.GetUrl(), subhubclient.HubSettingsPath) && in.GetMethod() == http.MethodGet:
			return &pluginv1.ExecutionHTTPResponse{
				Status: 200,
				Body: []byte(`{"data":{
					"auto_reset_enabled": true,
					"auto_reset_threshold_dir": "gte",
					"auto_reset_days": 4,
					"auto_credits_enabled": false
				}}`),
			}, nil
		case strings.HasSuffix(in.GetUrl(), subhubclient.HubAccountsSummariesPath) && in.GetMethod() == http.MethodPost:
			body := `{"data":{"by_id":{
				"1011":{"account_id":1011,"auto_reset_mode":"` + mode11Reset + `","auto_credits_mode":"` + mode11Credits + `"},
				"1012":{"account_id":1012,"auto_reset_mode":"off","auto_reset_threshold_dir":"lte","auto_reset_days":1.5,"auto_credits_mode":"inherit"},
				"1013":{"account_id":1013,"auto_reset_mode":"on","auto_reset_threshold_dir":"lte","auto_reset_days":0,"auto_credits_mode":"off"}
			}}}`
			return &pluginv1.ExecutionHTTPResponse{Status: 200, Body: []byte(body)}, nil
		default:
			return &pluginv1.ExecutionHTTPResponse{Status: 404, Body: []byte(`{}`)}, nil
		}
	}

	// 1. GET /automation/defaults
	if unauth := h.DoAs(0, http.MethodGet, AutomationDefaultsPath, nil, nil); unauth.GetStatus() != http.StatusUnauthorized {
		t.Fatalf("unauth defaults status = %d", unauth.GetStatus())
	}
	defResp := h.Do(http.MethodGet, AutomationDefaultsPath, nil, nil)
	if defResp.GetStatus() != http.StatusOK {
		t.Fatalf("defaults status = %d %s", defResp.GetStatus(), defResp.GetBody())
	}
	var gotDef AutomationDefaults
	mustData(t, defResp.GetBody(), &gotDef)
	if !gotDef.AutoResetEnabled || gotDef.AutoResetThresholdDir != "gte" || gotDef.AutoResetDays != 4 || gotDef.AutoCreditsEnabled {
		t.Fatalf("defaults mismatch: %+v", gotDef)
	}

	// Seed Credits and 12 history items (verifying max-10 truncation and newest-first ordering).
	h.svc.StoreCredits(ctx, 11, CreditsSnapshot{HasCredits: true, Balance: "24.80", UpdatedAt: testNow.Unix()})
	for i := 1; i <= 12; i++ {
		h.svc.AppendAutoHistory(ctx, 11, AutoHistoryEntry{
			TS:           testNow.Unix() + int64(i),
			Kind:         HistoryKindResetOK,
			Outcome:      "reset",
			WindowsReset: i,
		})
	}

	// 2. POST /automation/summary lazily syncs policies via ListAccounts (0 Host.Account calls!).
	sumResp := h.Do(http.MethodPost, AutomationSummaryPath, nil, map[string]any{
		"account_ids":     []int64{11, 12, 13, 11, -5},
		"include_history": false,
	})
	if sumResp.GetStatus() != http.StatusOK {
		t.Fatalf("summary status = %d %s", sumResp.GetStatus(), sumResp.GetBody())
	}
	if lh.accountReads != 0 || lh.listCalls == 0 {
		t.Fatalf("expected ListAccounts sync with 0 Host.Account reads, got listCalls=%d accountReads=%d", lh.listCalls, lh.accountReads)
	}
	var sum AutomationSummaryResponse
	mustData(t, sumResp.GetBody(), &sum)

	s11 := sum.Accounts["11"]
	if !s11.Policy.EffectiveAutoReset || s11.Policy.EffectiveThresholdDir != "gte" || s11.Policy.EffectiveDays != 4 || !s11.Policy.EffectiveAutoCredits {
		t.Fatalf("account 11 merged policy mismatch: %+v", s11.Policy)
	}
	if s11.Credits == nil || !s11.Credits.HasCredits || s11.Credits.Balance != "24.80" {
		t.Fatalf("account 11 credits mismatch: %+v", s11.Credits)
	}
	if s11.LastEvent == nil || s11.LastEvent.WindowsReset != 12 || len(s11.History) != 0 {
		t.Fatalf("account 11 last_event/history mismatch (include_history=false): %+v", s11)
	}

	s12 := sum.Accounts["12"]
	if s12.Policy.EffectiveAutoReset || s12.Policy.EffectiveThresholdDir != "lte" || s12.Policy.EffectiveDays != 1.5 || s12.Policy.EffectiveAutoCredits {
		t.Fatalf("account 12 merged policy mismatch: %+v", s12.Policy)
	}

	s13 := sum.Accounts["13"]
	if !s13.Policy.EffectiveAutoReset || s13.Policy.EffectiveThresholdDir != "lte" || s13.Policy.EffectiveDays != 0 ||
		s13.Policy.OverrideDays == nil || *s13.Policy.OverrideDays != 0 || s13.Policy.EffectiveAutoCredits {
		t.Fatalf("account 13 merged policy mismatch (explicit 0 days): %+v", s13.Policy)
	}

	// With include_history=true, returns newest-first capped at 10 items.
	sumWithHist := h.Do(http.MethodPost, AutomationSummaryPath, nil, map[string]any{
		"account_ids":     []int64{11},
		"include_history": true,
	})
	var sumH AutomationSummaryResponse
	mustData(t, sumWithHist.GetBody(), &sumH)
	hist := sumH.Accounts["11"].History
	if len(hist) != 10 || hist[0].WindowsReset != 12 || hist[9].WindowsReset != 3 {
		t.Fatalf("history cap/order mismatch: len=%d hist=%+v", len(hist), hist)
	}

	// EventAccountUpdated with "settings" refreshes policies from codex-hub; EventAccountDeleted cleans KV & memory.
	mode11Reset = "off"
	mode11Credits = "off"
	h.handleEvents(AccountEvent{Type: EventAccountUpdated, AccountID: 11, ChangedFields: []string{"settings"}})
	if pol := h.svc.ResolvePolicy(11); pol.EffectiveAutoReset || pol.EffectiveAutoCredits {
		t.Fatalf("policy not refreshed from codex-hub on account.updated(settings): %+v", pol)
	}

	h.handleEvents(AccountEvent{Type: EventAccountDeleted, AccountID: 11})
	sumAfterDel := h.Do(http.MethodPost, AutomationSummaryPath, nil, map[string]any{
		"account_ids":     []int64{11},
		"include_history": true,
	})
	var sumDel AutomationSummaryResponse
	mustData(t, sumAfterDel.GetBody(), &sumDel)
	if sumDel.Accounts["11"].Credits != nil || sumDel.Accounts["11"].LastEvent != nil || len(sumDel.Accounts["11"].History) != 0 {
		t.Fatalf("deleted account KV caches were not purged: %+v", sumDel.Accounts["11"])
	}

	// Oversized batch returns 400.
	many := make([]int64, manifest.MaxAccountBatch+1)
	for i := range many {
		many[i] = int64(i + 1)
	}
	if bad := h.Do(http.MethodPost, AutomationSummaryPath, nil, map[string]any{"account_ids": many}); bad.GetStatus() != http.StatusBadRequest || !strings.Contains(string(bad.GetBody()), "account_ids") {
		t.Fatalf("oversized batch = %d %s", bad.GetStatus(), bad.GetBody())
	}
}
