package account

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/persona"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	subhubclient "github.com/Sub2API-Devs/sup2api/next/subhub-client"
)

func validateJSON(ctx context.Context, h *accountTestHarness, creds map[string]any) *pluginv1.ValidateCredentialsResponse {
	raw, _ := json.Marshal(creds)
	return h.svc.ValidateAndPushCredentials(ctx, &pluginv1.ValidateCredentialsRequest{AccountType: TypeOAuth, CredentialsJson: string(raw), SettingsJson: "{}"})
}

// The time zone and the online session of an account reach codex-hub when they are submitted, each alone, and are
// never stored here.
func TestHubOnlyFieldsAreSentWhenSubmitted(t *testing.T) {
	h := startAccountHarness(t)
	h.settings.HubAPIKey = "cxh_adm_zone"
	var patches []string
	h.fetchFn = func(_ context.Context, in *pluginv1.ExecutionHTTPRequest) (*pluginv1.ExecutionHTTPResponse, error) {
		if in.GetMethod() == http.MethodPatch {
			patches = append(patches, string(in.GetBody()))
		}
		return &pluginv1.ExecutionHTTPResponse{Status: 200, Body: []byte(`{"data":{"id":7,"account_id":7}}`)}, nil
	}
	const thin = `{"account_api_key":"cxh_ak_7","remote_account_id":7}`
	for name, tc := range map[string]struct {
		submitted map[string]any
		want      string // the update of codex-hub, "" for none
	}{
		"neither":        {nil, ""},
		"time zone":      {map[string]any{"timezone": "Asia/Shanghai"}, `{"timezone":"Asia/Shanghai"}`},
		"proxy":          {map[string]any{"timezone": "proxy"}, `{"timezone":"proxy"}`},
		"global":         {map[string]any{"timezone": "global"}, `{"timezone":"global"}`},
		"session on":     {map[string]any{"telemetry_mode": "on"}, `{"telemetry_mode":"on"}`},
		"session off":    {map[string]any{"telemetry_mode": "off"}, `{"telemetry_mode":"off"}`},
		"session global": {map[string]any{"telemetry_mode": "inherit"}, `{"telemetry_mode":"inherit"}`},
		"with another field": {
			map[string]any{"installation_id": "550e8400-e29b-41d4-a716-446655440000", "timezone": "Etc/UTC"},
			`{"installation_id":"550e8400-e29b-41d4-a716-446655440000","timezone":"Etc/UTC"}`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			patches = nil
			creds := map[string]any{"account_api_key": "cxh_ak_7", "remote_account_id": 7}
			for k, v := range tc.submitted {
				creds[k] = v
			}
			out := validateJSON(t.Context(), h, creds)
			if len(out.GetErrors()) != 0 || strings.Join(patches, "\n") != tc.want {
				t.Errorf("errors %v, sent %q, want %q", out.GetErrors(), patches, tc.want)
			}
			if stored := out.GetNormalizedCredentialsJson(); tc.submitted != nil && stored != thin {
				t.Errorf("stored %s", stored)
			}
		})
	}
}

func TestHubOnlyFieldsRefuseInvalidValues(t *testing.T) {
	h := startAccountHarness(t)
	h.settings.HubAPIKey = "cxh_adm_zone"
	for field, values := range map[string][]any{
		"timezone":       {"", "server", "EST", "Mars/Base", "asia", 8, nil},
		"telemetry_mode": {"", "yes", true, nil},
	} {
		for _, v := range values {
			out := validateJSON(t.Context(), h, map[string]any{"account_api_key": "cxh_ak_7", field: v})
			if errs := out.GetErrors(); len(errs) != 1 || errs[0].GetField() != field {
				t.Errorf("%s %#v: errors %v", field, v, errs)
			}
		}
	}
	if len(h.fetches) != 0 {
		t.Errorf("%d requests to codex-hub", len(h.fetches))
	}
}

func TestAccountRemoteShowsHubOnlyFields(t *testing.T) {
	const fields = `"timezone":"proxy","effective_timezone":"Etc/UTC","proxy_timezone":"","has_proxy":true,"telemetry_mode":"off"`
	for hub, want := range map[string]string{
		fields:                 `{"timezone":"proxy","effective_timezone":"Etc/UTC","has_proxy":true,"telemetry_mode":"off"}`,
		`"email":"a@test.dev"`: `{}`, // an older codex-hub
	} {
		h := startAccountHarness(t)
		h.settings.HubAPIKey = "cxh_adm_zone"
		h.sdk.Host.Accounts = map[int64]*pluginv1.Account{
			7: {Id: 7, Platform: "openai", Type: TypeOAuth, CredentialsJson: `{"account_api_key":"cxh_ak_7","remote_account_id":70}`, SettingsJson: `{}`},
		}
		h.fetchFn = func(context.Context, *pluginv1.ExecutionHTTPRequest) (*pluginv1.ExecutionHTTPResponse, error) {
			return &pluginv1.ExecutionHTTPResponse{Status: 200, Body: []byte(`{"data":{"id":70,` + hub + `}}`)}, nil
		}
		r := h.Do(http.MethodPost, AccountRemotePath, nil, map[string]any{"account_id": 7})
		var out AccountRemoteResponse
		mustData(t, r.GetBody(), &out)
		if out.Account == nil {
			t.Fatalf("%s", r.GetBody())
		}
		if got, _ := json.Marshal(out.Account.HubAccountSettings); string(got) != want {
			t.Errorf("shown %s, want %s", got, want)
		}
	}
}

// The global time zone is shown and sent like the other settings; a codex-hub without it is not sent one it was not
// asked to set.
func TestGlobalTimezone(t *testing.T) {
	const hub = `"session_pool_size":9,"telemetry_enabled":true`
	for name, tc := range map[string]struct {
		hub       string
		submitted map[string]any
		want      string // the time zone sent
	}{
		"set":                     {hub + `,"timezone":"server","server_timezone":"Europe/Berlin"`, map[string]any{"timezone": "Asia/Shanghai"}, "Asia/Shanghai"},
		"another setting":         {hub + `,"timezone":"Asia/Tokyo"`, map[string]any{"ws_max_connections": 3}, "Asia/Tokyo"},
		"another, an older hub":   {hub, map[string]any{"ws_max_connections": 3}, ""},
		"time zone, an older hub": {hub, map[string]any{"timezone": "server"}, "server"}, // refused there, not dropped here
	} {
		t.Run(name, func(t *testing.T) {
			h := startAccountHarness(t)
			h.settings.HubAPIKey = "cxh_adm_zone"
			var sent gjson.Result
			h.fetchFn = func(_ context.Context, in *pluginv1.ExecutionHTTPRequest) (*pluginv1.ExecutionHTTPResponse, error) {
				if in.GetMethod() == http.MethodPut && strings.HasSuffix(in.GetUrl(), subhubclient.HubSettingsPath) {
					sent = gjson.ParseBytes(in.GetBody())
				}
				return &pluginv1.ExecutionHTTPResponse{Status: 200, Body: []byte(`{"data":{` + tc.hub + `}}`)}, nil
			}
			shown := gjson.ParseBytes(h.Do(http.MethodGet, HubSettingsRoutePath, nil, nil).GetBody()).Get("data")
			reported := gjson.Parse("{" + tc.hub + "}")
			if shown.Get("settings.timezone").Raw != reported.Get("timezone").Raw || shown.Get("server_timezone").Raw != reported.Get("server_timezone").Raw {
				t.Errorf("shown %s", shown.Raw)
			}
			r := h.Do(http.MethodPut, HubSettingsRoutePath, nil, tc.submitted)
			if r.GetStatus() != http.StatusOK || sent.Get("timezone").Str != tc.want || sent.Get("timezone").Exists() != (tc.want != "") {
				t.Errorf("%d %s, sent %s", r.GetStatus(), r.GetBody(), sent.Raw)
			}
			if sent.Get("session_pool_size").Int() != 9 || !sent.Get("telemetry_enabled").Bool() || sent.Get("server_timezone").Exists() {
				t.Errorf("sent %s", sent.Raw)
			}
		})
	}
	for _, bad := range []string{`""`, `"proxy"`, `"global"`, `"Mars/Base"`, `8`} {
		_, _, err := persona.ParseSubmittedSettings([]byte(`{"timezone":` + bad + `}`))
		if err == nil || !strings.Contains(err.Error(), "timezone") {
			t.Errorf("%s: %v", bad, err)
		}
	}
}
