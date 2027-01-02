package cluster

import (
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// callerTargets are a request's slots at four levels, two of them nothing in
// this package knows about: the script takes any number of them.
func callerTargets(limits ...int) []core.SlotTarget {
	kinds := []string{core.UserSlots, core.KeySlots, "group", "segment"}
	out := make([]core.SlotTarget, len(limits))
	for i, l := range limits {
		out[i] = core.SlotTarget{Kind: kinds[i], ID: 1, Limit: l}
	}
	return out
}

func requireAllInUse(t *testing.T, s *Slots, targets []core.SlotTarget, want int) {
	t.Helper()
	for _, target := range targets {
		requireInUse(t, s, target.Kind, want)
	}
}

// Every slot is taken, kept and freed together, or none is taken: a refusal
// by any one of them writes nothing to the others.
func TestAcquireLeasesTakesAllOrNothing(t *testing.T) {
	for full := range 4 {
		t.Run(fmt.Sprintf("target %d full", full), func(t *testing.T) {
			mr, rdb := newRedis(t)
			c := newClock()
			s := NewSlots(rdb, newReg(rdb, c, "node-a", "boot-a"), SlotOptions{Now: c.Now, TTL: time.Minute})
			limits := []int{0, 5, 0, 5}
			limits[full] = 1
			targets := callerTargets(limits...)
			other, ok, err := s.Acquire(t.Context(), targets[full].Kind, 1, 0, "other")
			require.NoError(t, err)
			require.True(t, ok)

			ctx, release, ok, err := s.AcquireLeases(t.Context(), targets, "req")
			require.NoError(t, err)
			require.False(t, ok)
			require.NoError(t, ctx.Err())
			release()
			for i, target := range targets {
				require.Equal(t, i == full, mr.Exists(SlotKey(target.Kind, 1)), target.Kind)
			}

			other()
			lease, release, ok, err := s.AcquireLeases(t.Context(), targets, "req")
			require.NoError(t, err)
			require.True(t, ok)
			requireAllInUse(t, s, targets, 1)
			// One heartbeat keeps them all past their TTL.
			c.Add(50 * time.Second)
			require.NoError(t, s.refresh(t.Context()))
			c.Add(50 * time.Second)
			requireAllInUse(t, s, targets, 1)
			release()
			release()
			require.Error(t, lease.Err())
			requireAllInUse(t, s, targets, 0)
			require.Empty(t, s.held)
		})
	}
}

func TestAcquireLeasesOfNothing(t *testing.T) {
	_, rdb := newRedis(t)
	s := NewSlots(rdb, newReg(rdb, newClock(), "node-a", "boot-a"), SlotOptions{})
	_, release, ok, err := s.AcquireLeases(t.Context(), nil, "req")
	require.NoError(t, err)
	require.True(t, ok)
	release()
}

// A repeated call whose answer was lost renews its own slots at every level;
// one that never got an answer leaves none of them, nor does one whose
// removal failed once the refresh loop ran.
func TestAcquireLeasesSurvivesLostAnswers(t *testing.T) {
	targets := callerTargets(1, 1, 1, 1)
	s, rdb, lose := lossySlots(t)
	lose.Store(retryTries - 1)
	_, release, ok, err := s.AcquireLeases(t.Context(), targets, "req")
	require.NoError(t, err)
	require.True(t, ok)
	requireAllInUse(t, s, targets, 1)
	release()
	requireAllInUse(t, s, targets, 0)

	lose.Store(retryTries)
	_, _, ok, err = s.AcquireLeases(t.Context(), targets, "req")
	require.Error(t, err)
	require.False(t, ok)
	requireAllInUse(t, s, targets, 0)
	require.Empty(t, s.unreleased)

	fail := &failRemovals{}
	fail.n.Store(1)
	rdb.AddHook(fail)
	lose.Store(retryTries)
	_, _, ok, err = s.AcquireLeases(t.Context(), targets, "req")
	require.Error(t, err)
	require.False(t, ok)
	require.Len(t, s.unreleased, len(targets))
	require.NoError(t, s.refresh(t.Context()))
	requireAllInUse(t, s, targets, 0)
}

// Requests of many keys of one user, all at once: never more than the user's
// limit in flight, and nothing left behind by the refused ones.
func TestAcquireLeasesHoldsTheLimitUnderContention(t *testing.T) {
	_, rdb := newRedis(t)
	c := newClock()
	s := NewSlots(rdb, newReg(rdb, c, "node-a", "boot-a"), SlotOptions{Now: c.Now})
	const userLimit, requests = 7, 120
	var running, most, admitted atomic.Int64
	var wg sync.WaitGroup
	for i := range requests {
		wg.Go(func() {
			_, release, ok, err := s.AcquireLeases(t.Context(), []core.SlotTarget{
				{Kind: core.UserSlots, ID: 1, Limit: userLimit}, {Kind: core.KeySlots, ID: int64(i % 3), Limit: 4}}, "")
			if err != nil {
				t.Error(err)
			}
			if !ok {
				return
			}
			admitted.Add(1)
			n := running.Add(1)
			for m := most.Load(); n > m && !most.CompareAndSwap(m, n); m = most.Load() {
			}
			time.Sleep(time.Millisecond)
			running.Add(-1)
			release()
		})
	}
	wg.Wait()
	require.Positive(t, admitted.Load())
	require.LessOrEqual(t, most.Load(), int64(userLimit))
	requireInUse(t, s, core.UserSlots, 0)
	keys, err := s.InUseMany(t.Context(), core.KeySlots, []int64{0, 1, 2})
	require.NoError(t, err)
	require.Equal(t, map[int64]int{0: 0, 1: 0, 2: 0}, keys)
}
