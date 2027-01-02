package httpapi_test

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/bridge/bridgetest"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/httpapi"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/store"
	subhubtest "github.com/Sub2API-Devs/sup2api/next/subhub/bridge/bridgetest"
)

// Accounts from before migration 0005 stay in Etc/UTC without any lookup until someone lets them follow their proxy.
func TestUpgradedAccountsAskNoTimezone(t *testing.T) {
	env := bootHubTestEnv(t)
	admin := loginTestAdmin(t, env)
	ctx, db := context.Background(), env.st.DB()
	proxied, _ := importTestAccount(t, env, admin, map[string]any{"name": "proxied", "proxy_url": "http://198.51.100.9:8080"})
	direct, _ := importTestAccount(t, env, admin, map[string]any{"name": "direct"})
	if err := db.Exec("ALTER TABLE gpt_accounts DROP COLUMN timezone, DROP COLUMN proxy_timezone, DROP COLUMN proxy_timezone_fp").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Where("version = ?", "0005_account_timezone.sql").Delete(&store.SchemaMigration{}).Error; err != nil {
		t.Fatal(err)
	}
	if err := env.st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}

	var lookups atomic.Int32
	opts := bridgetest.Options()
	opts.HTTP = func(w http.ResponseWriter, _ *http.Request, call subhubtest.Call) bool { // nothing leaves the test
		if strings.HasPrefix(call.URL, "https://ipwho.is/") {
			lookups.Add(1)
		}
		subhubtest.SetResponseMeta(w, http.StatusOK, "HTTP/1.1", http.Header{})
		_, _ = w.Write([]byte(`{"success":true,"timezone":{"id":"Asia/Shanghai"}}`))
		return true
	}
	backend := httpapi.NewStoreAccountBackend(env.st)
	eng, err := engine.New(engine.Config{
		Endpoints: engine.Endpoints{Auth: env.upstream.srv.URL, ChatGPT: env.upstream.srv.URL}, Bridge: subhubtest.NewClient(t, opts),
		Accounts: backend, InitialSettings: []byte(`{"timezone":"Asia/Tokyo"}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(ctx); err != nil { // with its background loops
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = eng.Shutdown(context.Background()) })
	zoneOf := func(id int64) string {
		t.Helper()
		acc, err := backend.GetAccount(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return eng.EffectiveTimezone(acc.TimezoneChoice()).String()
	}

	eng.RunProxyTimezonePass(ctx)
	if p, d, n := zoneOf(proxied), zoneOf(direct), lookups.Load(); p != "Etc/UTC" || d != "Etc/UTC" || n != 0 {
		t.Fatalf("after the upgrade: %s, %s, %d lookups", p, d, n)
	}

	follow := "proxy"
	if _, err := env.st.UpdateAccountFields(ctx, proxied, store.AccountPatch{Timezone: &follow}); err != nil {
		t.Fatal(err)
	}
	eng.OnAccountPolicyUpdated(ctx, proxied)
	for end := time.Now().Add(10 * time.Second); zoneOf(proxied) != "Asia/Shanghai"; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("zone = %s after %d lookups", zoneOf(proxied), lookups.Load())
		}
	}
	if n := lookups.Load(); n != 1 || zoneOf(direct) != "Etc/UTC" {
		t.Errorf("%d lookups, other account in %s", n, zoneOf(direct))
	}
}
