package grokbuild

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/tidwall/gjson"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

const (
	getSettings = "GET /api/v1/settings"
	putSettings = "PUT /api/v1/settings"
	hubSettings = `{"default_base_url":"","client_version":"1.0.45","client_identifier":"grok-shell","user_agent":"","session_pool_size":4,"session_ttl_minutes":240,"proactive_refresh_enabled":true,"require_proxy":true,"web_sso_enabled":false,"fallback_user_agent":"x"}`
	connection  = `"hub_base_url":"https://hub.grok.test/","hub_api_key":"gkh_adm_test_management_key"`
)

func fieldCode(err error, field string) string {
	fe, _ := pluginsdk.AsFieldErrors(err)
	for _, e := range fe {
		if e.GetField() == field {
			return e.GetCode()
		}
	}
	return ""
}

func TestValidateSettingsStoresTheConnectionAlone(t *testing.T) {
	h := start(t, nil)
	h.hub.on(getSettings, ok(hubSettings))
	h.hub.on(putSettings, ok(hubSettings))
	out, err := h.p.ValidateSettings(context.Background(), pluginsdk.Config{
		JSON: json.RawMessage(`{` + connection + `,"client_version":" 1.0.46 ","session_pool_size":0}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	wantJSON(t, out, `{"hub_base_url":"https://hub.grok.test","hub_api_key":"gkh_adm_test_management_key"}`)
	// What was not submitted keeps the hub's value.
	wantJSON(t, h.hub.last(putSettings).GetBody(), `{"default_base_url":"","client_version":"1.0.46","client_identifier":"grok-shell","user_agent":"","session_pool_size":0,"session_ttl_minutes":240,"proactive_refresh_enabled":true,"require_proxy":true,"web_sso_enabled":false}`)
}

// grok-hub answers the identity in effect next to the configured one. Changing
// another setting must not save the defaults as fixed values.
func TestSavingKeepsAnIdentityThatFollowsTheDefaults(t *testing.T) {
	const answer = `{"default_base_url":"https://api.x.ai/v1","session_pool_size":4,"session_ttl_minutes":240,"proactive_refresh_enabled":true,
		"client_version":"1.0.45","client_identifier":"grok-shell","user_agent":"grok-shell/1.0.45 (linux; x86_64)",
		"configured_client_version":"","configured_client_identifier":"","configured_user_agent":%q}`
	const sent = `{"default_base_url":"https://api.x.ai/v1","client_version":"","client_identifier":"","user_agent":%q,"session_pool_size":8,"session_ttl_minutes":240,"proactive_refresh_enabled":true,"require_proxy":false,"web_sso_enabled":false}`
	for _, userAgent := range []string{"", "custom/1"} {
		h := start(t, nil)
		h.hub.on(getSettings, ok(fmt.Sprintf(answer, userAgent)))
		h.hub.on(putSettings, ok(fmt.Sprintf(answer, userAgent)))
		if _, err := h.p.ValidateSettings(t.Context(), pluginsdk.Config{JSON: json.RawMessage(`{` + connection + `,"session_pool_size":8}`)}); err != nil {
			t.Fatal(err)
		}
		wantJSON(t, h.hub.last(putSettings).GetBody(), fmt.Sprintf(sent, userAgent))

		h.hub.on(putSettings, ok(fmt.Sprintf(answer, userAgent)))
		saved := data(t, h.Do("PUT", hubSettingsRoute, nil, map[string]any{"session_pool_size": 8}))
		wantJSON(t, h.hub.last(putSettings).GetBody(), fmt.Sprintf(sent, userAgent))
		shown := data(t, h.Do("GET", hubSettingsRoute, nil, nil))
		for _, got := range []gjson.Result{saved, shown} {
			if got.Get("settings.client_version").Str != "" || got.Get("settings.client_identifier").Str != "" || got.Get("settings.user_agent").Str != userAgent {
				t.Errorf("settings = %s", got.Raw)
			}
		}
	}
}

func TestValidateSettingsRefuses(t *testing.T) {
	h := start(t, nil)
	h.hub.on(getSettings, hubReply{err: status.Error(codes.PermissionDenied, "host is not in ui.settings.upstreamFields")})
	for name, tc := range map[string]struct{ in, field, code string }{
		"address":         {`{"hub_base_url":"ftp://x"}`, "hub_base_url", "invalid_url"},
		"account key":     {`{"hub_api_key":"gkh_ak_x"}`, "hub_api_key", "wrong_key_kind"},
		"key with space":  {`{"hub_api_key":"a b"}`, "hub_api_key", "pattern"},
		"pool size":       {`{"session_pool_size":65}`, "session_pool_size", "maximum"},
		"unknown":         {`{"nope":1}`, "nope", "unknown"},
		"control":         {`{"user_agent":"a\nb"}`, "user_agent", "pattern"},
		"unsaved address": {`{"hub_base_url":"https://new.test","hub_api_key":"gkh_adm_x","client_version":"1"}`, "hub_base_url", "hub_url_not_saved"},
	} {
		_, err := h.p.ValidateSettings(context.Background(), pluginsdk.Config{JSON: json.RawMessage(tc.in)})
		if got := fieldCode(err, tc.field); got != tc.code {
			t.Errorf("%s: %s = %q (%v), want %q", name, tc.field, got, err, tc.code)
		}
	}
}

// Settings stored before 0.4.0 are accepted and never reach the hub by
// themselves.
func TestConfigureOnlyReads(t *testing.T) {
	h := start(t, map[string]any{"client_version": "1.0.45", "user_agent": "", "session_pool_size": 4, "session_ttl_minutes": 240})
	if calls := h.hub.names(); len(calls) != 0 {
		t.Fatalf("calls = %v", calls)
	}
	if out := data(t, h.Do("GET", hubSettingsRoute, nil, nil)); out.Raw != `{"configured":false,"reachable":false}` {
		t.Fatalf("settings = %s", out.Raw)
	}
	wantStatus(t, h.Do("PUT", hubSettingsRoute, nil, map[string]any{"client_version": "1"}), 400, "hub_not_configured")
}

func TestHubSettingsRoutes(t *testing.T) {
	h := start(t, nil)
	h.hub.on(getSettings, ok(hubSettings))
	h.hub.on(putSettings, refused(400, "invalid_request"))
	got := data(t, h.Do("GET", hubSettingsRoute, nil, nil))
	if !got.Get("reachable").Bool() || got.Get("settings.session_ttl_minutes").Int() != 240 || got.Get("settings.fallback_user_agent").Exists() {
		t.Fatalf("settings = %s", got.Raw)
	}
	wantStatus(t, h.Do("PUT", hubSettingsRoute, nil, map[string]any{"client_version": "2"}), 400, "invalid_request")
	wantStatus(t, h.Do("PUT", hubSettingsRoute, nil, map[string]any{"session_ttl_minutes": 1}), 400, "invalid_argument")
	h.hub.on(putSettings, hubReply{status: 200, body: `{"code":0}`})
	if got := data(t, h.Do("PUT", hubSettingsRoute, nil, map[string]any{"client_version": "2"})); got.Get("settings.client_version").Str != "2" {
		t.Fatalf("settings = %s", got.Raw)
	}
	// The page shows what the hub has now, also when another node or the hub's
	// own console changed it, and not what was read or saved here before.
	for _, version := range []string{"3", "4"} {
		h.hub.on(getSettings, ok(strings.Replace(hubSettings, "1.0.45", version, 1)))
		if got := data(t, h.Do("GET", hubSettingsRoute, nil, nil)); !got.Get("reachable").Bool() || got.Get("settings.client_version").Str != version {
			t.Fatalf("settings = %s", got.Raw)
		}
	}
	h.hub.on(getSettings, refused(503, "service_unavailable"))
	if got := data(t, h.Do("GET", hubSettingsRoute, nil, nil)); got.Get("reachable").Bool() || got.Get("settings").Exists() || got.Get("warning").Str == "" {
		t.Fatalf("settings of a hub that is down = %s", got.Raw)
	}
}

func TestHubSettingsOfAnotherService(t *testing.T) {
	h := start(t, nil)
	h.hub.on(getSettings, hubReply{status: 200, body: `{"hello":"world"}`})
	got := data(t, h.Do("GET", hubSettingsRoute, nil, nil))
	if got.Get("reachable").Bool() || !got.Get("configured").Bool() || got.Get("warning").Str == "" {
		t.Fatalf("settings = %s", got.Raw)
	}
}

func TestHubTest(t *testing.T) {
	h := start(t, nil)
	h.hub.on("GET /healthz", hubReply{status: 200, body: `{"status":"ok","bridge_healthy":true}`})
	h.hub.on("GET /api/v1/overview", ok(`{"total_accounts":3,"active":2,"active_sessions":0}`))
	got := data(t, h.post("/hub/test", "", map[string]any{}))
	if !got.Get("auth_ok").Bool() || got.Get("total_accounts").Int() != 3 || got.Get("active_accounts").Int() != 2 {
		t.Fatalf("test = %s", got.Raw)
	}
	h.hub.on("GET /healthz", hubReply{status: 200, body: `{"status":"ok"}`})
	data(t, h.post("/hub/test", "", map[string]any{})) // the overview tells
	wantStatus(t, h.post("/hub/test", "", map[string]any{"hub_api_key": ""}), 502, "not_a_hub")
}

func TestRoutesNeedAUser(t *testing.T) {
	h := start(t, nil)
	for _, r := range gjson.GetBytes(readManifest(t), "routes").Array() {
		if resp := h.DoAs(0, r.Get("method").Str, r.Get("path").Str, nil, nil); resp.GetStatus() != 401 {
			t.Errorf("%s = %d", r.Get("path").Str, resp.GetStatus())
		}
	}
}
