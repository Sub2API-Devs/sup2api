package httpapi

import (
	"context"
	"sync"
	"time"
)

const (
	asyncSlots       = 64
	asyncTaskTimeout = 5 * time.Second
)

// AsyncRunner runs short bookkeeping tasks (usage counters, last-used times) outside the request. Use NewAsyncRunner.
type AsyncRunner struct {
	// mu makes "not closing, so wg.Add" and "closing" exclusive: once Shutdown waits on wg, no task can be added.
	mu      sync.Mutex
	closing bool
	slots   chan struct{}
	wg      sync.WaitGroup
}

// NewAsyncRunner returns a runner for up to 64 concurrent tasks.
func NewAsyncRunner() *AsyncRunner { return &AsyncRunner{slots: make(chan struct{}, asyncSlots)} }

// Go runs fn in the background with a 5 second deadline. It never blocks: fn is dropped when every slot is taken or
// the runner is shutting down.
func (a *AsyncRunner) Go(fn func(ctx context.Context)) {
	if !a.begin() {
		return
	}
	go func() {
		defer a.wg.Done()
		defer func() { <-a.slots }()
		ctx, cancel := context.WithTimeout(context.Background(), asyncTaskTimeout)
		defer cancel()
		fn(ctx)
	}()
}

func (a *AsyncRunner) begin() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closing {
		return false
	}
	select {
	case a.slots <- struct{}{}:
		a.wg.Add(1)
		return true
	default:
		return false
	}
}

// Shutdown refuses new tasks and waits for the running ones. It can be repeated.
func (a *AsyncRunner) Shutdown(ctx context.Context) error {
	a.mu.Lock()
	a.closing = true
	a.mu.Unlock()
	done := make(chan struct{})
	go func() {
		a.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
