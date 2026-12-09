package irconv

import (
	"fmt"

	irv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/irv1"
)

// EventChecker checks the invariants of the events of one reply (the Event
// message of sub2api.ir.v1): seq counts from 1 without a gap, blocks are
// numbered from 0 and one is open at a time, an event of a block names a
// block that may take it, and exactly one finish or error ends the reply. A
// reply breaking one is a failure of the converter that read it; the core
// checks every reply and the SDK checks a plugin's own before it leaves.
// The zero value is ready; one checker checks one reply.
type EventChecker struct {
	seq    uint64
	blocks uint32 // started so far
	open   bool   // the last started block is not stopped
	ended  bool
}

// Check takes the next events of the reply, however they are batched.
func (c *EventChecker) Check(events []*irv1.Event) error {
	for _, ev := range events {
		if err := c.check(ev); err != nil {
			return fmt.Errorf("event %d: %w", ev.GetSeq(), err)
		}
	}
	return nil
}

// End is called when the reply has no more events.
func (c *EventChecker) End() error {
	if !c.ended {
		return fmt.Errorf("the reply ends after event %d without a finish or an error", c.seq)
	}
	return nil
}

// Ended reports whether the reply's finish or error was seen.
func (c *EventChecker) Ended() bool { return c.ended }

// Seq is the seq of the last event checked, 0 before the first.
func (c *EventChecker) Seq() uint64 { return c.seq }

func (c *EventChecker) check(ev *irv1.Event) error {
	if c.ended {
		return fmt.Errorf("it follows the event that ended the reply")
	}
	if ev.GetSeq() != c.seq+1 {
		return fmt.Errorf("seq follows %d", c.seq)
	}
	c.seq++
	switch k := ev.GetKind().(type) {
	case nil:
		return fmt.Errorf("it has no kind")
	case *irv1.Event_BlockStart:
		return c.start(k.BlockStart.GetIndex())
	case *irv1.Event_BlockStop:
		if err := c.openBlock(k.BlockStop.GetIndex()); err != nil {
			return err
		}
		c.open = false
	case *irv1.Event_Delta:
		return c.openBlock(k.Delta.GetIndex())
	case *irv1.Event_Citation:
		return c.openBlock(k.Citation.GetIndex())
	case *irv1.Event_ImageData:
		return c.openBlock(k.ImageData.GetIndex())
	case *irv1.Event_Signature:
		return c.startedBlock(k.Signature.GetIndex())
	case *irv1.Event_Sealed:
		return c.startedBlock(k.Sealed.GetIndex())
	case *irv1.Event_Finish:
		c.ended = true
		if c.open {
			return fmt.Errorf("finish while block %d is open", c.blocks-1)
		}
	case *irv1.Event_Error:
		c.ended = true
	}
	return nil
}

func (c *EventChecker) start(index uint32) error {
	if c.open {
		return fmt.Errorf("block %d starts while block %d is open", index, c.blocks-1)
	}
	if index != c.blocks {
		return fmt.Errorf("block %d starts, the next block is %d", index, c.blocks)
	}
	c.blocks, c.open = c.blocks+1, true
	return nil
}

// openBlock checks that index is the open block.
func (c *EventChecker) openBlock(index uint32) error {
	if !c.open || index != c.blocks-1 {
		return fmt.Errorf("block %d is not the open block", index)
	}
	return nil
}

// startedBlock checks that block index has started, open or not.
func (c *EventChecker) startedBlock(index uint32) error {
	if index >= c.blocks {
		return fmt.Errorf("block %d has not started", index)
	}
	return nil
}
