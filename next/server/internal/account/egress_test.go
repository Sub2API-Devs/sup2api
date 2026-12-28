package account

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// Egress follows the account through the real service: a proxy changed with
// PATCH /accounts/:id carries the next request at once on this node, and on
// a node whose bus lost the account:changed, from the bus's reconnect on.
func TestEgressFollowsTheAccountsSavedProxy(t *testing.T) {
	e := setup(t)
	id := e.mkRawAccount("anthropic", "apikey", "egress", "sk-good-key-123", true)
	aHost, aPort, aHits := forwardProxy(t)
	bHost, bPort, bHits := forwardProxy(t)
	a := e.exec1(`INSERT INTO proxies (name, protocol, host, port) VALUES ('a', 'http', $1, $2) RETURNING id`, aHost, aPort)
	b := e.exec1(`INSERT INTO proxies (name, protocol, host, port) VALUES ('b', 'http', $1, $2) RETURNING id`, bHost, bPort)
	setProxy := func(p any) {
		t.Helper()
		if code, out := e.do("PATCH", fmt.Sprintf("/accounts/%d", id), map[string]any{"proxy_id": p}); code != http.StatusOK {
			t.Fatalf("set proxy %v: %d %v", p, code, out)
		}
	}
	// send makes one request through svc's egress of the account and
	// reports which way it went.
	send := func(svc *Service) string {
		t.Helper()
		viaA, viaB := aHits.Load(), bHits.Load()
		eg, err := svc.Egress(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := eg.Client.Get(e.upstream.URL + "/v1/models")
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		via := "direct"
		if aHits.Load() > viaA {
			via = "a"
		} else if bHits.Load() > viaB {
			via = "b"
		}
		if (via == "direct") == eg.Proxied {
			t.Fatalf("went %q with Proxied %v", via, eg.Proxied)
		}
		return via
	}

	// Another node on the same database, whose bus this node does not reach:
	// every account:changed is lost to it, as during a disconnect.
	bus := &reconnectBus{}
	other := New(Deps{DB: e.db, Cipher: e.svc.d.Cipher, Registry: e.reg, Proxies: e.prx, Bus: bus, Events: dbEvents{}})
	defer other.watchChanges(t.Context())()

	setProxy(a)
	if via := send(e.svc); via != "a" {
		t.Fatalf("first request went %q, want a", via)
	}
	if via := send(other); via != "a" {
		t.Fatalf("other node's first request went %q, want a", via)
	}

	setProxy(b)
	if via := send(e.svc); via != "b" {
		t.Fatalf("request after the change went %q, want b", via)
	}
	if via := send(other); via != "a" {
		t.Fatalf("other node before its reconnect went %q, want its snapshot's a", via)
	}
	bus.reconnect()
	if via := send(other); via != "b" {
		t.Fatalf("other node after its bus reconnected went %q, want b", via)
	}

	setProxy(nil)
	if via := send(e.svc); via != "direct" {
		t.Fatalf("request without a proxy went %q, want direct", via)
	}
}

// A plugin declaring ui.settings.upstreamFields with neither externalServices
// nor account-level upstreamFields sends all core outbound traffic directly to
// its configured service (never through the account's residential proxy),
// while preserving Account.Proxy metadata and failing closed on disabled proxies.
func TestPureSettingsUpstreamPluginDirectEgressPreservesAccountProxy(t *testing.T) {
	e := setup(t)
	ctx := t.Context()

	codexManifest := &manifest.Manifest{
		Key: "codex",
		AccountTypes: []manifest.AccountType{
			{
				ID:        "apikey",
				Platforms: []manifest.AccountPlatform{{Platform: "anthropic"}},
			},
		},
		UI: &manifest.UI{
			Settings: &manifest.Form{
				Mode:           "native",
				Component:      "Settings",
				UpstreamFields: []string{"hub_base_url"},
			},
		},
	}
	pInfo := core.PluginInfo{Key: "codex", Version: "0.8.14", Manifest: codexManifest}
	e.gen.plugins = append(e.gen.plugins, pInfo)
	e.gen.types = append(e.gen.types, core.AccountTypeBinding{
		Plugin: pInfo,
		Type:   codexManifest.AccountTypes[0],
		Client: e.plat,
	})
	if e.gen.configs == nil {
		e.gen.configs = map[string]string{}
	}
	e.gen.configs["codex"] = `{"hub_base_url":"` + e.upstream.URL + `"}`

	pHost, pPort, pHits := forwardProxy(t)
	on := e.exec1(`INSERT INTO proxies (name, protocol, host, port) VALUES ('res-on', 'http', $1, $2) RETURNING id`, pHost, pPort)
	off := e.exec1(`INSERT INTO proxies (name, protocol, host, port, status) VALUES ('res-off', 'http', $1, $2, 'disabled') RETURNING id`, pHost, pPort)

	id := e.mkRawAccount("codex", "apikey", "codex-acc", "sk-good-key-123", true)
	e.exec1(`UPDATE accounts SET proxy_id = $1 WHERE id = $2 RETURNING id`, on, id)
	e.svc.invalidate()

	// 1. Egress returns a direct HTTP client (Proxied == false) while keeping Proxy metadata.
	eg, err := e.svc.Egress(ctx, id)
	if err != nil {
		t.Fatalf("Egress: %v", err)
	}
	if eg.Proxied {
		t.Fatalf("expected eg.Proxied = false for pure settings upstream plugin, got true")
	}
	if eg.Proxy == nil || eg.Proxy.ID != on || eg.Proxy.Host != pHost || eg.Proxy.Port != pPort {
		t.Fatalf("expected eg.Proxy preserved with id=%d %s:%d, got %+v", on, pHost, pPort, eg.Proxy)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, e.upstream.URL+"/v1/models", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("x-api-key", "sk-good-key-123")
	resp, err := eg.Client.Do(req)
	if err != nil {
		t.Fatalf("direct client request: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || pHits.Load() != 0 {
		t.Fatalf("expected direct request (0 proxy hits, 200), got status=%d proxyHits=%d", resp.StatusCode, pHits.Load())
	}

	// 2. ReadPluginAccount still hands the residential proxy metadata to the plugin.
	pacct, err := e.svc.ReadPluginAccount(ctx, "codex", id)
	if err != nil {
		t.Fatalf("ReadPluginAccount: %v", err)
	}
	if pacct.GetProxy().GetId() != on || pacct.GetProxy().GetPort() != int32(pPort) {
		t.Fatalf("ReadPluginAccount lost proxy metadata: %v", pacct.GetProxy())
	}

	// 3. Account test and type models/fetch (both proxy_id and pasted proxy_url) go direct while passing Account.Proxy.
	if code, out := e.do("POST", fmt.Sprintf("/accounts/%d/test", id), map[string]any{}); code != http.StatusOK || pHits.Load() != 0 {
		t.Fatalf("account test should bypass residential proxy: code=%d hits=%d out=%v", code, pHits.Load(), out)
	}
	e.plat.mu.Lock()
	lastTest := e.plat.tests[len(e.plat.tests)-1]
	e.plat.mu.Unlock()
	if lastTest.GetAccount().GetProxy().GetId() != on {
		t.Fatalf("BuildTestRequest did not receive residential proxy metadata: %v", lastTest.GetAccount().GetProxy())
	}

	pastedURL := fmt.Sprintf("http://%s:%d", pHost, pPort)
	if code, out := e.do("POST", "/account-types/codex/apikey/models/fetch", map[string]any{
		"credentials": map[string]any{"api_key": "sk-good-key-123"},
		"proxy_url":   pastedURL,
	}); code != http.StatusOK || pHits.Load() != 0 {
		t.Fatalf("models/fetch with pasted proxy_url should go direct to hub: code=%d hits=%d out=%v", code, pHits.Load(), out)
	}
	e.plat.mu.Lock()
	lastModels := e.plat.models[len(e.plat.models)-1]
	e.plat.mu.Unlock()
	if lastModels.GetAccount().GetProxy().GetPort() != int32(pPort) {
		t.Fatalf("BuildModelsRequest did not receive pasted proxy metadata: %v", lastModels.GetAccount().GetProxy())
	}

	// 4. Disabled proxy_id still fails closed instead of silently bypassing validation.
	e.exec1(`UPDATE accounts SET proxy_id = $1 WHERE id = $2 RETURNING id`, off, id)
	e.svc.invalidate()
	if _, err := e.svc.Egress(ctx, id); err == nil || !strings.Contains(err.Error(), "disabled") {
		t.Fatalf("disabled proxy must fail closed in Egress, got %v", err)
	}

	// 5. Contrast: if externalServices is non-empty, pluginUsesDirectSettingsEgress is false.
	codexManifest.ExternalServices = []string{"api.openai.com"}
	e.exec1(`UPDATE accounts SET proxy_id = $1 WHERE id = $2 RETURNING id`, on, id)
	e.svc.invalidate()
	egHybrid, err := e.svc.Egress(ctx, id)
	if err != nil || !egHybrid.Proxied {
		t.Fatalf("hybrid plugin with externalServices must remain proxied: eg=%+v err=%v", egHybrid, err)
	}
}
