package clitransport

import (
	"context"
	"net/http"

	"github.com/coder/websocket"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// Registry dispatches outbound HTTP egress wrapping and WebSocket dialing to
// plugin-specific CLI transport managers in O(1) by plugin key.
type Registry struct {
	byPlugin map[string]*Manager
	ordered  []*Manager
}

// NewRegistry builds a Registry over the given managers. Nil entries are ignored.
func NewRegistry(mgrs ...*Manager) *Registry {
	r := &Registry{
		byPlugin: make(map[string]*Manager, len(mgrs)),
	}
	for _, m := range mgrs {
		if m == nil || m.cfg.PluginKey == "" {
			continue
		}
		r.byPlugin[m.cfg.PluginKey] = m
		r.ordered = append(r.ordered, m)
	}
	return r
}

// WrapEgress implements core.PluginEgress.
func (r *Registry) WrapEgress(pluginKey string, eg core.Egress) core.Egress {
	if r == nil {
		return eg
	}
	if m, ok := r.byPlugin[pluginKey]; ok {
		return m.WrapEgress(pluginKey, eg)
	}
	return eg
}

// DialWebSocket dispatches WebSocket dials to the matching plugin's transport
// manager when registered and WebSocket-enabled.
func (r *Registry) DialWebSocket(
	ctx context.Context,
	pluginKey, targetURL string,
	header http.Header,
	eg core.Egress,
) (*websocket.Conn, *http.Response, bool, error) {
	if r == nil {
		return nil, nil, false, nil
	}
	if m, ok := r.byPlugin[pluginKey]; ok {
		return m.DialWebSocket(ctx, pluginKey, targetURL, header, eg)
	}
	return nil, nil, false, nil
}

// Close shuts down all registered CLI transport managers.
func (r *Registry) Close() error {
	if r == nil {
		return nil
	}
	var firstErr error
	for _, m := range r.ordered {
		if err := m.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}
