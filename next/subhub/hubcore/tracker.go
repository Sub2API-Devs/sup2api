package hubcore

import (
	"context"
	"sync"
)

// Tracker counts running work until it is closed. A WaitGroup alone does not allow Add while Wait runs. The zero
// value is ready to use.
type Tracker struct {
	mu     sync.Mutex
	closed bool
	wg     sync.WaitGroup
}

// Start registers a piece of work, which must end with Done. It reports false once the Tracker is closed.
func (t *Tracker) Start() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return false
	}
	t.wg.Add(1)
	return true
}

// Done ends a piece of work.
func (t *Tracker) Done() { t.wg.Done() }

// Close refuses new work and waits for the running one, or for ctx. It can be repeated.
func (t *Tracker) Close(ctx context.Context) error {
	t.mu.Lock()
	t.closed = true
	t.mu.Unlock()
	idle := make(chan struct{})
	go func() {
		t.wg.Wait()
		close(idle)
	}()
	select {
	case <-idle:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
