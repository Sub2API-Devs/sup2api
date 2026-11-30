package grokbuild

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tidwall/gjson"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/pluginsdktest"
)

func loadTestManifest(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "manifest.json"))
	if err != nil {
		t.Fatalf("read manifest.json: %v", err)
	}
	return b
}

func makeFakeJWT(claims map[string]any) string {
	b, _ := json.Marshal(claims)
	return base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none"}`)) + "." +
		base64.RawURLEncoding.EncodeToString(b) + ".sig"
}

func startTestPlugin(t *testing.T, ep Endpoints) (*Plugin, *pluginsdktest.Harness) {
	t.Helper()
	m := loadTestManifest(t)
	p, err := NewWithEndpoints(ep, m)
	if err != nil {
		t.Fatalf("NewWithEndpoints: %v", err)
	}
	p.ssoPollDelay = time.Millisecond
	h := pluginsdktest.Start(t, p, pluginsdktest.Options{
		Manifest: m,
		SDK:      []pluginsdk.Option{pluginsdk.WithInfo("grok_build", Version)},
	})
	h.Host.ExternalServices = []string{"127.0.0.1", "auth.x.ai", "accounts.x.ai", "cli-chat-proxy.grok.com", "api.x.ai"}
	h.Host.ExecuteHTTPFunc = func(ctx context.Context, in *pluginv1.ExecutionHTTPRequest) (*pluginv1.ExecutionHTTPResponse, error) {
		req, err := http.NewRequestWithContext(ctx, in.GetMethod(), in.GetUrl(), bytes.NewReader(in.GetBody()))
		if err != nil {
			return nil, err
		}
		for k, v := range in.GetHeaders() {
			req.Header.Set(k, v)
		}
		client := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		resp, err := client.Do(req)
		if err != nil {
			return &pluginv1.ExecutionHTTPResponse{TransportError: err.Error()}, nil
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		hdrs := map[string]string{}
		for k := range resp.Header {
			hdrs[strings.ToLower(k)] = resp.Header.Get(k)
		}
		return &pluginv1.ExecutionHTTPResponse{Status: int32(resp.StatusCode), Headers: hdrs, Body: body}, nil
	}
	return p, h
}

func callRoute(t *testing.T, h *pluginsdktest.Harness, path string, payload map[string]any) *pluginv1.HTTPResponse {
	t.Helper()
	return h.Do(http.MethodPost, path, nil, payload)
}

func TestOAuthPKCEFlowRoutes(t *testing.T) {
	idTok := makeFakeJWT(map[string]any{"sub": "u-oauth", "email": "oauth@example.com"})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/oauth2/token" {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		raw, _ := io.ReadAll(r.Body)
		q, _ := url.ParseQuery(string(raw))
		if q.Get("grant_type") != "authorization_code" || q.Get("code") != "auth-code-1" || q.Get("code_verifier") == "" {
			http.Error(w, "bad token exchange", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"at-oauth","refresh_token":"rt-oauth","id_token":"` + idTok + `","expires_in":3600}`))
	}))
	defer srv.Close()

	p, h := startTestPlugin(t, Endpoints{Auth: srv.URL, Accounts: srv.URL, CLIBase: srv.URL + "/v1"})

	// Whitespace-only body decodes cleanly via decodeBody.
	wsResp, err := p.HandleHTTP(context.Background(), &pluginv1.HTTPRequest{
		Method:    http.MethodPost,
		Path:      "/auth/oauth/start",
		RoutePath: "/auth/oauth/start",
		Caller:    &pluginv1.Caller{UserId: 1},
		Body:      []byte("   \n\t "),
	})
	if err != nil || wsResp.GetStatus() != http.StatusOK {
		t.Fatalf("whitespace body start failed: status=%d err=%v body=%s", wsResp.GetStatus(), err, string(wsResp.GetBody()))
	}

	// Non-loopback custom redirect_uri must be rejected!
	for _, badRedir := range []string{"https://evil.example/cb", "http://127.0.0.1:56121/cb?x=1", "http://user:pw@127.0.0.1:56121/cb"} {
		badRedirResp := callRoute(t, h, "/auth/oauth/start", map[string]any{"redirect_uri": badRedir})
		if badRedirResp.GetStatus() != http.StatusBadRequest {
			t.Fatalf("expected 400 for invalid redirect_uri %q, got %d %s", badRedir, badRedirResp.GetStatus(), string(badRedirResp.GetBody()))
		}
	}
	if okLocalhost := callRoute(t, h, "/auth/oauth/start", map[string]any{"redirect_uri": "http://localhost:56121/callback"}); okLocalhost.GetStatus() != http.StatusOK {
		t.Fatalf("expected localhost loopback redirect_uri to pass, got %d %s", okLocalhost.GetStatus(), string(okLocalhost.GetBody()))
	}

	startResp := callRoute(t, h, "/auth/oauth/start", map[string]any{"team": true})
	if startResp.GetStatus() != http.StatusOK {
		t.Fatalf("start status=%d body=%s", startResp.GetStatus(), string(startResp.GetBody()))
	}
	sid := gjson.GetBytes(startResp.GetBody(), "data.session_id").String()
	authURL := gjson.GetBytes(startResp.GetBody(), "data.authorize_url").String()
	parsed, _ := url.Parse(authURL)
	state := parsed.Query().Get("state")
	if parsed.Query().Get("principal_type") != "Team" || parsed.Query().Get("nonce") == "" {
		t.Fatalf("expected principal_type=Team and non-empty nonce in authorize_url: %s", authURL)
	}

	// Empty state MUST be rejected (no empty-state bypass!).
	emptyStateResp := callRoute(t, h, "/auth/oauth/exchange", map[string]any{
		"session_id":   sid,
		"code":         "auth-code-1",
		"proxy_ticket": "ticket-1",
	})
	if emptyStateResp.GetStatus() != http.StatusBadRequest || gjson.GetBytes(emptyStateResp.GetBody(), "error.code").String() != "state_mismatch" {
		t.Fatalf("expected 400 state_mismatch on empty state, got %d %s", emptyStateResp.GetStatus(), string(emptyStateResp.GetBody()))
	}

	// State mismatch must be rejected.
	badResp := callRoute(t, h, "/auth/oauth/exchange", map[string]any{
		"session_id":   sid,
		"callback_url": "http://127.0.0.1:56121/callback?code=auth-code-1&state=wrong",
		"proxy_ticket": "ticket-1",
	})
	if badResp.GetStatus() != http.StatusBadRequest || gjson.GetBytes(badResp.GetBody(), "error.code").String() != "state_mismatch" {
		t.Fatalf("expected 400 state_mismatch, got %d %s", badResp.GetStatus(), string(badResp.GetBody()))
	}

	// Cross-user hijacking attempt must fail as session_expired without consuming User 1's session.
	hijackResp := h.DoAs(2, http.MethodPost, "/auth/oauth/exchange", nil, map[string]any{
		"session_id":   sid,
		"callback_url": "http://127.0.0.1:56121/callback?code=auth-code-1&state=" + state,
		"proxy_ticket": "ticket-1",
	})
	if hijackResp.GetStatus() != http.StatusBadRequest || gjson.GetBytes(hijackResp.GetBody(), "error.code").String() != "session_expired" {
		t.Fatalf("expected cross-user exchange to fail as session_expired, got %d %s", hijackResp.GetStatus(), string(hijackResp.GetBody()))
	}

	// Callback error with matching state ends session when access_denied.
	denyStart := callRoute(t, h, "/auth/oauth/start", map[string]any{})
	denySid := gjson.GetBytes(denyStart.GetBody(), "data.session_id").String()
	denyURL, _ := url.Parse(gjson.GetBytes(denyStart.GetBody(), "data.authorize_url").String())
	denyState := denyURL.Query().Get("state")
	denyResp := callRoute(t, h, "/auth/oauth/exchange", map[string]any{
		"session_id":   denySid,
		"callback_url": "http://127.0.0.1:56121/callback?error=access_denied&error_description=User+cancelled&state=" + denyState,
		"proxy_ticket": "ticket-1",
	})
	if denyResp.GetStatus() != http.StatusBadRequest ||
		gjson.GetBytes(denyResp.GetBody(), "error.code").String() != "access_denied" ||
		!strings.Contains(string(denyResp.GetBody()), "User cancelled") {
		t.Fatalf("expected access_denied with error_description, got %d %s", denyResp.GetStatus(), string(denyResp.GetBody()))
	}

	// Original User 1 session is still intact and valid exchange preserves operator-provided agent_id!
	const customAgent = "550e8400-e29b-41d4-a716-446655440000"
	exResp := callRoute(t, h, "/auth/oauth/exchange", map[string]any{
		"session_id":   sid,
		"callback_url": "http://127.0.0.1:56121/callback?code=auth-code-1&state=" + state,
		"proxy_ticket": "ticket-1",
		"agent_id":     customAgent,
	})
	if exResp.GetStatus() != http.StatusOK {
		t.Fatalf("exchange status=%d body=%s", exResp.GetStatus(), string(exResp.GetBody()))
	}
	if got := gjson.GetBytes(exResp.GetBody(), "data.credentials.access_token").String(); got != "at-oauth" {
		t.Fatalf("unexpected access_token: %q", got)
	}
	if got := gjson.GetBytes(exResp.GetBody(), "data.credentials.email").String(); got != "oauth@example.com" {
		t.Fatalf("unexpected email: %q", got)
	}
	if got := gjson.GetBytes(exResp.GetBody(), "data.credentials.agent_id").String(); got != customAgent {
		t.Fatalf("expected preserved agent_id %q, got %q", customAgent, got)
	}
}

func TestDeviceFlowAndSSOConvertRoutes(t *testing.T) {
	pollCount := 0
	ssoTokenAttempts := 0
	var lastTokenHeaders http.Header
	var verifyHeaders, approveHeaders http.Header
	checkStatusOverride := 0
	verifySignInRedirect := false

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			if checkStatusOverride != 0 {
				w.WriteHeader(checkStatusOverride)
				return
			}
			if strings.Contains(r.Header.Get("Cookie"), "sso=signup-sso") {
				w.Header().Set("Location", "https://accounts.x.ai/sign-up")
				w.WriteHeader(http.StatusFound)
				return
			}
			if !strings.Contains(r.Header.Get("Cookie"), "sso=valid-sso; sso-rw=valid-sso") {
				w.Header().Set("Location", "/sign-in")
				w.WriteHeader(http.StatusFound)
				return
			}
			w.WriteHeader(http.StatusOK)
		case "/oauth2/device/code":
			if r.Header.Get("Cookie") == "" && r.Header.Get("x-grok-client-surface") != "cli" {
				http.Error(w, "expected x-grok-client-surface: cli on device start", http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"device_code":"dc-1","user_code":"ABCD-EFGH","verification_uri":"https://accounts.x.ai/device","verification_uri_complete":"https://accounts.x.ai/device?user_code=ABCD-EFGH","interval":5,"expires_in":600}`))
		case "/oauth2/device/verify":
			verifyHeaders = r.Header.Clone()
			if verifySignInRedirect {
				w.Header().Set("Location", "/sign-in")
				w.WriteHeader(http.StatusFound)
				return
			}
			w.WriteHeader(http.StatusOK)
		case "/oauth2/device/approve":
			approveHeaders = r.Header.Clone()
			w.WriteHeader(http.StatusOK)
		case "/oauth2/token":
			lastTokenHeaders = r.Header.Clone()
			if r.Header.Get("x-grok-client-surface") != "cli" {
				http.Error(w, "expected x-grok-client-surface: cli", http.StatusBadRequest)
				return
			}
			if ssoTokenAttempts > 0 {
				ssoTokenAttempts--
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusPreconditionRequired)
				_, _ = w.Write([]byte(`{"error":"authorization_pending"}`))
				return
			}
			pollCount++
			w.Header().Set("Content-Type", "application/json")
			if pollCount == 1 {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":"slow_down"}`))
				return
			}
			if pollCount == 2 {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":"authorization_pending"}`))
				return
			}
			_, _ = w.Write([]byte(`{"access_token":"at-dev","refresh_token":"rt-dev","expires_in":3600}`))
		default:
			http.Error(w, "not found", http.StatusNotFound)
		}
	}))
	defer srv.Close()

	p, h := startTestPlugin(t, Endpoints{Auth: srv.URL, Accounts: srv.URL, CLIBase: srv.URL + "/v1"})
	curNow := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	p.fixedNowUnixNano.Store(curNow.UnixNano())
	advance := func(d time.Duration) {
		curNow = curNow.Add(d)
		p.fixedNowUnixNano.Store(curNow.UnixNano())
	}

	// Unauthenticated start & SSO convert requests must return 401.
	if unauth := h.DoAs(0, http.MethodPost, "/auth/device/start", nil, map[string]any{"proxy_ticket": "t1"}); unauth.GetStatus() != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauthenticated device start, got %d", unauth.GetStatus())
	}
	if unauthSSO := h.DoAs(0, http.MethodPost, "/auth/sso/convert", nil, map[string]any{"sso_token": "valid-sso", "proxy_ticket": "t1"}); unauthSSO.GetStatus() != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauthenticated sso convert, got %d", unauthSSO.GetStatus())
	}

	// Control characters in sso_token return 400 (never 502).
	if ctrlSSO := callRoute(t, h, "/auth/sso/convert", map[string]any{"sso_token": "bad\nsso", "proxy_ticket": "t1"}); ctrlSSO.GetStatus() != http.StatusBadRequest {
		t.Fatalf("expected 400 for control-char sso_token, got %d %s", ctrlSSO.GetStatus(), string(ctrlSSO.GetBody()))
	}

	// Device start + poll lock validation + cross-user protection + throttle + complete.
	st := callRoute(t, h, "/auth/device/start", map[string]any{"proxy_ticket": "t1", "team": true})
	if st.GetStatus() != http.StatusOK {
		t.Fatalf("device start failed: %d %s", st.GetStatus(), string(st.GetBody()))
	}
	sid := gjson.GetBytes(st.GetBody(), "data.session_id").String()
	if !pluginsdk.ValidLockName(devicePollLockName(sid)) {
		t.Fatalf("invalid lock name %q", devicePollLockName(sid))
	}

	// Another user polling User 1's session gets session_expired without hitting upstream.
	foreignPoll := h.DoAs(2, http.MethodPost, "/auth/device/poll", nil, map[string]any{"session_id": sid, "proxy_ticket": "t1"})
	if foreignPoll.GetStatus() != http.StatusBadRequest || pollCount != 0 {
		t.Fatalf("foreign user poll should fail before lock/upstream: status=%d pollCount=%d", foreignPoll.GetStatus(), pollCount)
	}

	p1 := callRoute(t, h, "/auth/device/poll", map[string]any{"session_id": sid, "proxy_ticket": "t1"})
	if gjson.GetBytes(p1.GetBody(), "data.status").String() != "pending" || gjson.GetBytes(p1.GetBody(), "data.interval").Int() != 10 {
		t.Fatalf("expected slow_down to bump interval to 10, got %s", string(p1.GetBody()))
	}

	// Polling again after only 2s is throttled locally via LastPollMs without hitting upstream!
	advance(2 * time.Second)
	throttled := callRoute(t, h, "/auth/device/poll", map[string]any{"session_id": sid, "proxy_ticket": "t1"})
	if gjson.GetBytes(throttled.GetBody(), "data.status").String() != "pending" || pollCount != 1 {
		t.Fatalf("expected early poll to be throttled locally: pollCount=%d body=%s", pollCount, string(throttled.GetBody()))
	}

	advance(10 * time.Second)
	p2 := callRoute(t, h, "/auth/device/poll", map[string]any{"session_id": sid, "proxy_ticket": "t1"})
	if gjson.GetBytes(p2.GetBody(), "data.status").String() != "pending" || gjson.GetBytes(p2.GetBody(), "data.interval").Int() != 10 {
		t.Fatalf("expected persisted interval 10 on subsequent pending poll, got %s", string(p2.GetBody()))
	}

	advance(10 * time.Second)
	p3 := callRoute(t, h, "/auth/device/poll", map[string]any{"session_id": sid, "proxy_ticket": "t1"})
	if gjson.GetBytes(p3.GetBody(), "data.status").String() != "complete" ||
		!isUUIDv4(gjson.GetBytes(p3.GetBody(), "data.credentials.agent_id").String()) {
		t.Fatalf("expected complete with generated UUIDv4 agent_id, got %s", string(p3.GetBody()))
	}

	// SSO invalid / sign-up redirect -> 401; 403/500 on accounts.x.ai -> 502; 302 sign-in on verify -> 401.
	if badSSO := callRoute(t, h, "/auth/sso/convert", map[string]any{"sso_token": "expired", "proxy_ticket": "t1"}); badSSO.GetStatus() != http.StatusUnauthorized {
		t.Fatalf("expected 401 for invalid sso, got %d", badSSO.GetStatus())
	}
	if signUpSSO := callRoute(t, h, "/auth/sso/convert", map[string]any{"sso_token": "signup-sso", "proxy_ticket": "t1"}); signUpSSO.GetStatus() != http.StatusUnauthorized {
		t.Fatalf("expected 401 for sign-up redirect, got %d", signUpSSO.GetStatus())
	}
	checkStatusOverride = http.StatusForbidden
	if forbiddenSSO := callRoute(t, h, "/auth/sso/convert", map[string]any{"sso_token": "valid-sso", "proxy_ticket": "t1"}); forbiddenSSO.GetStatus() != http.StatusBadGateway {
		t.Fatalf("expected 502 for 403 on accounts.x.ai, got %d", forbiddenSSO.GetStatus())
	}
	checkStatusOverride = 0

	verifySignInRedirect = true
	if redirVerify := callRoute(t, h, "/auth/sso/convert", map[string]any{"sso_token": "valid-sso", "proxy_ticket": "t1"}); redirVerify.GetStatus() != http.StatusUnauthorized {
		t.Fatalf("expected 401 when /oauth2/device/verify redirects to /sign-in, got %d %s", redirVerify.GetStatus(), string(redirVerify.GetBody()))
	}
	verifySignInRedirect = false

	// Multi-cookie string (`sso-rw=other; sso=valid-sso`) + Step 4 eventual-consistency polling + pure browser headers on verify/approve!
	ssoTokenAttempts = 2
	const ssoAgent = "123e4567-e89b-42d3-a456-426614174000"
	okSSO := callRoute(t, h, "/auth/sso/convert", map[string]any{
		"sso_token":         "sso-rw=other; cf_clearance=abc; sso=valid-sso",
		"proxy_ticket":      "t1",
		"client_version":    "1.9.0",
		"client_identifier": "grok-sso-cli",
		"user_agent":        "grok-sso-cli/1.9.0",
		"agent_id":          ssoAgent,
	})
	if okSSO.GetStatus() != http.StatusOK {
		t.Fatalf("sso convert failed: %d %s", okSSO.GetStatus(), string(okSSO.GetBody()))
	}
	if verifyHeaders.Get("x-grok-client-version") != "" || verifyHeaders.Get("x-grok-client-identifier") != "" ||
		approveHeaders.Get("x-grok-client-version") != "" || approveHeaders.Get("x-grok-client-identifier") != "" {
		t.Fatalf("browser verify/approve steps must NOT carry CLI x-grok-client-* headers: verify=%v approve=%v", verifyHeaders, approveHeaders)
	}
	if got := gjson.GetBytes(okSSO.GetBody(), "data.credentials.access_token").String(); got != "at-dev" {
		t.Fatalf("unexpected sso converted token: %q", got)
	}
	if gjson.GetBytes(okSSO.GetBody(), "data.credentials.agent_id").String() != ssoAgent ||
		gjson.GetBytes(okSSO.GetBody(), "data.credentials.client_version").String() != "1.9.0" ||
		gjson.GetBytes(okSSO.GetBody(), "data.credentials.client_identifier").String() != "grok-sso-cli" ||
		gjson.GetBytes(okSSO.GetBody(), "data.credentials.user_agent").String() != "grok-sso-cli/1.9.0" {
		t.Fatalf("sso convert did not apply identity overrides / agent_id: %s", string(okSSO.GetBody()))
	}
	if lastTokenHeaders.Get("x-grok-client-version") != "1.9.0" ||
		lastTokenHeaders.Get("x-grok-client-identifier") != "grok-sso-cli" ||
		lastTokenHeaders.Get("x-grok-client-surface") != "cli" ||
		lastTokenHeaders.Get("User-Agent") != "grok-sso-cli/1.9.0" {
		t.Fatalf("sso convert did not send identity overrides + surface=cli on token request: %v", lastTokenHeaders)
	}
}

func TestBuildModelsRequest(t *testing.T) {
	p, err := New(nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := p.BuildModelsRequest(context.Background(), &pluginv1.BuildModelsRequestRequest{
		Account: &pluginv1.Account{
			Id:              5,
			Type:            TypeOAuth,
			CredentialsJson: `{"access_token":"at-models"}`,
		},
	})
	if err != nil {
		t.Fatalf("BuildModelsRequest: %v", err)
	}
	if res.GetMethod() != http.MethodGet || res.GetUrl() != DefaultCLIBaseURL+"/models" {
		t.Fatalf("unexpected models request: %s %s", res.GetMethod(), res.GetUrl())
	}
	if res.GetHeaders()["x-grok-client-version"] != OfficialCLIVersion {
		t.Fatalf("missing CLI version header: %v", res.GetHeaders())
	}
}
