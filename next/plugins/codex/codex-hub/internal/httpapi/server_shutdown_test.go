package httpapi

import (
	"context"
	"errors"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func newAsyncTestServer() *Server {
	return &Server{
		bgSem:      make(chan struct{}, asyncWorkerConcurrency),
		wsSessions: newWSSessionRegistry(),
	}
}

// A handler of an upgraded WebSocket outlives http.Server.Shutdown, so it can
// call runAsync at any point of Shutdown. Once Shutdown has returned nil the
// store is closed: no task may still run, and none may start.
func TestRunAsyncConcurrentWithShutdown(t *testing.T) {
	const rounds, callers = 2000, 4
	for round := range rounds {
		s := newAsyncTestServer()
		var running, late atomic.Int64
		var drained atomic.Bool
		task := func(context.Context) {
			running.Add(1)
			defer running.Add(-1)
			runtime.Gosched()
			if drained.Load() {
				late.Add(1)
			}
		}

		start := make(chan struct{})
		var wg sync.WaitGroup
		for range callers {
			wg.Go(func() {
				<-start
				for range 4 {
					s.runAsync(task)
				}
			})
		}
		close(start)
		if err := s.Shutdown(context.Background()); err != nil {
			t.Fatalf("round %d: Shutdown: %v", round, err)
		}
		left := running.Load()
		drained.Store(true)
		wg.Wait()
		s.bgWG.Wait() // every caller has returned: collect whatever slipped through
		if left != 0 || late.Load() != 0 {
			t.Fatalf("round %d: after Shutdown returned, %d tasks were running and %d ran later", round, left, late.Load())
		}
	}
}

func TestRunAsyncDropsWhenFullAndAllowsNesting(t *testing.T) {
	s := newAsyncTestServer()
	release := make(chan struct{})
	var ran, nested atomic.Int64
	for range asyncWorkerConcurrency {
		s.runAsync(func(context.Context) {
			<-release
			ran.Add(1)
		})
	}
	s.runAsync(func(context.Context) { ran.Add(1000) }) // no free slot: dropped, not queued

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := s.Shutdown(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Shutdown with blocked tasks = %v, want deadline exceeded", err)
	}
	close(release)
	for range 2 { // Shutdown can be repeated
		if err := s.Shutdown(context.Background()); err != nil {
			t.Fatalf("repeated Shutdown: %v", err)
		}
	}
	if got := ran.Load(); got != asyncWorkerConcurrency {
		t.Fatalf("ran = %d, want %d", got, asyncWorkerConcurrency)
	}

	s = newAsyncTestServer()
	done := make(chan struct{})
	s.runAsync(func(context.Context) {
		s.runAsync(func(context.Context) {
			nested.Add(1)
			close(done)
		})
	})
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("a task calling runAsync deadlocked")
	}
	if err := s.Shutdown(context.Background()); err != nil || nested.Load() != 1 {
		t.Fatalf("Shutdown = %v, nested = %d", err, nested.Load())
	}
}

// A request already inside its handler can reserve its WebSocket slot after
// Shutdown revoked the sessions: it must be cut off like the ones before it.
func TestWSSessionReservedAfterShutdownIsRevoked(t *testing.T) {
	s := newAsyncTestServer()
	before, ok := s.tryReserveWSSession(7, nil, 1)
	if !ok {
		t.Fatal("reserve before Shutdown failed")
	}
	if err := s.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	after, ok := s.tryReserveWSSession(7, nil, 1)
	if !ok {
		t.Fatal("a late reservation must not be reported as a capacity problem")
	}
	for name, h := range map[string]*wsSessionHandle{"before": before, "after": after} {
		ctx, cancel := context.WithCancel(context.Background())
		if h.attachDownstream(cancel, nil) {
			t.Errorf("%s: session still accepted after Shutdown", name)
		}
		if ctx.Err() == nil {
			t.Errorf("%s: session context not canceled", name)
		}
		cancel()
		h.unregister()
	}
	if n := s.wsSessions.CountByAccount(7); n != 0 {
		t.Errorf("%d sessions left in the registry", n)
	}
}
