package simstate

import (
	"context"
	"sync"
	"testing"
)

// A WebSocket turn can start the lease heartbeat while the engine shuts down.
func TestStartHeartbeatConcurrentWithShutdown(t *testing.T) {
	for range 2000 {
		m := NewManager(Config{NodeID: "node-test"})
		start := make(chan struct{})
		var wg sync.WaitGroup
		wg.Go(func() {
			<-start
			m.StartHeartbeat()
		})
		close(start)
		if err := m.Shutdown(context.Background()); err != nil {
			t.Fatal(err)
		}
		wg.Wait()
	}
}
