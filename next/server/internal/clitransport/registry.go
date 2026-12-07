package clitransport

import (
	"fmt"
	"net/http"
	"sync"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// Router dynamically maps plugin keys to the UpstreamTransport endpoints
// registered by active plugin instances during InitHost, implementing
// core.PluginEgress without hardcoding any plugin or vendor logic in Core.
type Router struct {
	allowPrivateUpstream bool

	mu       sync.RWMutex
	closed   bool
	byPlugin map[string][]*Endpoint
	required map[string]bool
}

var (
	_ core.PluginEgress              = (*Router)(nil)
	_ core.UpstreamTransportRegistry = (*Router)(nil)
)

// NewRouter constructs a dynamic plugin transport router.
func NewRouter(allowPrivateUpstream bool) *Router {
	return &Router{
		allowPrivateUpstream: allowPrivateUpstream,
		byPlugin:             make(map[string][]*Endpoint),
		required:             make(map[string]bool),
	}
}

// SetRequired marks whether pluginKey requires a local transport bridge. When
// true, WrapEgress always wraps outbound clients for pluginKey and RoundTrip
// fails closed whenever no active endpoint is currently registered.
func (r *Router) SetRequired(pluginKey string, required bool) {
	if r == nil || pluginKey == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return
	}
	if required {
		r.required[pluginKey] = true
	} else {
		delete(r.required, pluginKey)
	}
}

// RegisterUpstreamTransport implements core.UpstreamTransportRegistry.
func (r *Router) RegisterUpstreamTransport(pluginKey string, ut *pluginv1.UpstreamTransport) (core.UpstreamTransportHandle, error) {
	ep, err := r.Register(pluginKey, ut)
	if err != nil {
		return nil, err
	}
	return transportHandle{r: r, key: pluginKey, ep: ep}, nil
}

// transportHandle is one endpoint as its plugin process holds it; a nil ep
// (the router was closed) does nothing.
type transportHandle struct {
	r   *Router
	key string
	ep  *Endpoint
}

func (h transportHandle) SetWebSocket(on bool) {
	if h.ep != nil {
		h.ep.websocket.Store(on)
	}
}

func (h transportHandle) Unregister() { h.r.Unregister(h.key, h.ep) }

// Register appends a transport endpoint for pluginKey without closing any
// earlier still-serving endpoint of another instance generation. The newest
// active endpoint is at the top of the stack (eps[len(eps)-1]).
func (r *Router) Register(pluginKey string, ut *pluginv1.UpstreamTransport) (*Endpoint, error) {
	ep, err := NewEndpoint(EndpointOptions{
		PluginKey:            pluginKey,
		Transport:            ut,
		AllowPrivateUpstream: r.allowPrivateUpstream,
	})
	if err != nil {
		return nil, err
	}

	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		_ = ep.Close()
		return nil, nil
	}
	r.byPlugin[pluginKey] = append(r.byPlugin[pluginKey], ep)
	r.mu.Unlock()

	return ep, nil
}

// Unregister removes only the exact ep pointer from pluginKey's active stack
// and closes ep alone, leaving any older or newer live endpoint untouched.
func (r *Router) Unregister(pluginKey string, ep *Endpoint) {
	if r == nil || ep == nil {
		return
	}
	r.mu.Lock()
	eps := r.byPlugin[pluginKey]
	for i, cur := range eps {
		if cur == ep {
			eps = append(eps[:i], eps[i+1:]...)
			if len(eps) == 0 {
				delete(r.byPlugin, pluginKey)
			} else {
				r.byPlugin[pluginKey] = eps
			}
			break
		}
	}
	r.mu.Unlock()
	_ = ep.Close()
}

func (r *Router) hasOrRequiresEndpoint(pluginKey string) bool {
	r.mu.RLock()
	ok := len(r.byPlugin[pluginKey]) > 0 || r.required[pluginKey]
	r.mu.RUnlock()
	return ok
}

func (r *Router) currentEndpoint(pluginKey string) *Endpoint {
	r.mu.RLock()
	eps := r.byPlugin[pluginKey]
	var ep *Endpoint
	if len(eps) > 0 {
		ep = eps[len(eps)-1]
	}
	r.mu.RUnlock()
	return ep
}

// UpstreamWebSocket implements core.UpstreamTransportRegistry: a plugin
// without (and not requiring) a transport bridge dials its WebSocket
// upstreams through the core's client; one with a bridge only when its
// active endpoint serves the WebSocket upgrade (CONTRACTS §157.5).
func (r *Router) UpstreamWebSocket(pluginKey string) bool {
	if r == nil || !r.hasOrRequiresEndpoint(pluginKey) {
		return true
	}
	ep := r.currentEndpoint(pluginKey)
	return ep != nil && ep.websocket.Load()
}

// WrapEgress implements core.PluginEgress.
func (r *Router) WrapEgress(pluginKey string, eg core.Egress) core.Egress {
	if r == nil || eg.Client == nil {
		return eg
	}
	if !r.hasOrRequiresEndpoint(pluginKey) {
		return eg
	}
	if eg.Proxied && eg.Proxy == nil {
		// The account's proxy cannot be used: a bridged plugin's request
		// fails here instead of leaving through the core's own client
		// (CONTRACTS §159.6).
		failing := *eg.Client
		failing.Transport = proxyUnavailable{pluginKey: pluginKey}
		eg.Client = &failing
		return eg
	}
	scope, ephemeral := accountScope(eg.AccountID)
	wrapped := *eg.Client
	wrapped.Transport = &routerRoundTripper{
		router:            r,
		pluginKey:         pluginKey,
		proxyURL:          formatProxyURL(eg.Proxy),
		allowPrivateProxy: eg.Proxy != nil && eg.Proxy.AllowPrivate,
		cookieScope:       scope,
		ephemeral:         ephemeral,
	}
	eg.Client = &wrapped
	return eg
}

// proxyUnavailable fails every request of a bridged plugin whose account
// proxy cannot be used: nothing is sent.
type proxyUnavailable struct{ pluginKey string }

func (p proxyUnavailable) RoundTrip(req *http.Request) (*http.Response, error) {
	if req != nil && req.Body != nil {
		_ = req.Body.Close()
	}
	return nil, fmt.Errorf("clitransport: the account proxy of plugin %s is unavailable (fail-closed): %w", p.pluginKey, core.ErrUpstreamTransportLocal)
}

type routerRoundTripper struct {
	router            *Router
	pluginKey         string
	proxyURL          string
	allowPrivateProxy bool
	cookieScope       string
	ephemeral         bool
}

// CookieScope reports the cookie/connection isolation key assigned to rt.
func (rt *routerRoundTripper) CookieScope() string { return rt.cookieScope }

// Ephemeral reports whether rt uses a non-cached one-off client scope.
func (rt *routerRoundTripper) Ephemeral() bool { return rt.ephemeral }

// RoundTrip resolves the active transport endpoint at execution time and fails
// closed without opening any network connection if none is available.
func (rt *routerRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	ep := rt.router.currentEndpoint(rt.pluginKey)
	if ep == nil {
		if req != nil && req.Body != nil {
			_ = req.Body.Close()
		}
		// Nothing reached the upstream: the plugin is restarting or its
		// bridge is gone, not the account's fault (CONTRACTS §157.9).
		return nil, fmt.Errorf("clitransport: upstream transport bridge for plugin %s is unavailable (fail-closed): %w", rt.pluginKey, core.ErrUpstreamTransportLocal)
	}
	return (&RoundTripper{
		ep:                ep,
		proxyURL:          rt.proxyURL,
		allowPrivateProxy: rt.allowPrivateProxy,
		cookieScope:       rt.cookieScope,
		ephemeral:         rt.ephemeral,
	}).RoundTrip(req)
}

// Close shuts down all registered endpoints.
func (r *Router) Close() error {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	r.closed = true
	var eps []*Endpoint
	for k, list := range r.byPlugin {
		eps = append(eps, list...)
		delete(r.byPlugin, k)
	}
	clear(r.required)
	r.mu.Unlock()

	for _, ep := range eps {
		_ = ep.Close()
	}
	return nil
}
