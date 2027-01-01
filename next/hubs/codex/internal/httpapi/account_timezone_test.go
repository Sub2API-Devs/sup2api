package httpapi_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/codexprim"
)

func TestTimezoneSettingsAndAccounts(t *testing.T) {
	env := bootHubTestEnv(t)
	admin := loginTestAdmin(t, env)
	ctx := context.Background()
	const proxyURL = "http://198.51.100.9:8080"
	direct, directKey := importTestAccount(t, env, admin, map[string]any{"name": "direct"})
	proxied, _ := importTestAccount(t, env, admin, map[string]any{"name": "proxied", "proxy_url": proxyURL})

	// zones reads an account from its own route and from the list, which must agree.
	zones := func(id int64) string {
		t.Helper()
		const fields = "[timezone,proxy_timezone,effective_timezone]"
		_, _, raw := env.doJSON(t, http.MethodGet, fmt.Sprintf("/api/v1/accounts/%d", id), admin, nil, nil)
		_, _, list := env.doJSON(t, http.MethodGet, "/api/v1/accounts", admin, nil, nil)
		one := gjson.GetBytes(raw, "data."+fields).Raw
		if other := gjson.GetBytes(list, fmt.Sprintf("data.items.#(id==%d).%s", id, fields)).Raw; other != one {
			t.Errorf("account %d: list %s, detail %s", id, other, one)
		}
		return one
	}
	expect := func(step string, id int64, want string) {
		t.Helper()
		if got := zones(id); got != want {
			t.Errorf("%s: account %d = %s, want %s", step, id, got, want)
		}
	}
	patch := func(id int64, tz any) (int, gjson.Result) {
		t.Helper()
		st, _, raw := env.doJSON(t, http.MethodPatch, fmt.Sprintf("/api/v1/accounts/%d", id), admin, nil, map[string]any{"timezone": tz})
		return st, gjson.ParseBytes(raw)
	}

	server := env.eng.ServerTimezone()
	if got := requestSettings(t, env, admin, http.MethodGet, nil); got["timezone"] != "server" || got["server_timezone"] != server {
		t.Errorf("settings = %v", got)
	}
	expect("new", direct, `["proxy","","Etc/UTC"]`)

	got := requestSettings(t, env, admin, http.MethodPut, map[string]any{"timezone": "Asia/Tokyo", "server_timezone": "Mars/Olympus"})
	if got["timezone"] != "Asia/Tokyo" || got["server_timezone"] != server {
		t.Errorf("settings = %v", got)
	}
	expect("the hub zone is no fallback", direct, `["proxy","","Etc/UTC"]`)
	expect("the hub zone is no fallback", proxied, `["proxy","","Etc/UTC"]`)
	for _, tz := range []string{"", "Local", "CST", "UTC+8", "proxy"} {
		st, _, raw := env.doJSON(t, http.MethodPut, "/api/v1/settings", admin, nil, map[string]any{"timezone": tz})
		if msg := gjson.GetBytes(raw, "error.message").Str; st != http.StatusBadRequest || !strings.Contains(msg, "IANA time zone") || !strings.Contains(msg, "时区名") {
			t.Errorf("hub zone %q: %d %s", tz, st, raw)
		}
	}

	if err := env.st.SaveProxyTimezone(ctx, proxied, "America/New_York", codexprim.ProxyFingerprint(proxyURL)); err != nil {
		t.Fatal(err)
	}
	expect("found", proxied, `["proxy","America/New_York","America/New_York"]`)

	// A change of the zone alone keeps the sessions of the account.
	if st, _, raw := env.doJSON(t, http.MethodPost, "/v1/responses", directKey, nil, map[string]any{"model": "gpt-6-sol", "input": "hi"}); st != http.StatusOK {
		t.Fatalf("turn: %d %s", st, raw)
	}
	_, before := env.eng.Simulator().AccountLiveStatus(ctx, direct)
	for _, tc := range []struct{ tz, want string }{
		{"global", `["global","","Asia/Tokyo"]`},
		{" Europe/Berlin ", `["Europe/Berlin","","Europe/Berlin"]`},
		{"UTC", `["UTC","","Etc/UTC"]`},
		{"proxy", `["proxy","","Etc/UTC"]`},
	} {
		st, body := patch(direct, tc.tz)
		if answer := body.Get("data.[timezone,proxy_timezone,effective_timezone]").Raw; st != http.StatusOK || answer != tc.want {
			t.Errorf("PATCH %q = %d %s", tc.tz, st, body.Raw)
		}
		expect("patched", direct, tc.want)
	}
	if _, after := env.eng.Simulator().AccountLiveStatus(ctx, direct); before < 1 || after != before {
		t.Errorf("%d live sessions before the changes, %d after", before, after)
	}
	for _, tz := range []any{"", "server", "Local", "CST", "UTC+8", "Asia/Nowhere", 8} {
		st, body := patch(direct, tz)
		if st != http.StatusBadRequest || !strings.Contains(body.Get("error.message").Str, " / ") {
			t.Errorf("account zone %v: %d %s", tz, st, body.Raw)
		}
	}
	expect("after refused changes", direct, `["proxy","","Etc/UTC"]`)
}
