package httpapi_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/store"
)

func TestParityAccountSelfSettingsSummariesAndUsageHeaders(t *testing.T) {
	env := bootHubTestEnv(t)
	adminTok := loginTestAdmin(t, env)
	nowUnix := env.upstream.now.Unix()

	// 1. Import account with pin_user_agent_version=true + older 0.175.0 first-party UA.
	// The OS must not be one tests run on: the host's own 0.175.0 TUI User-Agent is a legacy
	// default and counts as unset (Ubuntu 24.04 CI runners produce "Ubuntu 24.4.0").
	pinnedUA := "codex-tui/0.175.0 (Ubuntu 22.4.0; x86_64) xterm-256color (codex-tui; 0.175.0)"
	jwtTok := makeSyntheticJWT("pin@example.com", "org-pin-1", "plus", "2027-08-01T00:00:00Z", "p1", nowUnix, nowUnix+7200)
	accID, ak := importTestAccount(t, env, adminTok, map[string]any{
		"name":                   "pinned-account",
		"access_token":           jwtTok,
		"id_token":               jwtTok,
		"originator":             "codex-tui",
		"user_agent":             pinnedUA,
		"pin_user_agent_version": true,
	})

	// Outbound /v1/responses MUST send the pinned User-Agent verbatim (RuntimeToEngineInfo copies PinUserAgentVersion=true!).
	stResp, _, _ := env.doJSON(t, http.MethodPost, "/v1/responses", ak, nil, map[string]any{
		"model": "gpt-5.4-codex",
		"input": "check pinned ua",
	})
	if stResp != http.StatusOK {
		t.Fatalf("POST /v1/responses = %d", stResp)
	}
	upReq, ok := env.upstream.lastRequestForPath("/backend-api/codex/responses")
	if !ok || upReq.Headers.Get("User-Agent") != pinnedUA {
		t.Fatalf("upstream User-Agent = %q, want the pinned %q", upReq.Headers.Get("User-Agent"), pinnedUA)
	}

	// 2. PATCH /api/v1/accounts/:id supports installation_id (UUIDv4 validated) & pin_user_agent_version.
	badInstSt, _, _ := env.doJSON(t, http.MethodPatch, fmt.Sprintf("/api/v1/accounts/%d", accID), adminTok, nil, map[string]any{
		"installation_id": "invalid-uuid",
	})
	if badInstSt != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid installation_id, got %d", badInstSt)
	}
	validInst := "123e4567-e89b-42d3-a456-426614174000"
	patchSt, _, patchBody := env.doJSON(t, http.MethodPatch, fmt.Sprintf("/api/v1/accounts/%d", accID), adminTok, nil, map[string]any{
		"installation_id":        validInst,
		"pin_user_agent_version": true,
	})
	if patchSt != http.StatusOK || gjson.GetBytes(patchBody, "data.installation_id").Str != validInst ||
		!gjson.GetBytes(patchBody, "data.pin_user_agent_version").Bool() {
		t.Fatalf("PATCH /api/v1/accounts/%d = %d %s", accID, patchSt, patchBody)
	}

	// 3. PATCH /api/v1/account/self (authenticated via cxh_ak_...): metadata edit, disable (revoking WS), and re-enable!
	selfInst := "550e8400-e29b-41d4-a716-446655440099"
	selfSt, _, selfRaw := env.doJSON(t, http.MethodPatch, "/api/v1/account/self", ak, nil, map[string]any{
		"name":                     "self-edited-name",
		"installation_id":          selfInst,
		"auto_reset_mode":          "on",
		"auto_reset_threshold_dir": "gte",
		"auto_reset_days":          2.0,
		"auto_credits_mode":        "on",
	})
	if selfSt != http.StatusOK || gjson.GetBytes(selfRaw, "data.account_id").Int() != accID ||
		gjson.GetBytes(selfRaw, "data.name").Str != "self-edited-name" ||
		gjson.GetBytes(selfRaw, "data.installation_id").Str != selfInst {
		t.Fatalf("PATCH /api/v1/account/self = %d %s", selfSt, selfRaw)
	}

	// Reject non-active/disabled status on self PATCH
	badSelfSt, _, _ := env.doJSON(t, http.MethodPatch, "/api/v1/account/self", ak, nil, map[string]any{
		"status": "rate_limited",
	})
	if badSelfSt != http.StatusBadRequest {
		t.Fatalf("expected 400 for status=rate_limited on self PATCH, got %d", badSelfSt)
	}

	// Disable via PATCH /api/v1/account/self -> dataplane blocked with 403, then re-enable via PATCH /api/v1/account/self!
	disSt, _, disRaw := env.doJSON(t, http.MethodPatch, "/api/v1/account/self", ak, nil, map[string]any{"status": "disabled"})
	if disSt != http.StatusOK || gjson.GetBytes(disRaw, "data.status").Str != store.StatusDisabled {
		t.Fatalf("self disable = %d %s", disSt, disRaw)
	}
	dpDisSt, _, _ := env.doJSON(t, http.MethodPost, "/v1/responses", ak, nil, map[string]any{"model": "gpt-5.4-codex", "input": "hi"})
	if dpDisSt != http.StatusForbidden {
		t.Fatalf("disabled account dataplane = %d, want 403", dpDisSt)
	}
	enSt, _, enRaw := env.doJSON(t, http.MethodPatch, "/api/v1/account/self", ak, nil, map[string]any{"status": "active"})
	if enSt != http.StatusOK || gjson.GetBytes(enRaw, "data.status").Str != store.StatusActive {
		t.Fatalf("self re-enable = %d %s", enSt, enRaw)
	}

	// 4. GET /api/v1/account/usage returns X-Codex-Hub-* metadata headers (including cleared header on downgrade to free!).
	usageSt, usageHdr, _ := env.doJSON(t, http.MethodGet, "/api/v1/account/usage", ak, nil, nil)
	if usageSt != http.StatusOK {
		t.Fatalf("GET /api/v1/account/usage = %d", usageSt)
	}
	if usageHdr.Get("X-Codex-Hub-Remote-Account-Id") != fmt.Sprintf("%d", accID) ||
		usageHdr.Get("X-Codex-Hub-Email") != "pin@example.com" ||
		usageHdr.Get("X-Codex-Hub-Plan-Type") != "pro" ||
		usageHdr.Get("X-Codex-Hub-Subscription-Active-Until") != "2027-08-01T00:00:00Z" ||
		usageHdr.Get("X-Codex-Hub-Token-Expires-At") == "" {
		t.Fatalf("unexpected /account/usage headers: %+v", usageHdr)
	}

	// Simulate downgrade to "free" on wham/usage -> X-Codex-Hub-Subscription-Cleared: 1 & empty Active-Until!
	env.upstream.usagePlanOverride.Store("free")
	freeSt, freeHdr, _ := env.doJSON(t, http.MethodGet, "/api/v1/account/usage", ak, nil, nil)
	env.upstream.usagePlanOverride.Store("")
	if freeSt != http.StatusOK || freeHdr.Get("X-Codex-Hub-Plan-Type") != "free" ||
		freeHdr.Get("X-Codex-Hub-Subscription-Active-Until") != "" ||
		freeHdr.Get("X-Codex-Hub-Subscription-Cleared") != "1" {
		t.Fatalf("free plan /account/usage headers = %+v (status=%d)", freeHdr, freeSt)
	}

	// 5. GET /api/v1/settings exposes empty configured_originator / configured_user_agent when using built-in defaults,
	// and PUT /api/v1/settings updates them while keeping backward-compatible originator / user_agent keys!
	initSetSt, _, initSetBody := env.doJSON(t, http.MethodGet, "/api/v1/settings", adminTok, nil, nil)
	if initSetSt != http.StatusOK ||
		!gjson.GetBytes(initSetBody, "data.configured_originator").Exists() ||
		gjson.GetBytes(initSetBody, "data.configured_originator").Str != "" ||
		!gjson.GetBytes(initSetBody, "data.configured_user_agent").Exists() ||
		gjson.GetBytes(initSetBody, "data.configured_user_agent").Str != "" ||
		gjson.GetBytes(initSetBody, "data.originator").Str == "" ||
		gjson.GetBytes(initSetBody, "data.user_agent").Str == "" {
		t.Fatalf("GET /api/v1/settings default configured_* mismatch: %d %s", initSetSt, initSetBody)
	}

	// PUT /api/v1/settings compatibility: default_user_agent, default_originator, turn_pool_size=128, native_websocket=false -> 503 WS!
	setSt, _, setBody := env.doJSON(t, http.MethodPut, "/api/v1/settings", adminTok, nil, map[string]any{
		"default_originator":        "Codex CLI",
		"default_user_agent":        "Codex CLI/0.180.0 (Linux; x86_64) xterm",
		"session_pool_size":         64,
		"session_ttl_minutes":       1440,
		"turn_pool_size":            128,
		"turn_ttl_minutes":          1440,
		"ws_max_connections":        1024,
		"native_websocket":          false,
		"telemetry_enabled":         true,
		"encrypted_rectify_enabled": true,
		"auto_reset_enabled":        true,
		"auto_reset_threshold_dir":  "gte",
		"auto_reset_days":           1.0,
		"auto_credits_enabled":      true,
	})
	if setSt != http.StatusOK || gjson.GetBytes(setBody, "data.turn_pool_size").Int() != 128 ||
		gjson.GetBytes(setBody, "data.native_websocket").Bool() ||
		gjson.GetBytes(setBody, "data.default_originator").Str != "Codex CLI" ||
		gjson.GetBytes(setBody, "data.configured_originator").Str != "Codex CLI" ||
		gjson.GetBytes(setBody, "data.configured_user_agent").Str != "Codex CLI/0.180.0 (Linux; x86_64) xterm" {
		t.Fatalf("PUT /api/v1/settings = %d %s", setSt, setBody)
	}

	wsURL := "ws" + strings.TrimPrefix(env.httpSrv.URL, "http") + "/v1/responses"
	wsConn, wsRefusal, wsErr := websocket.Dial(context.Background(), wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": []string{"Bearer " + ak}},
	})
	if wsErr == nil {
		_ = wsConn.CloseNow()
		t.Fatal("expected WS dial to fail with 503 when native_websocket=false")
	}
	if wsRefusal == nil || wsRefusal.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("WS refusal when native_websocket=false = %+v, want 503", wsRefusal)
	}
	wsRefBody, _ := io.ReadAll(wsRefusal.Body)
	_ = wsRefusal.Body.Close()
	if gjson.GetBytes(wsRefBody, "error.code").Str != "websocket_disabled" {
		t.Fatalf("expected error.code=websocket_disabled on 503 WS refusal, got %s", wsRefBody)
	}

	// Re-enable native_websocket for subsequent summaries / WS checks.
	_, _, _ = env.doJSON(t, http.MethodPut, "/api/v1/settings", adminTok, nil, map[string]any{
		"native_websocket": true,
	})

	// 5b. Full GET /api/v1/settings -> modify fields while keeping configured_originator & configured_user_agent -> PUT /api/v1/settings round-trip!
	rtGetSt, _, rtGetBody := env.doJSON(t, http.MethodGet, "/api/v1/settings", adminTok, nil, nil)
	if rtGetSt != http.StatusOK {
		t.Fatalf("round-trip GET /api/v1/settings = %d %s", rtGetSt, rtGetBody)
	}
	var rtEnvelope struct {
		Data map[string]any `json:"data"`
	}
	if err := json.Unmarshal(rtGetBody, &rtEnvelope); err != nil || rtEnvelope.Data == nil {
		t.Fatalf("unmarshal GET /api/v1/settings data: %v (%s)", err, rtGetBody)
	}
	if _, ok := rtEnvelope.Data["configured_originator"]; !ok {
		t.Fatalf("expected configured_originator in GET /api/v1/settings response: %v", rtEnvelope.Data)
	}
	if _, ok := rtEnvelope.Data["configured_user_agent"]; !ok {
		t.Fatalf("expected configured_user_agent in GET /api/v1/settings response: %v", rtEnvelope.Data)
	}
	rtEnvelope.Data["auto_reset_enabled"] = true
	rtEnvelope.Data["auto_reset_days"] = 4.0
	rtEnvelope.Data["originator"] = "Codex Desktop"
	rtPutSt, _, rtPutBody := env.doJSON(t, http.MethodPut, "/api/v1/settings", adminTok, nil, rtEnvelope.Data)
	if rtPutSt != http.StatusOK ||
		!gjson.GetBytes(rtPutBody, "data.auto_reset_enabled").Bool() ||
		gjson.GetBytes(rtPutBody, "data.auto_reset_days").Float() != 4.0 ||
		gjson.GetBytes(rtPutBody, "data.originator").Str != "Codex Desktop" ||
		gjson.GetBytes(rtPutBody, "data.configured_originator").Str != "Codex Desktop" {
		t.Fatalf("round-trip PUT /api/v1/settings with configured_* = %d %s", rtPutSt, rtPutBody)
	}
	rtVerifySt, _, rtVerifyBody := env.doJSON(t, http.MethodGet, "/api/v1/settings", adminTok, nil, nil)
	if rtVerifySt != http.StatusOK ||
		!gjson.GetBytes(rtVerifyBody, "data.auto_reset_enabled").Bool() ||
		gjson.GetBytes(rtVerifyBody, "data.auto_reset_days").Float() != 4.0 ||
		gjson.GetBytes(rtVerifyBody, "data.originator").Str != "Codex Desktop" ||
		gjson.GetBytes(rtVerifyBody, "data.configured_originator").Str != "Codex Desktop" {
		t.Fatalf("persisted GET /api/v1/settings after round-trip = %d %s", rtVerifySt, rtVerifyBody)
	}

	// 6. POST /api/v1/accounts/summaries with account_ids & auto_history!
	// Trigger an auto_reset via pure-body 429 first so auto_history is populated!
	reset7d := nowUnix + 5*86400
	pureBody429 := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(fmt.Sprintf(`{"error":{"code":"usage_limit_reached","resets_at":%d}}`, reset7d)))
	})
	env.upstream.responsesOverride.Store(&pureBody429)
	st429, hdr429, _ := env.doJSON(t, http.MethodPost, "/v1/responses", ak, nil, map[string]any{
		"model": "gpt-5.4-codex",
		"input": "trigger pure-body 429 auto-reset",
	})
	env.upstream.responsesOverride.Store(nil)
	if st429 != http.StatusTooManyRequests || hdr429.Get(engine.HeaderRateLimitShield) != engine.RateLimitShieldAutoReset {
		t.Fatalf("pure-body 429 = %d shield=%q, want 429 %q", st429, hdr429.Get(engine.HeaderRateLimitShield), engine.RateLimitShieldAutoReset)
	}

	// Wait briefly for async auto_reset worker to append auto_history.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if len(env.eng.LoadAutoHistories(context.Background(), []int64{accID})[accID]) > 0 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	sumSt, _, sumRaw := env.doJSON(t, http.MethodPost, "/api/v1/accounts/summaries", adminTok, nil, map[string]any{
		"account_ids":          []int64{accID},
		"include_auto_history": true,
	})
	if sumSt != http.StatusOK {
		t.Fatalf("POST /api/v1/accounts/summaries = %d %s", sumSt, sumRaw)
	}
	item := gjson.GetBytes(sumRaw, "data.items.0")
	if item.Get("account_id").Int() != accID ||
		item.Get("email").Str != "pin@example.com" ||
		item.Get("chatgpt_account_id").Str != "org-pin-1" ||
		item.Get("installation_id").Str != selfInst ||
		!item.Get("pin_user_agent_version").Bool() ||
		item.Get("token_expires_at").Str == "" ||
		item.Get("auto_reset_mode").Str != "on" ||
		item.Get("auto_reset_threshold_dir").Str != "gte" ||
		item.Get("auto_reset_days").Float() != 2.0 ||
		item.Get("auto_credits_mode").Str != "on" ||
		!item.Get("auto_last_event").IsObject() ||
		item.Get("auto_history.#").Int() < 1 {
		t.Fatalf("enriched account summary missing parity fields: %s", sumRaw)
	}
}

func TestParityAuthRejected401DeadTokenShortCircuitAndWS429Shield(t *testing.T) {
	env := bootHubTestEnv(t)
	adminTok := loginTestAdmin(t, env)
	ctx := context.Background()
	nowUnix := env.upstream.now.Unix()

	// 1. Account with expired access_token + invalid_grant on /oauth/token:
	//    Must return HTTP 401 upstream_auth_rejected (never 502 or 409) and transition to auth_expired,
	//    then short-circuit subsequent calls with ZERO additional /oauth/token hits!
	expJWT := makeSyntheticJWT("dead@example.com", "org-dead-1", "plus", "2027-08-01T00:00:00Z", "d1", nowUnix-7200, nowUnix-3600)
	deadAccID, deadAK := importTestAccount(t, env, adminTok, map[string]any{
		"name":          "dead-token-account",
		"access_token":  expJWT,
		"id_token":      expJWT,
		"refresh_token": "rt_revoked_1",
	})

	var oauthHits atomic.Int32
	oauth401 := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		oauthHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"invalid_grant","error_description":"refresh token revoked"}`))
	})
	env.upstream.oauthOverride.Store(&oauth401)
	defer env.upstream.oauthOverride.Store(nil)

	// First call hits /oauth/token once, transitions account to auth_expired, and returns 401 upstream_auth_rejected!
	st1, _, raw1 := env.doJSON(t, http.MethodPost, "/v1/responses", deadAK, nil, map[string]any{
		"model": "gpt-5.4-codex",
		"input": "first call",
	})
	if st1 != http.StatusUnauthorized ||
		gjson.GetBytes(raw1, "error.type").Str != "invalid_request_error" ||
		gjson.GetBytes(raw1, "error.code").Str != "upstream_auth_rejected" {
		t.Fatalf("auth-rejected POST /v1/responses = %d %s, want 401 upstream_auth_rejected", st1, raw1)
	}
	if oauthHits.Load() != 1 {
		t.Fatalf("oauthHits after 1st call = %d, want 1", oauthHits.Load())
	}
	awaitParityAccountStatus(t, env, deadAccID, store.StatusAuthExpired)

	// Subsequent HTTP /v1/responses, GET /api/v1/account/usage, pre-init WS, and direct WS MUST short-circuit with 0 /oauth/token hits!
	st2, _, raw2 := env.doJSON(t, http.MethodPost, "/v1/responses", deadAK, nil, map[string]any{
		"model": "gpt-5.4-codex",
		"input": "short-circuited call",
	})
	if st2 != http.StatusUnauthorized || gjson.GetBytes(raw2, "error.code").Str != "upstream_auth_rejected" {
		t.Fatalf("short-circuited POST /v1/responses = %d %s, want 401 upstream_auth_rejected", st2, raw2)
	}
	uSt, _, uRaw := env.doJSON(t, http.MethodGet, "/api/v1/account/usage", deadAK, nil, nil)
	if uSt != http.StatusUnauthorized || gjson.GetBytes(uRaw, "error.code").Str != "upstream_auth_rejected" {
		t.Fatalf("short-circuited GET /api/v1/account/usage = %d %s, want 401 upstream_auth_rejected", uSt, uRaw)
	}

	wsURL := "ws" + strings.TrimPrefix(env.httpSrv.URL, "http") + "/v1/responses"
	wsInit := base64.RawURLEncoding.EncodeToString([]byte(`{"model":"gpt-5.4-codex","first_user_text":"hi"}`))
	preConn, preResp, preErr := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{
			"Authorization":       []string{"Bearer " + deadAK},
			"X-Codex-Hub-WS-Init": []string{wsInit},
		},
	})
	if preErr == nil {
		_ = preConn.CloseNow()
		t.Fatal("expected pre-init WS dial on auth_expired account to return 401 before upgrade")
	}
	if preResp == nil || preResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("pre-init WS status = %+v, want 401", preResp)
	}

	// Direct WS (without X-Codex-Hub-WS-Init) upgrades downstream, reads first frame, and emits 401 upstream_auth_rejected error frame!
	dirConn, _, dirErr := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": []string{"Bearer " + deadAK}},
	})
	if dirErr != nil {
		t.Fatalf("direct WS dial failed: %v", dirErr)
	}
	_ = dirConn.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create","model":"gpt-5.4-codex","input":"hi"}`))
	_, errFrame, rErr := dirConn.Read(ctx)
	_ = dirConn.CloseNow()
	if rErr != nil || gjson.GetBytes(errFrame, "status").Int() != http.StatusUnauthorized ||
		gjson.GetBytes(errFrame, "error.code").Str != "upstream_auth_rejected" {
		t.Fatalf("direct WS auth_rejected frame = (%s, %v), want 401 upstream_auth_rejected", errFrame, rErr)
	}

	if oauthHits.Load() != 1 {
		t.Fatalf("dead token hammered /oauth/token! oauthHits = %d, want 1", oauthHits.Load())
	}

	// 2. WebSocket in-stream codex.rate_limits (7d=100%) + error/response.failed 429 shield & status transition!
	wsAccID, wsAK := importTestAccount(t, env, adminTok, map[string]any{
		"name": "ws-429-shield-acc",
	})
	_, _, _ = env.doJSON(t, http.MethodPatch, fmt.Sprintf("/api/v1/accounts/%d", wsAccID), adminTok, nil, map[string]any{
		"auto_reset_mode": "on",
	})

	reset7d := nowUnix + 5*86400
	ws429Handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upConn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		defer upConn.CloseNow()
		_, _, err = upConn.Read(r.Context())
		if err != nil {
			return
		}
		rlFrame := fmt.Sprintf(
			`{"type":"codex.rate_limits","rate_limits":{"primary":{"used_percent":40.0,"window_minutes":300,"reset_at":%d},"secondary":{"used_percent":100.0,"window_minutes":10080,"reset_at":%d}}}`,
			nowUnix+3600, reset7d,
		)
		_ = upConn.Write(r.Context(), websocket.MessageText, []byte(rlFrame))
		failFrame := `{"type":"response.failed","response":{"id":"resp_1","status":"failed","error":{"code":"rate_limit_exceeded","message":"7d limit reached"}}}`
		_ = upConn.Write(r.Context(), websocket.MessageText, []byte(failFrame))
		_ = upConn.Close(websocket.StatusNormalClosure, "")
	})
	env.upstream.wsOverride.Store(&ws429Handler)
	defer env.upstream.wsOverride.Store(nil)

	shieldConn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": []string{"Bearer " + wsAK}},
	})
	if err != nil {
		t.Fatalf("WS dial for shield test: %v", err)
	}
	_ = shieldConn.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create","model":"gpt-5.4-codex","input":"run"}`))
	_, frame1, err1 := shieldConn.Read(ctx)
	_, frame2, err2 := shieldConn.Read(ctx)
	_ = shieldConn.CloseNow()
	if err1 != nil || gjson.GetBytes(frame1, "type").Str != "codex.rate_limits" {
		t.Fatalf("WS frame1 = (%s, %v)", frame1, err1)
	}
	if err2 != nil ||
		gjson.GetBytes(frame2, "codex_hub_rate_limit_shield").Str != engine.RateLimitShieldAutoReset ||
		gjson.GetBytes(frame2, "response.error.codex_hub_rate_limit_shield").Str != engine.RateLimitShieldAutoReset {
		t.Fatalf("WS frame2 missing codex_hub_rate_limit_shield: (%s, %v)", frame2, err2)
	}
	vShield, _ := env.st.GetAccountViewByID(ctx, wsAccID)
	if vShield.Status != store.StatusActive {
		t.Fatalf("shielded WS 429 degraded account status to %q (want active)", vShield.Status)
	}

	// Now test unshielded WS 429 (auto_reset_mode="off") -> must transition account to StatusRateLimited!
	wsUnshieldID, wsUnshieldAK := importTestAccount(t, env, adminTok, map[string]any{
		"name": "ws-429-unshielded-acc",
	})
	_, _, _ = env.doJSON(t, http.MethodPatch, fmt.Sprintf("/api/v1/accounts/%d", wsUnshieldID), adminTok, nil, map[string]any{
		"auto_reset_mode":   "off",
		"auto_credits_mode": "off",
	})
	unshieldConn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": []string{"Bearer " + wsUnshieldAK}},
	})
	if err != nil {
		t.Fatalf("WS dial for unshielded test: %v", err)
	}
	_ = unshieldConn.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create","model":"gpt-5.4-codex","input":"run"}`))
	_, _, _ = unshieldConn.Read(ctx)
	_, uFrame2, uErr2 := unshieldConn.Read(ctx)
	_ = unshieldConn.CloseNow()
	if uErr2 != nil || bytes.Contains(uFrame2, []byte("codex_hub_rate_limit_shield")) {
		t.Fatalf("unexpected shield on auto_reset_mode=off WS 429: (%s, %v)", uFrame2, uErr2)
	}
	awaitParityAccountStatus(t, env, wsUnshieldID, store.StatusRateLimited)
}

func awaitParityAccountStatus(t *testing.T, env *hubTestEnv, accID int64, want string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	var last string
	for time.Now().Before(deadline) {
		v, err := env.st.GetAccountViewByID(context.Background(), accID)
		if err == nil {
			last = v.Status
			if last == want {
				return
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("account %d status = %q, want %q", accID, last, want)
}
