package account

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/persona"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	subhubclient "github.com/Sub2API-Devs/sup2api/next/subhub-client"
)

type parityListHost struct {
	pluginsdk.Host
	accounts []pluginsdk.AccountSummary
}

func (h *parityListHost) ListAccounts(context.Context, pluginsdk.AccountQuery) ([]pluginsdk.AccountSummary, string, error) {
	return h.accounts, "", nil
}

func TestDefaultAgentProxyTicketCredentialsAndTwoWaySync(t *testing.T) {
	h := startAccountHarness(t)
	ctx := context.Background()
	h.settings.HubAPIKey = "cxh_adm_parity"

	// 1. GET /agent/default returns resolved default UA & Originator, and reflects settings overrides.
	if rUnauth := h.DoAs(0, http.MethodGet, DefaultAgentPath, nil, nil); rUnauth.GetStatus() != http.StatusUnauthorized {
		t.Fatalf("expected 401 on unauthenticated /agent/default, got %d", rUnauth.GetStatus())
	}
	rDef := h.Do(http.MethodGet, DefaultAgentPath, nil, nil)
	if rDef.GetStatus() != http.StatusOK {
		t.Fatalf("GET /agent/default = %d %s", rDef.GetStatus(), rDef.GetBody())
	}
	var defAg DefaultAgent
	mustData(t, rDef.GetBody(), &defAg)
	if defAg.UserAgent != persona.DefaultUserAgent || defAg.Originator != persona.DefaultOriginator {
		t.Fatalf("default agent = %+v", defAg)
	}
	h.settings.UserAgent, h.settings.Originator = "codex-tui/0.179.0 (Ubuntu 24.04; x86_64) xterm-256color (codex-tui; 0.179.0)", ""
	rCustom := h.Do(http.MethodGet, DefaultAgentPath, nil, nil)
	mustData(t, rCustom.GetBody(), &defAg)
	if defAg.Originator != "codex-tui" || !strings.Contains(defAg.UserAgent, "0.180.0") {
		t.Fatalf("expected settings UA auto-upgraded to 0.180.0 with codex-tui originator, got %+v", defAg)
	}
	h.settings.UserAgent = ""

	// 2. ValidateCredentials compatibility: hub_api_key -> account_api_key, strip 0.8.x raw tokens,
	// normalize expires_at to Unix ms, validate installation_id UUIDv4 & pin_user_agent_version.
	valResp := ValidateCredentials(&pluginv1.ValidateCredentialsRequest{
		AccountType: TypeOAuth,
		CredentialsJson: `{
			"hub_api_key": "cxh_ak_migrated_1",
			"access_token": "eyJ_old",
			"refresh_token": "rt_old",
			"id_token": "id_old",
			"frozen_user_agent": "old_frozen",
			"expires_at": 1800003600,
			"installation_id": "550E8400-E29B-41D4-A716-446655440000",
			"user_agent": "Codex Desktop/0.180.0 (Mac OS 15.7.1; arm64) unknown (Codex Desktop; 26.1215.22330)",
			"originator": "Codex Desktop",
			"pin_user_agent_version": true
		}`,
	})
	if len(valResp.GetErrors()) != 0 {
		t.Fatalf("ValidateCredentials errors: %v", valResp.GetErrors())
	}
	normCreds := gjson.Parse(valResp.GetNormalizedCredentialsJson())
	if normCreds.Get("account_api_key").Str != "cxh_ak_migrated_1" ||
		len(normCreds.Map()) != 1 {
		t.Fatalf("expected thin normalized credentials {\"account_api_key\":\"cxh_ak_migrated_1\"}, got %s", valResp.GetNormalizedCredentialsJson())
	}
	badUUID := ValidateCredentials(&pluginv1.ValidateCredentialsRequest{
		AccountType:     TypeOAuth,
		CredentialsJson: `{"account_api_key":"cxh_ak_1","installation_id":"not-a-uuid"}`,
	})
	if len(badUUID.GetErrors()) == 0 || badUUID.GetErrors()[0].GetField() != "installation_id" {
		t.Fatalf("expected installation_id validation failure, got %+v", badUUID)
	}

	// 3. Outer proxy ticket resolution in /auth/codex/{start,exchange} + identity fields in returned credentials.
	h.sdk.Host.ResolveProxyTicketFunc = func(_ context.Context, ticket string) (*pluginv1.AccountProxy, error) {
		if ticket == "pt_socks_1" {
			return &pluginv1.AccountProxy{
				Id: 9, Protocol: "socks5h", Host: "198.51.100.10", Port: 1080, Username: "u1", Password: "p@1",
			}, nil
		}
		return nil, nil
	}

	var mu sync.Mutex
	var capturedPayloads []gjson.Result
	var capturedReqs []string
	h.fetchFn = func(_ context.Context, in *pluginv1.ExecutionHTTPRequest) (*pluginv1.ExecutionHTTPResponse, error) {
		mu.Lock()
		capturedReqs = append(capturedReqs, in.GetMethod()+" "+in.GetUrl())
		if len(in.GetBody()) > 0 {
			capturedPayloads = append(capturedPayloads, gjson.ParseBytes(in.GetBody()))
		} else {
			capturedPayloads = append(capturedPayloads, gjson.Result{})
		}
		mu.Unlock()

		switch {
		case strings.HasSuffix(in.GetUrl(), HubOAuthCodexStartPath):
			return &pluginv1.ExecutionHTTPResponse{
				Status: 200,
				Body:   []byte(`{"data":{"session_id":"sess_pt_1","authorize_url":"https://auth.openai.com/authorize?state=st1"}}`),
			}, nil
		case strings.HasSuffix(in.GetUrl(), HubOAuthCodexExchangePath):
			return &pluginv1.ExecutionHTTPResponse{
				Status: 200,
				Body: []byte(`{"data":{
					"account_api_key":"cxh_ak_exchanged_77",
					"account":{
						"account_id":77,
						"email":"pt@example.com",
						"plan_type":"pro",
						"chatgpt_account_id":"cgpt-77",
						"token_expires_at":"2027-02-01T00:00:00Z",
						"subscription_active_until":"2027-03-01T00:00:00Z",
						"installation_id":"550e8400-e29b-41d4-a716-446655440000",
						"user_agent":"Codex CLI/0.178.0 (Ubuntu 24.04; x86_64) xterm-256color",
						"originator":"Codex CLI",
						"pin_user_agent_version":true
					}
				}}`),
			}, nil
		case strings.HasSuffix(in.GetUrl(), subhubclient.HubSettingsPath):
			return &pluginv1.ExecutionHTTPResponse{Status: 200, Body: []byte(`{"data":{}}`)}, nil
		case strings.HasSuffix(in.GetUrl(), subhubclient.HubAccountsSummariesPath):
			return &pluginv1.ExecutionHTTPResponse{
				Status: 200,
				Body: []byte(`{"data":{"by_id":{"77":{
					"account_id":77,
					"plan_type":"team",
					"subscription_active_until":"2027-05-01T00:00:00Z",
					"token_expires_at":"2027-02-15T00:00:00Z",
					"verified_at":1800000500,
					"auto_history":[
						{"ts":1800000200,"kind":"reset_ok","outcome":"reset","windows_reset":2,"detail":"hub_7d"},
						{"ts":1800000100,"kind":"credits_shielded","detail":"dup"}
					]
				}}}}`),
			}, nil
		case strings.Contains(in.GetUrl(), subhubclient.HubAccountsPrefix) || strings.HasSuffix(in.GetUrl(), subhubclient.HubAccountSelfPath):
			return &pluginv1.ExecutionHTTPResponse{Status: 200, Body: []byte(`{"data":{"account_id":77}}`)}, nil
		default:
			return &pluginv1.ExecutionHTTPResponse{Status: 404, Body: []byte(`{}`)}, nil
		}
	}

	pinTrue := true
	rStart := h.DoHeaders(http.MethodPost, "/auth/codex/start", map[string]string{
		"x-sub2api-proxy-ticket": "pt_socks_1",
	}, map[string]any{
		"name":                   "Proxy Acct",
		"installation_id":        "550e8400-e29b-41d4-a716-446655440000",
		"pin_user_agent_version": pinTrue,
	})
	if rStart.GetStatus() != http.StatusOK {
		t.Fatalf("/auth/codex/start = %d %s", rStart.GetStatus(), rStart.GetBody())
	}
	rEx := h.DoHeaders(http.MethodPost, "/auth/codex/exchange", map[string]string{
		"X-Sub2API-Proxy-Ticket": "pt_socks_1",
	}, map[string]any{
		"session_id":   "sess_pt_1",
		"callback_url": "http://localhost:1455/auth/callback?code=c1&state=st1",
	})
	if rEx.GetStatus() != http.StatusOK {
		t.Fatalf("/auth/codex/exchange = %d %s", rEx.GetStatus(), rEx.GetBody())
	}
	var exOut CodexExchangeResponse
	mustData(t, rEx.GetBody(), &exOut)
	wantExpMs, _ := time.Parse(time.RFC3339, "2027-02-01T00:00:00Z")
	if exOut.Credentials.ExpiresAt != wantExpMs.UnixMilli() ||
		exOut.Credentials.InstallationID != "550e8400-e29b-41d4-a716-446655440000" ||
		exOut.Credentials.Originator != "Codex CLI" ||
		!exOut.Credentials.PinUserAgentVersion {
		t.Fatalf("exchange credentials missing identity/expires_at: %+v", exOut.Credentials)
	}
	mu.Lock()
	if len(capturedPayloads) < 2 ||
		capturedPayloads[0].Get("proxy_url").Str != "socks5h://u1:p%401@198.51.100.10:1080" ||
		!capturedPayloads[0].Get("pin_user_agent_version").Bool() ||
		capturedPayloads[1].Get("proxy_url").Str != "socks5h://u1:p%401@198.51.100.10:1080" {
		t.Fatalf("expected proxy ticket URL & pin_user_agent_version forwarded to Hub: %+v", capturedPayloads)
	}
	mu.Unlock()

	// [S4-05] On a real host supporting proxy tickets, client-supplied raw JSON proxy_url is rejected with 400 proxy_ticket_required
	// (both without a ticket header and when paired with a direct/valid ticket header).
	for _, hdrs := range []map[string]string{nil, {"X-Sub2API-Proxy-Ticket": "pt_direct"}} {
		for _, path := range []string{"/auth/codex/start", "/auth/device/start"} {
			rSmuggle := h.DoHeaders(http.MethodPost, path, hdrs, map[string]any{
				"proxy_url": "socks5://10.0.0.9:1080",
			})
			if rSmuggle.GetStatus() != http.StatusBadRequest || !strings.Contains(string(rSmuggle.GetBody()), "proxy_ticket_required") {
				t.Fatalf("%s raw proxy_url bypass (headers=%v) = %d %s, want 400 proxy_ticket_required", path, hdrs, rSmuggle.GetStatus(), rSmuggle.GetBody())
			}
		}
	}

	// 4. Startup Pull (0 PUT/PATCH overwrites!) & Delta-Only OnEvents (created, updated, deleted).
	h.sdk.Host.Accounts = map[int64]*pluginv1.Account{
		501: {
			Id:              501,
			Name:            "Acct 501",
			Platform:        "openai",
			Type:            TypeOAuth,
			CredentialsJson: `{"account_api_key":"cxh_ak_501"}`,
			SettingsJson:    `{}`,
			Properties:      &pluginv1.AccountProperties{Status: "active"},
		},
	}
	baseHost := h.svc.host()
	h.svc.SetHost(&parityListHost{
		Host: baseHost,
		accounts: []pluginsdk.AccountSummary{
			{ID: 501, Name: "Acct 501", Type: TypeOAuth, Status: "active", Enabled: true},
		},
	})

	mu.Lock()
	capturedReqs = nil
	capturedPayloads = nil
	mu.Unlock()

	h.svc.OnSettingsConfigured(ctx, h.settings)
	h.svc.SyncAccountPolicies(ctx)
	if err := h.svc.WaitAsync(ctx); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	for _, reqLine := range capturedReqs {
		if strings.HasPrefix(reqLine, "PUT ") || strings.HasPrefix(reqLine, "PATCH ") {
			mu.Unlock()
			t.Fatalf("startup / OnSettingsConfigured must send 0 PUT/PATCH overwrite requests, got %v", capturedReqs)
		}
	}
	capturedReqs = nil
	capturedPayloads = nil
	mu.Unlock()

	// EventAccountCreated with Proxy == nil pushes ONLY the host-owned name (no status, no clear_proxy, no identity/automation overwrite)
	// and populates hub_binding remote_account_id=77!
	h.handleEvents(
		AccountEvent{Type: EventAccountCreated, AccountID: 501},
	)
	bind, okBind := h.svc.LoadHubBinding(ctx, 501)
	if !okBind || bind.RemoteAccountID != 77 {
		t.Fatalf("expected account.created via /account/self to populate hub_binding remote_account_id=77, got %+v", bind)
	}
	mu.Lock()
	var createPatch gjson.Result
	for i, reqLine := range capturedReqs {
		if strings.HasSuffix(reqLine, subhubclient.HubAccountSelfPath) {
			createPatch = capturedPayloads[i]
		}
	}
	mu.Unlock()
	if createPatch.Get("name").Str != "Acct 501" ||
		createPatch.Get("status").Exists() ||
		createPatch.Get("clear_proxy").Exists() ||
		createPatch.Get("proxy_url").Exists() ||
		createPatch.Get("clear_client_identity").Exists() ||
		createPatch.Get("auto_reset_mode").Exists() {
		t.Fatalf("account.created must push only the host-owned name without status, clear_proxy or remote fields: %s", createPatch.Raw)
	}

	// Cross-month subscription renewal via /subscription/summary (even though creds.Subscription().known() is true!)
	// and /automation/summary merging Hub + local auto_history!
	h.svc.AppendAutoHistory(ctx, 501, AutoHistoryEntry{TS: 1800000100, Kind: HistoryKindCreditsShielded, Detail: "dup"})
	h.svc.AppendAutoHistory(ctx, 501, AutoHistoryEntry{TS: 1800000300, Kind: HistoryKindCreditsActive, Detail: "local_newest"})

	subHTTP := h.Do(http.MethodPost, "/subscription/summary", nil, map[string]any{"account_ids": []int64{501}})
	var subOut SubscriptionSummaryResponse
	mustData(t, subHTTP.GetBody(), &subOut)
	if subOut.Accounts["501"].Plan != "team" || subOut.Accounts["501"].ActiveUntil != "2027-05-01T00:00:00Z" || subOut.Accounts["501"].ExpiresAt <= 0 {
		t.Fatalf("expected Hub cross-month renewal to override stale creds snapshot: %+v", subOut.Accounts["501"])
	}

	autoHTTP := h.Do(http.MethodPost, AutomationSummaryPath, nil, map[string]any{"account_ids": []int64{501}, "include_history": true})
	var autoOut AutomationSummaryResponse
	mustData(t, autoHTTP.GetBody(), &autoOut)
	hist501 := autoOut.Accounts["501"].History
	if len(hist501) != 3 || hist501[0].Detail != "local_newest" || hist501[1].Detail != "hub_7d" || hist501[2].Detail != "dup" {
		t.Fatalf("expected merged & deduplicated auto_history sorted descending, got %+v", hist501)
	}

	// [S4-04] Draft re-auth in create mode (remote_account_id without local account_id):
	// 1) Bare remote_account_id without an unmasked account_api_key is rejected with 403 forbidden!
	for _, badDraft := range []map[string]any{
		{"remote_account_id": 77},
		{"account_id": 0, "remote_account_id": 77, "account_api_key": MaskedSecret},
	} {
		for _, path := range []string{"/auth/codex/start", "/auth/device/start"} {
			rIDOR := h.Do(http.MethodPost, path, nil, badDraft)
			if rIDOR.GetStatus() != http.StatusForbidden {
				t.Fatalf("%s bare remote_account_id IDOR (%v) = %d %s, want 403", path, badDraft, rIDOR.GetStatus(), rIDOR.GetBody())
			}
		}
	}
	// 2) With an unmasked account_api_key, untrusted remote_account_id is omitted so Hub resolves strictly by account_api_key,
	// and local hub_binding is never polluted!
	mu.Lock()
	capturedPayloads = nil
	mu.Unlock()
	rDraft := h.Do(http.MethodPost, "/auth/codex/start", nil, map[string]any{
		"remote_account_id": 9999,
		"account_api_key":   "cxh_ak_exchanged_77",
	})
	if rDraft.GetStatus() != http.StatusOK {
		t.Fatalf("draft /auth/codex/start = %d %s", rDraft.GetStatus(), rDraft.GetBody())
	}
	mu.Lock()
	draftPayload := capturedPayloads[len(capturedPayloads)-1]
	mu.Unlock()
	if draftPayload.Get("account_api_key").Str != "cxh_ak_exchanged_77" || draftPayload.Get("account_id").Exists() {
		t.Fatalf("draft re-auth must omit untrusted remote_account_id and forward only account_api_key, got %s", draftPayload.Raw)
	}
	if _, polluted := h.svc.LoadHubBinding(ctx, 77); polluted {
		t.Fatal("draft remote_account_id must never write local hub_binding/77")
	}

	// EventAccountUpdated with non-host-synced fields (["priority"], or ["status"] when an
	// account is enabled or disabled in sup2api) MUST send 0 PATCH requests to codex-hub!
	mu.Lock()
	capturedReqs = nil
	capturedPayloads = nil
	mu.Unlock()

	h.handleEvents(
		AccountEvent{Type: EventAccountUpdated, AccountID: 501, ChangedFields: []string{"priority", "concurrency"}},
	)
	for _, st := range []string{"disabled", "auto_disabled", "active"} {
		h.sdk.Host.Accounts[501].Properties.Status = st
		h.handleEvents(
			AccountEvent{Type: EventAccountUpdated, AccountID: 501, ChangedFields: []string{"status"}},
		)
	}
	mu.Lock()
	if len(capturedReqs) != 0 {
		mu.Unlock()
		t.Fatalf("expected 0 Hub requests on changed_fields=[priority,concurrency] and [status], got %v", capturedReqs)
	}
	mu.Unlock()

	// Now bind a local proxy on 501 (patching ONLY proxy_url), then clear it with new
	// credentials (patching clear_proxy and the name a new hub account does not know),
	// plus DELETE on account.deleted!
	h.sdk.Host.Accounts[501].Proxy = &pluginv1.AccountProxy{Id: 84, Protocol: "http", Host: "198.51.100.84", Port: 8443}
	h.handleEvents(
		AccountEvent{Type: EventAccountUpdated, AccountID: 501, ChangedFields: []string{"proxy_id"}},
	)
	h.sdk.Host.Accounts[501].Proxy = nil
	h.handleEvents(
		AccountEvent{Type: EventAccountUpdated, AccountID: 501, ChangedFields: []string{"proxy_id", "credentials"}},
		AccountEvent{Type: EventAccountDeleted, AccountID: 501},
	)
	mu.Lock()
	gotReqs := append([]string(nil), capturedReqs...)
	gotPayloads := append([]gjson.Result(nil), capturedPayloads...)
	mu.Unlock()

	var patchReqs []string
	var patchPayloads []gjson.Result
	for i, rLine := range gotReqs {
		if strings.HasPrefix(rLine, "PATCH ") || strings.HasPrefix(rLine, "DELETE ") {
			patchReqs = append(patchReqs, rLine)
			patchPayloads = append(patchPayloads, gotPayloads[i])
		}
	}
	if len(patchReqs) != 3 ||
		patchReqs[0] != "PATCH https://hub.codex.test/api/v1/accounts/77" ||
		len(patchPayloads[0].Map()) != 1 || patchPayloads[0].Get("proxy_url").Str != "http://198.51.100.84:8443" ||
		patchReqs[1] != "PATCH https://hub.codex.test/api/v1/accounts/77" ||
		len(patchPayloads[1].Map()) != 2 || patchPayloads[1].Get("name").Str == "" || !patchPayloads[1].Get("clear_proxy").Bool() ||
		patchReqs[2] != "DELETE https://hub.codex.test/api/v1/accounts/77" {
		t.Fatalf("unexpected delta OnEvents Hub calls: reqs=%v payloads=%v", patchReqs, patchPayloads)
	}
	if _, stillBound := h.svc.LoadHubBinding(ctx, 501); stillBound {
		t.Fatal("expected hub_binding deleted on account.deleted")
	}
}

// The account status belongs to the core: creating an account pushes its name and proxy only,
// whatever its initial status is.
func TestAccountCreatedPushesNameAndProxyWithoutStatus(t *testing.T) {
	for _, st := range []string{"active", "disabled"} {
		h := startAccountHarness(t)
		h.settings.HubAPIKey = "cxh_adm_create"
		h.sdk.Host.Accounts = map[int64]*pluginv1.Account{
			601: {
				Id:              601,
				Name:            "Acct 601",
				Type:            TypeOAuth,
				CredentialsJson: `{"account_api_key":"cxh_ak_601","remote_account_id":9601}`,
				SettingsJson:    `{}`,
				Properties:      &pluginv1.AccountProperties{Status: st},
				Proxy:           &pluginv1.AccountProxy{Id: 84, Protocol: "http", Host: "198.51.100.84", Port: 8443},
			},
		}
		var patches []gjson.Result
		h.fetchFn = func(_ context.Context, in *pluginv1.ExecutionHTTPRequest) (*pluginv1.ExecutionHTTPResponse, error) {
			if in.GetMethod() == http.MethodPatch {
				patches = append(patches, gjson.ParseBytes(in.GetBody()))
			}
			return &pluginv1.ExecutionHTTPResponse{Status: 200, Body: []byte(`{"data":{"id":9601}}`)}, nil
		}
		acked, err := h.svc.ProcessRawEvents(context.Background(), []*pluginv1.Event{
			{Id: 31, Type: EventAccountCreated, PayloadJson: `{"account_id":601,"plugin_key":"codex"}`},
		})
		if err != nil || acked != 31 {
			t.Fatalf("%s: acked=%d err=%v", st, acked, err)
		}
		if len(patches) != 1 || len(patches[0].Map()) != 2 ||
			patches[0].Get("name").Str != "Acct 601" || patches[0].Get("proxy_url").Str != "http://198.51.100.84:8443" {
			t.Fatalf("%s: account.created patches = %v, want exactly name and proxy_url", st, patches)
		}
	}
}

// An account may have its proxy on codex-hub alone. Only an authorization through a proxy that ends
// in a direct account, or the removal of the proxy the core had, takes the hub's.
func TestHubKeepsAProxyTheCoreDoesNotKnow(t *testing.T) {
	h := startAccountHarness(t)
	h.settings.HubAPIKey = "cxh_adm_keep"
	h.sdk.Host.Accounts = map[int64]*pluginv1.Account{701: {
		Id: 701, Name: "Acct 701", Type: TypeDevice, CredentialsJson: `{"account_api_key":"cxh_ak_701","remote_account_id":9701}`,
		Properties: &pluginv1.AccountProperties{Status: "active"},
	}}
	h.sdk.Host.ResolveProxyTicketFunc = func(context.Context, string) (*pluginv1.AccountProxy, error) {
		return &pluginv1.AccountProxy{Id: 9, Protocol: "socks5h", Host: "198.51.100.10", Port: 1080}, nil
	}
	cleared := 0
	h.fetchFn = func(_ context.Context, in *pluginv1.ExecutionHTTPRequest) (*pluginv1.ExecutionHTTPResponse, error) {
		switch {
		case in.GetMethod() == http.MethodPatch && gjson.GetBytes(in.GetBody(), "clear_proxy").Bool():
			cleared++
		case strings.HasSuffix(in.GetUrl(), HubOAuthDeviceStartPath):
			return &pluginv1.ExecutionHTTPResponse{Status: 200, Body: []byte(`{"data":{"session_id":"s1","user_code":"A-B","verification_url":"https://auth.openai.com/codex/device","interval":5,"expires_in":900}}`)}, nil
		case strings.HasSuffix(in.GetUrl(), HubOAuthDevicePollPath):
			return &pluginv1.ExecutionHTTPResponse{Status: 200, Body: []byte(`{"data":{"status":"done","account":{"id":9701},"account_api_key":"cxh_ak_701"}}`)}, nil
		}
		return &pluginv1.ExecutionHTTPResponse{Status: 200, Body: []byte(`{"data":{"id":9701}}`)}, nil
	}
	expect := func(step string, want int) {
		t.Helper()
		if cleared != want {
			t.Fatalf("%s: the hub was told to drop the proxy %d times, want %d", step, cleared, want)
		}
	}
	h.handleEvents(
		AccountEvent{Type: EventAccountCreated, AccountID: 701},
		AccountEvent{Type: EventAccountUpdated, AccountID: 701},
		AccountEvent{Type: EventAccountUpdated, AccountID: 701, ChangedFields: []string{"name", "priority"}},
		AccountEvent{Type: EventAccountUpdated, AccountID: 701, ChangedFields: []string{"status"}},
		AccountEvent{Type: EventAccountUpdated, AccountID: 701, ChangedFields: []string{"name", "credentials"}},
	)
	expect("saves without an authorization", 0)

	ticket := map[string]string{"X-Sub2API-Proxy-Ticket": "pt"}
	if r := h.DoHeaders(http.MethodPost, "/auth/device/start", ticket, map[string]any{"account_id": 701}); r.GetStatus() != http.StatusOK {
		t.Fatalf("start = %d %s", r.GetStatus(), r.GetBody())
	}
	expect("authorized, not saved", 0)
	if r := h.DoHeaders(http.MethodPost, "/auth/device/poll", ticket, map[string]any{"account_id": 701, "session_id": "s1"}); r.GetStatus() != http.StatusOK || !strings.Contains(string(r.GetBody()), `"done"`) {
		t.Fatalf("poll = %d %s", r.GetStatus(), r.GetBody())
	}
	h.handleEvents(AccountEvent{Type: EventAccountUpdated, AccountID: 701, ChangedFields: []string{"name"}})
	expect("saved direct", 1)
	h.handleEvents(AccountEvent{Type: EventAccountUpdated, AccountID: 701, ChangedFields: []string{"name"}})
	expect("saved again", 1)
}

func TestWSBodyShieldAuthRejectedFull7dUnblockAndL1TTL(t *testing.T) {
	h, sc := newShieldEnv(t, 10*time.Millisecond)
	svc := h.svc
	ctx := context.Background()
	nowUnix := testNow.Unix()

	// 1. 401 upstream_auth_rejected & 409 auth_rejected disable with "Codex " prefix + Quota AUTH_REJECTED.
	for _, tc := range []struct {
		st   int32
		code string
	}{
		{http.StatusUnauthorized, "upstream_auth_rejected"},
		{http.StatusConflict, "auth_rejected"},
	} {
		body := []byte(`{"error":{"code":"` + tc.code + `","message":"refresh token revoked"}}`)
		cResp, err := svc.ClassifyError(ctx, &pluginv1.ClassifyErrorRequest{
			Account: &pluginv1.Account{Id: 42, Type: TypeOAuth}, Status: tc.st, BodyPrefix: body,
		})
		if err != nil || cResp.GetAutomaticState().GetAction() != pluginv1.AccountAutomaticState_ACTION_DISABLE ||
			!strings.HasPrefix(cResp.GetReason(), AutoLimitClearPrefix) ||
			!strings.Contains(cResp.GetReason(), AuthRejectedReason) {
			t.Fatalf("status %d %s classify = %+v err=%v", tc.st, tc.code, cResp, err)
		}
		qOut, qErr := ParseQuotaResponse(&pluginv1.ParseQuotaResponseRequest{
			Account: &pluginv1.Account{Id: 42, Type: TypeOAuth}, Status: tc.st, Body: body,
		}, testNow)
		if qErr != nil || qOut.Result.GetErrorType() != pluginv1.QuotaResult_ERROR_TYPE_AUTH_REJECTED {
			t.Fatalf("status %d %s quota = %+v err=%v", tc.st, tc.code, qOut, qErr)
		}
	}

	// 2. WebSocket in-stream 429 error frame carrying response.error.codex_hub_rate_limit_shield.
	wsFrame := []byte(`{"type":"response.failed","response":{"error":{"code":"usage_limit_reached","codex_hub_rate_limit_shield":"auto_reset_inflight"}}}`)
	wsResp, err := svc.ClassifyError(ctx, &pluginv1.ClassifyErrorRequest{
		Account:    &pluginv1.Account{Id: 42, Type: TypeOAuth},
		Status:     http.StatusTooManyRequests,
		BodyPrefix: wsFrame,
	})
	if err != nil || wsResp.GetAccountEffect() != pluginv1.ClassifyErrorResponse_ACCOUNT_EFFECT_COOLDOWN ||
		wsResp.GetAutomaticState() != nil || wsResp.GetCooldownUntilUnix() != nowUnix+15 {
		t.Fatalf("WS body shield classify mismatch: %+v err=%v", wsResp, err)
	}
	_ = svc.WaitAsync(ctx)
	if sc.quotaCalls.Load() != 1 {
		t.Fatalf("expected 1 async quota refresh from WS shield, got %d", sc.quotaCalls.Load())
	}

	// 3. full7d with EffectiveAutoReset=true (even when EffectiveAutoCredits=false) triggers debounced async RefreshAccountQuota.
	svc.UpsertAccountSettingsJSON(42, `{"auto_reset_mode":"on","auto_credits_mode":"off"}`)
	cand7d := &pluginv1.ModelAvailabilityCandidate{
		AccountId: 42, AccountType: TypeOAuth, Model: "gpt-6.3-astra",
		Quota: &pluginv1.AccountQuotaSnapshot{
			UpdatedAtUnix: nowUnix,
			Windows: []*pluginv1.QuotaWindow{
				{Key: "5h", Utilization: 10, ResetsAtUnix: nowUnix + 3600},
				{Key: "7d", Utilization: 100, ResetsAtUnix: nowUnix + 4*86400},
			},
		},
	}
	for range 3 {
		_, _ = svc.CheckModelAvailability(ctx, &pluginv1.CheckModelAvailabilityRequest{
			NowUnix: nowUnix, Candidates: []*pluginv1.ModelAvailabilityCandidate{cand7d},
		})
	}
	_ = svc.WaitAsync(ctx)
	if sc.quotaCalls.Load() != 2 {
		t.Fatalf("expected debounced 1 async RefreshAccountQuota for full7d auto-reset (total 2), got %d", sc.quotaCalls.Load())
	}

	// 4. ParseAndCacheQuotaResponse X-Codex-Hub-* headers (including cleared subscription) & the 5s in-process Credits memo.
	svc.StoreSubscription(ctx, 42, Subscription{Plan: "pro", ActiveUntil: "2026-12-31T00:00:00Z"})
	_, err = svc.ParseAndCacheQuotaResponse(ctx, &pluginv1.ParseQuotaResponseRequest{
		Account: &pluginv1.Account{Id: 42, Type: TypeOAuth, CredentialsJson: `{"account_api_key":"cxh_ak_42"}`},
		Status:  200,
		Headers: map[string]string{
			HeaderHubRemoteAccountID:   "909",
			HeaderHubPlanType:          "free",
			HeaderHubSubscriptionClear: "1",
			HeaderHubTokenExpiresAt:    "2027-02-10T00:00:00Z",
		},
		Body: []byte(`{"rate_limit":{"allowed":true,"limit_reached":false},"credits":{"has_credits":true,"balance":"5.00"}}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if b42, ok := svc.LoadHubBinding(ctx, 42); !ok || b42.RemoteAccountID != 909 {
		t.Fatalf("expected X-Codex-Hub-Remote-Account-Id cached in hub_binding, got %+v", b42)
	}
	subs42, _ := svc.LoadSubscriptions(ctx, []int64{42})
	if subs42["42"].Plan != "free" || subs42["42"].ActiveUntil != "" || subs42["42"].ExpiresAt <= 0 {
		t.Fatalf("expected free plan to clear ActiveUntil and store ExpiresAt, got %+v", subs42["42"])
	}

	// Update KV credits directly as another sup2api node would: this process trusts what it stored for 5 seconds, a new one reads it.
	rawExhausted, _ := json.Marshal(CreditsSnapshot{HasCredits: false, UpdatedAt: nowUnix + 2})
	_ = svc.host().KV().Set(ctx, KVCreditsNamespace, strconv.FormatInt(42, 10), rawExhausted, 0)
	if snap, _ := svc.loadAccountCredits(ctx, 42); !snap.Usable() {
		t.Fatal("within 5s, expected the stored credits to stay usable")
	}
	restarted := NewService(ServiceConfig{})
	restarted.SetHost(svc.host())
	if snap, _ := restarted.loadAccountCredits(ctx, 42); snap.Usable() {
		t.Fatalf("a new process must read the exhausted snapshot from the KV: %+v", snap)
	}
}
