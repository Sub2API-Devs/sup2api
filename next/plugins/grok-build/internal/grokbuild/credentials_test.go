package grokbuild

import (
	"strings"
	"testing"

	"github.com/tidwall/gjson"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
)

const (
	getSelf   = "GET /api/v1/account/self"
	patchSelf = "PATCH /api/v1/account/self"
	importAcc = "POST /api/v1/accounts/import"
	selfData  = `{"id":12,"email":"dev@example.com","agent_id":"11111111-1111-4111-8111-111111111111","base_url":"","access_token":"never-shown"}`
	imported  = `{"account":{"id":12,"email":"dev@example.com"},"account_api_key":"gkh_ak_test_account_key"}`
)

func TestValidateStoresKeyAndIDAlone(t *testing.T) {
	h := start(t, nil)
	h.hub.on(getSelf, ok(selfData))
	h.hub.on(patchSelf, ok(selfData))
	out := h.validate(`{"account_api_key":" gkh_ak_test_account_key ","email":"x@example.com","access_token":"old"}`,
		`{"base_url":"https://api.x.ai/v1/","client_version":"","client_identifier":"","user_agent":""}`)
	if len(out.GetErrors()) != 0 {
		t.Fatal(out.GetErrors())
	}
	wantJSON(t, []byte(out.GetNormalizedCredentialsJson()), thinCreds)
	wantJSON(t, []byte(out.GetNormalizedSettingsJson()), `{}`)
	call := h.hub.last(patchSelf)
	wantJSON(t, call.GetBody(), `{"base_url":"https://api.x.ai/v1","client_version":"","client_identifier":"","user_agent":"","clear_client_identity":true}`)
	if got := call.GetHeaders()["Authorization"]; got != "Bearer "+testAcctKey {
		t.Errorf("authorization = %q", got)
	}
	// Thin credentials stay as they are.
	if out := h.validate(thinCreds, `{}`); out.GetNormalizedCredentialsJson() != "" || out.GetNormalizedSettingsJson() != "" || len(out.GetErrors()) != 0 {
		t.Fatalf("thin = %v", out)
	}
}

// A form says nothing about the account's proxy, so saving it must not hand the tokens to the hub.
func TestValidateDoesNotImportLegacyTokens(t *testing.T) {
	h := start(t, nil)
	for _, settings := range []string{`{}`, `{"client_version":"1.0.45"}`} {
		out := h.validate(legacyCreds, settings)
		if len(out.GetErrors()) != 1 || out.GetErrors()[0].GetField() != keyField || out.GetErrors()[0].GetCode() != "legacy_import_required" ||
			!strings.Contains(out.GetErrors()[0].GetMessage(), "一键导入至 Grok Hub") {
			t.Fatalf("errors = %v", out.GetErrors())
		}
	}
	if calls := h.hub.names(); len(calls) != 0 {
		t.Errorf("the hub was called: %v", calls)
	}
}

func TestImportFailureKeepsTheTokensSecret(t *testing.T) {
	h := start(t, nil)
	h.account(7, legacyCreds, `{}`)
	h.hub.on(importAcc, hubReply{status: 400, body: `{"error":{"code":"invalid_request","message":"bad token xai-refresh"}}`})
	resp := h.post("/account/import-legacy", "", map[string]any{"account_id": 7})
	wantStatus(t, resp, 502, "hub_import_failed")
	if strings.Contains(string(resp.GetBody()), "xai-refresh") {
		t.Errorf("answer = %s", resp.GetBody())
	}
}

func TestValidateRefuses(t *testing.T) {
	h := start(t, nil)
	h.hub.on(getSelf, ok(selfData))
	check := func(h *harness, name, creds, settings, field, code string) {
		t.Helper()
		out := h.validate(creds, settings)
		if len(out.GetErrors()) != 1 || out.GetErrors()[0].GetField() != field || out.GetErrors()[0].GetCode() != code {
			t.Errorf("%s: errors = %v, want %s %s", name, out.GetErrors(), field, code)
		}
	}
	check(h, "empty", `{}`, `{}`, keyField, "required")
	check(h, "management key", `{"account_api_key":"gkh_adm_x"}`, `{}`, keyField, "wrong_key_kind")
	check(h, "another account", `{"account_api_key":"gkh_ak_x","remote_account_id":99}`, `{}`, remoteIDField, "account_mismatch")
	check(h, "agent id", `{"account_api_key":"gkh_ak_x","agent_id":"no"}`, `{}`, agentIDField, "pattern")
	check(h, "unknown", `{"account_api_key":"gkh_ak_x","nope":"1"}`, `{}`, "nope", "unknown")
	check(h, "expiry", `{"access_token":"a","expires_at":1.5}`, `{}`, "expires_at", "pattern")
	check(h, "number", `{"account_api_key":5}`, `{}`, keyField, "pattern")
	h.hub.on(getSelf, refused(401, "invalid_api_key"))
	check(h, "rejected key", `{"account_api_key":"gkh_ak_x"}`, `{}`, keyField, "invalid_account_key")

	off := start(t, map[string]any{})
	check(off, "legacy without a hub", legacyCreds, `{}`, keyField, "legacy_import_required")
	check(off, "parameters without a hub", `{"account_api_key":"gkh_ak_x","user_agent":"a"}`, `{}`, keyField, "hub_not_configured")
	if out := off.validate(thinCreds, `{}`); len(out.GetErrors()) != 0 {
		t.Errorf("thin without a hub: %v", out.GetErrors())
	}
}

func TestImportLegacyRoute(t *testing.T) {
	h := start(t, nil)
	h.hub.on(importAcc, ok(imported))
	acc := h.account(7, `{"access_token":"xai-access"}`, `{"base_url":"https://api.x.ai/v1","user_agent":""}`)
	acc.Proxy = &pluginv1.AccountProxy{Protocol: "socks5", Host: "10.0.0.1", Port: 1080, Username: "u", Password: "p"}
	wantJSON(t, []byte(data(t, h.post("/account/import-legacy", "", map[string]any{"account_id": 7})).Raw), `{"account_api_key":"gkh_ak_test_account_key","remote_account_id":12}`)
	sent := gjson.ParseBytes(h.hub.last(importAcc).GetBody())
	for path, want := range map[string]string{
		"name": "acct", "proxy_url": "socks5://u:p@10.0.0.1:1080", "auth_type": TypeOAuth,
		// The id requests had before the import.
		"agent_id": accountAgentID(7), "base_url": "https://api.x.ai/v1",
	} {
		if got := sent.Get(path).String(); got != want {
			t.Errorf("%s = %q, want %q", path, got, want)
		}
	}
	if sent.Get("user_agent").Exists() || !isUUID(accountAgentID(7)) {
		t.Errorf("sent = %s", sent.Raw)
	}
	// The account is bound only once it was saved.
	if _, found, err := h.p.hub.Bindings.Load(t.Context(), 7); found || err != nil {
		t.Errorf("binding before the save: %v %v", found, err)
	}

	acc.Proxy = &pluginv1.AccountProxy{Protocol: "http"}
	wantStatus(t, h.post("/account/import-legacy", "", map[string]any{"account_id": 7}), 400, "invalid_proxy")
	acc.Proxy = nil
	data(t, h.post("/account/import-legacy", "", map[string]any{"account_id": 7}))
	if !gjson.GetBytes(h.hub.last(importAcc).GetBody(), "clear_proxy").Bool() {
		t.Error("an account without a proxy must be imported without one")
	}
}

func TestImportLegacyLeavesTheDefaultsToTheHub(t *testing.T) {
	h := start(t, nil)
	h.hub.on(importAcc, ok(imported))
	h.account(7, `{"access_token":"xai-access","client_identifier":"grok-shell"}`, `{"base_url":"https://cli-chat-proxy.grok.com/v1/","client_version":"1.0.45"}`)
	h.account(8, `{"access_token":"xai-access","agent_id":"6BA7B812-9DAD-51D1-80B4-00C04FD430C8"}`, `{"base_url":"https://api.x.ai/v1","client_version":"1.0.44","client_identifier":"mine"}`)
	data(t, h.post("/account/import-legacy", "", map[string]any{"account_id": 7}))
	sent := gjson.ParseBytes(h.hub.last(importAcc).GetBody())
	for _, k := range []string{"base_url", "client_version", "client_identifier"} {
		if sent.Get(k).Exists() {
			t.Errorf("the default %s was sent: %s", k, sent.Raw)
		}
	}
	data(t, h.post("/account/import-legacy", "", map[string]any{"account_id": 8}))
	sent = gjson.ParseBytes(h.hub.last(importAcc).GetBody())
	if sent.Get("base_url").Str != "https://api.x.ai/v1" || sent.Get("client_version").Str != "1.0.44" || sent.Get("client_identifier").Str != "mine" ||
		sent.Get("agent_id").Str != "6ba7b812-9dad-51d1-80b4-00c04fd430c8" {
		t.Errorf("sent = %s", sent.Raw)
	}
}

func TestIsUUID(t *testing.T) {
	for id, want := range map[string]bool{
		"11111111-1111-4111-8111-111111111111": true, "6ba7b812-9dad-51d1-80b4-00c04fd430c8": true, "019b0000-0000-7000-8000-000000000000": true,
		"": false, "00000000-0000-0000-0000-000000000000": false, "6ba7b812-9dad-51d1-00b4-00c04fd430c8": false, "6ba7b8129dad51d180b400c04fd430c8": false,
	} {
		if isUUID(id) != want {
			t.Errorf("isUUID(%q) = %v", id, !want)
		}
	}
}

func TestImportLegacyRouteOtherAccounts(t *testing.T) {
	h := start(t, nil)
	h.hub.on(getSelf, ok(selfData))
	h.account(7, thinCreds, `{}`)
	h.account(8, `{"email":"x@example.com"}`, `{}`)
	h.account(9, legacyCreds, `{}`)
	h.Host.AccountScope = func(_ int64, _ string, ids []int64) (bool, []int64, error) {
		var out []int64
		for _, id := range ids {
			if id != 9 {
				out = append(out, id)
			}
		}
		return false, out, nil
	}
	wantJSON(t, []byte(data(t, h.post("/account/import-legacy", "", map[string]any{"account_id": 7})).Raw), `{"account_api_key":"gkh_ak_test_account_key","remote_account_id":12}`)
	wantStatus(t, h.post("/account/import-legacy", "", map[string]any{"account_id": 8}), 400, "no_credentials")
	wantStatus(t, h.post("/account/import-legacy", "", map[string]any{"account_id": 9}), 404, "not_found")
	wantStatus(t, h.post("/account/import-legacy", "", map[string]any{"account_id": 10}), 404, "account_not_found")
}

func TestAccountRemote(t *testing.T) {
	h := start(t, nil)
	h.hub.on(getSelf, ok(selfData), refused(503, "upstream_unavailable"))
	h.account(7, thinCreds, `{}`)
	h.account(8, legacyCreds, `{}`)
	got := data(t, h.post("/account/remote", "", map[string]any{"account_id": 7}))
	if !got.Get("reachable").Bool() || got.Get("account.agent_id").Str != testAgentID || strings.Contains(got.Raw, "never-shown") {
		t.Fatalf("remote = %s", got.Raw)
	}
	if got := data(t, h.post("/account/remote", "", map[string]any{"account_id": 7})); got.Get("reachable").Bool() || got.Get("warning").Str == "" {
		t.Fatalf("remote = %s", got.Raw)
	}
	if got := data(t, h.post("/account/remote", "", map[string]any{"account_id": 8})); got.Get("migrated").Bool() {
		t.Fatalf("remote = %s", got.Raw)
	}
}
