package httpapi_test

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/tidwall/gjson"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/runtime-contract/gormpg"
)

func loginTestAdmin(t *testing.T, env *hubTestEnv) string {
	t.Helper()
	st, _, raw := env.doJSON(t, http.MethodPost, "/api/v1/admin/login", "", nil, map[string]string{
		"username": "admin",
		"password": "e2e-admin-secret-pw",
	})
	if st != http.StatusOK {
		t.Fatalf("admin login status = %d, body = %s", st, raw)
	}
	tok := gjson.GetBytes(raw, "data.token").Str
	if tok == "" {
		t.Fatalf("missing login token in %s", raw)
	}
	return tok
}

func importTestAccount(t *testing.T, env *hubTestEnv, adminTok string, extra map[string]any) (int64, string) {
	t.Helper()
	jwtTok := makeSyntheticJWT("remed@example.com", "org-remed-01", "pro", "2027-06-01T00:00:00Z", "n1", env.upstream.now.Unix(), env.upstream.now.Add(24*time.Hour).Unix())
	payload := map[string]any{
		"name":          "remed-acc",
		"access_token":  jwtTok,
		"refresh_token": "rt_initial_keep",
		"id_token":      jwtTok,
	}
	for k, v := range extra {
		payload[k] = v
	}
	st, _, raw := env.doJSON(t, http.MethodPost, "/api/v1/accounts/import", adminTok, nil, payload)
	if st != http.StatusOK {
		t.Fatalf("import account status = %d, body = %s", st, raw)
	}
	accID := gjson.GetBytes(raw, "data.account.id").Int()
	ak := gjson.GetBytes(raw, "data.account_api_key").Str
	if accID <= 0 || ak == "" {
		t.Fatalf("unexpected import response: %s", raw)
	}
	return accID, ak
}

func TestAuditRemediationWSPreInitSingleLineageCapacityAndAbnormalClose(t *testing.T) {
	env := bootHubTestEnv(t)
	adminTok := loginTestAdmin(t, env)
	_, ak := importTestAccount(t, env, adminTok, nil)

	// Set ws_max_connections = 1 so Frame #1 / Frame #2 would fail if reserveWSBudget were double-called,
	// and a concurrent second WS connection triggers 426 local_ws_capacity!
	st, _, raw := env.doJSON(t, http.MethodPut, "/api/v1/settings", adminTok, nil, map[string]any{
		"native_websocket_enabled": true,
		"ws_max_connections":       1,
	})
	if st != http.StatusOK {
		t.Fatalf("PUT /api/v1/settings: %d %s", st, raw)
	}

	wsInitB64 := base64.RawURLEncoding.EncodeToString([]byte(`{"model":"gpt-6-alias"}`))
	wsURL := "ws" + strings.TrimPrefix(env.httpSrv.URL, "http") + "/v1/responses"
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()

	wsHdr := http.Header{}
	wsHdr.Set("Authorization", "Bearer "+ak)
	wsHdr.Set("X-Codex-Hub-WS-Init", wsInitB64)
	wsHdr.Set("X-Codex-Hub-Upstream-Model", "gpt-5.4-codex")

	conn1, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPHeader: wsHdr})
	if err != nil {
		t.Fatalf("WS Dial 1 failed: %v", err)
	}
	defer conn1.CloseNow()

	// Concurrent 2nd physical WS connection under ws_max_connections=1 must return 426 local_ws_capacity!
	_, resp2, err2 := websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPHeader: wsHdr})
	if err2 == nil {
		t.Fatal("expected 2nd concurrent WS dial to be rejected by ws_max_connections=1")
	}
	if resp2 == nil || resp2.StatusCode != http.StatusUpgradeRequired {
		t.Fatalf("2nd WS dial status = %v (err=%v), want 426", resp2, err2)
	}
	body2, _ := io.ReadAll(resp2.Body)
	_ = resp2.Body.Close()
	if gjson.GetBytes(body2, "error.code").Str != "local_ws_capacity" {
		t.Fatalf("expected error.code=local_ws_capacity, got %s", body2)
	}

	// Frame #1 (real response.create, no prompt_cache_key): must reuse EXACT 101 handshake lineage & UpstreamModel!
	if err := conn1.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create","model":"gpt-6-alias","input":"turn one"}`)); err != nil {
		t.Fatalf("Write Frame #1: %v", err)
	}
	// Read rate_limits + response.completed for Turn 1.
	for range 2 {
		if _, _, rErr := conn1.Read(ctx); rErr != nil {
			t.Fatalf("Read Turn 1 reply: %v", rErr)
		}
	}

	// Frame #2 on same WS connection: must keep same thread/session/window, derive FRESH turn_id,
	// and preserve Frame #2's own per-turn mapped model instead of stale Turn-1 handshake UpstreamModel!
	if err := conn1.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create","model":"gpt-5.6-sol","input":"turn two"}`)); err != nil {
		t.Fatalf("Write Frame #2: %v", err)
	}
	if _, _, rErr := conn1.Read(ctx); rErr != nil {
		t.Fatalf("Read Turn 2 reply: %v", rErr)
	}
	_ = conn1.Close(websocket.StatusNormalClosure, "")

	frames, headers := env.upstream.recordedWSFrames()
	if len(headers) != 1 || len(frames) != 2 {
		t.Fatalf("recorded %d ws handshakes and %d frames, want 1 and 2", len(headers), len(frames))
	}
	hs := headers[0]
	hsTurnID := gjson.Get(hs.Get("X-Codex-Turn-Metadata"), "turn_id").Str
	f1 := gjson.ParseBytes(frames[0])
	f2 := gjson.ParseBytes(frames[1])

	if f1.Get("model").Str != "gpt-5.4-codex" || f2.Get("model").Str != "gpt-5.6-sol" {
		t.Fatalf("WS frame models mismatch: f1=%s (want gpt-5.4-codex) f2=%s (want gpt-5.6-sol)", f1.Get("model").Str, f2.Get("model").Str)
	}
	if f1.Get("client_metadata.thread_id").Str != hs.Get("Thread-Id") ||
		f1.Get("client_metadata.session_id").Str != hs.Get("Session-Id") ||
		f1.Get("client_metadata.x-codex-window-id").Str != hs.Get("X-Codex-Window-Id") ||
		f1.Get("client_metadata.turn_id").Str != hsTurnID {
		t.Fatalf("Frame #1 client_metadata %s mismatched 101 handshake (thr=%s sess=%s win=%s turn=%s)",
			f1.Get("client_metadata").Raw, hs.Get("Thread-Id"), hs.Get("Session-Id"), hs.Get("X-Codex-Window-Id"), hsTurnID)
	}
	if f2.Get("client_metadata.thread_id").Str != hs.Get("Thread-Id") ||
		f2.Get("client_metadata.x-codex-window-id").Str != hs.Get("X-Codex-Window-Id") ||
		f2.Get("client_metadata.turn_id").Str == hsTurnID {
		t.Fatalf("Frame #2 expected same thread/window and fresh turn_id != %s, got %s", hsTurnID, f2.Get("client_metadata").Raw)
	}

	// Raise ws_max_connections and test abnormal upstream TCP drop -> downstream receives 1011 StatusInternalError!
	_, _, _ = env.doJSON(t, http.MethodPut, "/api/v1/settings", adminTok, nil, map[string]any{
		"native_websocket_enabled": true,
		"ws_max_connections":       8,
	})
	abruptHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upConn, aErr := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if aErr != nil {
			return
		}
		// Immediately tear down underlying TCP socket without sending an RFC 6455 close frame!
		_ = upConn.CloseNow()
	})
	env.upstream.wsOverride.Store(&abruptHandler)
	defer env.upstream.wsOverride.Store(nil)

	connDrop, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{
			"Authorization":       []string{"Bearer " + ak},
			"X-Codex-Hub-WS-Init": []string{wsInitB64},
		},
	})
	if err != nil {
		t.Fatalf("WS Dial for abrupt drop test failed: %v", err)
	}
	defer connDrop.CloseNow()

	_, _, readErr := connDrop.Read(ctx)
	if gotClose := websocket.CloseStatus(readErr); gotClose != websocket.StatusInternalError {
		t.Fatalf("downstream close code on abnormal upstream disconnect = %d (err=%v), want %d (1011 StatusInternalError)", gotClose, readErr, websocket.StatusInternalError)
	}
}

func TestAuditRemediationDisabledEnforcementAtomicTransitionAndValkeyEviction(t *testing.T) {
	env := bootHubTestEnv(t)
	adminTok := loginTestAdmin(t, env)
	accID, ak := importTestAccount(t, env, adminTok, nil)

	// Warm Valkey key cache via /api/v1/account/info (and verify nil reset_credits_updated_at is omitted!).
	st, _, infoRaw := env.doJSON(t, http.MethodGet, "/api/v1/account/info", ak, nil, nil)
	if st != http.StatusOK {
		t.Fatalf("GET /api/v1/account/info: %d %s", st, infoRaw)
	}
	if gjson.GetBytes(infoRaw, "data.reset_credits_updated_at").Exists() {
		t.Fatalf("reset_credits_updated_at must be omitted when nil so outer plugin Exists() is false: %s", infoRaw)
	}

	// Simulate in-flight /v1/responses request racing with admin PATCH status = "disabled".
	enteredUpstream := make(chan struct{})
	releaseUpstream := make(chan struct{})
	raceHandler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(enteredUpstream)
		<-releaseUpstream
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Codex-Primary-Used-Percent", "100")
		w.Header().Set("X-Codex-Primary-Window-Minutes", "300")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":{"type":"usage_limit_reached","message":"window full"}}`))
	})
	env.upstream.responsesOverride.Store(&raceHandler)

	inflightDone := make(chan int, 1)
	go func() {
		code, _, _ := env.doJSON(t, http.MethodPost, "/v1/responses", ak, nil, map[string]any{
			"model": "gpt-5.4-codex",
			"input": "hello",
		})
		inflightDone <- code
	}()

	<-enteredUpstream
	// Admin disables the account while request is mid-flight!
	patchCode, _, patchRaw := env.doJSON(t, http.MethodPatch, fmt.Sprintf("/api/v1/accounts/%d", accID), adminTok, nil, map[string]any{
		"status": "disabled",
	})
	if patchCode != http.StatusOK {
		close(releaseUpstream)
		t.Fatalf("PATCH status=disabled: %d %s", patchCode, patchRaw)
	}
	// Verify bound key hash was immediately evicted from Valkey cache!
	if _, cErr := env.vk.GetCachedAPIKey(context.Background(), ak); cErr == nil {
		close(releaseUpstream)
		t.Fatal("expected PATCH status=disabled to evict bound cxh_ak_ key from Valkey cache")
	}

	close(releaseUpstream)
	<-inflightDone
	env.upstream.responsesOverride.Store(nil)

	// Account status MUST remain "disabled" (NEVER overwritten to "rate_limited"!).
	getCode, _, getRaw := env.doJSON(t, http.MethodGet, fmt.Sprintf("/api/v1/accounts/%d", accID), adminTok, nil, nil)
	if getCode != http.StatusOK || gjson.GetBytes(getRaw, "data.status").Str != store.StatusDisabled {
		t.Fatalf("expected status to remain disabled after in-flight 429, got %d %s", getCode, getRaw)
	}

	// ALL 4 /api/v1/account/* routes must return 403 account_disabled when status == "disabled"!
	for _, ep := range []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/api/v1/account/info"},
		{http.MethodGet, "/api/v1/account/usage"},
		{http.MethodGet, "/api/v1/account/reset-credits"},
		{http.MethodPost, "/api/v1/account/reset-credits/consume"},
	} {
		code, _, body := env.doJSON(t, ep.method, ep.path, ak, nil, nil)
		if code != http.StatusForbidden || gjson.GetBytes(body, "error.code").Str != "account_disabled" {
			t.Fatalf("%s %s on disabled account = %d %s, want 403 account_disabled", ep.method, ep.path, code, body)
		}
	}

	// Disable the admin user while holding an active Valkey session and verify control-plane immediately rejects with 401 unauthorized!
	ctx := context.Background()
	adminUser, err := env.st.AuthenticateUser(ctx, "admin", "e2e-admin-secret-pw")
	if err != nil {
		t.Fatalf("AuthenticateUser(admin): %v", err)
	}
	setTestUserStatusDirect(t, env, adminUser.ID, store.StatusDisabled)
	meCode, _, meRaw := env.doJSON(t, http.MethodGet, "/api/v1/admin/me", adminTok, nil, nil)
	if meCode != http.StatusUnauthorized || gjson.GetBytes(meRaw, "error.code").Str != "unauthorized" {
		t.Fatalf("GET /api/v1/admin/me for disabled user = %d %s, want 401 unauthorized", meCode, meRaw)
	}
}

func TestAuditRemediationReauthProxyPersonaInheritanceAndRefreshTokenPreservation(t *testing.T) {
	env := bootHubTestEnv(t)
	adminTok := loginTestAdmin(t, env)
	instID := engine.NewUUIDv4()

	// Use env.upstream.srv.URL as a valid HTTP proxy URL in test (direct bridge mode ignores proxy transport or routes via HTTP proxy).
	savedProxy := "http://resuser:respass@198.51.100.88:8080"
	accID, _ := importTestAccount(t, env, adminTok, map[string]any{
		"proxy_url":       savedProxy,
		"installation_id": instID,
		"originator":      "codex_vscode",
		"user_agent":      "codex_vscode/0.180.0 (Windows 11; x86_64)",
		"refresh_token":   "rt_precious_do_not_wipe",
	})

	// 1. Re-auth via POST /api/v1/accounts/import omitting proxy_url, persona, and refresh_token!
	newJWT := makeSyntheticJWT("remed@example.com", "org-remed-01", "pro", "2027-08-01T00:00:00Z", "n2", env.upstream.now.Unix(), env.upstream.now.Add(48*time.Hour).Unix())
	impSt, _, impRaw := env.doJSON(t, http.MethodPost, "/api/v1/accounts/import", adminTok, nil, map[string]any{
		"account_id":   accID,
		"access_token": newJWT,
		"id_token":     newJWT,
		// refresh_token, proxy_url, installation_id, originator, user_agent ALL omitted!
	})
	if impSt != http.StatusOK {
		t.Fatalf("reauth import status = %d, body = %s", impSt, impRaw)
	}
	accDoc := gjson.GetBytes(impRaw, "data.account")
	if accDoc.Get("installation_id").Str != instID ||
		accDoc.Get("originator").Str != "codex_vscode" ||
		!strings.Contains(accDoc.Get("proxy_display").Str, "198.51.100.88:8080") {
		t.Fatalf("reauth import lost saved proxy/persona: %s", impRaw)
	}
	rt, err := env.st.GetAccountRuntimeByID(context.Background(), accID)
	if err != nil {
		t.Fatalf("GetAccountRuntimeByID: %v", err)
	}
	if rt.ProxyURL != savedProxy || rt.Tokens.RefreshToken != "rt_precious_do_not_wipe" {
		t.Fatalf("expected preserved ProxyURL=%q and RefreshToken=rt_precious_do_not_wipe, got proxy=%q rt=%q", savedProxy, rt.ProxyURL, rt.Tokens.RefreshToken)
	}

	// 2. OAuth PKCE start + exchange for account_id with omitted proxy/persona inherits saved proxy & persona!
	// Clear proxy first to local mock proxy-compatible empty or update proxy to upstream URL?
	// Wait: in ForceDirect test mode, bridge.DoHTTP uses direct HTTP transport which connects through ProxyURL!
	// So if savedProxy is unreachable 198.51.100.88:8080, StartDeviceOAuth WILL attempt to connect to 198.51.100.88:8080 (proving it inherited savedProxy instead of bypassing to direct)!
	// Let's point the account's saved proxy to a real local HTTP proxy httptest.Server that records proxy hits and forwards to env.upstream.srv!
	var proxyHits int
	localProxy := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyHits++
		outReq, _ := http.NewRequestWithContext(r.Context(), r.Method, env.upstream.srv.URL+r.URL.RequestURI(), r.Body)
		outReq.Header = r.Header.Clone()
		resp, dErr := http.DefaultClient.Do(outReq)
		if dErr != nil {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		for k, vals := range resp.Header {
			for _, v := range vals {
				w.Header().Add(k, v)
			}
		}
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, resp.Body)
	})
	proxySrv := newLocalHTTPServer(t, localProxy)
	patchSt, _, patchRaw := env.doJSON(t, http.MethodPatch, fmt.Sprintf("/api/v1/accounts/%d", accID), adminTok, nil, map[string]any{
		"proxy_url": proxySrv,
	})
	if patchSt != http.StatusOK {
		t.Fatalf("patch account to local proxy: %d %s", patchSt, patchRaw)
	}

	// Call POST /api/v1/oauth/device/start with ONLY {"account_id": accID} (NO proxy_url in request!).
	devSt, _, devRaw := env.doJSON(t, http.MethodPost, "/api/v1/oauth/device/start", adminTok, nil, map[string]any{
		"account_id": accID,
	})
	if devSt != http.StatusOK {
		t.Fatalf("POST /api/v1/oauth/device/start: %d %s", devSt, devRaw)
	}
	if proxyHits == 0 {
		t.Fatal("StartDeviceOAuth bypassed the account's saved proxy_url during in-place re-authorization!")
	}
}

func newLocalHTTPServer(t *testing.T, h http.Handler) string {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv.URL
}

func setTestUserStatusDirect(t *testing.T, env *hubTestEnv, userID int64, status string) {
	t.Helper()
	cfg, err := gormpg.ParseConfig(env.dsn)
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	cfg.RuntimeParams["search_path"] = env.schema
	db, sqlDB, err := gormpg.Open(cfg, gormpg.Options{
		Pool: gormpg.Settings{MaxConns: 1},
		Gorm: &gorm.Config{SkipDefaultTransaction: true, DisableAutomaticPing: true, Logger: logger.Discard},
	})
	if err != nil {
		t.Fatalf("gormpg.Open: %v", err)
	}
	defer sqlDB.Close()
	if err := db.Model(&store.User{}).Where("id = ?", userID).Update("status", status).Error; err != nil {
		t.Fatalf("update test user status: %v", err)
	}
}
