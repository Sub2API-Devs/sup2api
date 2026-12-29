package engine

import (
	"context"
	"sync"
)

// tasks is the background work of an engine. Unlike with a sync.WaitGroup, new work may start while somebody waits.
type tasks struct {
	*taskState
	ctx context.Context // ends with close
	end context.CancelFunc
}

type taskState struct {
	mu      sync.Mutex
	running int
	idle    chan struct{} // closed when running drops to 0; nil while nobody waits
}

func newTasks() tasks {
	ctx, cancel := context.WithCancel(context.Background())
	return tasks{taskState: &taskState{}, ctx: ctx, end: cancel}
}

// run starts work unless close was called. The context of work ends with close.
func (t tasks) run(work func(ctx context.Context)) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.ctx.Err() != nil {
		return
	}
	t.running++
	go func() {
		defer t.finished()
		work(t.ctx)
	}()
}

func (t tasks) finished() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.running--
	if t.running == 0 && t.idle != nil {
		close(t.idle)
		t.idle = nil
	}
}

func (t tasks) close() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.end()
}

// wait returns once nothing runs, or with the error of ctx.
func (t tasks) wait(ctx context.Context) error {
	t.mu.Lock()
	if t.running == 0 {
		t.mu.Unlock()
		return nil
	}
	if t.idle == nil {
		t.idle = make(chan struct{})
	}
	idle := t.idle
	t.mu.Unlock()
	select {
	case <-idle:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
