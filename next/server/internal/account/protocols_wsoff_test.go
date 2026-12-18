package account

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/httpapi"
)

// offWSPlatform is a platform client of a plugin building upstream
// WebSocket requests that cannot dial one now (core.UpstreamWebSocketer):
// its switch off, its plugin or transport bridge restarting.
type offWSPlatform struct{ *fakePlatform }

func (offWSPlatform) UpstreamWebSocket() bool { return false }

// While the type's plugin cannot dial the WebSocket it declares
// (core.ServesNatively false), the gateway serves it through the HTTP
// bridge, but the declaration is static: an account still opens it in
// protocols, never in extra_protocols, and is served on it without an extra
// protocol (CONTRACTS §157.5).
func TestDeclaredWebSocketWhileItCannotDial(t *testing.T) {
	ctx := context.Background()
	g, _, full := protocolGen()
	full.Client = offWSPlatform{&fakePlatform{}}
	served := typeProtocols(g, full, bindingConverters{})
	tp := findProtocol(served, "openai.responses_ws")
	require.NotNil(t, tp)
	require.Equal(t, viaConverted, tp.via, "its turns go over HTTP")
	require.False(t, tp.cross || tp.selectable(), "still declared")

	out, fe := normalizeProtocols(ctx, []string{"openai.responses", "openai.responses_ws"}, served)
	require.Empty(t, fe)
	require.Equal(t, []string{"openai.responses", "openai.responses_ws"}, out)

	ts := typeServing{protocols: served, nativeOnly: nativeOnlyProtocols(g)}
	require.True(t, ts.declares("openai.responses_ws"))
	_, fe = normalizeExtraProtocols(ctx, []string{"openai.responses_ws"}, ts, nil)
	require.Equal(t, []string{"extra_protocols[0]:native"}, fieldErrors(fe))

	// Saving an account whose protocols list it.
	in := input{Protocols: httpapi.Nullable[[]string]{Set: true, Valid: true, V: []string{"openai.responses_ws"}}}
	require.Empty(t, in.checkProtocols(ctx, ts, nil))

	// Scheduled on it: not cross, its protocols decide.
	rules := core.NewProtocolRules([]string{"openai.responses_ws"}, nil, nil)
	_, ok := rules.Serves("m", "openai.responses_ws", tp.cross)
	require.True(t, ok)
	reason, ok := core.NewProtocolRules([]string{"openai.responses"}, nil, nil).Serves("m", "openai.responses_ws", tp.cross)
	require.False(t, ok)
	require.Equal(t, core.SchedProtocolClosed, reason)
}
