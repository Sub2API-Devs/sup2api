package codex

import (
	"context"
	"encoding/json"
	"maps"
	"testing"

	"github.com/tidwall/gjson"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
)

// legacyCreds are credentials as 0.2.5 stored them (both logins wrote the
// same fields): no installation_id and no client headers of the account's
// own.
func legacyCreds(t *testing.T) string {
	t.Helper()
	b, _ := json.Marshal(map[string]any{
		"access_token": "at-legacy", "refresh_token": "rt-legacy", "id_token": idToken("me@example.com", "acct-legacy", "plus"),
		"expires_at": 1800003600, "email": "me@example.com", "plan_type": "plus", "chatgpt_account_id": "acct-legacy",
	})
	return string(b)
}

// An account authorized by 0.2.5 works on 0.3.0 as it is stored, for both
// account types: it validates, it is relayed and it renews, and its
// installation_id (none stored) is the one derived from the account id.
func TestLegacyCredentialsWork(t *testing.T) {
	ctx := context.Background()
	raw := legacyCreds(t)
	for _, typ := range accountTypes {
		// ValidateCredentials (an edit that resubmits them) accepts them and
		// adds an installation_id, every other field as stored.
		h := startPlugin(t, newTestPlugin(DefaultEndpoints))
		v, err := h.Platform.ValidateCredentials(ctx, &pluginv1.ValidateCredentialsRequest{AccountType: typ, CredentialsJson: raw})
		if err != nil || len(v.GetErrors()) != 0 {
			t.Fatalf("%s: validate = %v %v", typ, v, err)
		}
		var stored, normalized map[string]any
		mustJSON(t, []byte(raw), &stored)
		mustJSON(t, []byte(v.GetNormalizedCredentialsJson()), &normalized)
		inst, _ := normalized["installation_id"].(string)
		delete(normalized, "installation_id")
		if !isUUIDv4(inst) || !maps.Equal(normalized, stored) {
			t.Fatalf("%s: normalized = %s", typ, v.GetNormalizedCredentialsJson())
		}

		// Execute: the stored tokens go out, under the derived installation_id.
		hx := startExecuting(t, DefaultEndpoints)
		in := execRequest(typ, ProtocolResponses, `{"model":"gpt-6-sol","input":"hi","prompt_cache_key":"conv-1"}`)
		in.Account = account(typ, raw)
		r := relayed(t, hx, in)
		if r.GetHeaders()["authorization"] != "Bearer at-legacy" || r.GetHeaders()["chatgpt-account-id"] != "acct-legacy" ||
			gjson.GetBytes(r.GetBody(), "client_metadata.x-codex-installation-id").Str != installationID(in.Account.Id) {
			t.Fatalf("%s: relayed %v %s", typ, r.GetHeaders(), r.GetBody())
		}

		// BuildRefreshRequest renews with the stored refresh token and the
		// Codex CLI's public client, as 0.2.5 did.
		br, err := h.Platform.BuildRefreshRequest(ctx, &pluginv1.BuildRefreshRequestRequest{Account: account(typ, raw),
			Reason: pluginv1.BuildRefreshRequestRequest_REASON_SCHEDULED})
		if err != nil {
			t.Fatalf("%s: refresh: %v", typ, err)
		}
		var body map[string]string
		mustJSON(t, []byte(br.GetBodyJson()), &body)
		if body["refresh_token"] != "rt-legacy" || body["client_id"] != CodexClientID || body["grant_type"] != "refresh_token" {
			t.Fatalf("%s: refresh body = %v", typ, body)
		}
	}
}

// The first refresh of a 0.2.5 account saves the installation_id it is
// already relayed under (legacyInstallationID), so the upgrade to the new
// format changes nothing the upstream sees; an account that has one keeps it.
func TestRefreshSavesLegacyInstallationID(t *testing.T) {
	ctx := context.Background()
	h := startPlugin(t, newTestPlugin(DefaultEndpoints))
	parse := func(acc *pluginv1.Account) map[string]any {
		t.Helper()
		r, err := h.Platform.ParseRefreshResponse(ctx, &pluginv1.ParseRefreshResponseRequest{
			Account: acc, Status: 200, Body: []byte(`{"access_token":"at-new","expires_in":3600}`)})
		if err != nil || r.GetErrorType() != pluginv1.RefreshResult_ERROR_TYPE_UNSPECIFIED {
			t.Fatalf("parse = %v %v", r, err)
		}
		var patch map[string]any
		mustJSON(t, []byte(r.GetCredentialsPatchJson()), &patch)
		return patch
	}
	legacy := account(TypeDevice, legacyCreds(t))
	saved := parse(legacy)["installation_id"]
	if saved != installationID(legacy.Id) {
		t.Fatalf("saved installation_id = %v, want %s", saved, installationID(legacy.Id))
	}

	// Relaying the upgraded credentials is byte for byte what the legacy
	// ones were relayed as.
	hx := startExecuting(t, DefaultEndpoints)
	body := `{"model":"gpt-6-sol","input":"hi","prompt_cache_key":"conv-1"}`
	before := execRequest(TypeDevice, ProtocolResponses, body)
	before.Account = legacy
	var upgraded map[string]any
	mustJSON(t, []byte(legacy.GetCredentialsJson()), &upgraded)
	upgraded["installation_id"] = saved
	ub, _ := json.Marshal(upgraded)
	after := execRequest(TypeDevice, ProtocolResponses, body)
	after.Account = account(TypeDevice, string(ub))
	rb, ra := relayed(t, hx, before), relayed(t, hx, after)
	if !maps.Equal(rb.GetHeaders(), ra.GetHeaders()) || string(rb.GetBody()) != string(ra.GetBody()) {
		t.Fatalf("upgrade changed the request:\n%v %s\n%v %s", rb.GetHeaders(), rb.GetBody(), ra.GetHeaders(), ra.GetBody())
	}

	// Credentials with their own installation_id: the refresh leaves it.
	own := account(TypeOAuth, `{"access_token":"at","refresh_token":"rt","installation_id":"550e8400-e29b-41d4-a716-446655440000"}`)
	if _, ok := parse(own)["installation_id"]; ok {
		t.Fatal("refresh rewrote an installation_id the account has")
	}
}
