package billing

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/store"
)

// The billing circuit breaker (CONTRACTS §170). Requests are admitted on the
// cached balance and billed after they finish, one statement each
// (BillUsage): while PostgreSQL cannot bill, nothing a user spends reaches
// the balance admission reads. So when BillUsage keeps failing for the
// database's sake (store.IsTransient) the breaker opens and no request is
// admitted (core.ErrBillingUnavailable, 503) until the database bills
// again.
//
// The node that counts Failures such failures in a row opens it, for every
// node: it sets breakerKey in Valkey with a TTL of three probe intervals,
// (at least three seconds), and every node reads the key every second
// (watch). The opening node then
// pings PostgreSQL every Probe; a failed probe renews the key, a successful
// one - like any BillUsage that succeeds on any node - deletes it, which
// closes the breaker everywhere within a second. A node that dies while it
// holds the breaker open leaves the key to expire.

// breakerKey is the Valkey key of an open breaker; its TTL is how long it
// stays open unless renewed.
const breakerKey = "billing:breaker"

// BreakerOptions tune the breaker: SUB2API_BILLING_BREAKER_FAILURES and
// SUB2API_BILLING_BREAKER_PROBE; zero values take the defaults.
type BreakerOptions struct {
	// Failures is how many BillUsage in a row that fail for the database's
	// sake open the breaker (default 10).
	Failures int
	// Probe is how often the opening node pings PostgreSQL (default 5s).
	Probe time.Duration
}

const (
	defaultBreakerFailures = 10
	defaultBreakerProbe    = 5 * time.Second
	// breakerWatch is how often every node reads breakerKey.
	breakerWatch = time.Second
)

// breaker is one node's view of the billing breaker.
type breaker struct {
	failures int
	probe    time.Duration
	rdb      redis.UniversalClient
	ping     func(context.Context) error

	// fails counts the failures in a row; until is the time (unix nanos)
	// the breaker is open until, 0 when it is closed.
	fails atomic.Int64
	until atomic.Int64
	// probing: this node opened the breaker and probes the database;
	// generation tells a probe loop of an earlier opening to stop.
	probing    atomic.Bool
	generation atomic.Int64

	stopOnce sync.Once
	stop     chan struct{}
}

func newBreaker(rdb redis.UniversalClient, ping func(context.Context) error, o BreakerOptions) *breaker {
	if o.Failures <= 0 {
		o.Failures = defaultBreakerFailures
	}
	if o.Probe <= 0 {
		o.Probe = defaultBreakerProbe
	}
	return &breaker{failures: o.Failures, probe: o.Probe, rdb: rdb, ping: ping, stop: make(chan struct{})}
}

// ttl is how long an opening lasts unless the probe renews it: three probe
// intervals, and never less than three reads of the other nodes (watch).
func (b *breaker) ttl() time.Duration { return 3 * max(b.probe, breakerWatch) }

// open reports whether requests are refused.
func (b *breaker) open() bool {
	u := b.until.Load()
	return u != 0 && time.Now().UnixNano() < u
}

// observe counts the outcome of a BillUsage: a success closes the breaker,
// a failure for the database's sake counts towards opening it. A
// cancellation (the caller stopped) and the statement's own errors count
// for neither.
func (b *breaker) observe(ctx context.Context, err error) {
	switch {
	case err == nil:
		b.fails.Store(0)
		if b.open() || b.probing.Load() {
			b.close(ctx, "a usage row was billed")
		}
	case errors.Is(err, context.Canceled) || !store.IsTransient(err):
	case b.fails.Add(1) >= int64(b.failures):
		b.trip(ctx, err)
	}
}

// trip opens the breaker for every node and starts probing, unless this
// node probes already.
func (b *breaker) trip(ctx context.Context, cause error) {
	b.extend(ctx)
	if b.probing.Swap(true) {
		return
	}
	slog.ErrorContext(ctx, "billing: circuit breaker open, requests are refused until billing works again",
		"failures", b.fails.Load(), "err", cause)
	go b.probeLoop(b.generation.Add(1))
}

// extend keeps the breaker open for another ttl, here and in Valkey.
func (b *breaker) extend(ctx context.Context) {
	b.until.Store(time.Now().Add(b.ttl()).UnixNano())
	if b.rdb == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), b.probe)
	defer cancel()
	if err := b.rdb.Set(ctx, breakerKey, "open", b.ttl()).Err(); err != nil {
		slog.WarnContext(ctx, "billing: publish open breaker", "err", err)
	}
}

// close closes the breaker here and, by deleting the key, everywhere.
func (b *breaker) close(ctx context.Context, why string) {
	b.fails.Store(0)
	b.until.Store(0)
	wasProbing := b.probing.Swap(false)
	if b.rdb != nil {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), b.probe)
		defer cancel()
		if err := b.rdb.Del(ctx, breakerKey).Err(); err != nil {
			slog.WarnContext(ctx, "billing: clear open breaker", "err", err)
		}
	}
	if wasProbing {
		slog.InfoContext(ctx, "billing: circuit breaker closed", "why", why)
	}
}

// probeLoop pings the database every probe interval while this node holds
// the breaker open: a failure renews the opening, a success closes it.
func (b *breaker) probeLoop(generation int64) {
	t := time.NewTicker(b.probe)
	defer t.Stop()
	for {
		select {
		case <-b.stop:
			return
		case <-t.C:
		}
		if !b.probing.Load() || b.generation.Load() != generation {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), b.probe)
		err := b.ping(ctx)
		cancel()
		if err == nil {
			b.close(context.Background(), "the database answers again")
			return
		}
		b.extend(context.Background())
	}
}

// watch adopts the openings of the other nodes until stop: every
// breakerWatch it reads breakerKey's TTL.
func (b *breaker) watch() {
	if b.rdb == nil {
		return
	}
	t := time.NewTicker(breakerWatch)
	defer t.Stop()
	for {
		select {
		case <-b.stop:
			return
		case <-t.C:
		}
		b.sync()
	}
}

// sync reads breakerKey once: present, the breaker is open as long as the
// key lives; gone, it is closed unless this node holds it open. An
// unreadable key changes nothing.
func (b *breaker) sync() {
	ctx, cancel := context.WithTimeout(context.Background(), breakerWatch)
	defer cancel()
	ttl, err := b.rdb.PTTL(ctx, breakerKey).Result()
	switch {
	case err != nil:
	case ttl > 0:
		b.until.Store(time.Now().Add(ttl).UnixNano())
	case !b.probing.Load():
		b.until.Store(0)
	}
}

// shutdown stops watching and probing.
func (b *breaker) shutdown() { b.stopOnce.Do(func() { close(b.stop) }) }

// StartBreaker sets the breaker's options and starts adopting the other
// nodes' openings (CONTRACTS §170). Without it the breaker still opens on
// this node's failures, with the default options.
func (s *Service) StartBreaker(o BreakerOptions) {
	s.breaker = newBreaker(s.rdb, s.pingDB, o)
	go s.breaker.watch()
}

// pingDB is the breaker's probe: one round trip to PostgreSQL through the
// pool billing uses.
func (s *Service) pingDB(ctx context.Context) error { return s.db.Ping(ctx) }

// checkBreaker is admission's first question: nil unless the breaker is
// open.
func (s *Service) checkBreaker() error {
	if s.breaker.open() {
		return core.ErrBillingUnavailable
	}
	return nil
}
