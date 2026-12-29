package valkey

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
)

// DefaultSingletonLeaseTTL is the default Valkey PX expiry (15000ms) for the single-instance guard.
const DefaultSingletonLeaseTTL = 15 * time.Second

// ErrSingletonLeaseHeld indicates another live process of this Hub currently owns the singleton lease.
var ErrSingletonLeaseHeld = errors.New("valkey: singleton lease is already held by another live instance")

var renewLeaseLua = redis.NewScript(`
if redis.call("GET", KEYS[1]) == ARGV[1] then
	return redis.call("PEXPIRE", KEYS[1], ARGV[2])
end
return 0
`)

// singletonLeaseKey leaves the lease key unprefixed under the default prefix: deployed instances use that name, and
// a renamed key would let an old and a new process run side by side.
func (c *Client) singletonLeaseKey() string {
	if c.prefix == "" || c.prefix == c.opts.DefaultPrefix {
		return c.opts.LeaseKey
	}
	return c.prefix + c.opts.LeaseKey
}

// AcquireSingletonLease claims the single-instance lease in Valkey via SET ... NX PX <ttl>.
// Re-acquiring with the same instanceID refreshes the lease TTL idempotently.
func (c *Client) AcquireSingletonLease(ctx context.Context, instanceID string, ttl time.Duration) error {
	if c == nil || c.rdb == nil {
		return errors.New("valkey: client is nil")
	}
	id := strings.TrimSpace(instanceID)
	if id == "" {
		return ErrInvalidInput
	}
	if ttl <= 0 {
		ttl = DefaultSingletonLeaseTTL
	}
	if c.opts.LeaseKey == "" {
		return errors.New("valkey: no singleton lease key configured")
	}
	key := c.singletonLeaseKey()
	err := c.rdb.SetArgs(ctx, key, id, redis.SetArgs{
		Mode: "NX",
		TTL:  ttl,
	}).Err()
	if err == nil {
		return nil
	}
	if !errors.Is(err, redis.Nil) {
		return fmt.Errorf("valkey: acquire singleton lease: %w", err)
	}
	holder, getErr := c.rdb.Get(ctx, key).Result()
	if getErr == nil && holder == id {
		_, rErr := c.RenewSingletonLease(ctx, id, ttl)
		return rErr
	}
	if errors.Is(getErr, redis.Nil) {
		retryErr := c.rdb.SetArgs(ctx, key, id, redis.SetArgs{Mode: "NX", TTL: ttl}).Err()
		if retryErr == nil {
			return nil
		}
	}
	return fmt.Errorf(
		"%w (holder=%q): %s is a single-instance stateful engine; stop the other running instance or set %s=true only if intentional",
		ErrSingletonLeaseHeld,
		holder,
		c.opts.ServiceName,
		cmp.Or(c.opts.IgnoreLeaseEnv, "IGNORE_SINGLETON_LEASE"),
	)
}

// RenewSingletonLease extends the singleton lease TTL only if instanceID still owns it.
func (c *Client) RenewSingletonLease(ctx context.Context, instanceID string, ttl time.Duration) (bool, error) {
	if c == nil || c.rdb == nil {
		return false, errors.New("valkey: client is nil")
	}
	id := strings.TrimSpace(instanceID)
	if id == "" {
		return false, ErrInvalidInput
	}
	if ttl <= 0 {
		ttl = DefaultSingletonLeaseTTL
	}
	ms := max(ttl.Milliseconds(), 1)
	n, err := renewLeaseLua.Run(ctx, c.rdb, []string{c.singletonLeaseKey()}, id, ms).Int64()
	if err != nil {
		return false, fmt.Errorf("valkey: renew singleton lease: %w", err)
	}
	return n == 1, nil
}

// ReleaseSingletonLease deletes the singleton lease in Valkey only if instanceID owns it.
func (c *Client) ReleaseSingletonLease(ctx context.Context, instanceID string) error {
	if c == nil || c.rdb == nil {
		return nil
	}
	id := strings.TrimSpace(instanceID)
	if id == "" {
		return nil
	}
	err := unlockLua.Run(ctx, c.rdb, []string{c.singletonLeaseKey()}, id).Err()
	if err != nil && !errors.Is(err, redis.Nil) {
		return fmt.Errorf("valkey: release singleton lease: %w", err)
	}
	return nil
}

// SingletonLeaseGuard owns an acquired singleton lease and renews it in the background every ttl/3.
type SingletonLeaseGuard struct {
	client        *Client
	instanceID    string
	ttl           time.Duration
	lastRenewedAt time.Time
	onWarn        func(error)
	onLost        func(error)
	lostOnce      sync.Once
	loopCtx       context.Context
	loopCancel    context.CancelFunc
	stopCh        chan struct{}
	stopOnce      sync.Once
	wg            sync.WaitGroup
}

// StartSingletonLeaseGuard acquires the Valkey singleton lease and spawns a background renewal loop.
// If optional onLost is provided, it is invoked at most once when another live instance takes over
// the lease (ErrSingletonLeaseHeld) or renewal fails continuously across the remaining lease TTL.
func (c *Client) StartSingletonLeaseGuard(
	ctx context.Context,
	instanceID string,
	ttl time.Duration,
	onWarn func(error),
	onLost ...func(error),
) (*SingletonLeaseGuard, error) {
	id := strings.TrimSpace(instanceID)
	if ttl <= 0 {
		ttl = DefaultSingletonLeaseTTL
	}
	if err := c.AcquireSingletonLease(ctx, id, ttl); err != nil {
		return nil, err
	}
	var lostFn func(error)
	if len(onLost) > 0 {
		lostFn = onLost[0]
	}
	loopCtx, loopCancel := context.WithCancel(context.Background())
	g := &SingletonLeaseGuard{
		client:        c,
		instanceID:    id,
		ttl:           ttl,
		lastRenewedAt: time.Now(),
		onWarn:        onWarn,
		onLost:        lostFn,
		loopCtx:       loopCtx,
		loopCancel:    loopCancel,
		stopCh:        make(chan struct{}),
	}
	g.wg.Add(1)
	go g.runRenewalLoop()
	return g, nil
}

func (g *SingletonLeaseGuard) runRenewalLoop() {
	defer g.wg.Done()
	interval := max(g.ttl/3, 20*time.Millisecond)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-g.stopCh:
			return
		case <-ticker.C:
			if g.renewOnce() {
				return
			}
		}
	}
}

func (g *SingletonLeaseGuard) renewOnce() (stop bool) {
	if g.loopCtx.Err() != nil {
		return true
	}
	ctx, cancel := context.WithTimeout(g.loopCtx, max(g.ttl/2, time.Second))
	defer cancel()
	ok, err := g.client.RenewSingletonLease(ctx, g.instanceID, g.ttl)
	if err == nil && !ok {
		err = g.client.AcquireSingletonLease(ctx, g.instanceID, g.ttl)
	}
	if g.loopCtx.Err() != nil {
		return true
	}
	if err == nil {
		g.lastRenewedAt = time.Now()
		return false
	}
	if errors.Is(err, ErrSingletonLeaseHeld) {
		g.notifyLost(err)
		return true
	}
	now := time.Now()
	if !now.Before(g.lastRenewedAt.Add(g.ttl)) {
		g.notifyLost(fmt.Errorf("valkey: singleton lease expired after renewal failure (%s): %w", now.Sub(g.lastRenewedAt).Round(time.Millisecond), err))
		return true
	}
	if g.onWarn != nil {
		g.onWarn(err)
	}
	return false
}

func (g *SingletonLeaseGuard) notifyLost(err error) {
	if g == nil || g.onLost == nil || err == nil {
		return
	}
	g.lostOnce.Do(func() {
		g.onLost(err)
	})
}

// Release stops the background renewal loop and deletes the singleton lease in Valkey.
func (g *SingletonLeaseGuard) Release(ctx context.Context) error {
	if g == nil {
		return nil
	}
	var relErr error
	g.stopOnce.Do(func() {
		if g.loopCancel != nil {
			g.loopCancel()
		}
		close(g.stopCh)
		g.wg.Wait()
		relErr = g.client.ReleaseSingletonLease(ctx, g.instanceID)
	})
	return relErr
}

// Close releases the singleton lease using a bounded background context.
func (g *SingletonLeaseGuard) Close() error {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return g.Release(ctx)
}
