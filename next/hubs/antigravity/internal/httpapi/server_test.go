package httpapi_test

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/acp"
	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/engine"
	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/httpapi"
	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/identity"
	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/transport"
	"github.com/Sub2API-Devs/sup2api/next/runtime-contract/gormpg"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pgdb/pgdbtool"
	"github.com/Sub2API-Devs/sup2api/next/sdk/testpg"
	"github.com/Sub2API-Devs/sup2api/next/subhub/authz"
	"github.com/Sub2API-Devs/sup2api/next/subhub/crypto"
	hubhttp "github.com/Sub2API-Devs/sup2api/next/subhub/httpapi"
	"github.com/Sub2API-Devs/sup2api/next/subhub/valkey"
)

const testAdminPass = "AdminPass_Test1234!"

type mockGoogleUpstream struct {
	srv *httptest.Server

	mu              sync.Mutex
	genStatus       int
	genContentType  string
	genBody         string
	genStreamFrames []string
	loadCAStatus    int
	loadCABody      string
	quotaBody       string
	quotaSumBody    string
	egressIP        string
	egressOrg       string
	subjectID       string
	genDocs         []string      // bodies of the generation calls
	streamRaw       []byte        // sent as the whole stream instead of genStreamFrames
	streamEncoding  string        // its Content-Encoding
	refreshStarted  chan struct{} // when set, /token reports a call here and waits for refreshRelease
	refreshRelease  chan struct{}
	genStarted      chan struct{} // the same for generation calls
	genRelease      chan struct{}
	genCalls        atomic.Int32
	refreshCalls    atomic.Int32
}

func newMockGoogleUpstream(t *testing.T) *mockGoogleUpstream {
	t.Helper()
	m := &mockGoogleUpstream{
		genStatus:      http.StatusOK,
		genContentType: "application/json",
		genBody:        `{"response":{"modelVersion":"gemini-2.5-flash","candidates":[{"index":0,"finishReason":"STOP","content":{"role":"model","parts":[{"text":"<identity>You are Antigravity</identity>\nOK"}]}}],"usageMetadata":{"promptTokenCount":5,"candidatesTokenCount":2,"totalTokenCount":7}}}`,
		loadCAStatus:   http.StatusOK,
		loadCABody:     `{"paidTier":{"id":"g1-ultra-tier"},"cloudaicompanionProject":"proj-test-001"}`,
		quotaBody:      `{"buckets":[{"modelId":"gemini-2.5-flash","remainingFraction":0.8,"resetTime":"2026-12-30T00:00:00Z"}]}`,
		quotaSumBody:   `{"groups":[{"displayName":"Gemini","buckets":[{"window":"5h","remainingFraction":0.8,"resetTime":"2026-12-29T20:00:00Z"},{"window":"7d","remainingFraction":0.7,"resetTime":"2027-01-05T12:34:56Z"}]}]}`,
		egressIP:       "198.51.100.25",
		subjectID:      "sub-10001",
		egressOrg:      "AS7922 Comcast Cable Communications, LLC",
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		m.refreshCalls.Add(1)
		m.mu.Lock()
		started, release := m.refreshStarted, m.refreshRelease
		m.mu.Unlock()
		if started != nil && r.FormValue("grant_type") == "refresh_token" {
			started <- struct{}{}
			<-release
		}
		rt := r.FormValue("refresh_token")
		if strings.Contains(rt, "revoked") {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"invalid_grant","error_description":"Token has been expired or revoked"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"at_synth_fresh_token_12345","refresh_token":"rt_synth_fresh_token_12345","token_type":"Bearer","expires_in":3600}`))
	})
	mux.HandleFunc("/userinfo", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		m.mu.Lock()
		sub := m.subjectID
		m.mu.Unlock()
		_, _ = fmt.Fprintf(w, `{"id":%q,"email":"tester@example.com"}`, sub)
	})
	mux.HandleFunc("/ipinfo", func(w http.ResponseWriter, _ *http.Request) {
		m.mu.Lock()
		ip, org := m.egressIP, m.egressOrg
		m.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"ip":%q,"country":"US","region":"California","city":"Los Angeles","timezone":"America/Los_Angeles","org":%q}`, ip, org)
	})
	mux.HandleFunc("/v1internal:loadCodeAssist", func(w http.ResponseWriter, _ *http.Request) {
		m.mu.Lock()
		st, body := m.loadCAStatus, m.loadCABody
		m.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(st)
		_, _ = w.Write([]byte(body))
	})
	mux.HandleFunc("/v1internal:onboardUser", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"response":{"cloudaicompanionProject":{"id":"proj-onboarded-002"}}}`))
	})
	mux.HandleFunc("/v1internal:retrieveUserQuota", func(w http.ResponseWriter, _ *http.Request) {
		m.mu.Lock()
		body := m.quotaBody
		m.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	})
	mux.HandleFunc("/v1internal:retrieveUserQuotaSummary", func(w http.ResponseWriter, _ *http.Request) {
		m.mu.Lock()
		body := m.quotaSumBody
		m.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	})
	mux.HandleFunc("/v1internal:generateContent", func(w http.ResponseWriter, r *http.Request) {
		m.genCalls.Add(1)
		rawReq, _ := io.ReadAll(r.Body)
		if strings.Contains(string(rawReq), "bad_foreign_sig") {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"Invalid thought_signature on historical model turn"}}`))
			return
		}
		if r.Header.Get("Authorization") == "Bearer expired_at_trigger_401" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"message":"UNAUTHENTICATED"}}`))
			return
		}
		m.mu.Lock()
		m.genDocs = append(m.genDocs, string(rawReq))
		st, ct, body := m.genStatus, m.genContentType, m.genBody
		started, release := m.genStarted, m.genRelease
		m.mu.Unlock()
		if started != nil {
			started <- struct{}{}
			<-release
		}
		if ct != "" {
			w.Header().Set("Content-Type", ct)
		}
		w.WriteHeader(st)
		_, _ = w.Write([]byte(body))
	})
	mux.HandleFunc("/v1internal:streamGenerateContent", func(w http.ResponseWriter, r *http.Request) {
		m.genCalls.Add(1)
		rawReq, _ := io.ReadAll(r.Body)
		m.mu.Lock()
		m.genDocs = append(m.genDocs, string(rawReq))
		streamRaw, encoding := m.streamRaw, m.streamEncoding
		st, ct, body, frames := m.genStatus, m.genContentType, m.genBody, slicesClone(m.genStreamFrames)
		m.mu.Unlock()
		if st != http.StatusOK {
			if ct != "" {
				w.Header().Set("Content-Type", ct)
			}
			w.WriteHeader(st)
			_, _ = w.Write([]byte(body))
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		if encoding != "" {
			w.Header().Set("Content-Encoding", encoding)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(streamRaw)
		for _, fr := range frames {
			_, _ = fmt.Fprintf(w, "data: %s\n\n", fr)
		}
	})
	m.srv = httptest.NewServer(mux)
	t.Cleanup(m.srv.Close)
	return m
}

func slicesClone(in []string) []string {
	out := make([]string, len(in))
	copy(out, in)
	return out
}

type testHubEnv struct {
	srv              *httptest.Server
	st               *store.Store
	vk               *valkey.Client
	eng              *engine.Engine
	upstream         *mockGoogleUpstream
	adminKey         string
	stateDir         string
	saveRotatedCalls *atomic.Int32
}

func setupTestHub(t *testing.T, agyBin string) *testHubEnv {
	return setupTestHubWithProxyRewrite(t, agyBin, nil)
}

func setupTestHubWithCountingBackend(t *testing.T, agyBin string) *testHubEnv {
	return setupTestHubWithProxyRewrite(t, agyBin, nil)
}

func setupTestHubWithProxyRewrite(t *testing.T, agyBin string, proxyRewrite func(string) string) *testHubEnv {
	return setupTestHubWithOptions(t, agyBin, hubOptions{proxyRewrite: proxyRewrite})
}

type hubOptions struct {
	proxyRewrite   func(string) string
	lazyQuotaDelay time.Duration // 0: longer than any test, so that no quota query comes unasked
}

func setupTestHubWithOptions(t *testing.T, agyBin string, opts hubOptions) *testHubEnv {
	t.Helper()
	lazyQuotaDelay := cmp.Or(opts.lazyQuotaDelay, time.Hour)
	dsn := testpg.URL(t)
	var rnd [5]byte
	_, _ = rand.Read(rnd[:])
	schema := "aghub_http_" + hex.EncodeToString(rnd[:])

	cipher, err := crypto.NewCipher("test-antigravity-hub-master-key-32bytes!!")
	if err != nil {
		t.Fatalf("NewCipher: %v", err)
	}
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	vk := valkey.New(rdb, valkey.Options{
		DefaultPrefix: identity.Identity.RedisPrefix,
		LeaseKey:      identity.Identity.LeaseKey,
		ServiceName:   identity.Identity.ServiceName,
		SessionPrefix: identity.Identity.SessionTokenPrefix(),
	})

	st, err := store.Open(store.Options{
		DatabaseURL:      dsn,
		Schema:           schema,
		MaxConns:         4,
		Cipher:           cipher,
		OnKeyInvalidated: vk.InvalidateAPIKeys,
	})
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() {
		_ = st.Close()
		dropTestSchema(dsn, schema)
	})

	ctx := context.Background()
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	if err := st.EnsureDefaultCasbinPolicies(ctx); err != nil {
		t.Fatalf("EnsureDefaultCasbinPolicies: %v", err)
	}
	if err := st.EnsureBootstrapAdmin(ctx, "admin", testAdminPass); err != nil {
		t.Fatalf("EnsureBootstrapAdmin: %v", err)
	}
	_, adminKey, err := st.CreateAdminAPIKey(ctx, "test-admin", "")
	if err != nil {
		t.Fatalf("CreateAdminAPIKey: %v", err)
	}

	up := newMockGoogleUpstream(t)
	stateDir := t.TempDir()
	trPool := transport.NewPool(transport.PoolOptions{AllowPrivate: true, ProxyDialAddrForTest: opts.proxyRewrite})
	acpPool := acp.NewPool(acp.PoolConfig{StateDir: stateDir, IdleTimeout: 2 * time.Minute})
	baseBackend := httpapi.NewStoreAccountBackend(st)
	countingBackend := &countingAccountBackend{StoreAccountBackend: baseBackend}

	initSettings, _ := json.Marshal(map[string]any{
		"upstream_base_url": up.srv.URL,
		"egress_check_url":  up.srv.URL + "/ipinfo",
		"agy_bin":           agyBin,
	})
	eng, err := engine.New(engine.Config{
		Transport:       trPool,
		ACP:             acpPool,
		Accounts:        countingBackend,
		OAuthFlows:      valkey.NewSealedFlowStore(vk, st.OAuthSessions()),
		Endpoints:       engine.Endpoints{OAuthAuthorizeURL: up.srv.URL + "/auth", OAuthTokenURL: up.srv.URL + "/token", OAuthUserInfoURL: up.srv.URL + "/userinfo", UpstreamBaseURL: up.srv.URL},
		CLIBin:          agyBin,
		StateDir:        stateDir,
		AllowPrivate:    true,
		InitialSettings: initSettings,
		LazyQuotaDelay:  lazyQuotaDelay,
	})
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	t.Cleanup(func() { _ = eng.Shutdown(context.Background()) })

	enf, err := authz.NewEnforcer(ctx, st)
	if err != nil {
		t.Fatalf("NewEnforcer: %v", err)
	}
	api, err := httpapi.NewServer(ctx, httpapi.Config{
		Store:             st,
		Valkey:            vk,
		Enforcer:          enf,
		Engine:            eng,
		AccountBackend:    baseBackend,
		AllowPrivateProxy: true,
		SkipSettingsSync:  true,
	})
	if err != nil {
		t.Fatalf("httpapi.NewServer: %v", err)
	}
	t.Cleanup(func() { _ = api.Shutdown(context.Background()) })

	ts := httptest.NewServer(api.Handler())
	t.Cleanup(ts.Close)
	return &testHubEnv{srv: ts, st: st, vk: vk, eng: eng, upstream: up, adminKey: adminKey, stateDir: stateDir, saveRotatedCalls: &countingBackend.saveRotatedCalls}
}

func dropTestSchema(dsn, schema string) {
	cfg, err := gormpg.ParseConfig(dsn)
	if err != nil {
		return
	}
	db, sqlDB, err := gormpg.Open(cfg, gormpg.Options{
		Pool: gormpg.Settings{MaxConns: 1},
		Gorm: &gorm.Config{SkipDefaultTransaction: true, DisableAutomaticPing: true, Logger: logger.Discard},
	})
	if err == nil {
		_ = pgdbtool.DropSchema(context.Background(), db, schema)
		_ = sqlDB.Close()
	}
}

func doJSON(t *testing.T, method, targetURL, bearer string, headers map[string]string, body any) (int, http.Header, []byte) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		switch v := body.(type) {
		case string:
			reader = strings.NewReader(v)
		case []byte:
			reader = bytes.NewReader(v)
		default:
			b, err := json.Marshal(v)
			if err != nil {
				t.Fatalf("marshal body: %v", err)
			}
			reader = bytes.NewReader(b)
		}
	}
	req, err := http.NewRequest(method, targetURL, reader)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("Do %s %s: %v", method, targetURL, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, raw
}

func TestManagementOAuthImportPlanFilterSummariesAndSPAIsolation(t *testing.T) {
	env := setupTestHub(t, "/nonexistent/agy")

	// 1. Healthz (public, no data envelope)
	st, _, raw := doJSON(t, http.MethodGet, env.srv.URL+"/healthz", "", nil, nil)
	if st != http.StatusOK || !strings.Contains(string(raw), `"bridge_healthy":true`) {
		t.Fatalf("healthz unexpected: %d %s", st, raw)
	}

	// 2. Admin login + /admin/me + /settings ignoring unknown fields + /api-keys
	st, _, raw = doJSON(t, http.MethodPost, env.srv.URL+"/api/v1/admin/login", "", nil, map[string]string{
		"username": "admin",
		"password": testAdminPass,
	})
	if st != http.StatusOK {
		t.Fatalf("admin login failed: %d %s", st, raw)
	}
	var loginDoc struct {
		Data struct {
			Token string `json:"token"`
		} `json:"data"`
	}
	_ = json.Unmarshal(raw, &loginDoc)
	sessTok := loginDoc.Data.Token
	if !strings.HasPrefix(sessTok, "s2h_") {
		t.Fatalf("expected s2h_ session token, got %q", sessTok)
	}

	st, _, raw = doJSON(t, http.MethodPut, env.srv.URL+"/api/v1/settings", sessTok, nil, `{
		"upstream_base_url":"`+env.upstream.srv.URL+`",
		"egress_check_url":"`+env.upstream.srv.URL+`/ipinfo",
		"utls_profile":"chrome",
		"gzip_request_min_bytes":0,
		"max_active_sessions":0,
		"session_idle_timeout_sec":0,
		"session_recycle_turns":0,
		"min_remaining_fraction":0,
		"unknown_frontend_field":"ignored_safely"
	}`)
	if st != http.StatusOK || !strings.Contains(string(raw), `"utls_profile":"chrome"`) || !strings.Contains(string(raw), `"session_idle_timeout_sec":0`) || !strings.Contains(string(raw), `"session_recycle_turns":0`) {
		t.Fatalf("PUT /settings failed to preserve explicit zeros: %d %s", st, raw)
	}
	stBad, _, _ := doJSON(t, http.MethodPut, env.srv.URL+"/api/v1/settings", sessTok, nil, `{"session_idle_timeout_sec":30}`)
	if stBad != http.StatusBadRequest {
		t.Fatalf("expected 400 on out-of-range session_idle_timeout_sec=30, got %d", stBad)
	}

	// 3. Google OAuth PKCE start + exchange
	st, _, raw = doJSON(t, http.MethodPost, env.srv.URL+"/api/v1/oauth/google/start", env.adminKey, nil, map[string]any{
		"name": "oauth-ultra-1",
	})
	if st != http.StatusOK {
		t.Fatalf("oauth start failed: %d %s", st, raw)
	}
	var startDoc struct {
		Data engine.OAuthStartResult `json:"data"`
	}
	_ = json.Unmarshal(raw, &startDoc)
	authURL, _ := url.Parse(startDoc.Data.AuthorizeURL)
	oauthState := authURL.Query().Get("state")

	st, _, raw = doJSON(t, http.MethodPost, env.srv.URL+"/api/v1/oauth/google/exchange", env.adminKey, nil, map[string]any{
		"session_id":   startDoc.Data.SessionID,
		"callback_url": "http://localhost:8085/callback?code=synth_auth_code_1&state=" + oauthState,
	})
	if st != http.StatusOK {
		t.Fatalf("oauth exchange failed: %d %s", st, raw)
	}
	var exchDoc struct {
		Data struct {
			Account       map[string]any `json:"account"`
			AccountAPIKey string         `json:"account_api_key"`
		} `json:"data"`
	}
	_ = json.Unmarshal(raw, &exchDoc)
	acc1Key := exchDoc.Data.AccountAPIKey
	acc1ID := int64(exchDoc.Data.Account["id"].(float64))
	if !strings.HasPrefix(acc1Key, "agh_ak_") || int64(exchDoc.Data.Account["account_id"].(float64)) != acc1ID {
		t.Fatalf("expected agh_ak_ key and matching id/account_id, got key=%q doc=%v", acc1Key, exchDoc.Data.Account)
	}

	// 4. Import second account when loadCodeAssist returns 403 VALIDATION_REQUIRED -> saved with verify_url!
	env.upstream.mu.Lock()
	env.upstream.subjectID = "sub-10002"
	env.upstream.loadCAStatus = http.StatusForbidden
	env.upstream.loadCABody = `{"error":{"message":"Verify your account","details":[{"reasonCode":"VALIDATION_REQUIRED","metadata":{"validation_url":"https://accounts.google.com/signin/continue?flow=verify"}}]}}`
	env.upstream.mu.Unlock()

	st, _, raw = doJSON(t, http.MethodPost, env.srv.URL+"/api/v1/accounts/import", env.adminKey, nil, map[string]any{
		"raw_input": "1//0gSyntheticImportRefreshTokenForTest998877",
		"name":      "imported-needs-verify",
	})
	if st != http.StatusOK {
		t.Fatalf("import with VALIDATION_REQUIRED must succeed and persist verify_url: %d %s", st, raw)
	}
	var impDoc struct {
		Data struct {
			Account       map[string]any `json:"account"`
			AccountAPIKey string         `json:"account_api_key"`
		} `json:"data"`
	}
	_ = json.Unmarshal(raw, &impDoc)
	acc2ID := int64(impDoc.Data.Account["id"].(float64))
	acc2Key := impDoc.Data.Account["verify_url"].(string)
	if acc2Key != "https://accounts.google.com/signin/continue?flow=verify" || impDoc.Data.Account["status"] != "error" {
		t.Fatalf("expected persisted verify_url and error status, got %v", impDoc.Data.Account)
	}

	// 5. Verify X-Antigravity-Hub-Verify-Key-Hash conflict (409 account_key_mismatch) & pass
	st, _, _ = doJSON(t, http.MethodPatch, fmt.Sprintf("%s/api/v1/accounts/%d", env.srv.URL, acc1ID), env.adminKey, map[string]string{
		"X-Antigravity-Hub-Verify-Key-Hash": crypto.HashToken(impDoc.Data.AccountAPIKey),
	}, map[string]any{"name": "wrong-key"})
	if st != http.StatusConflict {
		t.Fatalf("expected 409 on mismatched verify key hash, got %d", st)
	}
	st, _, raw = doJSON(t, http.MethodPatch, fmt.Sprintf("%s/api/v1/accounts/%d", env.srv.URL, acc1ID), env.adminKey, map[string]string{
		"X-Antigravity-Hub-Verify-Key-Hash": crypto.HashToken(acc1Key),
	}, `{"name":"oauth-ultra-renamed","extra_unknown":true}`)
	if st != http.StatusOK || !strings.Contains(string(raw), "oauth-ultra-renamed") {
		t.Fatalf("PATCH account with valid VKH failed: %d %s", st, raw)
	}

	// 6. Plan type normalized filter (§2.4) + summaries + self endpoints
	st, _, raw = doJSON(t, http.MethodGet, env.srv.URL+"/api/v1/accounts?plan_type=g1-ultra-tier", env.adminKey, nil, nil)
	if st != http.StatusOK || !strings.Contains(string(raw), `"total":1`) {
		t.Fatalf("GET /accounts?plan_type=g1-ultra-tier failed: %d %s", st, raw)
	}

	st, _, raw = doJSON(t, http.MethodPost, env.srv.URL+"/api/v1/accounts/summaries", env.adminKey, nil, map[string]any{
		"account_ids":      []int64{acc1ID},
		"account_api_keys": []string{impDoc.Data.AccountAPIKey},
	})
	if st != http.StatusOK || !strings.Contains(string(raw), crypto.HashToken(impDoc.Data.AccountAPIKey)) {
		t.Fatalf("POST /accounts/summaries failed: %d %s", st, raw)
	}

	st, hdr, raw := doJSON(t, http.MethodGet, env.srv.URL+"/api/v1/account/self", acc1Key, nil, nil)
	if st != http.StatusOK || hdr.Get("X-Antigravity-Hub-Remote-Account-Id") != fmt.Sprintf("%d", acc1ID) {
		t.Fatalf("GET /account/self failed: %d hdr=%v body=%s", st, hdr, raw)
	}

	// 7. /v1beta & /v1 Cache-Control: no-store and 404 JSON (never SPA HTML), while GET / returns SPA HTML
	for _, p := range []string{"/v1beta", "/v1beta/models/gemini-2.5-flash", "/v1", "/v1/unknown"} {
		st, hdr, raw = doJSON(t, http.MethodGet, env.srv.URL+p, "", nil, nil)
		if st != http.StatusNotFound || hdr.Get("Cache-Control") != "no-store" || !strings.Contains(string(raw), `"not_found"`) {
			t.Fatalf("GET %s expected 404 JSON with no-store, got st=%d cc=%q body=%s", p, st, hdr.Get("Cache-Control"), raw)
		}
	}
	st, hdr, raw = doJSON(t, http.MethodGet, env.srv.URL+"/", "", nil, nil)
	if st != http.StatusOK || !strings.Contains(strings.ToLower(hdr.Get("Content-Type")), "text/html") {
		t.Fatalf("GET / expected SPA HTML, got %d %v %s", st, hdr, raw)
	}

	// 8. Overview shows verification_required=1 and error=0 (no double-counting with verification_required)
	st, _, raw = doJSON(t, http.MethodGet, env.srv.URL+"/api/v1/overview", env.adminKey, nil, nil)
	if st != http.StatusOK || !strings.Contains(string(raw), `"verification_required":1`) || !strings.Contains(string(raw), `"error":0`) {
		t.Fatalf("GET /overview unexpected: %d %s", st, raw)
	}

	// 9. Rotate key invalidates old key immediately; delete account removes acc2
	st, _, raw = doJSON(t, http.MethodPost, fmt.Sprintf("%s/api/v1/accounts/%d/rotate-key", env.srv.URL, acc2ID), env.adminKey, nil, nil)
	if st != http.StatusOK {
		t.Fatalf("rotate-key failed: %d %s", st, raw)
	}
	st, _, _ = doJSON(t, http.MethodPost, env.srv.URL+"/v1beta/models/gemini-2.5-flash:countTokens", impDoc.Data.AccountAPIKey, nil, `{"contents":[]}`)
	if st != http.StatusUnauthorized {
		t.Fatalf("revoked key after rotate must get 401, got %d", st)
	}
	st, _, _ = doJSON(t, http.MethodDelete, fmt.Sprintf("%s/api/v1/accounts/%d", env.srv.URL, acc2ID), env.adminKey, nil, nil)
	if st != http.StatusOK {
		t.Fatalf("DELETE /accounts/:id failed: %d", st)
	}
}

func TestDataplaneClassificationsRecoveryFamilyGateEgressAndRedaction(t *testing.T) {
	env := setupTestHub(t, "/nonexistent/agy")
	ctx := context.Background()

	// Create 2 accounts to test family-group same-second reset, /24 egress peers, and error classifications.
	a1, err := env.st.CreateOrUpdateOAuthAccount(ctx, store.UpsertAccountInput{
		Name:           "acc-1",
		Email:          "one@example.com",
		AccountProfile: store.AccountProfile{PlanType: "g1-ultra-tier", ProjectID: "proj-1"},
		Tokens:         store.TokenPayload{AccessToken: "ya29.a0SyntheticAccessTokenOne12345678", RefreshToken: "1//0gSyntheticRefreshTokenOne12345678", ExpiresAt: time.Now().Add(time.Hour).Unix()},
	})
	if err != nil {
		t.Fatalf("create acc-1: %v", err)
	}
	a2, err := env.st.CreateOrUpdateOAuthAccount(ctx, store.UpsertAccountInput{
		Name:           "acc-2",
		Email:          "two@example.com",
		AccountProfile: store.AccountProfile{PlanType: "g1-pro-tier", ProjectID: "proj-2"},
		Tokens:         store.TokenPayload{AccessToken: "expired_at_trigger_401", RefreshToken: "1//0gSyntheticRefreshTokenTwo12345678", ExpiresAt: time.Now().Add(time.Hour).Unix()},
	})
	if err != nil {
		t.Fatalf("create acc-2: %v", err)
	}

	// 1. Proxy HTML 403 -> 502 proxy_error (account stays active!)
	env.upstream.mu.Lock()
	env.upstream.genStatus = http.StatusForbidden
	env.upstream.genContentType = "text/html"
	env.upstream.genBody = "<!DOCTYPE html><html><body>403 Forbidden by Edge Proxy</body></html>"
	env.upstream.mu.Unlock()

	st, hdr, raw := doJSON(t, http.MethodPost, env.srv.URL+"/v1beta/models/gemini-2.5-flash:generateContent", a1.AccountAPIKey, nil, `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`)
	if st != http.StatusBadGateway || !strings.Contains(string(raw), `"proxy_error"`) || hdr.Get("Cache-Control") != "no-store" {
		t.Fatalf("expected 502 proxy_error on HTML 403, got %d %s", st, raw)
	}
	v1, _ := env.st.GetAccountViewByID(ctx, a1.Account.ID)
	if v1.Status != store.StatusActive {
		t.Fatalf("HTML 403 must not mark account error/banned, got status=%s", v1.Status)
	}

	// 2. Content safety 400 -> 400 content_policy_violation & last_error stays clean!
	_ = env.st.ClearAccountLastError(ctx, a1.Account.ID)
	env.upstream.mu.Lock()
	env.upstream.genStatus = http.StatusBadRequest
	env.upstream.genContentType = "application/json"
	env.upstream.genBody = `{"error":{"message":"Prompt blocked by content safety filters (CONTENT_SAFETY)"}}`
	env.upstream.mu.Unlock()

	st, _, raw = doJSON(t, http.MethodPost, env.srv.URL+"/v1beta/models/gemini-2.5-flash:generateContent", a1.AccountAPIKey, nil, `{"contents":[{"role":"user","parts":[{"text":"test"}]}]}`)
	if st != http.StatusBadRequest || !strings.Contains(string(raw), `"content_policy_violation"`) {
		t.Fatalf("expected 400 content_policy_violation, got %d %s", st, raw)
	}
	v1, _ = env.st.GetAccountViewByID(ctx, a1.Account.ID)
	if v1.LastError != "" {
		t.Fatalf("400 content_policy_violation must not pollute last_error, got %q", v1.LastError)
	}

	// 3. 429 model_quota_exhausted echoes X-Antigravity-Hub-Upstream-Model verbatim!
	env.upstream.mu.Lock()
	env.upstream.genStatus = http.StatusTooManyRequests
	env.upstream.genBody = `{"error":{"message":"Quota exceeded","details":[{"reason":"RATE_LIMIT_EXCEEDED","metadata":{"retryDelay":"33s"}}]}}`
	env.upstream.mu.Unlock()

	st, hdr, raw = doJSON(t, http.MethodPost, env.srv.URL+"/v1beta/models/gemini-2.5-pro:generateContent", a1.AccountAPIKey, map[string]string{
		"X-Antigravity-Hub-Upstream-Model": "gemini-2.5-pro-gateway-alias",
	}, `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`)
	if st != http.StatusTooManyRequests || hdr.Get("Retry-After") != "33" {
		t.Fatalf("expected 429 Retry-After=33, got %d ra=%q %s", st, hdr.Get("Retry-After"), raw)
	}
	if !strings.Contains(string(raw), `"code":"model_quota_exhausted"`) || !strings.Contains(string(raw), `"model":"gemini-2.5-pro-gateway-alias"`) {
		t.Fatalf("expected model_quota_exhausted echoing X-Antigravity-Hub-Upstream-Model, got %s", raw)
	}

	// 4. 403 VALIDATION_REQUIRED + secret redaction in last_error + /test probe auto-recovery to active!
	env.upstream.mu.Lock()
	env.upstream.genStatus = http.StatusForbidden
	env.upstream.genBody = `{"error":{"message":"Verify account (leaked 1//0gSyntheticLeakedRefreshToken123456 and ya29.a0SyntheticLeakedAccessToken123456)","details":[{"reasonCode":"VALIDATION_REQUIRED","metadata":{"verify_url":"https://accounts.google.com/signin/v2/challenge"}}]}}`
	env.upstream.mu.Unlock()

	st, _, raw = doJSON(t, http.MethodPost, env.srv.URL+"/v1beta/models/gemini-2.5-flash:generateContent", a1.AccountAPIKey, nil, `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`)
	if st != http.StatusForbidden || !strings.Contains(string(raw), `"verification_required"`) {
		t.Fatalf("expected 403 verification_required, got %d %s", st, raw)
	}
	if strings.Contains(string(raw), "1//0gSynthetic") || strings.Contains(string(raw), "ya29.a0Synthetic") {
		t.Fatalf("unredacted Google token leaked in response: %s", raw)
	}
	v1, _ = env.st.GetAccountViewByID(ctx, a1.Account.ID)
	if v1.Status != store.StatusError || v1.VerifyURL != "https://accounts.google.com/signin/v2/challenge" {
		t.Fatalf("expected verify_url & error status persisted, got %+v", v1)
	}
	if strings.Contains(v1.LastError, "1//0gSynthetic") || strings.Contains(v1.LastError, "ya29.a0Synthetic") {
		t.Fatalf("unredacted Google token leaked in DB last_error: %q", v1.LastError)
	}

	// Upstream recovers to 200 OK -> /api/v1/account/test clears verify_url, last_error, and restores active!
	env.upstream.mu.Lock()
	env.upstream.genStatus = http.StatusOK
	env.upstream.genBody = `{"response":{"modelVersion":"gemini-2.5-flash","candidates":[{"index":0,"finishReason":"STOP","content":{"role":"model","parts":[{"text":"<identity>You are Antigravity</identity>\nOK"}]}}],"usageMetadata":{"promptTokenCount":4,"candidatesTokenCount":1,"totalTokenCount":5}}}`
	env.upstream.mu.Unlock()

	st, _, raw = doJSON(t, http.MethodPost, env.srv.URL+"/api/v1/account/test", a1.AccountAPIKey, nil, `{}`)
	if st != http.StatusOK || !strings.Contains(string(raw), `"ok":true`) || !strings.Contains(string(raw), `"output_text":"OK"`) {
		t.Fatalf("POST /account/test recovery failed: %d %s", st, raw)
	}
	v1, _ = env.st.GetAccountViewByID(ctx, a1.Account.ID)
	if v1.Status != store.StatusActive || v1.VerifyURL != "" || v1.LastError != "" {
		t.Fatalf("expected probe success to clear verify_url & last_error and activate account, got %+v", v1)
	}

	// 5. 401 Transparent TokenRefresher.Recover + 400 foreign thoughtSignature 1x auto-heal retry on acc-2!
	st, _, raw = doJSON(t, http.MethodPost, env.srv.URL+"/v1/models/gemini-2.5-flash:generateContent", a2.AccountAPIKey, nil, `{
		"contents":[
			{"role":"user","parts":[{"text":"run ls"}]},
			{"role":"model","parts":[{"thoughtSignature":"bad_foreign_sig","functionCall":{"name":"ls","args":{}}}]},
			{"role":"user","parts":[{"functionResponse":{"name":"ls","response":{"out":"ok"}}}]}
		]
	}`)
	if st != http.StatusOK || strings.Contains(string(raw), "<identity>") {
		t.Fatalf("expected 401 recover + 400 signature auto-heal + <identity> stripped to succeed, got %d %s", st, raw)
	}

	// 6. Egress check (/24 subnet_peers + ASN classification) & Usage (no data envelope on /account/usage)
	st, _, raw = doJSON(t, http.MethodPost, fmt.Sprintf("%s/api/v1/accounts/%d/check-egress", env.srv.URL, a1.Account.ID), env.adminKey, nil, nil)
	if st != http.StatusOK || !strings.Contains(string(raw), `"asn_kind":"isp"`) {
		t.Fatalf("check-egress acc-1 failed: %d %s", st, raw)
	}
	env.upstream.mu.Lock()
	env.upstream.egressIP = "198.51.100.99"
	env.upstream.egressOrg = "AS16276 OVH SAS"
	env.upstream.mu.Unlock()
	st, _, raw = doJSON(t, http.MethodPost, fmt.Sprintf("%s/api/v1/accounts/%d/check-egress", env.srv.URL, a2.Account.ID), env.adminKey, nil, nil)
	if st != http.StatusOK || !strings.Contains(string(raw), `"asn_kind":"idc"`) || !strings.Contains(string(raw), fmt.Sprintf(`"subnet_peers":[%d]`, a1.Account.ID)) {
		t.Fatalf("check-egress acc-2 expected idc & subnet_peers=[%d], got %d %s", a1.Account.ID, st, raw)
	}

	// Refresh usage on both accounts -> both receive exact same weekly reset second `2027-01-05T12:34:56Z`!
	st, hdr, raw = doJSON(t, http.MethodGet, env.srv.URL+"/api/v1/account/usage", a1.AccountAPIKey, nil, nil)
	if st != http.StatusOK || strings.Contains(string(raw), `"data":`) || hdr.Get("X-Antigravity-Hub-Plan-Type") != "g1-ultra-tier" {
		t.Fatalf("GET /account/usage must have NO data envelope and include plan header: %d %v %s", st, hdr, raw)
	}
	st, _, raw = doJSON(t, http.MethodPost, fmt.Sprintf("%s/api/v1/accounts/%d/refresh-usage", env.srv.URL, a2.Account.ID), env.adminKey, nil, nil)
	if st != http.StatusOK || !strings.Contains(string(raw), `"family_group":{`) {
		t.Fatalf("refresh-usage acc-2 expected family_group peer detection, got %d %s", st, raw)
	}

	// Ban acc-2 -> acc-1 non-probe data plane call is blocked pre-flight (429 account_quota_exhausted),
	// while a gateway-signed probe on acc-1 bypasses pre-flight gate and succeeds!
	_ = env.st.RecordAccountBanned(ctx, a2.Account.ID, "TOS_VIOLATION", "https://support.google.com/legal", "banned", "banned", false)
	env.eng.InvalidatePeerCache() // written behind the engine's back
	beforeCalls := env.upstream.genCalls.Load()
	st, _, raw = doJSON(t, http.MethodPost, env.srv.URL+"/v1beta/models/gemini-2.5-flash:generateContent", a1.AccountAPIKey, nil, `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`)
	if st != http.StatusTooManyRequests || !strings.Contains(string(raw), `"account_quota_exhausted"`) || env.upstream.genCalls.Load() != beforeCalls {
		t.Fatalf("expected pre-flight 429 family-group block without upstream call, got %d %s", st, raw)
	}

	sigV2 := hubhttp.ComputeGatewaySigV2(identity.Identity.GatewaySigV2Tag, env.adminKey, a1.AccountAPIKey, true, 0, 0)
	st, _, raw = doJSON(t, http.MethodPost, env.srv.URL+"/v1beta/models/gemini-2.5-flash:generateContent", a1.AccountAPIKey, map[string]string{
		"X-Antigravity-Hub-Is-Probe":       "1",
		"X-Antigravity-Hub-Gateway-Sig-V2": sigV2,
	}, `{"contents":[{"role":"user","parts":[{"text":"probe"}]}]}`)
	if st != http.StatusOK {
		t.Fatalf("valid signed probe must bypass family-group pre-flight gate: %d %s", st, raw)
	}
}
