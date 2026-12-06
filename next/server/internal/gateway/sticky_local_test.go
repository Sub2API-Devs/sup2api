package gateway

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// Failing over from a refusal of the transport bridge's own (its
// connection limits full) keeps the session's sticky binding: the next
// request of the session goes back to its account. Any other failure
// releases it (CONTRACTS §157.9).
func TestFailOverKeepsStickyOnLocalTransportRefusal(t *testing.T) {
	e := newEnv(t)
	session := func(key string) *call {
		return &call{g: e.gw, sticky: &stickySession{rule: &stickyRule{Name: "test"}, key: key, ttl: time.Hour}}
	}
	bound := func(key string) int64 {
		raw, _ := e.rdb.Get(t.Context(), key).Result()
		return bindingAccount(raw)
	}
	ref := &core.AccountRef{ID: 1}

	c := session("local")
	require.Equal(t, int64(1), c.claimBinding(t.Context(), 1))
	local := pluginUnavailable(core.ErrPluginUnavailable)
	local.LocalFailure, local.LocalTransport = true, true
	require.False(t, c.failOver(t.Context(), ref, attemptResult{kind: attemptFailover, err: local}, map[int64]bool{}, true))
	require.Equal(t, int64(1), bound("local"))
	require.Equal(t, int64(1), c.sticky.bound)

	c = session("upstream")
	require.Equal(t, int64(1), c.claimBinding(t.Context(), 1))
	upstream := &gwError{Status: 503, RecordType: errTypeUpstream}
	require.False(t, c.failOver(t.Context(), ref, attemptResult{kind: attemptFailover, err: upstream}, map[int64]bool{}, true))
	require.Equal(t, int64(0), bound("upstream"))
}
