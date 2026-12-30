package account

import (
	"net/http"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// PluginProxyTestView is a plugin's proxy test route: a POST with the proxy as
// a proxy ticket (CONTRACTS §117) in X-Sub2API-Proxy-Ticket.
type PluginProxyTestView struct {
	// Path is relative to /api/v1.
	Path string `json:"path"`
	// Permission is the plugin-local permission the route asks for.
	Permission string `json:"permission,omitempty"`
}

// proxyTestRoute is the path a plugin declares its proxy test under.
const proxyTestRoute = "/proxy/test"

// proxyTestView finds the proxy test route of plugin p, nil without one.
func proxyTestView(p core.PluginInfo) *PluginProxyTestView {
	if p.Manifest == nil {
		return nil
	}
	for _, r := range p.Manifest.Routes {
		if r.Scope == "admin" && strings.EqualFold(r.Method, http.MethodPost) && r.Path == proxyTestRoute {
			return &PluginProxyTestView{Path: "/p/" + p.Key + r.Path, Permission: r.Permission}
		}
	}
	return nil
}
