package usage

import (
	"time"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// Options tune the settler; zero values take defaults.
type Options struct {
	// CanRetry gates new background retry batches; queued request usage still flushes.
	CanRetry func() bool
	// Environment overrides the task timeout and the poll failure limit per
	// group and account (CONTRACTS §74.3); nil keeps the reconcile settings.
	Environment   core.EnvironmentResolver
	QueueSize     int           // default 10000
	Workers       int           // default 4
	BatchSize     int           // default 200
	FlushInterval time.Duration // default 200ms
	RetryInterval time.Duration // default 1m
	RetryAfter    time.Duration // default 1m: only retry rows older than this
	// MaxAttempts bounds the attempts of a row whose billing fails for its
	// own sake (a price it cannot be priced at, a user that is gone); the
	// database's failures (store.IsTransient) are retried without end
	// (CONTRACTS §63.7). Default 10.
	MaxAttempts int
	// BillWorkers and BillQueue size the billing worker pool (biller.go):
	// SUB2API_BILLING_WORKERS, default max(4, half the pool's connections),
	// and SUB2API_BILLING_QUEUE, default 10000.
	BillWorkers int
	BillQueue   int
}

func (o *Options) defaults() {
	if o.QueueSize <= 0 {
		o.QueueSize = 10000
	}
	if o.Workers <= 0 {
		o.Workers = 4
	}
	if o.BatchSize <= 0 {
		o.BatchSize = 200
	}
	if o.FlushInterval <= 0 {
		o.FlushInterval = 200 * time.Millisecond
	}
	if o.RetryInterval <= 0 {
		o.RetryInterval = time.Minute
	}
	if o.RetryAfter <= 0 {
		o.RetryAfter = time.Minute
	}
	if o.MaxAttempts <= 0 {
		o.MaxAttempts = 10
	}
	if o.BillQueue <= 0 {
		o.BillQueue = 10000
	}
}
