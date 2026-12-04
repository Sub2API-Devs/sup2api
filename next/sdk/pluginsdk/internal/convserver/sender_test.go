package convserver

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	irv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/irv1"
)

// frames records what a sender sent: the number of events of every frame.
type frames struct {
	mu   sync.Mutex
	lens []int
	seqs []uint64
	err  error
}

func (f *frames) send(events []*irv1.Event) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lens = append(f.lens, len(events))
	for _, ev := range events {
		f.seqs = append(f.seqs, ev.GetSeq())
	}
	return f.err
}

func (f *frames) sent() []int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]int{}, f.lens...)
}

func events(from, n uint64) []*irv1.Event {
	var out []*irv1.Event
	for i := range n {
		out = append(out, &irv1.Event{Seq: from + i, Kind: &irv1.Event_Delta{Delta: &irv1.Delta{Content: &irv1.Delta_Text{Text: "0123456789"}}}})
	}
	return out
}

// However events are batched, they leave once and in order.
func TestSenderFrames(t *testing.T) {
	for name, tc := range map[string]struct {
		b    *Batching
		want []int // after two reads of 5 and 2 events
	}{
		"one by one":        {nil, []int{1, 1, 1, 1, 1, 1, 1}},
		"no limit: a read":  {&Batching{}, []int{5, 2}},
		"by events":         {&Batching{MaxEvents: 3}, []int{3, 2, 2}},
		"by bytes":          {&Batching{MaxBytes: 30}, []int{2, 2, 1, 2}},
		"by events or size": {&Batching{MaxEvents: 4, MaxBytes: 1 << 20}, []int{4, 1, 2}},
	} {
		var f frames
		s := newSender(tc.b, f.send)
		require.NoError(t, s.add(events(1, 5)), name)
		require.NoError(t, s.add(events(6, 2)), name)
		require.NoError(t, s.flush(), name)
		require.Equal(t, tc.want, f.lens, name)
		require.Equal(t, []uint64{1, 2, 3, 4, 5, 6, 7}, f.seqs, name)
	}
}

// With a delay events wait for the frame to fill, for the delay to pass or
// for the reply to end, whichever comes first.
func TestSenderDelay(t *testing.T) {
	var f frames
	s := newSender(&Batching{MaxEvents: 4, MaxDelay: time.Hour}, f.send)
	require.NoError(t, s.add(events(1, 3)))
	require.Empty(t, f.sent(), "held for the delay")
	require.NoError(t, s.add(events(4, 2)))
	require.Equal(t, []int{4}, f.sent(), "a full frame leaves")
	require.NoError(t, s.flush())
	require.Equal(t, []int{4, 1}, f.sent(), "the end sends what is held")

	f = frames{}
	s = newSender(&Batching{MaxDelay: 5 * time.Millisecond}, f.send)
	require.NoError(t, s.add(events(1, 2)))
	require.Eventually(t, func() bool { return len(f.sent()) == 1 }, 5*time.Second, time.Millisecond, "the delay passed")
	require.NoError(t, s.add(events(3, 1)))
	require.NoError(t, s.flush())
	require.Equal(t, []int{2, 1}, f.sent())
}

// A send that failed fails every later call and sends nothing more.
func TestSenderError(t *testing.T) {
	f := frames{err: errors.New("the host went away")}
	s := newSender(nil, f.send)
	require.Error(t, s.add(events(1, 3)))
	require.Error(t, s.flush())
	require.Equal(t, []int{1}, f.lens)
}

// Once the call is over nothing leaves, not even what the delay held.
func TestSenderStop(t *testing.T) {
	var f frames
	s := newSender(&Batching{MaxDelay: 5 * time.Millisecond}, f.send)
	require.NoError(t, s.add(events(1, 2)))
	s.stop()
	time.Sleep(20 * time.Millisecond)
	require.Empty(t, f.sent())
	require.Error(t, s.add(events(3, 1)))
	require.Empty(t, f.sent())
}
