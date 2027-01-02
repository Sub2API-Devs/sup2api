package engine

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/persona"
	subhubtest "github.com/Sub2API-Devs/sup2api/next/subhub/bridge/bridgetest"
)

func startLoginEngine(t *testing.T, settings string) (*Engine, *scriptedBridge, *MemoryAccountBackend) {
	t.Helper()
	mem := NewMemoryAccountBackend()
	eng, script := startGuardEngine(t, settings, mem)
	token := makeTestJWT("new@example.com", "org-new", "plus", "", time.Now().Unix(), time.Now().Add(time.Hour).Unix())
	script.answer = func(w http.ResponseWriter, call subhubtest.Call) {
		answer := map[string]any{"access_token": token, "refresh_token": "rt", "id_token": token, "expires_in": 3600}
		switch {
		case strings.HasSuffix(call.URL, "/deviceauth/usercode"):
			answer = map[string]any{"device_auth_id": "dev", "user_code": "ABCD", "interval": 1}
		case strings.HasSuffix(call.URL, "/deviceauth/token"):
			answer = map[string]any{"authorization_code": "code", "code_verifier": "verifier"}
		}
		raw, _ := json.Marshal(answer)
		respond(200, nil, string(raw))(w, call)
	}
	return eng, script, mem
}

// pkceLogin runs a whole login and returns the authorize originator, the token call and the account.
func pkceLogin(t *testing.T, eng *Engine, script *scriptedBridge, start OAuthStartInput, finish CodexOAuthExchangeInput) (string, subhubtest.Call, *AuthorizedAccountPayload) {
	t.Helper()
	started, err := eng.StartCodexOAuth(context.Background(), start)
	if err != nil {
		t.Fatal(err)
	}
	authorize, err := url.Parse(started.AuthorizeURL)
	if err != nil {
		t.Fatal(err)
	}
	finish.SessionID = started.SessionID
	finish.CallbackURL = "http://localhost:1455/auth/callback?code=c&state=" + authorize.Query().Get("state")
	payload, err := eng.ExchangeCodexOAuth(context.Background(), finish)
	if err != nil {
		t.Fatal(err)
	}
	calls := script.take()
	if len(calls) != 1 {
		t.Fatalf("%d calls, want 1", len(calls))
	}
	return authorize.Query().Get("originator"), calls[0], payload
}

// A login nobody chose an identity for stores none, and its requests carry the one of the hub.
func TestNewAccountsFollowTheHubIdentity(t *testing.T) {
	const linuxUA = "codex-tui/0.180.0 (Ubuntu 24.04; x86_64) xterm-256color (codex-tui; 0.180.0)"
	for _, hub := range []struct{ settings, originator, tls string }{
		{`{"telemetry_enabled":false}`, "Codex Desktop", "rustls"},
		{`{"telemetry_enabled":false,"user_agent":"` + linuxUA + `"}`, "codex-tui", "native"},
	} {
		eng, script, _ := startLoginEngine(t, hub.settings)
		check := func(payload *AuthorizedAccountPayload, calls ...subhubtest.Call) {
			t.Helper()
			if payload.Originator != "" || payload.UserAgent != "" || payload.Credentials.UserAgent != "" || !codexprim.IsUUIDv4(payload.InstallationID) {
				t.Errorf("%s: payload = %+v", hub.settings, payload)
			}
			for _, call := range calls {
				// The official client sends no User-Agent to the authorization server.
				if call.Header(codexprim.InternalTLSProfileHeader) != hub.tls || call.Header("user-agent") != "" {
					t.Errorf("%s: %s: headers = %v", hub.settings, call.URL, call.Headers)
				}
			}
		}

		originator, call, payload := pkceLogin(t, eng, script, OAuthStartInput{}, CodexOAuthExchangeInput{})
		check(payload, call)
		if originator != hub.originator {
			t.Errorf("%s: authorize originator %q", hub.settings, originator)
		}
		const installation = "7d9f3f0e-52a5-4c0c-9a53-0f3f1f0a4b11"
		if _, _, payload = pkceLogin(t, eng, script, OAuthStartInput{InstallationID: installation}, CodexOAuthExchangeInput{}); payload.InstallationID != installation {
			t.Errorf("installation id = %q", payload.InstallationID)
		}

		started, err := eng.StartDeviceOAuth(context.Background(), OAuthStartInput{})
		if err != nil {
			t.Fatal(err)
		}
		res, err := eng.PollDeviceOAuth(context.Background(), DeviceOAuthPollInput{SessionID: started.SessionID})
		if err != nil || res.Status != DevicePollDone {
			t.Fatalf("poll = %+v, %v", res, err)
		}
		calls := script.take()
		if len(calls) != 3 {
			t.Fatalf("%d calls, want 3", len(calls))
		}
		check(res.Account, calls...)

		// The proxy test without an account asks as the hub identity too.
		eng.cfg.ProxyPolicy = proxyPolicy(false)
		if _, err := eng.TestProxy(context.Background(), ProxyProbeInput{ProxyURL: testProxy}); err != nil {
			t.Fatal(err)
		}
		if calls = script.take(); len(calls) != 1 || calls[0].Header("user-agent") != eng.DefaultAgent().UserAgent || calls[0].Header(codexprim.InternalTLSProfileHeader) != hub.tls {
			t.Errorf("%s: proxy test calls = %+v", hub.settings, calls)
		}
	}
}

func TestLoginKeepsAnIdentityThatWasChosen(t *testing.T) {
	const windowsUA = "codex-tui/0.180.0 (Windows 10.0.26100; x86_64) WindowsTerminal (codex-tui; 0.180.0)"
	custom := OAuthStartInput{UserAgent: windowsUA, Originator: "codex-tui"}

	eng, script, mem := startLoginEngine(t, `{"telemetry_enabled":false}`)
	mem.Put(AccountRuntimeInfo{ID: 9, InstallationID: "0c4a4f2e-6c3e-4e0d-8d5b-2f9f6a1f7c22"})
	for name, tc := range map[string]struct {
		start      OAuthStartInput
		finish     CodexOAuthExchangeInput
		originator string // of the authorize URL
		ua         string // of the account
	}{
		"named at the start":    {custom, CodexOAuthExchangeInput{}, "codex-tui", windowsUA},
		"named at the end":      {OAuthStartInput{}, CodexOAuthExchangeInput{UserAgent: windowsUA}, DefaultOriginator, windowsUA},
		"existing account":      {OAuthStartInput{AccountID: 9}, CodexOAuthExchangeInput{}, DefaultOriginator, ""},
		"existing account key":  {OAuthStartInput{AccountAPIKey: "cxh_ak_x"}, CodexOAuthExchangeInput{}, DefaultOriginator, ""},
		"existing named at end": {OAuthStartInput{}, CodexOAuthExchangeInput{AccountID: 9}, DefaultOriginator, ""},
	} {
		originator, _, payload := pkceLogin(t, eng, script, tc.start, tc.finish)
		if originator != tc.originator || payload.UserAgent != tc.ua || (tc.ua == "" && payload.Originator != "") {
			t.Errorf("%s: authorize %q, account %q %q", name, originator, payload.Originator, payload.UserAgent)
		}
		if payload.AccountID == 9 && payload.InstallationID != "0c4a4f2e-6c3e-4e0d-8d5b-2f9f6a1f7c22" {
			t.Errorf("%s: installation id changed to %q", name, payload.InstallationID)
		}
	}
}

func TestExistingAccountWithoutIdentityDoesNotJump(t *testing.T) {
	acc := expiringAccount(4, "")
	acc.Credentials.ExpiresAt = time.Now().Add(24 * time.Hour).Unix()
	mem := NewMemoryAccountBackend()
	mem.Put(acc)
	eng, script := startGuardEngine(t, `{"telemetry_enabled":false}`, mem)
	if _, err := eng.QueryUsage(context.Background(), acc); err != nil {
		t.Fatal(err)
	}
	calls := script.take()
	if len(calls) != 1 || calls[0].Header("user-agent") != persona.DefaultUserAgent || calls[0].Header(codexprim.InternalTLSProfileHeader) == "native" {
		t.Fatalf("calls = %+v", calls)
	}
}
