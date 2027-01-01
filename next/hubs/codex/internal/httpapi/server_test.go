package httpapi_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/coder/websocket"
	"github.com/klauspost/compress/zstd"
	"github.com/tidwall/gjson"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/bridge/bridgetest"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/httpapi"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/identity"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/runtime-contract/gormpg"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pgdb/pgdbtool"
	"github.com/Sub2API-Devs/sup2api/next/sdk/testpg"
	"github.com/Sub2API-Devs/sup2api/next/subhub/authz"
	"github.com/Sub2API-Devs/sup2api/next/subhub/bridge"
	subhubconfig "github.com/Sub2API-Devs/sup2api/next/subhub/config"
	"github.com/Sub2API-Devs/sup2api/next/subhub/crypto"
	hubhttp "github.com/Sub2API-Devs/sup2api/next/subhub/httpapi"
	"github.com/Sub2API-Devs/sup2api/next/subhub/valkey"
)

type recordedUpstreamReq struct {
	Method  string
	Path    string
	Headers http.Header
	Body    []byte
}

type mockOpenAIUpstream struct {
	srv *httptest.Server
	now time.Time
	// clockSkew moves the hub clock past now; background goroutines read it, so tests advance it atomically.
	clockSkew atomic.Int64

	mu           sync.Mutex
	requests     []recordedUpstreamReq
	bgRequests   []recordedUpstreamReq
	wsFrames     [][]byte
	wsHeaders    []http.Header
	nextAuthMail string
	nextAuthAcct string
	nextAuthPlan string
	nextAccess   string
	nextRefresh  string
	resetOutcome string

	rejectTokenOnce   atomic.Value // string access token to reject with 401 once
	refuseWS426Once   atomic.Bool
	devicePolls       atomic.Int32
	refreshCalls      atomic.Int32
	responsesOverride atomic.Pointer[http.HandlerFunc]
	wsOverride        atomic.Pointer[http.HandlerFunc]
	oauthOverride     atomic.Pointer[http.HandlerFunc]
	usageOverride     atomic.Pointer[http.HandlerFunc]
	imagesOverride    atomic.Pointer[http.HandlerFunc]
	deviceOverride    atomic.Pointer[http.HandlerFunc]
	resetOverride     atomic.Pointer[http.HandlerFunc] // list and use of reset credits
	usagePlanOverride atomic.Value
}

func newMockOpenAIUpstream(t *testing.T) *mockOpenAIUpstream {
	t.Helper()
	m := &mockOpenAIUpstream{
		now:          time.Unix(1_770_500_000, 0).UTC(),
		nextAuthMail: "alice@example.com",
		nextAuthAcct: "org-alice-01",
		nextAuthPlan: "pro",
		nextAccess:   "at_alice_v1",
		nextRefresh:  "rt_alice_v1",
		resetOutcome: "reset",
	}
	m.rejectTokenOnce.Store("")

	mux := http.NewServeMux()
	mux.HandleFunc("/oauth/token", m.handleOAuthToken)
	mux.HandleFunc("/api/accounts/deviceauth/usercode", m.handleDeviceUserCode)
	mux.HandleFunc("/api/accounts/deviceauth/token", m.handleDeviceTokenPoll)
	mux.HandleFunc("/backend-api/codex/responses", m.handleCodexResponses)
	mux.HandleFunc("/backend-api/codex/images/generations", m.handleCodexImages)
	mux.HandleFunc("/backend-api/codex/images/edits", m.handleCodexImages)
	mux.HandleFunc("/backend-api/wham/usage", m.handleWhamUsage)
	mux.HandleFunc("/backend-api/wham/rate-limit-reset-credits", m.handleResetCreditsList)
	mux.HandleFunc("/backend-api/wham/rate-limit-reset-credits/consume", m.handleResetCreditsConsume)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		body, _ := readUpstreamBody(r)
		m.mu.Lock()
		m.bgRequests = append(m.bgRequests, recordedUpstreamReq{
			Method:  r.Method,
			Path:    r.URL.Path,
			Headers: r.Header.Clone(),
			Body:    bytes.Clone(body),
		})
		m.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		if strings.Contains(r.URL.Path, "/statsig/bootstrap") {
			_, _ = w.Write([]byte(`{"statsigPayload":"{\"has_updates\":true,\"time\":1770500000000,\"feature_gates\":{},\"dynamic_configs\":{}}"}`))
			return
		}
		_, _ = w.Write([]byte(`{}`))
	})

	m.srv = httptest.NewServer(mux)
	t.Cleanup(m.srv.Close)
	return m
}

func (m *mockOpenAIUpstream) hubNow() time.Time {
	return m.now.Add(time.Duration(m.clockSkew.Load()))
}

func (m *mockOpenAIUpstream) setNextOAuthIdentity(email, acctID, plan, accessPrefix, refreshTok string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.nextAuthMail = email
	m.nextAuthAcct = acctID
	m.nextAuthPlan = plan
	m.nextAccess = accessPrefix
	m.nextRefresh = refreshTok
}

func (m *mockOpenAIUpstream) setResetOutcome(outcome string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.resetOutcome = outcome
}

func (m *mockOpenAIUpstream) recordRequest(r *http.Request, body []byte) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.requests = append(m.requests, recordedUpstreamReq{
		Method:  r.Method,
		Path:    r.URL.Path,
		Headers: r.Header.Clone(),
		Body:    bytes.Clone(body),
	})
}

func (m *mockOpenAIUpstream) snapshotBackgroundRequests() []recordedUpstreamReq {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]recordedUpstreamReq, len(m.bgRequests))
	copy(out, m.bgRequests)
	return out
}

func (m *mockOpenAIUpstream) lastRequestForPath(path string) (recordedUpstreamReq, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := len(m.requests) - 1; i >= 0; i-- {
		if m.requests[i].Path == path {
			return m.requests[i], true
		}
	}
	return recordedUpstreamReq{}, false
}

func (m *mockOpenAIUpstream) recordedWSFrames() ([][]byte, []http.Header) {
	m.mu.Lock()
	defer m.mu.Unlock()
	frames := make([][]byte, len(m.wsFrames))
	for i, f := range m.wsFrames {
		frames[i] = bytes.Clone(f)
	}
	hdrs := make([]http.Header, len(m.wsHeaders))
	for i, h := range m.wsHeaders {
		hdrs[i] = h.Clone()
	}
	return frames, hdrs
}

func makeSyntheticJWT(email, acctID, plan, subUntil, nonce string, iat, exp int64) string {
	hdr := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`))
	claims := map[string]any{
		"email": email,
		"iat":   iat,
		"exp":   exp,
		"jti":   nonce,
		"https://api.openai.com/auth": map[string]any{
			"chatgpt_account_id":                acctID,
			"chatgpt_plan_type":                 plan,
			"chatgpt_subscription_active_until": subUntil,
		},
	}
	raw, _ := json.Marshal(claims)
	payload := base64.RawURLEncoding.EncodeToString(raw)
	return hdr + "." + payload + ".sig"
}

func readUpstreamBody(r *http.Request) ([]byte, error) {
	if r.Body == nil {
		return nil, nil
	}
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, err
	}
	if strings.EqualFold(strings.TrimSpace(r.Header.Get("Content-Encoding")), "zstd") {
		dec, dErr := zstd.NewReader(bytes.NewReader(raw))
		if dErr != nil {
			return nil, dErr
		}
		defer dec.Close()
		return io.ReadAll(dec)
	}
	return raw, nil
}

func (m *mockOpenAIUpstream) handleOAuthToken(w http.ResponseWriter, r *http.Request) {
	if fn := m.oauthOverride.Load(); fn != nil {
		(*fn)(w, r)
		return
	}
	body, _ := readUpstreamBody(r)
	m.recordRequest(r, body)

	m.mu.Lock()
	mail := m.nextAuthMail
	acct := m.nextAuthAcct
	plan := m.nextAuthPlan
	accPrefix := m.nextAccess
	refTok := m.nextRefresh
	m.mu.Unlock()

	isRefresh := bytes.Contains(body, []byte(`"refresh_token"`)) || strings.Contains(string(body), "grant_type=refresh_token")
	if isRefresh {
		n := m.refreshCalls.Add(1)
		accPrefix = fmt.Sprintf("%s_refreshed_%d", accPrefix, n)
		refTok = fmt.Sprintf("%s_rot_%d", refTok, n)
	}

	subUntil := m.now.Add(25 * 24 * time.Hour).Format(time.RFC3339)
	iat := m.hubNow().Unix()
	exp := m.hubNow().Add(4 * time.Hour).Unix()
	idTok := makeSyntheticJWT(mail, acct, plan, subUntil, accPrefix+"_id", iat, exp)
	accessTok := makeSyntheticJWT(mail, acct, plan, subUntil, accPrefix+"_at", iat, exp)

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"access_token":  accessTok,
		"refresh_token": refTok,
		"id_token":      idTok,
		"token_type":    "Bearer",
		"expires_in":    14400,
	})
}

func (m *mockOpenAIUpstream) handleDeviceUserCode(w http.ResponseWriter, r *http.Request) {
	body, _ := readUpstreamBody(r)
	m.recordRequest(r, body)
	if h := m.deviceOverride.Load(); h != nil {
		(*h)(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"device_auth_id":"dev_auth_1","user_code":"ABCD-EFGH","interval":1}`))
}

func (m *mockOpenAIUpstream) handleDeviceTokenPoll(w http.ResponseWriter, r *http.Request) {
	body, _ := readUpstreamBody(r)
	m.recordRequest(r, body)
	if h := m.deviceOverride.Load(); h != nil {
		(*h)(w, r)
		return
	}
	if m.devicePolls.Add(1) == 1 {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":"authorization_pending"}`))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"authorization_code":"dev_code_ok","code_verifier":"dev_verifier_0123456789abcdef0123456789abcdef"}`))
}

func (m *mockOpenAIUpstream) checkBearer401(w http.ResponseWriter, r *http.Request) bool {
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	tok := strings.TrimSpace(strings.TrimPrefix(auth, "Bearer "))
	if tok == "" {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":{"code":"invalid_api_key","message":"missing bearer token"}}`))
		return true
	}
	badTok, _ := m.rejectTokenOnce.Load().(string)
	if badTok != "" && tok == badTok {
		m.rejectTokenOnce.Store("")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":{"code":"token_expired","message":"access token expired"}}`))
		return true
	}
	return false
}

func (m *mockOpenAIUpstream) handleCodexResponses(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet && strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		m.handleCodexResponsesWS(w, r)
		return
	}
	if fn := m.responsesOverride.Load(); fn != nil && *fn != nil {
		(*fn)(w, r)
		return
	}
	body, err := readUpstreamBody(r)
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	m.recordRequest(r, body)
	if m.checkBearer401(w, r) {
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("X-Codex-Primary-Used-Percent", "19.5")
	w.Header().Set("X-Codex-Primary-Window-Minutes", "300")
	w.Header().Set("X-Codex-Primary-Reset-At", strconv.FormatInt(m.now.Add(2*time.Hour).Unix(), 10))
	w.Header().Set("X-Codex-Secondary-Used-Percent", "44.0")
	w.Header().Set("X-Codex-Secondary-Window-Minutes", "10080")
	w.Header().Set("X-Codex-Secondary-Reset-At", strconv.FormatInt(m.now.Add(5*24*time.Hour).Unix(), 10))
	w.Header().Set("X-Codex-Credits-Has-Credits", "true")
	w.Header().Set("X-Codex-Credits-Unlimited", "false")
	w.Header().Set("X-Codex-Credits-Balance", "42.75")
	w.WriteHeader(http.StatusOK)

	fl, _ := w.(http.Flusher)
	chunks := []string{
		"event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_00112233445566778899aabbccddeeff\",\"status\":\"in_progress\"}}\n\n",
		"event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"hello from codex-hub\"}\n\n",
		"event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_00112233445566778899aabbccddeeff\",\"status\":\"completed\",\"usage\":{\"input_tokens\":12,\"output_tokens\":5,\"total_tokens\":17}}}\n\n",
	}
	for _, chunk := range chunks {
		_, _ = w.Write([]byte(chunk))
		if fl != nil {
			fl.Flush()
		}
	}
}

func (m *mockOpenAIUpstream) handleCodexResponsesWS(w http.ResponseWriter, r *http.Request) {
	if fn := m.wsOverride.Load(); fn != nil && *fn != nil {
		(*fn)(w, r)
		return
	}
	if m.refuseWS426Once.CompareAndSwap(true, false) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Codex-Primary-Used-Percent", "21.0")
		w.Header().Set("X-Codex-Primary-Window-Minutes", "300")
		w.Header().Set("Retry-After", "7")
		w.WriteHeader(http.StatusUpgradeRequired)
		_, _ = w.Write([]byte(`{"error":{"code":"upgrade_required","message":"upstream ws maintenance"}}`))
		return
	}
	if m.checkBearer401(w, r) {
		return
	}

	m.mu.Lock()
	m.wsHeaders = append(m.wsHeaders, r.Header.Clone())
	m.mu.Unlock()

	w.Header().Set("X-Codex-Turn-State", "ts-ws-upstream-01")
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		CompressionMode:    websocket.CompressionDisabled,
		InsecureSkipVerify: true,
	})
	if err != nil {
		return
	}
	conn.SetReadLimit(32 << 20)
	defer conn.Close(websocket.StatusNormalClosure, "")

	ctx := r.Context()
	turnIdx := 0
	for {
		typ, data, readErr := conn.Read(ctx)
		if readErr != nil {
			return
		}
		if typ != websocket.MessageText {
			continue
		}
		turnIdx++
		m.mu.Lock()
		m.wsFrames = append(m.wsFrames, bytes.Clone(data))
		m.mu.Unlock()

		if turnIdx == 1 {
			rlEvent := fmt.Sprintf(
				`{"type":"codex.rate_limits","rate_limits":{"primary":{"used_percent":28.5,"window_minutes":300,"reset_at":%d},"secondary":{"used_percent":57.25,"window_minutes":10080,"reset_at":%d},"credits":{"has_credits":true,"unlimited":false,"balance":"31.50"}}}`,
				m.now.Add(3*time.Hour).Unix(),
				m.now.Add(4*24*time.Hour).Unix(),
			)
			if err := conn.Write(ctx, websocket.MessageText, []byte(rlEvent)); err != nil {
				return
			}
		}
		respID := fmt.Sprintf("resp_%032x", turnIdx)
		doneEvent := fmt.Sprintf(
			`{"type":"response.completed","turn":%d,"response":{"id":%q,"status":"completed"}}`,
			turnIdx, respID,
		)
		if err := conn.Write(ctx, websocket.MessageText, []byte(doneEvent)); err != nil {
			return
		}
	}
}

func (m *mockOpenAIUpstream) handleCodexImages(w http.ResponseWriter, r *http.Request) {
	if fn := m.imagesOverride.Load(); fn != nil && *fn != nil {
		(*fn)(w, r)
		return
	}
	body, err := readUpstreamBody(r)
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	m.recordRequest(r, body)
	if m.checkBearer401(w, r) {
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Codex-Primary-Used-Percent", "22.0")
	w.Header().Set("X-Codex-Primary-Window-Minutes", "300")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(`{"created":1770500000,"data":[{"b64_json":"aGVsbG8taW1hZ2U="}],"size":"1024x1024","quality":"low","background":"opaque","output_format":"png"}`))
}

func (m *mockOpenAIUpstream) handleWhamUsage(w http.ResponseWriter, r *http.Request) {
	if fn := m.usageOverride.Load(); fn != nil && *fn != nil {
		(*fn)(w, r)
		return
	}
	m.recordRequest(r, nil)
	if m.checkBearer401(w, r) {
		return
	}
	w.Header().Set("Content-Type", "application/json")
	planType := "pro"
	if v, ok := m.usagePlanOverride.Load().(string); ok && v != "" {
		planType = v
	}
	payload := fmt.Sprintf(`{
		"plan_type": %q,
		"rate_limit": {
			"allowed": true,
			"limit_reached": false,
			"primary_window": {"used_percent": 15, "limit_window_seconds": 18000, "reset_at": %d},
			"secondary_window": {"used_percent": 36, "limit_window_seconds": 604800, "reset_at": %d}
		},
		"credits": {"has_credits": true, "unlimited": false, "balance": "50.00"},
		"rate_limit_reset_credits": {"available_count": 3}
	}`, planType, m.now.Add(2*time.Hour).Unix(), m.now.Add(6*24*time.Hour).Unix())
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(payload))
}

func (m *mockOpenAIUpstream) handleResetCreditsList(w http.ResponseWriter, r *http.Request) {
	if h := m.resetOverride.Load(); h != nil {
		(*h)(w, r)
		return
	}
	m.recordRequest(r, nil)
	if m.checkBearer401(w, r) {
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{
		"available_count": 2,
		"credits": [
			{"id": "rc_01", "status": "available", "expires_at": 1780000000},
			{"id": "rc_02", "status": "available", "expires_at": 1790000000}
		]
	}`))
}

func (m *mockOpenAIUpstream) handleResetCreditsConsume(w http.ResponseWriter, r *http.Request) {
	if h := m.resetOverride.Load(); h != nil {
		(*h)(w, r)
		return
	}
	body, _ := readUpstreamBody(r)
	m.recordRequest(r, body)
	if m.checkBearer401(w, r) {
		return
	}
	m.mu.Lock()
	outcome := m.resetOutcome
	m.mu.Unlock()

	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(fmt.Sprintf(`{"code":%q,"windows_reset":2}`, outcome)))
}

type hubTestEnv struct {
	upstream *mockOpenAIUpstream
	dsn      string
	schema   string
	st       *store.Store
	vk       *valkey.Client
	mr       *miniredis.Miniredis
	enf      *authz.Enforcer
	eng      *engine.Engine
	bridge   *bridge.Client
	apiSrv   *httpapi.Server
	httpSrv  *httptest.Server
}

func bootHubTestEnv(t *testing.T) *hubTestEnv {
	t.Helper()
	ctx := context.Background()

	dsn := testpg.URL(t)
	var suffix [6]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		t.Fatalf("rand: %v", err)
	}
	schema := "cxhub_e2e_" + hex.EncodeToString(suffix[:])

	cipher, err := crypto.NewCipher("synthetic-httpapi-e2e-master-secret-key-32")
	if err != nil {
		t.Fatalf("NewCipher: %v", err)
	}

	mr := miniredis.RunT(t)
	vk, err := valkey.Open(valkey.OptionsFor(identity.CodexIdentity, &subhubconfig.Config{RedisURL: "redis://" + mr.Addr(), RedisDB: 1}))
	if err != nil {
		t.Fatalf("valkey.Open: %v", err)
	}

	st, err := store.Open(store.Options{
		DatabaseURL:      dsn,
		Schema:           schema,
		MaxConns:         6,
		Cipher:           cipher,
		OnKeyInvalidated: vk.InvalidateAPIKeys,
	})
	if err != nil {
		_ = vk.Close()
		t.Fatalf("store.Open: %v", err)
	}
	if err := st.Migrate(ctx); err != nil {
		_ = st.Close()
		_ = vk.Close()
		t.Fatalf("st.Migrate: %v", err)
	}
	if err := st.EnsureDefaultCasbinPolicies(ctx); err != nil {
		_ = st.Close()
		_ = vk.Close()
		t.Fatalf("EnsureDefaultCasbinPolicies: %v", err)
	}
	if err := st.EnsureBootstrapAdmin(ctx, "admin", "e2e-admin-secret-pw"); err != nil {
		_ = st.Close()
		_ = vk.Close()
		t.Fatalf("EnsureBootstrapAdmin: %v", err)
	}

	enf, err := authz.NewEnforcer(ctx, st)
	if err != nil {
		_ = st.Close()
		_ = vk.Close()
		t.Fatalf("authz.NewEnforcer: %v", err)
	}

	upstream := newMockOpenAIUpstream(t)
	backend := httpapi.NewStoreAccountBackend(st)
	vkAdapter := httpapi.NewValkeyEngineAdapter(vk)

	br := bridgetest.NewClient(t)
	eng, err := engine.New(engine.Config{
		Endpoints: engine.Endpoints{
			Auth:    upstream.srv.URL,
			ChatGPT: upstream.srv.URL,
		},
		Bridge:               br,
		Accounts:             backend,
		Persistence:          vkAdapter,
		OAuthSessions:        vkAdapter,
		Locker:               vkAdapter,
		DisableProactiveLoop: true,
		Clock:                upstream.hubNow,
		ProxyPolicy:          httpapi.BuildProxyPolicy(true),
	})
	if err != nil {
		_ = st.Close()
		_ = vk.Close()
		t.Fatalf("engine.New: %v", err)
	}
	if err := eng.Start(ctx); err != nil {
		_ = st.Close()
		_ = vk.Close()
		t.Fatalf("engine.Start: %v", err)
	}

	apiSrv, err := httpapi.NewServer(ctx, httpapi.Config{
		Store:             st,
		Valkey:            vk,
		Enforcer:          enf,
		Engine:            eng,
		AccountBackend:    backend,
		AllowPrivateProxy: true,
	})
	if err != nil {
		_ = eng.Shutdown(ctx)
		_ = st.Close()
		_ = vk.Close()
		t.Fatalf("httpapi.NewServer: %v", err)
	}

	httpSrv := httptest.NewServer(apiSrv.Handler())

	t.Cleanup(func() {
		httpSrv.Close()
		shutCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = apiSrv.Shutdown(shutCtx)
		_ = eng.Shutdown(shutCtx)
		_ = st.Close()
		_ = vk.Close()

		cfg, pErr := gormpg.ParseConfig(dsn)
		if pErr == nil {
			if db, sqlDB, oErr := gormpg.Open(cfg, gormpg.Options{
				Pool: gormpg.Settings{MaxConns: 1},
				Gorm: &gorm.Config{SkipDefaultTransaction: true, DisableAutomaticPing: true, Logger: logger.Discard},
			}); oErr == nil {
				_ = pgdbtool.DropSchema(context.Background(), db, schema)
				_ = sqlDB.Close()
			}
		}
	})

	return &hubTestEnv{
		upstream: upstream,
		dsn:      dsn,
		schema:   schema,
		st:       st,
		vk:       vk,
		mr:       mr,
		enf:      enf,
		eng:      eng,
		bridge:   br,
		apiSrv:   apiSrv,
		httpSrv:  httpSrv,
	}
}

func (e *hubTestEnv) doJSON(t *testing.T, method, path, bearer string, headers map[string]string, body any) (int, http.Header, []byte) {
	t.Helper()
	var bodyReader io.Reader
	if body != nil {
		switch b := body.(type) {
		case []byte:
			bodyReader = bytes.NewReader(b)
		case string:
			bodyReader = strings.NewReader(b)
		default:
			raw, err := json.Marshal(body)
			if err != nil {
				t.Fatalf("marshal body: %v", err)
			}
			bodyReader = bytes.NewReader(raw)
		}
	}
	req, err := http.NewRequest(method, e.httpSrv.URL+path, bodyReader)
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
		t.Fatalf("Do %s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	respBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("ReadAll %s %s: %v", method, path, err)
	}
	return resp.StatusCode, resp.Header, respBytes
}

func TestCodexHubServerEndToEnd(t *testing.T) {
	env := bootHubTestEnv(t)
	ctx := context.Background()

	// 1. Healthz & Element Plus SPA serving
	st, _, raw := env.doJSON(t, http.MethodGet, "/healthz", "", nil, nil)
	if st != http.StatusOK || gjson.GetBytes(raw, "status").Str != "ok" || !gjson.GetBytes(raw, "bridge_healthy").Bool() {
		t.Fatalf("GET /healthz = %d %s", st, raw)
	}
	st, hdr, spaHTML := env.doJSON(t, http.MethodGet, "/", "", nil, nil)
	lowerSPA := strings.ToLower(string(spaHTML))
	if st != http.StatusOK || !strings.Contains(hdr.Get("Content-Type"), "text/html") ||
		(!strings.Contains(lowerSPA, "<!doctype html") && !strings.Contains(lowerSPA, "<html")) {
		t.Fatalf("GET / SPA failed: status=%d ct=%q", st, hdr.Get("Content-Type"))
	}
	st, hdr, _ = env.doJSON(t, http.MethodGet, "/api/v1/does-not-exist", "", nil, nil)
	if st != http.StatusNotFound || !strings.Contains(hdr.Get("Content-Type"), "application/json") {
		t.Fatalf("GET /api/v1/does-not-exist = %d ct=%q, want 404 JSON", st, hdr.Get("Content-Type"))
	}

	// 2. Admin login (s2h_...), management key creation (cxh_adm_...), and global settings persistence
	st, _, _ = env.doJSON(t, http.MethodPost, "/api/v1/admin/login", "", nil, map[string]string{
		"username": "admin",
		"password": "wrong-password",
	})
	if st != http.StatusUnauthorized {
		t.Fatalf("wrong login status = %d, want 401", st)
	}

	st, _, loginBody := env.doJSON(t, http.MethodPost, "/api/v1/admin/login", "", nil, map[string]string{
		"username": "admin",
		"password": "e2e-admin-secret-pw",
	})
	if st != http.StatusOK {
		t.Fatalf("admin login failed: %d %s", st, loginBody)
	}
	adminSession := gjson.GetBytes(loginBody, "data.token").Str
	if !strings.HasPrefix(adminSession, identity.CodexIdentity.SessionPrefix) {
		t.Fatalf("expected s2h_ session token, got %q", adminSession)
	}

	st, _, meBody := env.doJSON(t, http.MethodGet, "/api/v1/admin/me", adminSession, nil, nil)
	if st != http.StatusOK || gjson.GetBytes(meBody, "data.username").Str != "admin" {
		t.Fatalf("GET /api/v1/admin/me = %d %s", st, meBody)
	}

	st, _, keyBody := env.doJSON(t, http.MethodPost, "/api/v1/api-keys", adminSession, nil, map[string]string{
		"name": "sup2api-cluster-key",
	})
	if st != http.StatusCreated {
		t.Fatalf("POST /api/v1/api-keys = %d %s", st, keyBody)
	}
	adminKey := gjson.GetBytes(keyBody, "data.api_key").Str
	adminKeyID := gjson.GetBytes(keyBody, "data.id").Int()
	if !strings.HasPrefix(adminKey, identity.CodexIdentity.AdminKeyPrefix) || adminKeyID <= 0 {
		t.Fatalf("unexpected admin key response: %s", keyBody)
	}

	st, _, listKeysBody := env.doJSON(t, http.MethodGet, "/api/v1/api-keys", adminSession, nil, nil)
	if st != http.StatusOK || gjson.GetBytes(listKeysBody, "data.items.#").Int() != 1 ||
		gjson.GetBytes(listKeysBody, "data.items.0.api_key").Str != "" {
		t.Fatalf("GET /api/v1/api-keys = %d %s", st, listKeysBody)
	}

	// Update global settings with Element Plus UI payload (native_websocket_enabled alias included)
	st, _, putSetBody := env.doJSON(t, http.MethodPut, "/api/v1/settings", adminKey, nil, map[string]any{
		"originator":                "Codex Desktop",
		"user_agent":                "Codex Desktop/0.180.0 (Mac OS 15.7.1; arm64) unknown (Codex Desktop; 26.1215.22330)",
		"telemetry_enabled":         true,
		"native_websocket_enabled":  true,
		"ws_max_connections":        12,
		"encrypted_rectify_enabled": true,
		"auto_reset_enabled":        true,
		"auto_reset_threshold_dir":  "gte",
		"auto_reset_days":           2.5,
		"auto_credits_enabled":      false,
	})
	if st != http.StatusOK || gjson.GetBytes(putSetBody, "data.ws_max_connections").Int() != 12 ||
		!gjson.GetBytes(putSetBody, "data.auto_reset_enabled").Bool() {
		t.Fatalf("PUT /api/v1/settings = %d %s", st, putSetBody)
	}
	if env.eng.Settings().EffectiveWSMaxConnections() != 12 || !env.eng.Settings().EffectiveAutoResetEnabled() {
		t.Fatalf("engine live settings were not updated: %+v", env.eng.Settings())
	}

	// Verify ValkeyEngineAdapter round-trip & cli:auth:* RAM-only isolation
	vkAdapter := httpapi.NewValkeyEngineAdapter(env.vk)
	if err := vkAdapter.Set(ctx, "telemetry", "cli:pool:1", []byte(`{"slot":1}`), time.Hour); err != nil {
		t.Fatalf("vkAdapter.Set durable: %v", err)
	}
	if err := vkAdapter.Set(ctx, "telemetry", "cli:auth:1", []byte(`{"secret":"never"}`), time.Hour); err != nil {
		t.Fatalf("vkAdapter.Set auth: %v", err)
	}
	loadedEntries, err := vkAdapter.LoadAll(ctx)
	if err != nil {
		t.Fatalf("vkAdapter.LoadAll: %v", err)
	}
	foundPool := false
	for _, entry := range loadedEntries {
		if entry.Key == "cli:auth:1" {
			t.Fatal("cli:auth:1 must never be persisted to Valkey")
		}
		if entry.Namespace == "telemetry" && entry.Key == "cli:pool:1" {
			foundPool = true
		}
	}
	if !foundPool {
		t.Fatalf("expected cli:pool:1 in Valkey durable entries, got %+v", loadedEntries)
	}

	// 3. OAuth PKCE start + exchange via cxh_adm_... -> creates GPT account #1 + issues cxh_ak_...
	env.upstream.setNextOAuthIdentity("alice@example.com", "org-alice-01", "pro", "at_alice_init", "rt_alice_init")
	st, _, startBody := env.doJSON(t, http.MethodPost, "/api/v1/oauth/codex/start", adminKey, nil, map[string]any{
		"name": "Alice Pro",
	})
	if st != http.StatusOK {
		t.Fatalf("oauth codex start = %d %s", st, startBody)
	}
	oauthSessID := gjson.GetBytes(startBody, "data.session_id").Str
	authURL, err := url.Parse(gjson.GetBytes(startBody, "data.authorize_url").Str)
	if err != nil || oauthSessID == "" {
		t.Fatalf("invalid start response: %s (err=%v)", startBody, err)
	}
	oauthState := authURL.Query().Get("state")

	cbURL := "http://localhost:1455/auth/callback?code=pkce_auth_code_1&state=" + url.QueryEscape(oauthState)
	st, _, exchBody := env.doJSON(t, http.MethodPost, "/api/v1/oauth/codex/exchange", adminKey, nil, map[string]any{
		"session_id":   oauthSessID,
		"callback_url": cbURL,
	})
	if st != http.StatusOK {
		t.Fatalf("oauth codex exchange = %d %s", st, exchBody)
	}
	acc1ID := gjson.GetBytes(exchBody, "data.account.id").Int()
	ak1 := gjson.GetBytes(exchBody, "data.account_api_key").Str
	if acc1ID <= 0 || !strings.HasPrefix(ak1, identity.CodexIdentity.AccountKeyPrefix) ||
		gjson.GetBytes(exchBody, "data.account.name").Str != "Alice Pro" ||
		gjson.GetBytes(exchBody, "data.account.email").Str != "alice@example.com" ||
		gjson.GetBytes(exchBody, "data.account.plan_type").Str != "pro" {
		t.Fatalf("unexpected exchange result: %s", exchBody)
	}

	// In-place re-auth using account_api_key preserves cxh_ak_1 and account ID while updating tokens!
	env.upstream.setNextOAuthIdentity("alice@example.com", "org-alice-01", "team", "at_alice_reauth", "rt_alice_reauth")
	st, _, reStartBody := env.doJSON(t, http.MethodPost, "/api/v1/oauth/codex/start", adminKey, nil, map[string]any{
		"account_api_key": ak1,
	})
	if st != http.StatusOK {
		t.Fatalf("reauth start = %d %s", st, reStartBody)
	}
	reSessID := gjson.GetBytes(reStartBody, "data.session_id").Str
	reURL, _ := url.Parse(gjson.GetBytes(reStartBody, "data.authorize_url").Str)
	reCB := "http://localhost:1455/auth/callback?code=pkce_auth_code_2&state=" + url.QueryEscape(reURL.Query().Get("state"))

	st, _, reExchBody := env.doJSON(t, http.MethodPost, "/api/v1/oauth/codex/exchange", adminKey, nil, map[string]any{
		"session_id":      reSessID,
		"callback_url":    reCB,
		"account_api_key": ak1,
	})
	if st != http.StatusOK {
		t.Fatalf("reauth exchange = %d %s", st, reExchBody)
	}
	if gjson.GetBytes(reExchBody, "data.account.id").Int() != acc1ID ||
		gjson.GetBytes(reExchBody, "data.account_api_key").Str != ak1 ||
		gjson.GetBytes(reExchBody, "data.account.plan_type").Str != "team" {
		t.Fatalf("reauth failed to preserve account ID / cxh_ak_ key: %s", reExchBody)
	}

	// Device Code flow -> creates GPT account #2 + issues cxh_ak_2
	env.upstream.setNextOAuthIdentity("bob@example.com", "org-bob-02", "plus", "at_bob_dev", "rt_bob_dev")
	st, _, devStart := env.doJSON(t, http.MethodPost, "/api/v1/oauth/device/start", adminKey, nil, map[string]any{
		"name": "Bob Device",
	})
	if st != http.StatusOK || gjson.GetBytes(devStart, "data.user_code").Str != "ABCD-EFGH" {
		t.Fatalf("device start = %d %s", st, devStart)
	}
	devSessID := gjson.GetBytes(devStart, "data.session_id").Str

	st, _, poll1 := env.doJSON(t, http.MethodPost, "/api/v1/oauth/device/poll", adminKey, nil, map[string]any{
		"session_id": devSessID,
	})
	if st != http.StatusOK || gjson.GetBytes(poll1, "data.status").Str != "pending" {
		t.Fatalf("device poll 1 = %d %s", st, poll1)
	}
	// Advance mock clock past device poll interval so immediate second poll hits upstream
	env.upstream.now = env.upstream.now.Add(5 * time.Second)
	st, _, poll2 := env.doJSON(t, http.MethodPost, "/api/v1/oauth/device/poll", adminKey, nil, map[string]any{
		"session_id": devSessID,
	})
	if st != http.StatusOK || gjson.GetBytes(poll2, "data.status").Str != "done" {
		t.Fatalf("device poll 2 = %d %s", st, poll2)
	}
	acc2ID := gjson.GetBytes(poll2, "data.account.id").Int()
	ak2 := gjson.GetBytes(poll2, "data.account_api_key").Str
	if acc2ID <= 0 || acc2ID == acc1ID || !strings.HasPrefix(ak2, identity.CodexIdentity.AccountKeyPrefix) {
		t.Fatalf("unexpected device poll account #2: %s", poll2)
	}

	// Token Import -> creates GPT account #3 + issues cxh_ak_3
	impUntil := env.upstream.now.Add(20 * 24 * time.Hour).Format(time.RFC3339)
	impJWT := makeSyntheticJWT("carol@example.com", "org-carol-03", "pro", impUntil, "carol_import", env.upstream.now.Unix(), env.upstream.now.Add(3*time.Hour).Unix())
	st, _, impBody := env.doJSON(t, http.MethodPost, "/api/v1/accounts/import", adminKey, nil, map[string]any{
		"name":          "Carol Imported",
		"access_token":  impJWT,
		"refresh_token": "rt_carol_imp",
		"id_token":      impJWT,
	})
	if st != http.StatusOK {
		t.Fatalf("accounts/import = %d %s", st, impBody)
	}
	acc3ID := gjson.GetBytes(impBody, "data.account.id").Int()
	ak3 := gjson.GetBytes(impBody, "data.account_api_key").Str
	if acc3ID <= 0 || !strings.HasPrefix(ak3, identity.CodexIdentity.AccountKeyPrefix) ||
		gjson.GetBytes(impBody, "data.account.email").Str != "carol@example.com" {
		t.Fatalf("unexpected import response: %s", impBody)
	}

	// Batch account summaries by raw key & hash
	ak1Hash := crypto.HashToken(ak1)
	st, _, sumBody := env.doJSON(t, http.MethodPost, "/api/v1/accounts/summaries", adminKey, nil, map[string]any{
		"account_api_keys": []string{ak1, ak2},
	})
	if st != http.StatusOK || gjson.GetBytes(sumBody, "data.by_key."+ak1Hash+".account_id").Int() != acc1ID ||
		gjson.GetBytes(sumBody, "data.by_key."+ak1Hash+".plan").Str != "team" {
		t.Fatalf("POST /api/v1/accounts/summaries = %d %s", st, sumBody)
	}

	// 4. Data-Plane POST /v1/responses: SSE streaming, 0.180.0 wire shaping, x-codex-* header passthrough & 401 refresh retry
	st, respHdr, sseBytes := env.doJSON(t, http.MethodPost, "/v1/responses", ak1, map[string]string{
		"X-Codex-Hub-Client-Protocol": "openai.responses",
		"X-Codex-Hub-Session-FP":      "fp-client-01",
		"X-Codex-Hub-Api-Key-Id":      "77",
		"X-Codex-Hub-User-Id":         "88",
		"X-Codex-Hub-Request-Id":      "req-e2e-1",
	}, map[string]any{
		"model":             "gpt-5.3-codex",
		"input":             "write hello world",
		"max_output_tokens": 256,
	})
	if st != http.StatusOK || !strings.Contains(respHdr.Get("Content-Type"), "text/event-stream") ||
		!bytes.Contains(sseBytes, []byte("hello from codex-hub")) {
		t.Fatalf("POST /v1/responses = %d ct=%q body=%s", st, respHdr.Get("Content-Type"), sseBytes)
	}
	if respHdr.Get("X-Codex-Primary-Used-Percent") != "19.5" || respHdr.Get("X-Codex-Credits-Balance") != "42.75" {
		t.Fatalf("missing x-codex-* response headers: %+v", respHdr)
	}

	upReq, ok := env.upstream.lastRequestForPath("/backend-api/codex/responses")
	if !ok {
		t.Fatal("upstream did not record /backend-api/codex/responses request")
	}
	if upReq.Headers.Get("X-Codex-Hub-Session-Fp") != "" || upReq.Headers.Get("X-Codex-Hub-Request-Id") != "" {
		t.Fatalf("X-Codex-Hub-* headers leaked to upstream: %+v", upReq.Headers)
	}
	if strings.Contains(upReq.Headers.Get("Authorization"), ak1) {
		t.Fatal("cxh_ak_ key must never be sent to OpenAI upstream")
	}
	if upReq.Headers.Get("Version") != "0.180.0" || upReq.Headers.Get("X-Codex-Installation-Id") == "" ||
		upReq.Headers.Get("X-Codex-Turn-Metadata") == "" || upReq.Headers.Get("Chatgpt-Account-Id") != "org-alice-01" {
		t.Fatalf("missing 0.180.0 wire headers on upstream request: %+v", upReq.Headers)
	}
	if gjson.GetBytes(upReq.Body, "store").Bool() || !gjson.GetBytes(upReq.Body, "stream").Bool() ||
		gjson.GetBytes(upReq.Body, "max_output_tokens").Exists() ||
		gjson.GetBytes(upReq.Body, "prompt_cache_key").Str == "" {
		t.Fatalf("unexpected shaped 0.180.0 request body: %s", upReq.Body)
	}

	// Force a 401 on the current access token and verify singleflight refresh retry recovers transparently!
	rt1Before, err := env.st.GetAccountRuntimeByID(ctx, acc1ID)
	if err != nil {
		t.Fatalf("GetAccountRuntimeByID: %v", err)
	}
	env.upstream.rejectTokenOnce.Store(rt1Before.Tokens.AccessToken)
	refreshesBefore := env.upstream.refreshCalls.Load()

	st, _, sseRetryBytes := env.doJSON(t, http.MethodPost, "/v1/responses", ak1, nil, map[string]any{
		"model": "gpt-5.3-codex",
		"input": "retry after 401",
	})
	if st != http.StatusOK || !bytes.Contains(sseRetryBytes, []byte("hello from codex-hub")) {
		t.Fatalf("401 auto-refresh retry failed: %d %s", st, sseRetryBytes)
	}
	if env.upstream.refreshCalls.Load() != refreshesBefore+1 {
		t.Fatalf("expected 1 singleflight token refresh, got delta=%d", env.upstream.refreshCalls.Load()-refreshesBefore)
	}
	rt1After, err := env.st.GetAccountRuntimeByID(ctx, acc1ID)
	if err != nil || rt1After.Tokens.AccessToken == rt1Before.Tokens.AccessToken {
		t.Fatalf("refreshed token was not persisted to PostgreSQL")
	}

	// Admin key + X-Codex-Hub-Account-Id on data plane, plus key rotation
	st, _, _ = env.doJSON(t, http.MethodPost, "/v1/responses", adminKey, nil, map[string]any{"model": "gpt-5.3-codex", "input": "hi"})
	if st != http.StatusForbidden {
		t.Fatalf("adminKey without X-Codex-Hub-Account-Id = %d, want 403", st)
	}
	st, _, _ = env.doJSON(t, http.MethodPost, "/v1/responses", adminKey, map[string]string{
		"X-Codex-Hub-Account-Id": strconv.FormatInt(acc1ID, 10),
	}, map[string]any{"model": "gpt-5.3-codex", "input": "hi"})
	if st != http.StatusOK {
		t.Fatalf("adminKey with X-Codex-Hub-Account-Id = %d, want 200", st)
	}

	st, _, rotBody := env.doJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/accounts/%d/rotate-key", acc3ID), adminKey, nil, nil)
	if st != http.StatusOK {
		t.Fatalf("rotate-key = %d %s", st, rotBody)
	}
	ak3New := gjson.GetBytes(rotBody, "data.account_api_key").Str
	st, _, _ = env.doJSON(t, http.MethodPost, "/v1/responses", ak3, nil, map[string]any{"model": "gpt-5.3-codex", "input": "hi"})
	if st != http.StatusUnauthorized {
		t.Fatalf("revoked ak3 after rotate = %d, want 401", st)
	}
	st, _, _ = env.doJSON(t, http.MethodPost, "/v1/responses", ak3New, nil, map[string]any{"model": "gpt-5.3-codex", "input": "hi"})
	if st != http.StatusOK {
		t.Fatalf("rotated ak3New = %d, want 200", st)
	}

	// 5. GET /v1/responses WebSocket: X-Codex-Hub-WS-Init pre-101 426 passthrough + 2-turn WS frame shaping + direct CLI WS
	wsURL := "ws" + strings.TrimPrefix(env.httpSrv.URL, "http") + "/v1/responses"
	wsInitJSON, _ := json.Marshal(map[string]any{
		"model":            "gpt-5.3-codex",
		"prompt_cache_key": "0195f2c0-0000-7000-8000-000000000001",
		"generate":         true,
	})
	wsInitB64 := base64.RawURLEncoding.EncodeToString(wsInitJSON)

	// 5a. Upstream returns 426 BEFORE 101 -> downstream HTTP caller receives 426 + headers + body verbatim!
	env.upstream.refuseWS426Once.Store(true)
	wsHdr := http.Header{}
	wsHdr.Set("Authorization", "Bearer "+ak1)
	wsHdr.Set("X-Codex-Hub-WS-Init", wsInitB64)
	badConn, refuseResp, dialErr := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPHeader:      wsHdr,
		CompressionMode: websocket.CompressionDisabled,
	})
	if dialErr == nil {
		_ = badConn.Close(websocket.StatusNormalClosure, "")
		t.Fatal("expected 426 refusal before WS upgrade")
	}
	if refuseResp == nil || refuseResp.StatusCode != http.StatusUpgradeRequired ||
		refuseResp.Header.Get("Retry-After") != "7" ||
		refuseResp.Header.Get("X-Codex-Primary-Used-Percent") != "21.0" {
		t.Fatalf("unexpected 426 refusal response: %+v", refuseResp)
	}
	refuseBytes, _ := io.ReadAll(refuseResp.Body)
	_ = refuseResp.Body.Close()
	if gjson.GetBytes(refuseBytes, "error.code").Str != "upgrade_required" {
		t.Fatalf("unexpected 426 body: %s", refuseBytes)
	}

	// 5b. Upstream upgrades 101 -> 2-turn WS frame shaping + codex.rate_limits passive DB quota update!
	wsCtx, wsCancel := context.WithTimeout(ctx, 10*time.Second)
	defer wsCancel()
	wsConn, upResp, err := websocket.Dial(wsCtx, wsURL, &websocket.DialOptions{
		HTTPHeader:      wsHdr,
		CompressionMode: websocket.CompressionDisabled,
	})
	if err != nil {
		t.Fatalf("websocket.Dial failed: %v", err)
	}
	if upResp == nil || upResp.Header.Get("X-Codex-Turn-State") != "ts-ws-upstream-01" {
		t.Fatalf("expected X-Codex-Turn-State handshake header passthrough, got %+v", upResp)
	}

	turn1Client := `{"type":"response.create","model":"gpt-5.3-codex","max_output_tokens":128,"input":"turn one over ws"}`
	if err := wsConn.Write(wsCtx, websocket.MessageText, []byte(turn1Client)); err != nil {
		t.Fatalf("ws write turn 1: %v", err)
	}
	_, msg1, err := wsConn.Read(wsCtx)
	if err != nil || gjson.GetBytes(msg1, "type").Str != "codex.rate_limits" {
		t.Fatalf("ws read 1 (rate_limits) = %s err=%v", msg1, err)
	}
	_, msg2, err := wsConn.Read(wsCtx)
	if err != nil || gjson.GetBytes(msg2, "type").Str != "response.completed" {
		t.Fatalf("ws read 2 (turn 1 completed) = %s err=%v", msg2, err)
	}
	turn1RespID := gjson.GetBytes(msg2, "response.id").Str

	turn2Client := fmt.Sprintf(
		`{"type":"response.create","model":"gpt-5.3-codex","previous_response_id":%q,"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"turn two over ws"}]}]}`,
		turn1RespID,
	)
	if err := wsConn.Write(wsCtx, websocket.MessageText, []byte(turn2Client)); err != nil {
		t.Fatalf("ws write turn 2: %v", err)
	}
	_, msg3, err := wsConn.Read(wsCtx)
	if err != nil || gjson.GetBytes(msg3, "turn").Int() != 2 {
		t.Fatalf("ws read 3 (turn 2 completed) = %s err=%v", msg3, err)
	}
	_ = wsConn.Close(websocket.StatusNormalClosure, "done")

	// Verify both WS client frames received by upstream were 0.180.0-shaped!
	wsFrames, wsUpHdrs := env.upstream.recordedWSFrames()
	if len(wsFrames) != 2 || len(wsUpHdrs) == 0 {
		t.Fatalf("expected 2 shaped upstream WS frames, got %d", len(wsFrames))
	}
	if wsUpHdrs[0].Get("Openai-Beta") == "" || wsUpHdrs[0].Get("X-Codex-Installation-Id") == "" {
		t.Fatalf("missing 0.180.0 WS handshake headers: %+v", wsUpHdrs[0])
	}
	if gjson.GetBytes(wsFrames[0], "max_output_tokens").Exists() || gjson.GetBytes(wsFrames[0], "type").Str != "response.create" {
		t.Fatalf("turn 1 WS frame was not shaped: %s", wsFrames[0])
	}
	var turn2Keys []string
	gjson.ParseBytes(wsFrames[1]).ForEach(func(k, _ gjson.Result) bool {
		turn2Keys = append(turn2Keys, k.Str)
		return true
	})
	wantWSKeyOrder := []string{"type", "model", "stream", "previous_response_id", "input"}
	if len(turn2Keys) < len(wantWSKeyOrder) || !slices.Equal(turn2Keys[:len(wantWSKeyOrder)], wantWSKeyOrder) {
		t.Fatalf("turn 2 WS frame key order = %v, want prefix %v", turn2Keys, wantWSKeyOrder)
	}

	// 5c. Direct CLI WebSocket (without X-Codex-Hub-WS-Init)
	directHdr := http.Header{}
	directHdr.Set("Authorization", "Bearer "+ak1)
	directWS, _, err := websocket.Dial(wsCtx, wsURL, &websocket.DialOptions{
		HTTPHeader:      directHdr,
		CompressionMode: websocket.CompressionDisabled,
	})
	if err != nil {
		t.Fatalf("direct WS dial: %v", err)
	}
	if err := directWS.Write(wsCtx, websocket.MessageText, []byte(`{"type":"response.create","model":"gpt-5.3-codex","input":"direct cli turn"}`)); err != nil {
		t.Fatalf("direct WS write: %v", err)
	}
	_, dMsg1, err := directWS.Read(wsCtx)
	if err != nil || gjson.GetBytes(dMsg1, "type").Str != "codex.rate_limits" {
		t.Fatalf("direct WS read 1 = %s err=%v", dMsg1, err)
	}
	_, dMsg2, err := directWS.Read(wsCtx)
	if err != nil || gjson.GetBytes(dMsg2, "type").Str != "response.completed" {
		t.Fatalf("direct WS read 2 = %s err=%v", dMsg2, err)
	}
	_ = directWS.Close(websocket.StatusNormalClosure, "done")

	// 6. POST /v1/images/generations (JSON + stream: true SSE) & POST /v1/images/edits (JSON + multipart)
	st, imgHdr, imgGenBody := env.doJSON(t, http.MethodPost, "/v1/images/generations", ak1, nil, map[string]any{
		"prompt":  "a minimalist lighthouse",
		"model":   "gpt-image-2",
		"size":    "1024x1024",
		"quality": "low",
	})
	if st != http.StatusOK || gjson.GetBytes(imgGenBody, "data.0.b64_json").Str != "aGVsbG8taW1hZ2U=" {
		t.Fatalf("POST /v1/images/generations = %d hdr=%+v body=%s", st, imgHdr, imgGenBody)
	}

	st, imgSSEHdr, imgSSEBody := env.doJSON(t, http.MethodPost, "/v1/images/generations", ak1, nil, map[string]any{
		"prompt": "streaming lighthouse",
		"stream": true,
	})
	if st != http.StatusOK || !strings.Contains(imgSSEHdr.Get("Content-Type"), "text/event-stream") ||
		!bytes.Contains(imgSSEBody, []byte("image_generation.completed")) {
		t.Fatalf("POST /v1/images/generations stream=true = %d ct=%q body=%s", st, imgSSEHdr.Get("Content-Type"), imgSSEBody)
	}

	st, _, imgEditBody := env.doJSON(t, http.MethodPost, "/v1/images/edits", ak1, nil, map[string]any{
		"prompt": "add clouds",
		"images": []map[string]string{{"image_url": "data:image/png;base64,aGVsbG8="}},
	})
	if st != http.StatusOK || gjson.GetBytes(imgEditBody, "data.0.b64_json").Str != "aGVsbG8taW1hZ2U=" {
		t.Fatalf("POST /v1/images/edits JSON = %d %s", st, imgEditBody)
	}

	// Multipart POST /v1/images/edits
	var mpBuf bytes.Buffer
	mpWriter := multipart.NewWriter(&mpBuf)
	_ = mpWriter.WriteField("prompt", "add sunset")
	fw, _ := mpWriter.CreateFormFile("image", "dot.png")
	_, _ = fw.Write([]byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR"))
	_ = mpWriter.Close()
	mpReq, _ := http.NewRequest(http.MethodPost, env.httpSrv.URL+"/v1/images/edits", &mpBuf)
	mpReq.Header.Set("Authorization", "Bearer "+ak1)
	mpReq.Header.Set("Content-Type", mpWriter.FormDataContentType())
	mpResp, err := http.DefaultClient.Do(mpReq)
	if err != nil {
		t.Fatalf("multipart /v1/images/edits: %v", err)
	}
	mpRespBytes, _ := io.ReadAll(mpResp.Body)
	_ = mpResp.Body.Close()
	if mpResp.StatusCode != http.StatusOK || gjson.GetBytes(mpRespBytes, "data.0.b64_json").Str != "aGVsbG8taW1hZ2U=" {
		t.Fatalf("multipart /v1/images/edits = %d %s", mpResp.StatusCode, mpRespBytes)
	}

	// 7. Account Self APIs & Cross-Account Isolation
	st, _, infoBody := env.doJSON(t, http.MethodGet, "/api/v1/account/info", ak1, nil, nil)
	if st != http.StatusOK || gjson.GetBytes(infoBody, "data.account_id").Int() != acc1ID ||
		gjson.GetBytes(infoBody, "data.email").Str != "alice@example.com" ||
		!gjson.GetBytes(infoBody, "data.credits.has_credits").Bool() {
		t.Fatalf("GET /api/v1/account/info = %d %s", st, infoBody)
	}

	// Raw wham/usage response (not wrapped in {"data":...}) + updates DB quota/reset_credits_available!
	st, _, usageBody := env.doJSON(t, http.MethodGet, "/api/v1/account/usage", ak1, nil, nil)
	if st != http.StatusOK || gjson.GetBytes(usageBody, "plan_type").Str != "pro" ||
		gjson.GetBytes(usageBody, "rate_limit.primary_window.used_percent").Int() != 15 {
		t.Fatalf("GET /api/v1/account/usage = %d %s", st, usageBody)
	}
	st, _, infoAfterUsage := env.doJSON(t, http.MethodGet, "/api/v1/account/info", ak1, nil, nil)
	if st != http.StatusOK || gjson.GetBytes(infoAfterUsage, "data.quota_5h_percent").Float() != 15 ||
		gjson.GetBytes(infoAfterUsage, "data.quota_7d_percent").Float() != 36 ||
		gjson.GetBytes(infoAfterUsage, "data.reset_credits_available").Int() != 3 {
		t.Fatalf("DB quota snapshot not updated after /account/usage: %s", infoAfterUsage)
	}

	// Reset credits list & consume (including rate_limited -> active recovery and 409 conflict mapping)
	st, _, rcListBody := env.doJSON(t, http.MethodGet, "/api/v1/account/reset-credits", ak1, nil, nil)
	if st != http.StatusOK || gjson.GetBytes(rcListBody, "data.available_count").Int() != 2 ||
		gjson.GetBytes(rcListBody, "data.credits.#").Int() != 2 {
		t.Fatalf("GET /api/v1/account/reset-credits = %d %s", st, rcListBody)
	}

	_, _ = env.st.TransitionAccountStatus(ctx, acc1ID, store.StatusRateLimited, "7d exhausted")
	st, _, rcConsumeBody := env.doJSON(t, http.MethodPost, "/api/v1/account/reset-credits/consume", ak1, nil, map[string]string{
		"credit_id": "rc_01",
	})
	if st != http.StatusOK || gjson.GetBytes(rcConsumeBody, "data.outcome").Str != "reset" ||
		gjson.GetBytes(rcConsumeBody, "data.windows_reset").Int() != 2 {
		t.Fatalf("POST /api/v1/account/reset-credits/consume = %d %s", st, rcConsumeBody)
	}
	viewAfterReset, _ := env.st.GetAccountViewByID(ctx, acc1ID)
	if viewAfterReset == nil || viewAfterReset.Status != store.StatusActive {
		t.Fatalf("expected rate_limited status cleared after reset consume, got %+v", viewAfterReset)
	}

	env.upstream.setResetOutcome("nothing_to_reset")
	st, _, conflictBody := env.doJSON(t, http.MethodPost, "/api/v1/account/reset-credits/consume", ak1, nil, nil)
	if st != http.StatusConflict || gjson.GetBytes(conflictBody, "error.code").Str != "nothing_to_reset" {
		t.Fatalf("expected 409 nothing_to_reset, got %d %s", st, conflictBody)
	}
	env.upstream.setResetOutcome("reset")

	// Cross-account & privilege isolation checks
	for _, forbiddenPath := range []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/api/v1/accounts"},
		{http.MethodGet, fmt.Sprintf("/api/v1/accounts/%d", acc2ID)},
		{http.MethodPatch, fmt.Sprintf("/api/v1/accounts/%d", acc2ID)},
		{http.MethodGet, "/api/v1/api-keys"},
		{http.MethodGet, "/api/v1/settings"},
		{http.MethodGet, "/api/v1/overview"},
	} {
		code, _, _ := env.doJSON(t, forbiddenPath.method, forbiddenPath.path, ak1, nil, nil)
		if code != http.StatusForbidden {
			t.Fatalf("cxh_ak_1 on %s %s = %d, want 403", forbiddenPath.method, forbiddenPath.path, code)
		}
	}
	st, _, crossBody := env.doJSON(t, http.MethodPost, "/v1/responses", ak1, map[string]string{
		"X-Codex-Hub-Account-Id": strconv.FormatInt(acc2ID, 10),
	}, map[string]any{"model": "gpt-5.3-codex", "input": "cross"})
	if st != http.StatusForbidden || gjson.GetBytes(crossBody, "error.code").Str != "cross_account_denied" {
		t.Fatalf("cross-account data-plane check = %d %s", st, crossBody)
	}

	// 8. Admin liveness test, refresh-usage, overview, account delete & admin logout
	st, _, testBody := env.doJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/accounts/%d/test", acc1ID), adminKey, nil, nil)
	if st != http.StatusOK || !gjson.GetBytes(testBody, "data.ok").Bool() || gjson.GetBytes(testBody, "data.status").Str != "ok" {
		t.Fatalf("POST /api/v1/accounts/:id/test = %d %s", st, testBody)
	}

	st, _, refUsageBody := env.doJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/accounts/%d/refresh-usage", acc2ID), adminKey, nil, nil)
	if st != http.StatusOK || gjson.GetBytes(refUsageBody, "data.account.id").Int() != acc2ID {
		t.Fatalf("POST /api/v1/accounts/:id/refresh-usage = %d %s", st, refUsageBody)
	}

	st, _, ovBody := env.doJSON(t, http.MethodGet, "/api/v1/overview", adminKey, nil, nil)
	if st != http.StatusOK || gjson.GetBytes(ovBody, "data.total_accounts").Int() != 3 ||
		gjson.GetBytes(ovBody, "data.active").Int() != 3 {
		t.Fatalf("GET /api/v1/overview = %d %s", st, ovBody)
	}

	st, _, _ = env.doJSON(t, http.MethodDelete, fmt.Sprintf("/api/v1/accounts/%d", acc3ID), adminKey, nil, nil)
	if st != http.StatusOK {
		t.Fatalf("DELETE /api/v1/accounts/%d = %d", acc3ID, st)
	}
	st, _, _ = env.doJSON(t, http.MethodPost, "/v1/responses", ak3New, nil, map[string]any{"model": "gpt-5.3-codex", "input": "deleted"})
	if st != http.StatusUnauthorized {
		t.Fatalf("deleted account key status = %d, want 401", st)
	}

	st, _, _ = env.doJSON(t, http.MethodPost, "/api/v1/admin/logout", adminSession, nil, nil)
	if st != http.StatusOK {
		t.Fatalf("admin logout = %d", st)
	}
	st, _, _ = env.doJSON(t, http.MethodGet, "/api/v1/admin/me", adminSession, nil, nil)
	if st != http.StatusUnauthorized {
		t.Fatalf("logged-out adminSession status = %d, want 401", st)
	}
}

func TestAdaptersStartupSettingsSyncAndHealthDegradation(t *testing.T) {
	env := bootHubTestEnv(t)
	ctx := context.Background()

	// 1. Save custom HubSettings to PostgreSQL and verify a fresh Engine + Server loads them on startup
	customSettings := []byte(`{"originator":"codex-tui","user_agent":"codex-tui/0.180.0 (Ubuntu 24.04; x86_64) xterm-256color (codex-tui; 0.180.0)","ws_max_connections":24,"auto_credits_enabled":true}`)
	if err := env.st.SaveHubSettings(ctx, customSettings); err != nil {
		t.Fatalf("SaveHubSettings: %v", err)
	}

	eng2Bridge := bridgetest.NewServer(t)
	eng2, err := engine.New(engine.Config{
		Endpoints:            engine.Endpoints{Auth: env.upstream.srv.URL, ChatGPT: env.upstream.srv.URL},
		BridgeConfig:         eng2Bridge.Config(),
		Accounts:             httpapi.NewStoreAccountBackend(env.st),
		Persistence:          httpapi.NewValkeyEngineAdapter(env.vk),
		OAuthSessions:        httpapi.NewValkeyEngineAdapter(env.vk),
		DisableProactiveLoop: true,
		ProxyPolicy:          httpapi.BuildProxyPolicy(true),
	})
	if err != nil {
		t.Fatalf("engine.New 2: %v", err)
	}
	if err := eng2.Start(ctx); err != nil {
		t.Fatalf("engine.Start 2: %v", err)
	}
	eng2Bridge.Attach(eng2.Bridge())
	defer func() { _ = eng2.Shutdown(context.Background()) }()

	srv2, err := httpapi.NewServer(ctx, httpapi.Config{
		Store:    env.st,
		Valkey:   env.vk,
		Enforcer: env.enf,
		Engine:   eng2,
	})
	if err != nil {
		t.Fatalf("httpapi.NewServer 2: %v", err)
	}
	defer func() { _ = srv2.Shutdown(context.Background()) }()

	if eng2.Settings().EffectiveWSMaxConnections() != 24 || !eng2.Settings().EffectiveAutoCreditsEnabled() ||
		eng2.Settings().Originator != "codex-tui" {
		t.Fatalf("startup settings sync failed: %+v", eng2.Settings())
	}

	// 2. Verify ListExpiringAccounts filters by token_expires_at and excludes auth_expired and error accounts
	now := env.upstream.now
	soonExp := now.Add(5 * time.Minute).Unix()
	farExp := now.Add(6 * time.Hour).Unix()

	soonAcc, err := env.st.CreateOrUpdateOAuthAccount(ctx, store.UpsertAccountInput{
		Name:   "Expiring Soon",
		Email:  "soon@example.com",
		Tokens: store.TokenPayload{AccessToken: "at_soon", RefreshToken: "rt_soon", ExpiresAt: soonExp},
	})
	if err != nil {
		t.Fatalf("create soonAcc: %v", err)
	}
	_, err = env.st.CreateOrUpdateOAuthAccount(ctx, store.UpsertAccountInput{
		Name:   "Expiring Far",
		Email:  "far@example.com",
		Tokens: store.TokenPayload{AccessToken: "at_far", RefreshToken: "rt_far", ExpiresAt: farExp},
	})
	if err != nil {
		t.Fatalf("create farAcc: %v", err)
	}
	deadAcc, err := env.st.CreateOrUpdateOAuthAccount(ctx, store.UpsertAccountInput{
		Name:   "Auth Expired Soon",
		Email:  "expired@example.com",
		Tokens: store.TokenPayload{AccessToken: "at_expired", RefreshToken: "rt_expired", ExpiresAt: soonExp},
	})
	if err != nil {
		t.Fatalf("create deadAcc: %v", err)
	}
	if _, err := env.st.TransitionAccountStatus(ctx, deadAcc.Account.ID, store.StatusAuthExpired, "refresh token refused"); err != nil {
		t.Fatalf("expire deadAcc: %v", err)
	}

	errAcc, err := env.st.CreateOrUpdateOAuthAccount(ctx, store.UpsertAccountInput{
		Name:   "Error Soon",
		Email:  "error@example.com",
		Tokens: store.TokenPayload{AccessToken: "at_error", RefreshToken: "rt_error", ExpiresAt: soonExp},
	})
	if err != nil {
		t.Fatalf("create errAcc: %v", err)
	}
	if _, err := env.st.TransitionAccountStatus(ctx, errAcc.Account.ID, store.StatusError, "upstream 403"); err != nil {
		t.Fatalf("mark errAcc: %v", err)
	}

	backend := httpapi.NewStoreAccountBackend(env.st)
	expiring, err := backend.ListExpiringAccounts(ctx, now.Add(15*time.Minute))
	if err != nil {
		t.Fatalf("ListExpiringAccounts: %v", err)
	}
	if len(expiring) != 1 || expiring[0].ID != soonAcc.Account.ID {
		t.Fatalf("ListExpiringAccounts = %+v, want only ID=%d", expiring, soonAcc.Account.ID)
	}

	// 3. Verify signed X-Codex-Hub-Is-Probe executes cleanly without inflating total_requests
	_, admRaw, err := env.st.CreateAdminAPIKey(ctx, "probe-signer", "")
	if err != nil {
		t.Fatalf("CreateAdminAPIKey(probe-signer): %v", err)
	}
	st, _, _ := env.doJSON(t, http.MethodPost, "/v1/responses", soonAcc.AccountAPIKey, map[string]string{
		"X-Codex-Hub-Is-Probe":                    "1",
		identity.CodexIdentity.HeaderGatewaySig(): hubhttp.ComputeGatewaySigV1(identity.CodexIdentity.GatewaySigV1Tag, admRaw, soonAcc.AccountAPIKey, true),
	}, map[string]any{"model": "gpt-5.3-codex", "input": "probe ping"})
	if st != http.StatusOK {
		t.Fatalf("probe POST /v1/responses = %d, want 200", st)
	}
	_ = env.apiSrv.Shutdown(ctx)
	viewSoon, err := env.st.GetAccountViewByID(ctx, soonAcc.Account.ID)
	if err != nil || viewSoon.TotalRequests != 0 {
		t.Fatalf("probe should not increment total_requests, got view=%+v err=%v", viewSoon, err)
	}

	// 4. Verify /healthz returns 503 when Valkey becomes unreachable
	env.mr.Close()
	st, _, healthRaw := env.doJSON(t, http.MethodGet, "/healthz", "", nil, nil)
	if st != http.StatusServiceUnavailable || gjson.GetBytes(healthRaw, "valkey_healthy").Bool() {
		t.Fatalf("expected 503 on /healthz when Valkey is down, got %d %s", st, healthRaw)
	}
}
