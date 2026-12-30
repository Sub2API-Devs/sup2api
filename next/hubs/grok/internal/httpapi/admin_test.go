package httpapi_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/subhub/crypto"
)

func TestLoginKeysAndSettings(t *testing.T) {
	e := newEnv(t)
	if r := e.want(e.do("GET", "/healthz", "", ""), 200); !r.get("bridge_healthy").Bool() {
		t.Errorf("healthz = %s", r.Body)
	}
	if r := e.want(e.do("GET", "/", "", ""), 200); !strings.Contains(string(r.Body), `<div id="app">`) {
		t.Errorf("console = %s", r.Body)
	}
	e.want(e.do("GET", "/api/v1/accounts", "", ""), 401)
	e.want(e.do("POST", "/api/v1/admin/login", "", `{"username":"admin","password":"wrong"}`), 401)
	session := e.want(e.do("POST", "/api/v1/admin/login", "", `{"username":"admin","password":"`+adminPassword+`"}`), 200).get("data.token").String()
	if r := e.want(e.do("GET", "/api/v1/admin/me", session, ""), 200); r.get("data.username").String() != "admin" {
		t.Errorf("me = %s", r.Body)
	}
	if r := e.want(e.do("GET", "/api/v1/admin/me", e.admin, ""), 200); r.get("data.username").String() != "api-key" || r.get("data.id").Int() != 0 {
		t.Errorf("me with a key = %s", r.Body)
	}
	e.want(e.do("GET", "/api/v1/admin/me", e.importAccount(nil).key, ""), 403)

	created := e.want(e.do("POST", "/api/v1/api-keys", session, `{"name":"second"}`), 201)
	second := created.get("data.api_key").String()
	e.want(e.do("GET", "/api/v1/overview", second, ""), 200)
	if r := e.want(e.do("GET", "/api/v1/api-keys", session, ""), 200); r.get("data.items.#").Int() != 2 || strings.Contains(string(r.Body), second) {
		t.Errorf("keys = %s", r.Body)
	}
	e.want(e.do("DELETE", "/api/v1/api-keys/"+created.get("data.id").String(), session, ""), 200)
	e.want(e.do("GET", "/api/v1/overview", second, ""), 401)

	r := e.want(e.do("GET", "/api/v1/settings", session, ""), 200)
	for path, want := range map[string]string{
		"client_version": "1.0.45", "configured_client_version": "", "default_client_version": "1.0.45",
		"client_identifier": "grok-shell", "user_agent": "grok-shell/1.0.45 (linux; x86_64)", "default_user_agent": "grok-shell/1.0.45 (linux; x86_64)",
		"configured_user_agent": "", "fallback_user_agent": "grok-shell/1.0.45 (linux; x86_64)", "configured_client_identifier": "", "default_client_identifier": "grok-shell",
		"session_pool_size": "4", "session_ttl_minutes": "240", "proactive_refresh_enabled": "true", "request_compression_enabled": "true",
	} {
		if v := r.get("data." + path); !v.Exists() || v.String() != want {
			t.Errorf("setting %s = %q, want %q", path, v.String(), want)
		}
	}
	r = e.want(e.do("PUT", "/api/v1/settings", session, `{"client_version":"1.0.46","session_pool_size":0,"proactive_refresh_enabled":false}`), 200)
	if r.get("data.user_agent").String() != "grok-shell/1.0.46 (linux; x86_64)" || r.get("data.fallback_user_agent").String() != "grok-shell/1.0.46 (linux; x86_64)" ||
		r.get("data.default_user_agent").String() != "grok-shell/1.0.45 (linux; x86_64)" || r.get("data.session_pool_size").Int() != 0 || r.get("data.proactive_refresh_enabled").Bool() {
		t.Errorf("changed settings = %s", r.Body)
	}
	for _, bad := range []string{`{"session_pool_size":65}`, `{"session_ttl_minutes":4}`, `{"session_pool_size":7,"user_agent":"a\nb"}`, `[]`} {
		e.want(e.do("PUT", "/api/v1/settings", session, bad), 400)
	}
	// A refused change must not leave half of itself behind.
	if r := e.do("GET", "/api/v1/settings", session, ""); r.get("data.session_pool_size").Int() != 0 {
		t.Errorf("settings after refused changes = %s", r.Body)
	}
	e.want(e.do("POST", "/api/v1/admin/logout", session, ""), 200)
	e.want(e.do("GET", "/api/v1/admin/me", session, ""), 401)
}

func TestImportListAndEditAccounts(t *testing.T) {
	e := newEnv(t)
	agent := "0a4e7d0c-3f0f-4a53-9d5e-0d1b6a4b9c11"
	acc := e.importAccount(map[string]any{"name": "main", "agent_id": agent, "proxy_url": "", "principal_id": "p-1"})
	path := fmt.Sprintf("/api/v1/accounts/%d", acc.id)
	e.queryMonth(acc.id)

	r := e.want(e.do("GET", path, e.admin, ""), 200)
	for field, want := range map[string]string{
		"plan_type": "SuperGrok", "monthly_limit_cents": "15000", "monthly_used_cents": "1200", "quota_used_percent": "12.5",
		"quota_window_key": "weekly", "agent_id": agent, "status": "active", "has_proxy": "false", "active_sessions": "0",
	} {
		if got := r.get("data." + field).String(); got != want {
			t.Errorf("%s = %q, want %q", field, got, want)
		}
	}
	if strings.Contains(string(r.Body), "rt-1") || strings.Contains(string(r.Body), "at-1") {
		t.Error("the account shows its tokens")
	}

	// The same agent again: refused, or the same account when asked for.
	again := `{"access_token":"at-2","agent_id":"` + agent + `","upsert_by_identity":%t}`
	e.want(e.do("POST", "/api/v1/accounts/import", e.admin, fmt.Sprintf(again, false)), 409)
	r = e.want(e.do("POST", "/api/v1/accounts/import", e.admin, fmt.Sprintf(again, true)), 200)
	if r.get("data.account.id").Int() != acc.id || r.get("data.account_api_key").String() != acc.key {
		t.Errorf("upsert = %s", r.Body)
	}
	// The same login without an agent.
	r = e.want(e.do("POST", "/api/v1/accounts/import", e.admin, `{"access_token":"at-3","user_id":"user-1","email":"owner@example.com","upsert_by_identity":true}`), 200)
	if r.get("data.account.id").Int() != acc.id {
		t.Errorf("upsert by login = %s", r.Body)
	}
	for _, bad := range []string{`{}`, `{"access_token":"a","base_url":"ftp://x"}`, `{"access_token":"a","agent_id":"x"}`, `{"access_token":"a","proxy_url":"nope"}`,
		`{"access_token":"a","account_id":1,"remote_account_id":2}`, `{`,
		`{"access_token":"a","name":"` + strings.Repeat("n", 256) + `"}`, `{"access_token":"a","email":"` + strings.Repeat("e", 256) + `"}`,
		`{"access_token":"a","user_id":"` + strings.Repeat("u", 256) + `"}`, `{"access_token":"a","team_id":"` + strings.Repeat("t", 256) + `"}`,
		`{"access_token":"a","principal_type":"` + strings.Repeat("p", 65) + `"}`} {
		e.want(e.do("POST", "/api/v1/accounts/import", e.admin, bad), 400)
	}

	e.want(e.do("PATCH", path, e.admin, `{"name":"`+strings.Repeat("n", 256)+`"}`), 400)
	// The agent of the official client is a UUID v5; case does not matter.
	r = e.want(e.do("PATCH", path, e.admin, `{"agent_id":"6BA7B812-9DAD-51D1-80B4-00C04FD430C8"}`), 200)
	if r.get("data.agent_id").String() != "6ba7b812-9dad-51d1-80b4-00c04fd430c8" {
		t.Errorf("agent = %s", r.Body)
	}

	// status is an observation: a PATCH cannot set it, and says so by ignoring it.
	r = e.want(e.do("PATCH", path, e.admin, `{"name":"renamed","status":"error","status_reason":"x","client_version":"1.0.50"}`), 200)
	if r.get("data.name").String() != "renamed" || r.get("data.status").String() != "active" || r.get("data.client_version").String() != "1.0.50" {
		t.Errorf("patched = %s", r.Body)
	}
	r = e.want(e.do("PATCH", path, e.admin, `{"proxy_url":"http://user:secret@127.0.0.1:9"}`), 200)
	if !r.get("data.has_proxy").Bool() || strings.Contains(string(r.Body), "secret") {
		t.Errorf("proxy = %s", r.Body)
	}
	r = e.want(e.do("PATCH", path, e.admin, `{"clear_proxy":true,"clear_client_identity":true}`), 200)
	if r.get("data.has_proxy").Bool() || r.get("data.client_version").String() != "" {
		t.Errorf("cleared = %s", r.Body)
	}

	other := e.importAccount(map[string]any{"user_id": "user-2", "email": "second@example.com"})
	e.queryMonth(other.id)
	r = e.want(e.do("GET", "/api/v1/accounts?page_size=1&search=example&status=all", e.admin, ""), 200)
	if r.get("data.total").Int() != 2 || r.get("data.items.#").Int() != 1 || r.get("data.items.0.id").Int() != other.id {
		t.Errorf("list = %s", r.Body)
	}
	if r := e.do("GET", "/api/v1/accounts?plan_type=none", e.admin, ""); r.get("data.total").Int() != 0 {
		t.Errorf("filtered list = %s", r.Body)
	}
	r = e.want(e.do("POST", "/api/v1/accounts/summaries", e.admin,
		fmt.Sprintf(`{"account_ids":[%d,999],"account_api_keys":["%s"]}`, acc.id, other.key)), 200)
	if r.get("data.items.#").Int() != 2 || r.get(fmt.Sprintf("data.by_id.%d.account_id", acc.id)).Int() != acc.id ||
		r.get("data.by_key."+crypto.NormalizeKeyHash(other.key)+".plan").String() != "SuperGrok" || strings.Contains(string(r.Body), "gkh_ak_") {
		t.Errorf("summaries = %s", r.Body)
	}

	// PATCH and DELETE refuse when the caller means another account.
	verify := []string{"X-Grok-Hub-Verify-Key-Hash", crypto.NormalizeKeyHash(other.key)}
	if r := e.do("DELETE", path, e.admin, "", verify...); r.Status/100 != 4 {
		t.Errorf("DELETE with another account's key hash = %d", r.Status)
	}
	if r := e.do("PATCH", path, e.admin, `{"name":"wrong"}`, verify...); r.Status/100 != 4 {
		t.Errorf("PATCH with another account's key hash = %d", r.Status)
	}
	rotated := e.want(e.do("POST", path+"/rotate-key", e.admin, ""), 200).get("data.account_api_key").String()
	if got := e.want(e.do("POST", path+"/reveal-key", e.admin, ""), 200).get("data.account_api_key").String(); got != rotated || rotated == acc.key {
		t.Errorf("revealed key does not match the rotated one")
	}
	e.want(e.do("GET", "/api/v1/account/self", acc.key, ""), 401)
	e.want(e.do("DELETE", path, e.admin, ""), 200)
	e.want(e.do("GET", path, e.admin, ""), 404)
	e.want(e.do("GET", "/api/v1/account/self", rotated, ""), 401)
}

func TestSelfRoutes(t *testing.T) {
	e := newEnv(t)
	acc := e.importAccount(nil)
	e.queryMonth(acc.id)
	r := e.want(e.do("GET", "/api/v1/account/self", acc.key, ""), 200)
	if r.get("data.account_id").Int() != acc.id || r.get("data.plan").String() != "SuperGrok" || strings.Contains(string(r.Body), acc.key) {
		t.Errorf("self = %s", r.Body)
	}
	e.want(e.do("GET", "/api/v1/account/info", acc.key, ""), 200)
	if r := e.want(e.do("PATCH", "/api/v1/account/self", acc.key, `{"name":"mine","status":"error"}`), 200); r.get("data.name").String() != "mine" || r.get("data.status").String() != "active" {
		t.Errorf("patched self = %s", r.Body)
	}
	e.want(e.do("GET", "/api/v1/account/self", e.admin, ""), 403)
	e.want(e.do("GET", "/api/v1/accounts", acc.key, ""), 403)

	r = e.want(e.do("GET", "/api/v1/account/usage", acc.key, ""), 200)
	for field, want := range map[string]string{
		"weekly_status_code": "200", "monthly_status_code": "", "plan": "SuperGrok", "usage_percent": "12.5",
		"monthly_limit_cents": "15000", "used_cents": "1200", "prepaid_balance": "300", "period_type": "weekly",
		"period_end": "2099-01-08T00:00:00Z", "config.creditUsagePercent": "12.5", "billing.used.val": "",
		"plan_type": "SuperGrok", "quota_window_key": "weekly", "monthly_used_cents": "1200", "prepaid_balance_cents": "300",
	} {
		if got := r.get("data." + field).String(); got != want {
			t.Errorf("usage %s = %q, want %q", field, got, want)
		}
	}
	if r.Header.Get("X-Grok-Hub-Plan-Type") != "SuperGrok" || r.Header.Get("X-Grok-Hub-Period-End") != "2099-01-08T00:00:00Z" ||
		r.Header.Get("X-Grok-Hub-Remote-Account-Id") != fmt.Sprint(acc.id) || r.Header.Get("X-Grok-Hub-Token-Expires-At") == "" {
		t.Errorf("usage headers = %v", r.Header)
	}

	// An HTML 403 comes from the exit, not from xAI: it says nothing about the account.
	e.xai.on("/v1/billing", answer(403, "<html><title>blocked</title></html>", "Content-Type", "text/html"))
	e.wantError(e.do("GET", "/api/v1/account/usage", acc.key, ""), http.StatusBadGateway, "proxy_error")
	e.wantError(e.do("POST", fmt.Sprintf("/api/v1/accounts/%d/refresh-usage", acc.id), e.admin, ""), http.StatusBadGateway, "proxy_error")
	if status, _ := e.status(acc.id); status != "active" {
		t.Errorf("status after a proxy error = %s", status)
	}
}

// The console tells "follows the default" from "set" by empty strings, and refuses settings without their numbers: no
// zero value may be left out.
func TestZeroValuesAreSent(t *testing.T) {
	e := newEnv(t)
	wantRaw := func(r reply, want map[string]string) {
		t.Helper()
		for field, raw := range want {
			if got := r.get("data." + field).Raw; got != raw {
				t.Errorf("%s = %q, want %q", field, got, raw)
			}
		}
	}
	settings := map[string]string{
		"session_pool_size": `0`, "session_ttl_minutes": `240`, "proactive_refresh_enabled": `false`, "request_compression_enabled": `false`,
		"configured_client_version": `""`, "configured_client_identifier": `""`, "configured_user_agent": `"custom"`,
		"client_version": `"1.0.45"`, "client_identifier": `"grok-shell"`, "user_agent": `"custom"`,
		"default_client_version": `"1.0.45"`, "default_client_identifier": `"grok-shell"`,
		"default_user_agent": `"grok-shell/1.0.45 (linux; x86_64)"`, "fallback_user_agent": `"grok-shell/1.0.45 (linux; x86_64)"`,
		"default_base_url": `"` + e.xai.URL + `/v1"`,
	}
	wantRaw(e.want(e.do("PUT", "/api/v1/settings", e.admin, `{"session_pool_size":0,"proactive_refresh_enabled":false,"request_compression_enabled":false,"user_agent":"custom"}`), 200), settings)
	wantRaw(e.want(e.do("GET", "/api/v1/settings", e.admin, ""), 200), settings)

	// Accounts show their own settings only, never the ones that apply to them.
	acc := e.importAccount(nil)
	path := fmt.Sprintf("/api/v1/accounts/%d", acc.id)
	own := map[string]string{"base_url": `""`, "client_version": `""`, "client_identifier": `""`, "user_agent": `""`, "active_sessions": `0`}
	wantRaw(e.want(e.do("GET", path, e.admin, ""), 200), own)
	listed := map[string]string{}
	for field, raw := range own {
		listed["items.0."+field] = raw
	}
	wantRaw(e.want(e.do("GET", "/api/v1/accounts", e.admin, ""), 200), listed)

	e.xai.on("/v1/responses", answer(500, `{}`))
	wantRaw(e.want(e.do("POST", path+"/test", e.admin, ``), 200), map[string]string{"ok": `false`, "input_tokens": `0`, "output_text": `""`})
	e.xai.on("/v1/responses", sse(`{"type":"response.created","response":{"id":"r"}}`)) // a 200 that never finishes
	wantRaw(e.want(e.do("POST", path+"/test", e.admin, ``), 200), map[string]string{"ok": `false`})
}

func TestActiveSessionsOfAnAccount(t *testing.T) {
	e := newEnv(t)
	acc := e.importAccount(nil)
	e.want(e.do("POST", "/v1/responses", acc.key, responsesBody), 200)
	if r := e.do("GET", "/api/v1/accounts", e.admin, ""); r.get("data.items.0.active_sessions").Raw != "1" {
		t.Errorf("accounts = %s", r.Body)
	}
}
