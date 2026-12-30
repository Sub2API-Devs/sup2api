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
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/acp"
	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/acp/agytest"
	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/engine"
	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/httpapi"
	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/identity"
	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/runtime-contract/gormpg"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pgdb/pgdbtool"
	"github.com/Sub2API-Devs/sup2api/next/sdk/testpg"
	"github.com/Sub2API-Devs/sup2api/next/subhub/authz"
	"github.com/Sub2API-Devs/sup2api/next/subhub/crypto"
	hubhttp "github.com/Sub2API-Devs/sup2api/next/subhub/httpapi"
	"github.com/Sub2API-Devs/sup2api/next/subhub/valkey"
)

const testAdminPass = "AdminPass_Test1234!"

type testHubEnv struct {
	srv            *httptest.Server
	st             *store.Store
	eng            *engine.Engine
	agy            *agytest.CLI // unused when the test brings its own
	adminKey       string
	stateDir       string
	schema         string
	saveStateCalls *atomic.Int32
	backend        *countingAccountBackend // what the engine uses
}

func setupTestHub(t *testing.T) *testHubEnv { return setupTestHubWithOptions(t, hubOptions{}) }

type hubOptions struct {
	schema         string        // of another Hub, whose database this one takes over
	agyBin         string        // instead of agytest
	lazyQuotaDelay time.Duration // 0: longer than any test, so that no quota query comes unasked
}

func setupTestHubWithOptions(t *testing.T, opts hubOptions) *testHubEnv {
	t.Helper()
	lazyQuotaDelay := cmp.Or(opts.lazyQuotaDelay, time.Hour)
	dsn := testpg.URL(t)
	var rnd [5]byte
	_, _ = rand.Read(rnd[:])
	schema := cmp.Or(opts.schema, "aghub_http_"+hex.EncodeToString(rnd[:]))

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

	agy := agytest.New(t)
	agyBin := cmp.Or(opts.agyBin, agy.Bin)
	stateDir := t.TempDir()
	acpPool := acp.NewPool(acp.PoolConfig{StateDir: stateDir, IdleTimeout: 2 * time.Minute})
	baseBackend := httpapi.NewStoreAccountBackend(st)
	countingBackend := &countingAccountBackend{StoreAccountBackend: baseBackend}

	// Written by a release that could also do without agy: the settings of that way are gone and must not stop the start.
	initSettings := []byte(`{"upstream_engine":"utls","upstream_base_url":"https://example.com","utls_profile":"chrome","agy_bin":"/former/agy"}`)
	eng, err := engine.New(engine.Config{
		ACP:             acpPool,
		Accounts:        countingBackend,
		OAuthFlows:      valkey.NewSealedFlowStore(vk, st.OAuthSessions()),
		CLIBin:          agyBin,
		StateDir:        stateDir,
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
	})
	if err != nil {
		t.Fatalf("httpapi.NewServer: %v", err)
	}
	t.Cleanup(func() { _ = api.Shutdown(context.Background()) })

	ts := httptest.NewServer(api.Handler())
	t.Cleanup(ts.Close)
	return &testHubEnv{srv: ts, st: st, eng: eng, agy: agy, adminKey: adminKey, stateDir: stateDir, schema: schema, saveStateCalls: &countingBackend.saveStateCalls, backend: countingBackend}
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
	env := setupTestHub(t)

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
		"utls_profile":"chrome",
		"max_active_sessions":0,
		"session_idle_timeout_sec":0,
		"session_recycle_turns":0,
		"min_remaining_fraction":0,
		"unknown_frontend_field":"ignored_safely"
	}`)
	if st != http.StatusOK || strings.Contains(string(raw), "utls_profile") || !strings.Contains(string(raw), `"session_idle_timeout_sec":0`) || !strings.Contains(string(raw), `"session_recycle_turns":0`) {
		t.Fatalf("PUT /settings failed to preserve explicit zeros: %d %s", st, raw)
	}
	stBad, _, _ := doJSON(t, http.MethodPut, env.srv.URL+"/api/v1/settings", sessTok, nil, `{"session_idle_timeout_sec":30}`)
	if stBad != http.StatusBadRequest {
		t.Fatalf("expected 400 on out-of-range session_idle_timeout_sec=30, got %d", stBad)
	}

	// 3. The login of agy, start + exchange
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
		"callback_url": "https://antigravity.google/oauth-callback?code=synth_auth_code_1&state=" + oauthState,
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

	// 4. Import second account when Google answers 403 VALIDATION_REQUIRED -> saved with verify_url!
	env.agy.Set(func(b *agytest.Behavior) {
		b.Email, b.SessionError = "second@example.com", "Authentication required"
		b.SessionLog = "HTTP 403 VALIDATION_REQUIRED: Verify your account https://accounts.google.com/signin/continue?flow=verify"
	})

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
	env := setupTestHub(t)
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
		Tokens:         store.TokenPayload{AccessToken: "stale_at_trigger_401", RefreshToken: "1//0gSyntheticRefreshTokenTwo12345678", ExpiresAt: time.Now().Add(time.Hour).Unix()},
	})
	if err != nil {
		t.Fatalf("create acc-2: %v", err)
	}

	// 1. Proxy HTML 403 -> 502 proxy_error (account stays active!)
	promptError := func(text string) { env.agy.Set(func(b *agytest.Behavior) { b.PromptError = text }) }
	promptError("HTTP 403 Forbidden: <!DOCTYPE html><html><body>403 Forbidden by Edge Proxy, TOS_VIOLATION</body></html>")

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
	promptError("Prompt blocked by content safety filters")

	st, _, raw = doJSON(t, http.MethodPost, env.srv.URL+"/v1beta/models/gemini-2.5-flash:generateContent", a1.AccountAPIKey, nil, `{"contents":[{"role":"user","parts":[{"text":"test"}]}]}`)
	if st != http.StatusBadRequest || !strings.Contains(string(raw), `"content_policy_violation"`) {
		t.Fatalf("expected 400 content_policy_violation, got %d %s", st, raw)
	}
	v1, _ = env.st.GetAccountViewByID(ctx, a1.Account.ID)
	if v1.LastError != "" {
		t.Fatalf("400 content_policy_violation must not pollute last_error, got %q", v1.LastError)
	}

	// 3. 429 model_quota_exhausted echoes X-Antigravity-Hub-Upstream-Model verbatim!
	promptError(`HTTP 429: RATE_LIMIT_EXCEEDED quota exceeded {"retryDelay": "33s"}`)

	st, hdr, raw = doJSON(t, http.MethodPost, env.srv.URL+"/v1beta/models/gemini-2.5-pro:generateContent", a1.AccountAPIKey, map[string]string{
		"X-Antigravity-Hub-Upstream-Model": "gemini-2.5-pro-gateway-alias",
	}, `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`)
	if st != http.StatusTooManyRequests || hdr.Get("Retry-After") != "38" {
		t.Fatalf("expected 429 Retry-After=38 (33 s and the margin), got %d ra=%q %s", st, hdr.Get("Retry-After"), raw)
	}
	if !strings.Contains(string(raw), `"code":"model_quota_exhausted"`) || !strings.Contains(string(raw), `"model":"gemini-2.5-pro-gateway-alias"`) {
		t.Fatalf("expected model_quota_exhausted echoing X-Antigravity-Hub-Upstream-Model, got %s", raw)
	}

	// 4. 403 VALIDATION_REQUIRED + secret redaction in last_error + /test probe auto-recovery to active!
	promptError("HTTP 403 VALIDATION_REQUIRED: Verify account (leaked 1//0gSyntheticLeakedRefreshToken123456 and ya29.a0SyntheticLeakedAccessToken123456) https://accounts.google.com/signin/v2/challenge")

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
	env.agy.Set(func(b *agytest.Behavior) {
		b.PromptError, b.Answer = "", []string{"<identity>You are Antigravity</ident", "ity>\nOK"}
	})

	st, _, raw = doJSON(t, http.MethodPost, env.srv.URL+"/api/v1/account/test", a1.AccountAPIKey, nil, `{}`)
	if st != http.StatusOK || !strings.Contains(string(raw), `"ok":true`) || !strings.Contains(string(raw), `"output_text":"OK"`) {
		t.Fatalf("POST /account/test recovery failed: %d %s", st, raw)
	}
	v1, _ = env.st.GetAccountViewByID(ctx, a1.Account.ID)
	if v1.Status != store.StatusActive || v1.VerifyURL != "" || v1.LastError != "" {
		t.Fatalf("expected probe success to clear verify_url & last_error and activate account, got %+v", v1)
	}

	// 5. A refused access token is replaced by agy, unseen by the caller; a signature of another account does no harm.
	st, _, raw = doJSON(t, http.MethodPost, env.srv.URL+"/v1/models/gemini-2.5-flash:generateContent", a2.AccountAPIKey, nil, `{
		"contents":[
			{"role":"user","parts":[{"text":"run ls"}]},
			{"role":"model","parts":[{"thoughtSignature":"bad_foreign_sig","functionCall":{"name":"ls","args":{}}}]},
			{"role":"user","parts":[{"functionResponse":{"name":"ls","response":{"out":"ok"}}}]}
		]
	}`)
	if st != http.StatusOK || strings.Contains(string(raw), "<identity>") {
		t.Fatalf("expected 401 recovery and <identity> stripped, got %d %s", st, raw)
	}

	// 6. Egress check (/24 subnet_peers + ASN classification) & Usage (no data envelope on /account/usage)
	// What an earlier release measured about the exits still counts.
	for id, exit := range map[int64]string{
		a1.Account.ID: `{"ip":"198.51.100.25","org":"AS7922 Comcast Cable Communications, LLC","checked_at":"2026-12-29T00:00:00Z"}`,
		a2.Account.ID: `{"ip":"198.51.100.99","org":"AS16276 OVH SAS","checked_at":"2026-12-29T00:00:00Z"}`,
	} {
		if err := env.st.UpdateAccountEgressJSON(ctx, id, exit); err != nil {
			t.Fatal(err)
		}
	}
	st, _, raw = doJSON(t, http.MethodPost, fmt.Sprintf("%s/api/v1/accounts/%d/check-egress", env.srv.URL, a1.Account.ID), env.adminKey, nil, nil)
	if st != http.StatusOK || !strings.Contains(string(raw), `"asn_kind":"isp"`) {
		t.Fatalf("check-egress acc-1 failed: %d %s", st, raw)
	}
	st, _, raw = doJSON(t, http.MethodPost, fmt.Sprintf("%s/api/v1/accounts/%d/check-egress", env.srv.URL, a2.Account.ID), env.adminKey, nil, nil)
	if st != http.StatusOK || !strings.Contains(string(raw), `"asn_kind":"idc"`) || !strings.Contains(string(raw), fmt.Sprintf(`"subnet_peers":[%d]`, a1.Account.ID)) {
		t.Fatalf("check-egress acc-2 expected idc & subnet_peers=[%d], got %d %s", a1.Account.ID, st, raw)
	}

	// Refresh usage on both accounts -> both receive exact same weekly reset second!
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
	beforeCalls := len(env.agy.Calls("prompt"))
	st, _, raw = doJSON(t, http.MethodPost, env.srv.URL+"/v1beta/models/gemini-2.5-flash:generateContent", a1.AccountAPIKey, nil, `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`)
	if st != http.StatusTooManyRequests || !strings.Contains(string(raw), `"account_quota_exhausted"`) || len(env.agy.Calls("prompt")) != beforeCalls {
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
