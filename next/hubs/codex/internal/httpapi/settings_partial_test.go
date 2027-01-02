package httpapi_test

import (
	"net/http"
	"testing"

	"github.com/tidwall/gjson"
)

// A setting a request leaves out keeps its value, after a restart too; both names of a setting change the same one.
func TestPartialSettingsUpdateKeepsTheRest(t *testing.T) {
	env := bootHubTestEnv(t)
	admin := loginTestAdmin(t, env)
	put := func(body map[string]any) gjson.Result {
		t.Helper()
		st, _, raw := env.doJSON(t, http.MethodPut, "/api/v1/settings", admin, nil, body)
		if st != http.StatusOK {
			t.Fatalf("PUT %v: %d %s", body, st, raw)
		}
		return gjson.GetBytes(raw, "data")
	}
	put(map[string]any{
		"originator": "codex-tui", "session_pool_size": 5, "turn_pool_size": 7, "ws_max_connections": 9, "telemetry_enabled": false,
		"encrypted_rectify_enabled": false, "native_websocket_enabled": true, "auto_reset_enabled": true, "auto_reset_threshold_dir": "lte", "auto_reset_days": 2.5,
	})
	got := put(map[string]any{"session_pool_size": 6, "native_websocket": false, "default_originator": ""})
	const fields = "[configured_originator,session_pool_size,turn_pool_size,ws_max_connections,telemetry_enabled,encrypted_rectify_enabled,native_websocket_enabled,auto_reset_enabled,auto_reset_threshold_dir,auto_reset_days]"
	const want = `["Codex Desktop",6,7,9,false,false,false,true,"lte",2.5]`
	if view := got.Get(fields).Raw; view != want {
		t.Errorf("settings %s, want %s", view, want)
	}
	stored, err := env.st.GetHubSettings(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if doc := gjson.ParseBytes(stored); doc.Get("session_pool_size").Int() != 6 || doc.Get("telemetry_enabled").Raw != "false" || doc.Get("native_websocket").Raw != "false" {
		t.Errorf("stored %s", stored)
	}
	if st, _, raw := env.doJSON(t, http.MethodPut, "/api/v1/settings", admin, nil, map[string]any{"session_pool_size": -1}); st != http.StatusBadRequest {
		t.Errorf("a bad value: %d %s", st, raw)
	}
}
