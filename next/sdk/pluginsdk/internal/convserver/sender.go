package convserver

import (
	"errors"
	"sync"
	"time"

	"google.golang.org/protobuf/proto"

	irv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/irv1"
)

// Batching lets the events of a reply read share frames. A frame leaves
// when it holds MaxEvents events or MaxBytes bytes of them, or MaxDelay
// after its first event; a limit of 0 is no limit. With no MaxDelay nothing
// is held between two reads: what one read gave leaves before the next.
type Batching struct {
	MaxEvents int
	MaxBytes  int
	MaxDelay  time.Duration
}

var errStopped = errors.New("convserver: the call is over")

// sender sends the events of one reply in order, every event in a frame of
// its own or batched. How they are batched means nothing to the host: the
// events and their order are the same.
type sender struct {
	b    *Batching
	send func([]*irv1.Event) error

	mu    sync.Mutex // the timer flushes from its own goroutine
	held  []*irv1.Event
	bytes int
	timer *time.Timer
	err   error // the first send that failed
}

func newSender(b *Batching, send func([]*irv1.Event) error) *sender {
	return &sender{b: b, send: send}
}

// add takes the events of one read.
func (s *sender) add(events []*irv1.Event) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, ev := range events {
		s.hold(ev)
		if s.full() {
			s.flushHeld()
		}
	}
	if len(s.held) == 0 || s.err != nil {
		return s.err
	}
	if s.b.MaxDelay <= 0 {
		s.flushHeld()
	} else if s.timer == nil {
		s.timer = time.AfterFunc(s.b.MaxDelay, s.expire)
	}
	return s.err
}

// flush sends what is held: the reply ended.
func (s *sender) flush() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.flushHeld()
	return s.err
}

// also sends another frame of the call's stream between two frames of
// events: a stream takes one send at a time, and the timer sends too.
func (s *sender) also(send func() error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err == nil {
		s.err = send()
	}
	return s.err
}

// stop drops what is held and sends nothing more: the call is over, and a
// frame must not leave after it (the timer's would).
func (s *sender) stop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err == nil {
		s.err = errStopped
	}
	s.flushHeld()
}

func (s *sender) hold(ev *irv1.Event) {
	s.held = append(s.held, ev)
	if s.b != nil && s.b.MaxBytes > 0 {
		s.bytes += proto.Size(ev)
	}
}

func (s *sender) full() bool {
	if s.b == nil {
		return true
	}
	return s.b.MaxEvents > 0 && len(s.held) >= s.b.MaxEvents || s.b.MaxBytes > 0 && s.bytes >= s.b.MaxBytes
}

func (s *sender) expire() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.flushHeld()
}

func (s *sender) flushHeld() {
	if s.timer != nil {
		s.timer.Stop()
		s.timer = nil
	}
	if len(s.held) > 0 && s.err == nil {
		s.err = s.send(s.held)
	}
	s.held, s.bytes = nil, 0
}
