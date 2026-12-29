package subhubclient

import (
	"context"
	"sync"
	"time"
)

// RemoteSettingsCache keeps the settings of the hub, which alone owns them,
// for five seconds. Concurrent callers share one fetch, and a hub that is down
// is asked at most once per five seconds. The value is shared between
// callers: do not change what it points to.
type RemoteSettingsCache[T any] struct {
	fetch func(ctx context.Context) (T, error)
	now   func() time.Time

	mu      sync.Mutex
	value   T
	has     bool
	err     error // of the last fetch
	expires time.Time
	flight  *settingsFlight
}

type settingsFlight struct{ done chan struct{} }

// NewRemoteSettingsCache returns a cache of what fetch reads.
func NewRemoteSettingsCache[T any](fetch func(ctx context.Context) (T, error)) *RemoteSettingsCache[T] {
	return &RemoteSettingsCache[T]{fetch: fetch, now: time.Now}
}

// Get returns the settings. When they could not be read, err says why, and ok
// whether v still holds the last ones known.
func (c *RemoteSettingsCache[T]) Get(ctx context.Context) (v T, ok bool, err error) {
	c.mu.Lock()
	for !c.now().Before(c.expires) {
		f := c.flight
		if f == nil {
			f = &settingsFlight{done: make(chan struct{})}
			c.flight = f
			go c.refresh(context.WithoutCancel(ctx), f)
		}
		c.mu.Unlock()
		select {
		case <-f.done:
		case <-ctx.Done():
			return v, false, ctx.Err()
		}
		c.mu.Lock()
	}
	defer c.mu.Unlock()
	return c.value, c.has, c.err
}

func (c *RemoteSettingsCache[T]) refresh(ctx context.Context, f *settingsFlight) {
	ctx, cancel := context.WithTimeout(ctx, remoteSettingsTimeout)
	defer cancel()
	v, err := c.fetch(ctx)
	c.mu.Lock()
	defer c.mu.Unlock()
	defer close(f.done)
	if c.flight != f {
		return // Store or Reset since: v may be older
	}
	c.flight, c.err, c.expires = nil, err, c.now().Add(remoteSettingsTTL)
	if err == nil {
		c.value, c.has = v, true
	}
}

// Store replaces the settings with what the hub has just accepted.
func (c *RemoteSettingsCache[T]) Store(v T) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.value, c.has, c.err, c.flight, c.expires = v, true, nil, nil, c.now().Add(remoteSettingsTTL)
}

// Reset forgets the settings, e.g. when the plugin points to another hub.
func (c *RemoteSettingsCache[T]) Reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	var zero T
	c.value, c.has, c.err, c.flight, c.expires = zero, false, nil, nil, time.Time{}
}
