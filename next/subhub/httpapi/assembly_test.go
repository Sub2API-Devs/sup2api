package httpapi_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"

	"github.com/Sub2API-Devs/sup2api/next/sdk/pgdb/pgdbtool"
	"github.com/Sub2API-Devs/sup2api/next/sdk/testpg"
	"github.com/Sub2API-Devs/sup2api/next/subhub/authz"
	"github.com/Sub2API-Devs/sup2api/next/subhub/config"
	"github.com/Sub2API-Devs/sup2api/next/subhub/crypto"
	"github.com/Sub2API-Devs/sup2api/next/subhub/httpapi"
	"github.com/Sub2API-Devs/sup2api/next/subhub/store"
	"github.com/Sub2API-Devs/sup2api/next/subhub/valkey"
)

type testHub struct {
	st       *store.BaseStore
	vk       *valkey.Client
	mr       *miniredis.Miniredis
	auth     *authz.Service
	enforcer *authz.Enforcer
	router   *gin.Engine
}

// openHub puts a Hub together from its environment, the way a real main does it.
func openHub(t *testing.T) *testHub {
	t.Helper()
	mr := miniredis.RunT(t)
	var suffix [6]byte
	_, _ = rand.Read(suffix[:])
	env := map[string]string{
		"DATABASE_URL": testpg.URL(t), "REDIS_URL": "redis://" + mr.Addr(),
		"CODEX_HUB_SCHEMA": "hub_asm_" + hex.EncodeToString(suffix[:]), "CODEX_HUB_MASTER_KEY": "synthetic-assembly-master-key",
		"CODEX_HUB_ADMIN_PASSWORD": "synthetic-pass", "CODEX_HUB_BOOTSTRAP_ADMIN_API_KEY": adminKey,
	}
	cfg, err := config.FromLookup(codexIdentity(), func(k string) string { return env[k] })
	if err != nil {
		t.Fatal(err)
	}
	cipher, err := crypto.NewCipher(cfg.MasterKey)
	if err != nil {
		t.Fatal(err)
	}
	vk, err := valkey.OpenFromConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = vk.Close() })
	st, err := store.Open(store.Options{
		DatabaseURL: cfg.DatabaseURL, Schema: cfg.DBSchema, MaxConns: 2, Cipher: cipher, Identity: cfg.Identity(),
		Migrations: os.DirFS("../store/testdata"), ExtraResources: []string{"responses"}, OnKeyInvalidated: vk.InvalidateAPIKeys,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := pgdbtool.DropSchema(context.Background(), st.DB(), cfg.DBSchema); err != nil {
			t.Errorf("drop schema: %v", err)
		}
		_ = st.Close()
	})
	ctx := context.Background()
	if err := httpapi.BootstrapStore(ctx, st, cfg, slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}
	enforcer, err := authz.NewEnforcer(ctx, st)
	if err != nil {
		t.Fatal(err)
	}
	auth := authz.NewService(authz.Config{
		Prefixes: crypto.KeyPrefixesFor(cfg.Identity()), Enforcer: enforcer, Keys: st, Cache: vk, UserChecker: httpapi.StoreUserChecker(st),
	})
	router, err := httpapi.NewRouter(cfg.TrustedProxies)
	if err != nil {
		t.Fatal(err)
	}
	return &testHub{st: st, vk: vk, mr: mr, auth: auth, enforcer: enforcer, router: router}
}

func TestHubAssembledFromTheEnvironment(t *testing.T) {
	hub, ctx := openHub(t), context.Background()
	st, vk, auth, router := hub.st, hub.vk, hub.auth, hub.router
	router.GET("/healthz", httpapi.Healthz(st, vk, nil))
	router.PUT("/api/v1/settings", auth.AuthMiddleware(), auth.RequirePermission(authz.ResourceSettings, authz.ActionWrite),
		func(c *gin.Context) { httpapi.RespondData(c, http.StatusOK, true) })
	call := func(method, path, token string) (int, string) {
		req := httptest.NewRequest(method, path, nil)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}
	if status, body := call(http.MethodGet, "/healthz", ""); status != http.StatusOK {
		t.Fatalf("healthz = %d %s", status, body)
	}
	user, err := st.AuthenticateUser(ctx, "admin", "synthetic-pass")
	if err != nil {
		t.Fatal(err)
	}
	session, err := vk.CreateSession(ctx, user.ID, user.Role, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	for name, token := range map[string]string{"session": session, "admin key": adminKey} {
		if status, body := call(http.MethodPut, "/api/v1/settings", token); status != http.StatusOK {
			t.Errorf("%s: %d %s", name, status, body)
		}
	}
	// A deleted key stops working at once, although it was cached a moment ago.
	keys, err := st.ListAdminAPIKeys(ctx)
	if err != nil || len(keys) != 1 {
		t.Fatalf("admin keys = %+v, %v", keys, err)
	}
	if err := st.DeleteAPIKey(ctx, keys[0].ID); err != nil {
		t.Fatal(err)
	}
	if status, body := call(http.MethodPut, "/api/v1/settings", adminKey); status != http.StatusUnauthorized || !strings.Contains(body, "invalid_api_key") {
		t.Errorf("deleted key: %d %s", status, body)
	}
}
