package gateway

import (
	"context"
	"runtime"
	"strings"
	"sync"
	"testing"
	"unsafe"
	"weak"

	"github.com/stretchr/testify/require"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
)

// fieldWatcher remembers, without keeping it alive, the copy of one field its
// hook is given.
type fieldWatcher struct {
	field string
	size  int
	got   weak.Pointer[byte]
}

func (h *fieldWatcher) OnGatewayRequest(_ context.Context, in *pluginv1.GatewayRequestHookRequest) (*pluginv1.GatewayRequestHookResponse, error) {
	v := in.GetFields()[h.field]
	h.size, h.got = len(v), weak.Make(unsafe.StringData(v))
	return allowResp(), nil
}

func (h *fieldWatcher) requireFreed(t *testing.T) {
	t.Helper()
	require.Greater(t, h.size, 512<<10, "the hook was not given the field")
	waitFor(t, func() bool { runtime.GC(); return h.got.Value() == nil })
}

// The fields hooks were given may be nearly the whole body: they are not kept
// while the answer streams.
func TestHookFieldsAreFreedWhileStreaming(t *testing.T) {
	big := strings.Repeat("x", 512<<10)
	t.Run("http", func(t *testing.T) {
		e := newEnv(t)
		hold := make(chan struct{})
		release := sync.OnceFunc(func() { close(hold) })
		t.Cleanup(release)
		e.up.set("acc-1", &upstreamRule{holdInContent: hold})
		h := &fieldWatcher{field: "pad"}
		e.addHook(guardHook(5000, "open"), []string{"pad"}, h)
		done := make(chan result, 1)
		go func() { done <- e.messages(body(testModel, true, "pad", big)) }()
		waitFor(t, func() bool { e.up.mu.Lock(); defer e.up.mu.Unlock(); return len(e.up.calls) == 1 })
		h.requireFreed(t)
		release()
		require.Equal(t, 200, (<-done).status)
		e.record()
	})
	t.Run("websocket", func(t *testing.T) {
		e := newWSEnv(t)
		hold := make(chan struct{})
		e.wsUp.hold = hold
		h := &fieldWatcher{field: "metadata"}
		e.addPluginHook("mod", attemptHook("fields"), []string{"metadata"}, h)
		c := e.mustDial()
		msg := create(wsModel, "hold")
		msg["metadata"] = map[string]any{"pad": big}
		c.send(msg)
		c.until("response.created")
		h.requireFreed(t)
		close(hold)
		c.until("response.completed")
		e.record()
	})
}
