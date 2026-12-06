package irconv_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	irv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/irv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/irconv"
)

// Shorthands for the events of a reply; seq is set by reply.
func blockStart(i uint32) *irv1.Event {
	return &irv1.Event{Kind: &irv1.Event_BlockStart{BlockStart: &irv1.BlockStart{Index: i}}}
}
func blockStop(i uint32) *irv1.Event {
	return &irv1.Event{Kind: &irv1.Event_BlockStop{BlockStop: &irv1.BlockStop{Index: i}}}
}
func delta(i uint32) *irv1.Event {
	return &irv1.Event{Kind: &irv1.Event_Delta{Delta: &irv1.Delta{Index: i}}}
}
func signature(i uint32) *irv1.Event {
	return &irv1.Event{Kind: &irv1.Event_Signature{Signature: &irv1.Signature{Index: i}}}
}
func finish() *irv1.Event                      { return &irv1.Event{Kind: &irv1.Event_Finish{Finish: &irv1.Finish{}}} }
func failed() *irv1.Event                      { return &irv1.Event{Kind: &irv1.Event_Error{Error: &irv1.Error{}}} }
func usage() *irv1.Event                       { return &irv1.Event{Kind: &irv1.Event_Usage{Usage: &irv1.Usage{}}} }
func noKind() *irv1.Event                      { return &irv1.Event{} }
func at(seq uint64, e *irv1.Event) *irv1.Event { e.Seq = seq; return e }

func reply(events ...*irv1.Event) []*irv1.Event {
	for i, e := range events {
		if e.Seq == 0 {
			e.Seq = uint64(i + 1)
		}
	}
	return events
}

func TestEventChecker(t *testing.T) {
	for name, tc := range map[string]struct {
		events []*irv1.Event
		want   string // "" keeps every invariant
	}{
		"a reply":                     {reply(usage(), blockStart(0), delta(0), blockStop(0), blockStart(1), delta(1), blockStop(1), signature(0), finish()), ""},
		"an error ends an open block": {reply(blockStart(0), delta(0), failed()), ""},
		"an error alone":              {reply(failed()), ""},
		"seq from 1":                  {reply(at(2, usage()), finish()), "event 2: seq follows 0"},
		"a seq gap":                   {reply(usage(), at(3, finish())), "event 3: seq follows 1"},
		"a seq twice":                 {reply(usage(), at(1, finish())), "event 1: seq follows 1"},
		"no kind":                     {reply(noKind(), finish()), "event 1: it has no kind"},
		"two open blocks":             {reply(blockStart(0), blockStart(1), finish()), "event 2: block 1 starts while block 0 is open"},
		"a block index skipped":       {reply(blockStart(1), finish()), "event 1: block 1 starts, the next block is 0"},
		"a delta of no block":         {reply(delta(0), finish()), "event 1: block 0 is not the open block"},
		"a delta of a stopped block":  {reply(blockStart(0), blockStop(0), delta(0), finish()), "event 3: block 0 is not the open block"},
		"a stop of another block":     {reply(blockStart(0), blockStop(1), finish()), "event 2: block 1 is not the open block"},
		"a signature of no block":     {reply(blockStart(0), signature(1), blockStop(0), finish()), "event 2: block 1 has not started"},
		"finish with an open block":   {reply(blockStart(0), finish()), "event 2: finish while block 0 is open"},
		"an event after the finish":   {reply(finish(), usage()), "event 2: it follows the event that ended the reply"},
		"a finish and an error":       {reply(finish(), failed()), "event 2: it follows the event that ended the reply"},
		"no finish":                   {reply(blockStart(0), blockStop(0)), "the reply ends after event 2 without a finish or an error"},
		"nothing":                     {nil, "the reply ends after event 0 without a finish or an error"},
	} {
		// The same whether the events come together or one by one.
		for _, size := range []int{len(tc.events) + 1, 1} {
			var c irconv.EventChecker
			var err error
			for rest := tc.events; len(rest) > 0 && err == nil; rest = rest[min(size, len(rest)):] {
				err = c.Check(rest[:min(size, len(rest))])
			}
			if err == nil {
				err = c.End()
			}
			if tc.want == "" {
				require.NoError(t, err, name)
				require.True(t, c.Ended(), name)
				require.Equal(t, uint64(len(tc.events)), c.Seq(), name)
				continue
			}
			require.EqualError(t, err, tc.want, name)
		}
	}
}
