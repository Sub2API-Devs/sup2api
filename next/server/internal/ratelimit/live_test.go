package ratelimit

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// liveReads are windows and slots whose reads each wait for the other to
// have started: read one after the other they would time out.
type liveReads struct {
	core.RateWindows
	core.Slots
	usage, slots       chan struct{}
	usageErr, slotsErr error
	scope              string
}

func meet(mine, other chan struct{}) error {
	close(mine)
	select {
	case <-other:
		return nil
	case <-time.After(5 * time.Second):
		return errors.New("the other read did not start")
	}
}

func (l *liveReads) Usage(context.Context, []int64) (map[int64]core.RateUsage, error) {
	if err := meet(l.usage, l.slots); err != nil {
		return nil, err
	}
	return map[int64]core.RateUsage{1: {RPM: 3, TPM: 40}}, l.usageErr
}

func (l *liveReads) InUseMany(_ context.Context, scope string, _ []int64) (map[int64]int, error) {
	l.scope = scope
	if err := meet(l.slots, l.usage); err != nil {
		return nil, err
	}
	return map[int64]int{1: 2}, l.slotsErr
}

func TestReadLive(t *testing.T) {
	read := func(usageErr, slotsErr error) (map[int64]*core.LiveLimits, *liveReads) {
		l := &liveReads{usage: make(chan struct{}), slots: make(chan struct{}), usageErr: usageErr, slotsErr: slotsErr}
		return ReadLive(t.Context(), l, l, core.UserSlots, []int64{1, 2}), l
	}
	live, l := read(nil, nil)
	require.Equal(t, core.UserSlots, l.scope)
	require.Equal(t, map[int64]*core.LiveLimits{1: {RPM: 3, TPM: 40, Concurrency: 2}, 2: {}}, live)

	down := errors.New("redis is down")
	live, _ = read(down, nil)
	require.Nil(t, live)
	live, _ = read(nil, down)
	require.Nil(t, live)
	require.Nil(t, ReadLive(t.Context(), nil, l, core.UserSlots, []int64{1}))
	require.Nil(t, ReadLive(t.Context(), l, nil, core.UserSlots, []int64{1}))
	require.Nil(t, ReadLive(t.Context(), l, l, core.UserSlots, nil))
}
