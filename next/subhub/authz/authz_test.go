package authz_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"

	"github.com/Sub2API-Devs/sup2api/next/subhub/authz"
	"github.com/Sub2API-Devs/sup2api/next/subhub/crypto"
	"github.com/Sub2API-Devs/sup2api/next/subhub/store"
	"github.com/Sub2API-Devs/sup2api/next/subhub/valkey"
)

func init() {
	gin.SetMode(gin.TestMode)
}

// codexPrefixes are the prefixes of the deployed Codex Hub.
var codexPrefixes = crypto.KeyPrefixes{Admin: "cxh_adm_", Account: "cxh_ak_", Session: "s2h_"}

type fakeKeyStore struct {
	mu      sync.Mutex
	keys    map[string]*store.ResolvedAPIKey
	lookups int
	failErr error
}

func newFakeKeyStore() *fakeKeyStore {
	return &fakeKeyStore{keys: make(map[string]*store.ResolvedAPIKey)}
}

func (f *fakeKeyStore) put(raw string, resolved store.ResolvedAPIKey) {
	f.mu.Lock()
	defer f.mu.Unlock()
	cp := resolved
	cp.KeyHash = crypto.HashToken(raw)
	f.keys[cp.KeyHash] = &cp
}

func (f *fakeKeyStore) revoke(raw string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.keys, crypto.HashToken(raw))
}

func (f *fakeKeyStore) ResolveAPIKeyByHash(_ context.Context, keyHash string) (*store.ResolvedAPIKey, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lookups++
	if f.failErr != nil {
		return nil, f.failErr
	}
	k, ok := f.keys[keyHash]
	if !ok || k.Status != store.StatusActive {
		return nil, store.ErrNotFound
	}
	cp := *k
	return &cp, nil
}

type brokenEnforcer struct{}

func (brokenEnforcer) Enforce(_, _, _ string) (bool, error) {
	return false, errors.New("casbin evaluation error")
}

func setupAuthTestHarness(t *testing.T) (*gin.Engine, *valkey.Client, *miniredis.Miniredis, *fakeKeyStore) {
	t.Helper()
	mr := miniredis.RunT(t)
	vk, err := valkey.Open(valkey.Options{
		RedisURL: "redis://" + mr.Addr(),
		RedisDB:  1,
		Prefix:   "cxhub:",
	})
	if err != nil {
		t.Fatalf("valkey.Open: %v", err)
	}
	t.Cleanup(func() { _ = vk.Close() })

	enf, err := authz.NewEnforcer(context.Background(), nil)
	if err != nil {
		t.Fatalf("NewEnforcer: %v", err)
	}
	ks := newFakeKeyStore()
	svc := authz.NewService(authz.Config{
		Prefixes:       codexPrefixes,
		Enforcer:       enf,
		Keys:           ks,
		Cache:          vk,
		SessionSlide:   time.Hour,
		APIKeyCacheTTL: 5 * time.Minute,
	})

	r := gin.New()
	auth := r.Group("/")
	auth.Use(svc.AuthMiddleware())

	// Management endpoints
	auth.GET("/api/v1/accounts", svc.RequirePermission(authz.ResourceAccounts, authz.ActionRead), func(c *gin.Context) {
		p, _ := authz.PrincipalFrom(c)
		c.JSON(http.StatusOK, gin.H{"subject": p.Subject(), "kind": p.Kind})
	})
	auth.POST("/api/v1/accounts/import", svc.RequirePermission(authz.ResourceAccounts, authz.ActionWrite), func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})

	// Data-plane & single-account self-service endpoints
	auth.POST("/v1/responses",
		svc.RequirePermission(authz.ResourceDataplane, authz.ActionInvoke),
		svc.RequireAccountKey(),
		func(c *gin.Context) {
			p, _ := authz.PrincipalFrom(c)
			c.JSON(http.StatusOK, gin.H{"account_id": p.AccountID, "api_key_id": p.APIKeyID})
		},
	)
	auth.GET("/api/v1/account/info",
		svc.RequirePermission(authz.ResourceAccountSelf, authz.ActionRead),
		svc.RequireAccountKey(),
		func(c *gin.Context) {
			p, _ := authz.PrincipalFrom(c)
			c.JSON(http.StatusOK, gin.H{"account_id": p.AccountID})
		},
	)
	auth.GET("/api/v1/account/:id/self",
		svc.RequirePermission(authz.ResourceAccountSelf, authz.ActionRead),
		svc.RequireAccountKey(),
		func(c *gin.Context) {
			p, _ := authz.PrincipalFrom(c)
			c.JSON(http.StatusOK, gin.H{"account_id": p.AccountID})
		},
	)

	return r, vk, mr, ks
}

func performReq(r http.Handler, method, path, headerName, headerVal string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, nil)
	if headerName != "" {
		req.Header.Set(headerName, headerVal)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func TestSessionViewerVsAdminRBAC(t *testing.T) {
	t.Parallel()
	r, vk, mr, _ := setupAuthTestHarness(t)
	ctx := context.Background()

	adminSess, err := vk.CreateSession(ctx, 1, "admin", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	viewerSess, err := vk.CreateSession(ctx, 2, "viewer", time.Hour)
	if err != nil {
		t.Fatal(err)
	}

	// Missing token -> 401 with code="unauthorized" and bilingual message
	wMissing := performReq(r, http.MethodGet, "/api/v1/accounts", "", "")
	if wMissing.Code != http.StatusUnauthorized || !strings.Contains(wMissing.Body.String(), `"unauthorized"`) || !strings.Contains(wMissing.Body.String(), " / ") {
		t.Fatalf("missing token = %d %s, want 401 unauthorized bilingual", wMissing.Code, wMissing.Body.String())
	}

	// Admin session can read AND write management endpoints, but cannot hit RequireAccountKey data-plane.
	if w := performReq(r, http.MethodGet, "/api/v1/accounts", "Authorization", "Bearer "+adminSess); w.Code != http.StatusOK {
		t.Fatalf("admin read accounts = %d, want 200", w.Code)
	}
	if w := performReq(r, http.MethodPost, "/api/v1/accounts/import", "Authorization", "Bearer "+adminSess); w.Code != http.StatusOK {
		t.Fatalf("admin write accounts = %d, want 200", w.Code)
	}
	if w := performReq(r, http.MethodPost, "/v1/responses", "Authorization", "Bearer "+adminSess); w.Code != http.StatusForbidden {
		t.Fatalf("admin session on RequireAccountKey route = %d, want 403", w.Code)
	}

	// Viewer session can read accounts (200), but CANNOT write accounts (403) or invoke dataplane (403).
	if w := performReq(r, http.MethodGet, "/api/v1/accounts", "Authorization", "Bearer "+viewerSess); w.Code != http.StatusOK {
		t.Fatalf("viewer read accounts = %d, want 200", w.Code)
	}
	if w := performReq(r, http.MethodPost, "/api/v1/accounts/import", "Authorization", "Bearer "+viewerSess); w.Code != http.StatusForbidden {
		t.Fatalf("viewer write accounts = %d, want 403", w.Code)
	}
	if w := performReq(r, http.MethodPost, "/v1/responses", "Authorization", "Bearer "+viewerSess); w.Code != http.StatusForbidden {
		t.Fatalf("viewer dataplane = %d, want 403", w.Code)
	}

	// Valkey outage on s2h_ session must return 503 (never silently fallback or 200).
	mr.Close()
	if w := performReq(r, http.MethodGet, "/api/v1/accounts", "Authorization", "Bearer "+adminSess); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("valkey down session status = %d, want 503", w.Code)
	}
}

func TestAdminKeyAccountKeyRevocationAndCrossAccountIsolation(t *testing.T) {
	t.Parallel()
	r, vk, _, ks := setupAuthTestHarness(t)
	ctx := context.Background()

	admRaw, admPref, _, err := crypto.GenerateAPIKey(codexPrefixes, crypto.KeyKindAdmin)
	if err != nil {
		t.Fatal(err)
	}
	ks.put(admRaw, store.ResolvedAPIKey{
		ID:        10,
		Name:      "sup2api-global",
		Kind:      crypto.KeyKindAdmin,
		KeyPrefix: admPref,
		Status:    store.StatusActive,
	})

	ak1Raw, ak1Pref, ak1Hash, err := crypto.GenerateAPIKey(codexPrefixes, crypto.KeyKindAccount)
	if err != nil {
		t.Fatal(err)
	}
	ks.put(ak1Raw, store.ResolvedAPIKey{
		ID:        21,
		Name:      "acct-101",
		Kind:      crypto.KeyKindAccount,
		AccountID: 101,
		KeyPrefix: ak1Pref,
		Status:    store.StatusActive,
	})

	ak2Raw, ak2Pref, _, err := crypto.GenerateAPIKey(codexPrefixes, crypto.KeyKindAccount)
	if err != nil {
		t.Fatal(err)
	}
	ks.put(ak2Raw, store.ResolvedAPIKey{
		ID:        22,
		Name:      "acct-202",
		Kind:      crypto.KeyKindAccount,
		AccountID: 202,
		KeyPrefix: ak2Pref,
		Status:    store.StatusActive,
	})

	// cxh_adm_... works via X-API-Key and Bearer on management endpoints, denied on data-plane /v1/responses.
	if w := performReq(r, http.MethodGet, "/api/v1/accounts", "X-API-Key", admRaw); w.Code != http.StatusOK {
		t.Fatalf("cxh_adm_ read accounts = %d, want 200", w.Code)
	}
	if w := performReq(r, http.MethodPost, "/api/v1/accounts/import", "Authorization", "Bearer "+admRaw); w.Code != http.StatusOK {
		t.Fatalf("cxh_adm_ write accounts = %d, want 200", w.Code)
	}
	if w := performReq(r, http.MethodPost, "/v1/responses", "Authorization", "Bearer "+admRaw); w.Code != http.StatusForbidden {
		t.Fatalf("cxh_adm_ on /v1/responses = %d, want 403", w.Code)
	}

	// cxh_ak_... works on /v1/responses and /api/v1/account/info, caches in Valkey (second call hits cache without store lookup).
	w1 := performReq(r, http.MethodPost, "/v1/responses", "Authorization", "Bearer "+ak1Raw)
	if w1.Code != http.StatusOK {
		t.Fatalf("cxh_ak_ /v1/responses = %d, body=%s", w1.Code, w1.Body.String())
	}
	var respBody map[string]int64
	_ = json.Unmarshal(w1.Body.Bytes(), &respBody)
	if respBody["account_id"] != 101 || respBody["api_key_id"] != 21 {
		t.Fatalf("unexpected principal binding: %+v", respBody)
	}
	lookupsAfterFirst := ks.lookups
	if w2 := performReq(r, http.MethodGet, "/api/v1/account/info", "Authorization", "Bearer "+ak1Raw); w2.Code != http.StatusOK {
		t.Fatalf("cxh_ak_ /api/v1/account/info = %d", w2.Code)
	}
	if ks.lookups != lookupsAfterFirst {
		t.Fatalf("expected Valkey cache hit without extra DB lookup: %d vs %d", ks.lookups, lookupsAfterFirst)
	}

	// Cross-account isolation: ak1 (AccountID 101) cannot access management /api/v1/accounts (403) nor /api/v1/account/202/self (403)!
	if w := performReq(r, http.MethodGet, "/api/v1/accounts", "Authorization", "Bearer "+ak1Raw); w.Code != http.StatusForbidden {
		t.Fatalf("cxh_ak_ on management /api/v1/accounts = %d, want 403", w.Code)
	}
	if w := performReq(r, http.MethodGet, "/api/v1/account/101/self", "Authorization", "Bearer "+ak1Raw); w.Code != http.StatusOK {
		t.Fatalf("cxh_ak_ on own /api/v1/account/101/self = %d, want 200", w.Code)
	}
	if w := performReq(r, http.MethodGet, "/api/v1/account/202/self", "Authorization", "Bearer "+ak1Raw); w.Code != http.StatusForbidden {
		t.Fatalf("cxh_ak_ cross-account /api/v1/account/202/self = %d, want 403", w.Code)
	}
	if w := performReq(r, http.MethodGet, "/api/v1/account/101/self", "Authorization", "Bearer "+ak2Raw); w.Code != http.StatusForbidden {
		t.Fatalf("ak2 cross-account /api/v1/account/101/self = %d, want 403", w.Code)
	}

	// Revoking ak1 + invalidating Valkey cache must immediately return 401 with code="invalid_api_key" (never overwritten to "unauthorized").
	ks.revoke(ak1Raw)
	if err := vk.InvalidateAPIKeysWithError(ctx, ak1Hash); err != nil {
		t.Fatal(err)
	}
	wRevoked := performReq(r, http.MethodPost, "/v1/responses", "Authorization", "Bearer "+ak1Raw)
	if wRevoked.Code != http.StatusUnauthorized || !strings.Contains(wRevoked.Body.String(), `"invalid_api_key"`) || !strings.Contains(wRevoked.Body.String(), " / ") {
		t.Fatalf("revoked cxh_ak_ = %d %s, want 401 invalid_api_key bilingual", wRevoked.Code, wRevoked.Body.String())
	}
}

func TestEnforcerFailureReturns503(t *testing.T) {
	t.Parallel()

	r := gin.New()
	r.Use(func(c *gin.Context) {
		authz.SetPrincipal(c, &authz.Principal{Kind: authz.PrincipalAdminKey, APIKeyID: 1})
		c.Next()
	})
	r.GET("/check", authz.RequirePermission(brokenEnforcer{}, authz.ResourceAccounts, authz.ActionRead), func(c *gin.Context) {
		c.Status(http.StatusOK)
	})

	w := performReq(r, http.MethodGet, "/check", "", "")
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("broken enforcer status = %d, want 503", w.Code)
	}
}

func TestConcurrentEnforceAndReload(t *testing.T) {
	t.Parallel()

	enf, err := authz.NewEnforcer(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				ok, eErr := enf.Enforce(authz.SubjectAccountKey, authz.ResourceDataplane, authz.ActionInvoke)
				if eErr != nil || !ok {
					t.Errorf("concurrent Enforce failed: ok=%v err=%v", ok, eErr)
					return
				}
			}
		}()
	}
	for i := 0; i < 5; i++ {
		if err := enf.Reload(context.Background()); err != nil {
			t.Fatalf("concurrent Reload: %v", err)
		}
	}
	wg.Wait()
}
