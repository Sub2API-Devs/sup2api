package ratelimit

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// target is a subject of scope with its caps; the same ID in every scope
// proves that the scope tells them apart.
func target(scope string, rpm int, tpm int64) core.RateTarget {
	return core.RateTarget{Scope: scope, ID: 1, RateLimits: core.RateLimits{RPM: rpm, TPM: tpm}}
}

func requireRates(t *testing.T, m *Minute, scope string, rpm, tpm int64) {
	t.Helper()
	u, err := NewMinute(m.rdb, scope).Usage(t.Context(), []int64{1})
	require.NoError(t, err)
	require.Equal(t, core.RateUsage{RPM: rpm, TPM: tpm}, u[1], scope)
}

// countScripts counts the scripts a client runs.
type countScripts struct{ n atomic.Int32 }

func (c *countScripts) DialHook(next redis.DialHook) redis.DialHook { return next }
func (c *countScripts) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return next
}
func (c *countScripts) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		if strings.HasPrefix(cmd.Name(), "eval") {
			c.n.Add(1)
		}
		return next(ctx, cmd)
	}
}

// Four levels, two of them unknown to this package, are admitted in one
// script and settled in one script, each against its own caps.
func TestReserveTargetsCountsEveryLevelAtOnce(t *testing.T) {
	rdb, mr := testRedis(t)
	if mr != nil {
		mr.SetTime(base)
	}
	m := NewMinute(rdb, core.KeySlots)
	targets := []core.RateTarget{target(core.UserSlots, 10, 1000), target(core.KeySlots, 0, 30), target("group", 0, 0), target("segment", 5, 500)}
	warm, ok, _, err := m.ReserveTargets(t.Context(), targets, 1) // loads the scripts
	require.NoError(t, err)
	require.True(t, ok)
	m.Settle(t.Context(), warm, 0)

	calls := &countScripts{}
	rdb.AddHook(calls)
	hold, ok, _, err := m.ReserveTargets(t.Context(), targets, 40)
	require.NoError(t, err)
	require.True(t, ok)
	require.EqualValues(t, 1, calls.n.Load(), "one script whatever the levels")
	require.Len(t, hold.Items, 4)

	requireRates(t, m, core.UserSlots, 2, 40)
	requireRates(t, m, core.KeySlots, 2, 30) // at most the cap
	requireRates(t, m, "group", 2, 0)        // no TPM cap, nothing reserved
	requireRates(t, m, "segment", 2, 40)
	calls.n.Store(0)
	m.Settle(t.Context(), hold, 25)
	require.EqualValues(t, 1, calls.n.Load())
	for _, l := range targets {
		requireRates(t, m, l.Scope, 2, 25)
	}
}

// A level at its cap refuses the request before any other counts it, and
// the wait is the longest one.
func TestReserveTargetsRefusedCountsNothing(t *testing.T) {
	rdb, mr := testRedis(t)
	if mr == nil {
		t.Skip("moves the clock of miniredis")
	}
	m := NewMinute(rdb, core.KeySlots)
	admit := func(targets ...core.RateTarget) (bool, time.Duration) {
		t.Helper()
		_, ok, retry, err := m.ReserveTargets(t.Context(), targets, 10)
		require.NoError(t, err)
		return ok, retry
	}
	mr.SetTime(base)
	ok, _ := admit(target(core.UserSlots, 0, 0))
	require.True(t, ok)
	mr.SetTime(base.Add(15 * time.Second))
	ok, _ = admit(target(core.KeySlots, 0, 100))
	require.True(t, ok)

	_, userWait := admit(target(core.UserSlots, 1, 0))
	_, keyWait := admit(target(core.KeySlots, 1, 0))
	require.Equal(t, 15*time.Second, keyWait-userWait, "the key's request is younger")
	for _, targets := range [][]core.RateTarget{
		{target(core.UserSlots, 1, 0), target(core.KeySlots, 1, 0), target("group", 1, 100)},
		{target("group", 1, 100), target(core.KeySlots, 0, 15), target(core.UserSlots, 1, 0)},
	} {
		ok, wait := admit(targets...)
		require.False(t, ok)
		require.Equal(t, keyWait, wait, "waiting less would be refused again")
	}
	ok, _ = admit(target(core.UserSlots, 1, 0), target("group", 1, 100))
	require.False(t, ok)
	ok, _ = admit(target("group", 1, 100), target(core.UserSlots, 1, 0))
	require.False(t, ok)
	requireRates(t, m, core.UserSlots, 1, 0)
	requireRates(t, m, core.KeySlots, 1, 10)
	requireRates(t, m, "group", 0, 0)
	keys, err := rdb.Keys(t.Context(), "rl:group:*").Result()
	require.NoError(t, err)
	require.Empty(t, keys)
}

// A settlement of nothing returns every reservation, and lost answers
// neither count nor settle a level twice.
func TestTargetsSurviveLostAnswers(t *testing.T) {
	m, _, lose := lossyMinute(t, core.KeySlots)
	targets := []core.RateTarget{target(core.UserSlots, 1, 100), target(core.KeySlots, 1, 100), target("group", 1, 100)}
	requireEach := func(tokens int64) {
		t.Helper()
		for _, l := range targets {
			used, err := m.UsageOf(t.Context(), []Limits{{Scope: l.Scope, ID: 1}})
			require.NoError(t, err)
			require.Equal(t, core.RateUsage{RPM: 1, TPM: tokens}, used[0], l.Scope)
		}
	}
	lose.Store(2)
	hold, ok, _, err := m.ReserveTargets(t.Context(), targets, 40)
	require.NoError(t, err)
	require.True(t, ok)
	require.LessOrEqual(t, lose.Load(), int32(0))
	requireEach(40)
	lose.Store(2)
	m.Settle(t.Context(), hold, 0)
	require.LessOrEqual(t, lose.Load(), int32(0))
	requireEach(0)
}

// Requests of several keys of one user at once: the user's cap is never
// passed and a refused request is counted nowhere.
func TestReserveTargetsHoldsTheCapUnderContention(t *testing.T) {
	rdb, mr := testRedis(t)
	if mr != nil {
		mr.SetTime(base)
	}
	m := NewMinute(rdb, core.KeySlots)
	var admitted atomic.Int64
	var wg sync.WaitGroup
	for i := range 90 {
		wg.Go(func() {
			key := core.RateTarget{Scope: core.KeySlots, ID: int64(1 + i%3), RateLimits: core.RateLimits{RPM: 50}}
			_, ok, _, err := m.ReserveTargets(t.Context(), []core.RateTarget{target(core.UserSlots, 20, 0), key}, 0)
			if err != nil {
				t.Error(err)
			}
			if ok {
				admitted.Add(1)
			}
		})
	}
	wg.Wait()
	require.EqualValues(t, 20, admitted.Load())
	u, err := m.Usage(t.Context(), []int64{1, 2, 3})
	require.NoError(t, err)
	require.EqualValues(t, 20, u[1].RPM+u[2].RPM+u[3].RPM)
}

// The shared copy keeps the counters of two scopes of the same ID apart.
func TestSharedCountsAreByScope(t *testing.T) {
	rdb, _ := testRedis(t)
	m := NewMinute(rdb, core.KeySlots).Shared()
	_, ok, _, err := m.ReserveTargets(t.Context(), []core.RateTarget{target(core.UserSlots, 0, 0)}, 0)
	require.NoError(t, err)
	require.True(t, ok)
	used, err := m.UsageOf(t.Context(), []Limits{{ID: 1}, {Scope: core.UserSlots, ID: 1}, {Scope: core.KeySlots, ID: 1}})
	require.NoError(t, err)
	require.Equal(t, []core.RateUsage{{}, {RPM: 1}, {}}, used)
}

// The answer of Reached names subjects by ID alone: sets of two scopes, whose
// IDs could be the same, are refused instead of mixed up.
func TestReachedRefusesSetsOfTwoScopes(t *testing.T) {
	rdb, _ := testRedis(t)
	m := NewMinute(rdb, core.KeySlots)
	mixed := []Limits{{ID: 1, RPM: 1}, {Scope: core.UserSlots, ID: 1}}
	one := []Limits{{ID: 1, RPM: 1}, {Scope: core.KeySlots, ID: 2, RPM: 1}} // "" is the scope of m
	_, _, err := m.Admit(t.Context(), 1, 1, 0)
	require.NoError(t, err)
	for name, reached := range map[string]func(context.Context, []Limits, Session) (map[int64]bool, error){"Reached": m.Reached, "ReachedNow": m.ReachedNow} {
		out, err := reached(t.Context(), mixed, Session{})
		require.ErrorIs(t, err, errMixedScopes, name)
		require.Empty(t, out, name)
		out, err = reached(t.Context(), one, Session{})
		require.NoError(t, err, name)
		require.Equal(t, map[int64]bool{1: true}, out, name)
	}
}
