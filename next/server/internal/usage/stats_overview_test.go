package usage

import (
	"encoding/json"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/cluster"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/ratelimit"
)

type liveNode struct{}

func (liveNode) NodeID() string { return "node-a" }
func (liveNode) BootID() string { return "boot-a" }

// liveFixture is a fixture whose overviews read their live use, as app wires
// it, and whose operator statistics are cached.
type liveFixture struct {
	*fixture
	redis *miniredis.Miniredis
}

func newLiveFixture(t *testing.T) liveFixture {
	t.Helper()
	f := liveFixture{fixture: newFixture(t), redis: miniredis.RunT(t)}
	rdb := redis.NewClient(&redis.Options{Addr: f.redis.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	f.svc.Slots = cluster.NewSlots(rdb, liveNode{}, cluster.SlotOptions{})
	f.svc.GlobalWindows = ratelimit.NewMinute(rdb, core.GlobalSlots)
	f.svc.UserWindows = ratelimit.NewMinute(rdb, core.UserSlots)
	f.svc.overviews = newSnapshotCache[Overview](overviewFresh, statsCacheTTL)
	return f
}

// use counts one request of user that stays in flight and used tokens, as the
// gateway does for the user and the whole site.
func (f liveFixture) use(user, tokens int64) {
	f.t.Helper()
	targets := []core.RateTarget{{Scope: core.UserSlots, ID: user}, {Scope: core.GlobalSlots, ID: core.GlobalSubjectID}}
	for _, target := range targets {
		_, ok, err := f.svc.Slots.Acquire(f.t.Context(), target.Scope, target.ID, 0, "")
		require.NoError(f.t, err)
		require.True(f.t, ok)
	}
	hold, ok, _, err := f.svc.GlobalWindows.ReserveTargets(f.t.Context(), targets, 0)
	require.NoError(f.t, err)
	require.True(f.t, ok)
	f.svc.GlobalWindows.Settle(f.t.Context(), hold, tokens)
}

// overview reads path as user: its live use, nil when absent, and the
// snapshot cache header.
func (f liveFixture) overview(user int64, path string) (live any, cache string) {
	f.t.Helper()
	req := httptest.NewRequest("GET", "/api/v1"+path+"?tz=UTC", nil)
	req.Header.Set("Authorization", "Bearer "+strconv.FormatInt(user, 10))
	w := httptest.NewRecorder()
	f.h.ServeHTTP(w, req)
	require.Equal(f.t, 200, w.Code, w.Body.String())
	var out struct{ Data map[string]any }
	require.NoError(f.t, json.Unmarshal(w.Body.Bytes(), &out))
	require.Contains(f.t, out.Data, "last_5m")
	return out.Data["live"], w.Header().Get("X-Snapshot-Cache")
}

func liveUse(rpm, tpm, concurrency float64) map[string]any {
	return map[string]any{"rpm": rpm, "tpm": tpm, "concurrency": concurrency}
}

// The site's overview shows the use of everyone as it is now, also when its
// figures come from the snapshot cache; a user's own shows that user's alone.
func TestOverviewLive(t *testing.T) {
	f := newLiveFixture(t)
	f.use(f.user, 40)
	live, cache := f.overview(f.user, "/usage/overview")
	require.Equal(t, "miss", cache)
	require.Equal(t, liveUse(1, 40, 1), live)

	f.use(f.other, 300)
	live, cache = f.overview(f.user, "/usage/overview")
	require.Equal(t, "hit", cache)
	require.Equal(t, liveUse(2, 340, 2), live)

	live, _ = f.overview(f.user, "/me/usage/overview")
	require.Equal(t, liveUse(1, 40, 1), live)
	live, _ = f.overview(f.other, "/me/usage/overview")
	require.Equal(t, liveUse(1, 300, 1), live)
}

// The overview of an account scope never tells the use of the whole site.
func TestScopedOverviewHasNoLive(t *testing.T) {
	f := newLiveFixture(t)
	f.use(f.user, 40)
	live, _ := f.overview(f.user, "/account-usage/overview")
	require.Nil(t, live)

	var out Overview
	f.svc.fillOverviewLive(t.Context(), &out, overviewOf{scoped: true, accounts: core.AllScope})
	require.Nil(t, out.Live)
}

// Without the counters the overviews answer as before, without live.
func TestOverviewWithoutCounters(t *testing.T) {
	f := newLiveFixture(t)
	f.redis.Close()
	for _, path := range []string{"/usage/overview", "/me/usage/overview"} {
		live, _ := f.overview(f.user, path)
		require.Nil(t, live, path)
	}
	f.svc.Slots, f.svc.GlobalWindows, f.svc.UserWindows = nil, nil, nil
	live, _ := f.overview(f.user, "/usage/overview")
	require.Nil(t, live)
}
