package httpapi_test

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/httpapi"
)

// requestSettings sends method /api/v1/settings and returns the decoded data object of its 200 answer.
func requestSettings(t *testing.T, env *hubTestEnv, tok, method string, body any) map[string]any {
	t.Helper()
	st, _, raw := env.doJSON(t, method, "/api/v1/settings", tok, nil, body)
	if st != http.StatusOK {
		t.Fatalf("%s /api/v1/settings = %d %s", method, st, raw)
	}
	var envelope struct {
		Data map[string]any `json:"data"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil || envelope.Data == nil {
		t.Fatalf("%s /api/v1/settings body %s: %v", method, raw, err)
	}
	return envelope.Data
}

// TestSettingsFullRoundTrip covers clients that PUT the whole GET answer back, read-only echo fields included.
func TestSettingsFullRoundTrip(t *testing.T) {
	const (
		orig = "Codex CLI"
		ua   = "Codex CLI/0.180.0 (Linux; x86_64) xterm"
	)
	env := bootHubTestEnv(t)
	tok := loginTestAdmin(t, env)
	builtin := requestSettings(t, env, tok, http.MethodGet, nil)

	// The untouched answer is accepted and changes no effective value.
	requestSettings(t, env, tok, http.MethodPut, builtin)
	got := requestSettings(t, env, tok, http.MethodGet, nil)
	for k, want := range builtin {
		if !reflect.DeepEqual(got[k], want) {
			t.Errorf("unmodified round trip changed %s: %v -> %v", k, want, got[k])
		}
	}

	requestSettings(t, env, tok, http.MethodPut, map[string]any{"originator": orig, "user_agent": ua})
	full := requestSettings(t, env, tok, http.MethodGet, nil)

	// One edited field: everything else reads back unchanged.
	edited := maps.Clone(full)
	edited["session_pool_size"] = 7.0
	requestSettings(t, env, tok, http.MethodPut, edited)
	if got = requestSettings(t, env, tok, http.MethodGet, nil); !reflect.DeepEqual(got, edited) {
		t.Fatalf("settings after editing one field = %v, want %v", got, edited)
	}

	// The User-Agent cannot be cleared, under none of its names, and the refused submission changes nothing.
	for _, body := range []map[string]any{{"user_agent": ""}, {"user_agent": " ", "session_pool_size": 9}, {"configured_user_agent": ""}, {"default_user_agent": ""}} {
		st, _, raw := env.doJSON(t, http.MethodPut, "/api/v1/settings", tok, nil, body)
		if msg := gjson.GetBytes(raw, "error.message").Str; st != http.StatusBadRequest || !strings.Contains(msg, "user_agent must not be empty") || !strings.Contains(msg, "不能为空") {
			t.Errorf("PUT %v = %d %s", body, st, raw)
		}
	}
	if got = requestSettings(t, env, tok, http.MethodGet, nil); !reflect.DeepEqual(got, edited) {
		t.Fatalf("settings after refused submissions = %v, want %v", got, edited)
	}

	// A row an older version saved with an empty identity loads as the default one and can still be edited.
	if err := env.st.SaveHubSettings(context.Background(), []byte(`{"originator":"","user_agent":"","session_pool_size":7}`)); err != nil {
		t.Fatal(err)
	}
	if err := httpapi.SyncSettingsFromStore(context.Background(), env.st, env.eng); err != nil {
		t.Fatalf("SyncSettingsFromStore: %v", err)
	}
	old := requestSettings(t, env, tok, http.MethodPut, map[string]any{"turn_pool_size": 3})
	for _, k := range []string{"originator", "user_agent", "configured_originator", "configured_user_agent"} {
		if old[k] != builtin[k] || old[k] == "" {
			t.Errorf("%s of an old row = %v, want %v", k, old[k], builtin[k])
		}
	}
	if old["session_pool_size"] != 7.0 || old["turn_pool_size"] != 3.0 {
		t.Errorf("old row = %v", old)
	}
}
