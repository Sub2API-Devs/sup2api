package account

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
)

// The console tests a proxy where the type's plugin declares the route, and
// only there.
func TestTypeViewProxyTest(t *testing.T) {
	g := testGen(&fakePlatform{})
	b := g.types[0]
	b.Plugin.Key = "codex"
	view := func(routes ...manifest.Route) AccountTypeView {
		b.Plugin.Manifest = &manifest.Manifest{Key: "codex", Routes: routes}
		return typeView(context.Background(), g, b, nil)
	}
	hub := manifest.Route{Method: "POST", Path: "/hub/test", Scope: "admin", Permission: "codex:manage"}
	test := manifest.Route{Method: "post", Path: "/proxy/test", Scope: "admin", Permission: "codex:manage"}
	require.Equal(t, &PluginProxyTestView{Path: "/p/codex/proxy/test", Permission: "codex:manage"}, view(hub, test).ProxyTest)

	for name, change := range map[string]func(*manifest.Route){
		"another method": func(r *manifest.Route) { r.Method = "GET" },
		"another path":   func(r *manifest.Route) { r.Path = "/proxy/test/all" },
		"user route":     func(r *manifest.Route) { r.Scope = "user" },
		"public route":   func(r *manifest.Route) { r.Scope = "public" },
	} {
		r := test
		change(&r)
		require.Nil(t, view(hub, r).ProxyTest, name)
	}
	raw, err := json.Marshal(view(hub))
	require.NoError(t, err)
	require.NotContains(t, string(raw), "proxy_test")
	b.Plugin.Manifest = nil
	require.Nil(t, typeView(context.Background(), g, b, nil).ProxyTest)
}
