package httpapi_test

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"reflect"
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/httpapi"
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
		if k != "configured_originator" && k != "configured_user_agent" && !reflect.DeepEqual(got[k], want) {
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

	// Explicitly cleared identity: the echoed default_* / configured_* values must not restore it.
	cleared := maps.Clone(got)
	cleared["originator"], cleared["user_agent"] = "", ""
	requestSettings(t, env, tok, http.MethodPut, cleared)
	checkCleared := func(when string) {
		t.Helper()
		cur := requestSettings(t, env, tok, http.MethodGet, nil)
		if cur["configured_originator"] != "" || cur["configured_user_agent"] != "" ||
			cur["originator"] != builtin["originator"] || cur["user_agent"] != builtin["user_agent"] ||
			cur["session_pool_size"] != 7.0 {
			t.Fatalf("%s: settings = %v, want the built-in identity and session_pool_size 7", when, cur)
		}
	}
	checkCleared("after clearing")

	if err := httpapi.SyncSettingsFromStore(context.Background(), env.st, env.eng); err != nil {
		t.Fatalf("SyncSettingsFromStore: %v", err)
	}
	checkCleared("after reloading from the store")
}
