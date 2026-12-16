package install

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

type recBus struct {
	channel string
	payload string
	err     error
}

func (b *recBus) Publish(_ context.Context, ch string, p []byte) error {
	b.channel, b.payload = ch, string(p)
	return b.err
}
func (b *recBus) Subscribe(string, func([]byte)) func() { return func() {} }

// Resource limit changes are broadcast as {"type":"resources"} so every
// node restarts the plugin's instances (CONTRACTS §14.3).
func TestNotifyResources(t *testing.T) {
	ctx := context.Background()
	b := &recBus{}
	if !NotifyResources(ctx, b, "guard") {
		t.Fatal("not notified")
	}
	if b.channel != core.ChannelPluginEvents || b.payload != `{"plugin_key":"guard","type":"resources"}` {
		t.Fatalf("published %s %s", b.channel, b.payload)
	}
	Notify(ctx, b, "guard")
	if b.payload != `{"plugin_key":"guard","type":"config"}` {
		t.Fatalf("config event = %s", b.payload)
	}
	if NotifyResources(ctx, nil, "guard") {
		t.Fatal("nil bus reported as notified")
	}
	if NotifyResources(ctx, &recBus{err: errors.New("down")}, "guard") {
		t.Fatal("failed publish reported as notified")
	}
}

// ctxBus records whether the context of each publish was still live and
// whether it had a deadline.
type ctxBus struct {
	live, bounded bool
	published     chan struct{}
}

func (b *ctxBus) Publish(ctx context.Context, _ string, _ []byte) error {
	_, b.bounded = ctx.Deadline()
	b.live = ctx.Err() == nil
	close(b.published)
	return nil
}
func (b *ctxBus) Subscribe(string, func([]byte)) func() { return func() {} }

// blockingRefresher is a local refresh that waits for release (a slow
// Configure) and records whether its context was live.
type blockingRefresher struct {
	release chan struct{}
	live    bool
}

func (r *blockingRefresher) RefreshPlugin(ctx context.Context, _ string) {
	<-r.release
	r.live = ctx.Err() == nil
}

// Service.Notify broadcasts before it refreshes this node (a slow local
// Configure does not hold the broadcast back), and neither step ends with
// the request: the broadcast is bounded by a deadline of its own.
func TestServiceNotifyBroadcastsFirstWhateverTheRequest(t *testing.T) {
	bus := &ctxBus{published: make(chan struct{})}
	local := &blockingRefresher{release: make(chan struct{})}
	s := &Service{d: Deps{Bus: bus, Local: local}}
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // the administrator disconnected
	done := make(chan struct{})
	go func() {
		s.Notify(ctx, "guard")
		close(done)
	}()
	select {
	case <-bus.published:
	case <-time.After(5 * time.Second):
		t.Fatal("broadcast waited for the local refresh")
	}
	close(local.release)
	<-done
	if !bus.live || !bus.bounded {
		t.Fatalf("publish context live=%v bounded=%v, want both", bus.live, bus.bounded)
	}
	if !local.live {
		t.Fatal("local refresh ran on the request's cancelled context")
	}
}
