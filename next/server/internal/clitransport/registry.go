package clitransport

import (
	"sync"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// Router dynamically maps plugin keys to the UpstreamTransport endpoints
// registered by active plugin instances during InitHost, implementing
// core.PluginEgress without hardcoding any plugin or vendor logic in Core.
type Router struct {
	observer             core.PluginBridgeObserver
	allowPrivateUpstream bool

	mu       sync.RWMutex
	closed   bool
	byPlugin map[string]*Endpoint
}

var (
	_ core.PluginEgress              = (*Router)(nil)
	_ core.UpstreamTransportRegistry = (*Router)(nil)
)

// NewRouter constructs a dynamic plugin transport router.
func NewRouter(observer core.PluginBridgeObserver, allowPrivateUpstream bool) *Router {
	return &Router{
		observer:             observer,
		allowPrivateUpstream: allowPrivateUpstream,
		byPlugin:             make(map[string]*Endpoint),
	}
}

// RegisterUpstreamTransport implements core.UpstreamTransportRegistry.
func (r *Router) RegisterUpstreamTransport(pluginKey string, ut *pluginv1.UpstreamTransport, policy func() core.EgressPolicy) (func(), error) {
	ep, err := r.Register(pluginKey, ut, policy)
	if err != nil {
		return nil, err
	}
	return func() { r.Unregister(pluginKey, ep) }, nil
}

// Register installs a transport endpoint for pluginKey. Returning the created
// *Endpoint lets the caller pass it back to Unregister so a newer process
// generation is never removed by an older process shutting down.
func (r *Router) Register(pluginKey string, ut *pluginv1.UpstreamTransport, policy func() core.EgressPolicy) (*Endpoint, error) {
	ep, err := NewEndpoint(EndpointOptions{
		PluginKey:            pluginKey,
		Transport:            ut,
		Observer:             r.observer,
		Policy:               policy,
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
	prev := r.byPlugin[pluginKey]
	r.byPlugin[pluginKey] = ep
	r.mu.Unlock()

	if prev != nil {
		_ = prev.Close()
	}
	return ep, nil
}

// Unregister removes ep from pluginKey if it is still the active endpoint.
func (r *Router) Unregister(pluginKey string, ep *Endpoint) {
	if r == nil || ep == nil {
		return
	}
	r.mu.Lock()
	cur := r.byPlugin[pluginKey]
	if cur == ep {
		delete(r.byPlugin, pluginKey)
	}
	r.mu.Unlock()
	_ = ep.Close()
}

// WrapEgress implements core.PluginEgress.
func (r *Router) WrapEgress(pluginKey string, eg core.Egress) core.Egress {
	if r == nil || eg.Client == nil {
		return eg
	}
	if eg.Proxied && eg.Proxy == nil {
		return eg
	}
	r.mu.RLock()
	ep := r.byPlugin[pluginKey]
	r.mu.RUnlock()
	if ep == nil {
		return eg
	}
	wrapped := *eg.Client
	wrapped.Transport = ep.RoundTripperForAccount(eg.Proxy, eg.AccountID)
	eg.Client = &wrapped
	return eg
}

// Close shuts down all registered endpoints.
func (r *Router) Close() error {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	r.closed = true
	eps := make([]*Endpoint, 0, len(r.byPlugin))
	for k, ep := range r.byPlugin {
		eps = append(eps, ep)
		delete(r.byPlugin, k)
	}
	r.mu.Unlock()

	for _, ep := range eps {
		_ = ep.Close()
	}
	return nil
}
