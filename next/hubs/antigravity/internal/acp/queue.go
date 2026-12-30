package acp

import (
	"errors"
	"sync"
	"time"
)

// maxQueuedTurnBytes bounds the output of one turn that its client has not consumed yet.
const maxQueuedTurnBytes = 64 << 20

var errTurnQueueOverflow = errors.New("client reads the answer too slowly: more than 64 MiB is waiting")

type streamKind uint8

const (
	streamText streamKind = iota
	streamThought
	streamRunaway // the model called a built-in agy tool
)

type streamItem struct {
	kind streamKind
	text string
}

// turnChannel is the ordered output queue of one session. push never blocks and never drops an item silently, so a
// slow client can neither stall the read loop shared by all sessions of a worker nor lose text.
type turnChannel struct {
	readyCh chan struct{} // holds one token while there may be something to pop

	mu        sync.Mutex
	items     []streamItem
	bytes     int
	limit     int
	overflow  bool
	closed    bool
	lastEvent time.Time
}

func newTurnChannel() *turnChannel {
	return &turnChannel{readyCh: make(chan struct{}, 1), limit: maxQueuedTurnBytes, lastEvent: time.Now()}
}

func (t *turnChannel) push(item streamItem) {
	t.mu.Lock()
	if t.closed || t.overflow {
		t.mu.Unlock()
		return
	}
	if t.bytes+len(item.text) > t.limit {
		t.overflow, t.items, t.bytes = true, nil, 0
	} else {
		t.items = append(t.items, item)
		t.bytes += len(item.text)
	}
	t.mu.Unlock()
	t.signal()
}

// pop returns the oldest item. ok is false when the queue is empty.
func (t *turnChannel) pop() (item streamItem, ok bool, err error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.overflow {
		return streamItem{}, false, errTurnQueueOverflow
	}
	if len(t.items) == 0 {
		t.items = nil
		return streamItem{}, false, nil
	}
	item = t.items[0]
	t.items[0] = streamItem{}
	t.items = t.items[1:]
	t.bytes -= len(item.text)
	return item, true, nil
}

// close makes later pushes no-ops. Items already queued can still be popped.
func (t *turnChannel) close() {
	t.mu.Lock()
	t.closed = true
	t.mu.Unlock()
	t.signal()
}

func (t *turnChannel) signal() {
	select {
	case t.readyCh <- struct{}{}:
	default:
	}
}

// markActivity records that the subprocess reported progress on this session, whatever the kind of update.
func (t *turnChannel) markActivity() {
	t.mu.Lock()
	t.lastEvent = time.Now()
	t.mu.Unlock()
}

func (t *turnChannel) lastActivity() time.Time {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.lastEvent
}
