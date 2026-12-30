package cluster

import (
	"bytes"
	"context"
	"net"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

// lossyConn loses the answers of the next lose scripts that ran: Redis did
// the work, the client reads a timeout,
// now and whenever it reads that connection again.
type lossyConn struct {
	net.Conn
	lose         *atomic.Int32
	script, lost bool
}

func (c *lossyConn) Write(b []byte) (int, error) {
	c.script = bytes.Contains(b, []byte("\r\neval"))
	return c.Conn.Write(b)
}

func (c *lossyConn) Read(b []byte) (int, error) {
	if c.lost {
		return 0, os.ErrDeadlineExceeded
	}
	n, err := c.Conn.Read(b)
	// An error answer (NOSCRIPT) ran nothing: it goes through.
	if err == nil && c.script && b[0] != '-' && c.lose.Add(-1) >= 0 {
		c.lost = true
		return 0, os.ErrDeadlineExceeded
	}
	return n, err
}

// failRemovals fails the next n ZREM pipelines before they reach Redis, once
// hang (when set) is closed.
type failRemovals struct {
	n    atomic.Int32
	hang chan struct{}
}

func (f *failRemovals) DialHook(next redis.DialHook) redis.DialHook          { return next }
func (f *failRemovals) ProcessHook(next redis.ProcessHook) redis.ProcessHook { return next }
func (f *failRemovals) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(ctx context.Context, cmds []redis.Cmder) error {
		if cmds[0].Name() != "zrem" || f.n.Add(-1) < 0 {
			return next(ctx, cmds)
		}
		if f.hang != nil {
			<-f.hang
		}
		for _, cmd := range cmds {
			cmd.SetErr(os.ErrDeadlineExceeded)
		}
		return os.ErrDeadlineExceeded
	}
}

const retryTries = 3

// lossySlots are slots whose client tries a call retryTries times and loses
// the answers of the next lose scripts.
func lossySlots(t *testing.T) (*Slots, *redis.Client, *atomic.Int32) {
	t.Helper()
	mr, lose := miniredis.RunT(t), &atomic.Int32{}
	rdb := redis.NewClient(&redis.Options{
		Addr: mr.Addr(), MaxRetries: retryTries - 1, MinRetryBackoff: time.Millisecond, MaxRetryBackoff: time.Millisecond,
		Dialer: func(ctx context.Context, network, addr string) (net.Conn, error) {
			conn, err := (&net.Dialer{}).DialContext(ctx, network, addr)
			if err != nil {
				return nil, err
			}
			return &lossyConn{Conn: conn, lose: lose}, nil
		},
	})
	t.Cleanup(func() { _ = rdb.Close() })
	c := newClock()
	return NewSlots(rdb, newReg(rdb, c, "node-a", "boot-a"), SlotOptions{Now: c.Now}), rdb, lose
}

func requireInUse(t *testing.T, s *Slots, kind string, want int) {
	t.Helper()
	n, err := s.InUse(t.Context(), kind, 1)
	require.NoError(t, err)
	require.Equal(t, want, n)
}

// The accounts' and the API keys' slots are the same component.
var slotKinds = []string{"account", "apikey"}

// go-redis repeats an acquisition whose answer was lost: the only slot, taken
// by the first try, is the request's own.
func TestAcquireSurvivesLostAnswer(t *testing.T) {
	for _, kind := range slotKinds {
		t.Run(kind, func(t *testing.T) {
			s, _, lose := lossySlots(t)
			lose.Store(retryTries - 1)
			release, ok, err := s.Acquire(t.Context(), kind, 1, 1, "req")
			require.NoError(t, err)
			require.True(t, ok)
			require.LessOrEqual(t, lose.Load(), int32(0), "every loss happened")
			requireInUse(t, s, kind, 1)

			_, ok, err = s.Acquire(t.Context(), kind, 1, 1, "other")
			require.NoError(t, err)
			require.False(t, ok, "the limit holds for another request")
			release()
			requireInUse(t, s, kind, 0)
		})
	}
}

// When no try got an answer the request fails, and the slot it may hold is
// given back at once.
func TestFailedAcquireLeavesNoSlot(t *testing.T) {
	for _, kind := range slotKinds {
		t.Run(kind, func(t *testing.T) {
			s, _, lose := lossySlots(t)
			lose.Store(retryTries)
			_, ok, err := s.Acquire(t.Context(), kind, 1, 1, "req")
			require.Error(t, err)
			require.False(t, ok)
			require.LessOrEqual(t, lose.Load(), int32(0), "every loss happened")
			require.Empty(t, s.unreleased)
			requireInUse(t, s, kind, 0)
		})
	}
}

// When giving it back fails too, the refresh loop does it.
func TestFailedAcquireIsRemovedByRefresh(t *testing.T) {
	for _, kind := range slotKinds {
		t.Run(kind, func(t *testing.T) {
			s, rdb, lose := lossySlots(t)
			fail := &failRemovals{}
			fail.n.Store(1)
			rdb.AddHook(fail)
			lose.Store(retryTries)
			_, ok, err := s.Acquire(t.Context(), kind, 1, 1, "req")
			require.Error(t, err)
			require.False(t, ok)
			requireInUse(t, s, kind, 1)
			require.Len(t, s.unreleased, 1)

			require.NoError(t, s.refresh(t.Context()))
			require.Empty(t, s.unreleased)
			requireInUse(t, s, kind, 0)
		})
	}
}

// A Redis that does not answer the removal holds the failed request back only
// briefly; the removal goes on and is left to the refresh loop when it fails.
func TestFailedAcquireDoesNotWaitForRedis(t *testing.T) {
	s, rdb, lose := lossySlots(t)
	fail := &failRemovals{hang: make(chan struct{})}
	fail.n.Store(1)
	rdb.AddHook(fail)
	lose.Store(retryTries)
	unreleased := func() int {
		s.mu.Lock()
		defer s.mu.Unlock()
		return len(s.unreleased)
	}

	// The removal hangs until this test ends it: Acquire returning proves the wait is bounded.
	_, ok, err := s.Acquire(t.Context(), "account", 1, 1, "req")
	require.Error(t, err)
	require.False(t, ok)
	require.Zero(t, unreleased(), "still being removed")

	close(fail.hang)
	require.Eventually(t, func() bool { return unreleased() == 1 }, 5*time.Second, time.Millisecond)
	require.NoError(t, s.refresh(t.Context()))
	require.Zero(t, unreleased())
	requireInUse(t, s, "account", 0)
}
