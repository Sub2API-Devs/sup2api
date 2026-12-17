// Package usage persists gateway usage records, settles their cost through
// the ledger and serves the usage console API.
package usage

import (
	"context"
	"encoding/json"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"gorm.io/gorm"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/store"
)

// Billing statuses of usage_logs.
const (
	StatusPending = "pending"
	StatusBilled  = "billed"
	StatusFailed  = "failed"
	StatusFree    = "free"
	// StatusReserved is a row whose cost was CHARGED from a plugin's
	// estimate and is waiting for the real figure (CONTRACTS §25.4); it is
	// inserted pending and becomes reserved when it is billed. It is
	// deliberately outside usage_logs_billing_pending_idx, which covers
	// ('pending','failed'): the money has already moved, so the settlement
	// retry loop must never see the row again.
	StatusReserved = "reserved"
)

// States of pending_settlements.state.
const (
	SettleStatePending = "pending"
	SettleStateSettled = "settled"
	SettleStateFailed  = "failed"
	// SettleStateAbandoned: the core stopped asking (attempts or deadline).
	// The reservation stands as the final charge.
	SettleStateAbandoned = "abandoned"
	// SettleStateEstimated: the plugin answered SETTLED_ESTIMATE - the work
	// finished and the upstream reported no usage. The reservation stands as
	// the final charge, for the opposite reason to abandoned; the manual
	// refund and re-check apply to both (settlements_api.go).
	SettleStateEstimated = "estimated"
)

// TxLedger is the ledger usage bills through. The billing module's
// *billing.Service implements it: BillUsage bills a row in one statement
// (CONTRACTS §63.7) and ApplyTx moves money in a reconcile or refund
// transaction.
type TxLedger interface {
	ApplyTx(ctx context.Context, tx *gorm.DB, ch core.LedgerChange) (*core.LedgerResult, error)
	core.UsageBiller
	core.BalanceCacher
}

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

// Service implements core.Settler and the usage console API.
type Service struct {
	db     *store.DB
	ledger TxLedger
	quoter core.Quoter
	events core.EventPublisher
	opts   Options

	queue    chan *core.UsageRecord
	wg       sync.WaitGroup
	stop     context.CancelFunc
	mu       sync.Mutex
	stopping bool // serializes Submit registration against Stop/Wait
	// overflow bounds the records persisted outside the queue when it is
	// full (Submit): one slot per worker.
	overflow chan struct{}

	billing *billPool
	// keyQuotas is SetKeyQuotas's watcher, nil until set.
	keyQuotas atomic.Pointer[core.APIKeyQuotaWatcher]

	// Reconcile loop (CONTRACTS §25.4); zero until StartReconcile.
	rec            *reconciler
	recStop        context.CancelFunc
	reconcileCfg   *resolved
	reconcileCfgAt time.Time
	reconcileEpoch uint64

	// Alerts keeps the notice of a row whose billing was given up, for the
	// console's record (notify); nil leaves the ERROR log and the row's
	// anomalies.
	Alerts core.NotificationRecorder

	// Authz answers the console statistics' optional sections (users and
	// accounts in GET /usage/overview); nil hides them.
	Authz core.Authorizer
	// Users decides whose reservation an operator may refund (POST
	// /usage/:id/refund); nil refuses all.
	Users core.UserGuard
	// overviews and summaries keep the operator's statistics briefly: they
	// scan every user's rows (snapshot_cache.go).
	overviews *snapshotCache[Overview]
	summaries *snapshotCache[[]SummaryRow]
}

var _ core.Settler = (*Service)(nil)

// New builds the usage service. Call Start to run the workers.
func New(db *store.DB, ledger TxLedger, quoter core.Quoter, events core.EventPublisher, opts Options) *Service {
	opts.defaults()
	if opts.BillWorkers <= 0 {
		opts.BillWorkers = max(4, db.MaxConns()/2)
	}
	s := &Service{
		db: db, ledger: ledger, quoter: quoter, events: events, opts: opts, queue: make(chan *core.UsageRecord, opts.QueueSize),
		overflow:  make(chan struct{}, opts.Workers),
		overviews: newSnapshotCache[Overview](overviewFresh, statsCacheTTL),
		summaries: newSnapshotCache[[]SummaryRow](statsCacheTTL, statsCacheTTL),
	}
	s.billing = newBillPool(opts.BillQueue, s.billWithRetry)
	return s
}

// Start runs the insert and billing workers until Stop, and retries once
// what an earlier run left unbilled; later retries are
// core.usage.settlement_retry (RetryTaskSpec).
func (s *Service) Start(ctx context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stop != nil {
		return
	}
	ctx, s.stop = context.WithCancel(context.WithoutCancel(ctx))
	s.billing.start(s.opts.BillWorkers)
	for range s.opts.Workers {
		s.wg.Go(func() { s.worker(ctx) })
	}
	s.wg.Go(func() { s.retryAtStart(ctx) })
}

// Stop drains the queue and waits for the workers (bounded by ctx).
func (s *Service) Stop(ctx context.Context) {
	s.mu.Lock()
	stop, recStop := s.stop, s.recStop
	rec := s.rec
	s.stopping = true
	s.mu.Unlock()
	if recStop != nil {
		recStop()
	}
	if rec != nil {
		_ = rec.group.Close(ctx)
	}
	if stop != nil {
		stop()
	}
	if !waitCtx(ctx, &s.wg) {
		slog.Warn("usage: stop timed out", "queued", len(s.queue))
	}
	// The insert workers are done (or out of time): what they handed the
	// billing pool is billed now, the rest stays pending for RetryPending.
	s.billing.stop(ctx)
}

// waitCtx waits for wg, or until ctx ends; false when ctx ended first.
func waitCtx(ctx context.Context, wg *sync.WaitGroup) bool {
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
		return true
	case <-ctx.Done():
		return false
	}
}

// Submit implements core.Settler. When the queue is full the caller
// persists the record itself, at most Options.Workers callers at a time:
// the back pressure of a busy database reaches the requests.
func (s *Service) Submit(rec *core.UsageRecord) {
	if rec == nil {
		return
	}
	rec = freeze(rec)
	persist := func() { s.persistOne(rec) }
	s.mu.Lock()
	if s.stopping {
		s.mu.Unlock()
		// The HTTP/gateway shutdown barrier normally prevents late producers.
		// A late caller must persist synchronously, never enqueue into a stopped
		// worker or spawn a goroutine behind Stop's completion barrier.
		persist()
		return
	}
	select {
	case s.queue <- rec:
		s.mu.Unlock()
		return
	default:
	}
	// Add while holding mu: Stop cannot begin waiting before this fallback
	// has joined the same lifecycle as the regular workers.
	s.wg.Add(1)
	s.mu.Unlock()
	defer s.wg.Done()
	s.overflow <- struct{}{}
	defer func() { <-s.overflow }()
	persist()
}

// freeze copies rec, with its priced usage, so the caller may reuse it.
func freeze(rec *core.UsageRecord) *core.UsageRecord {
	frozen := *rec
	frozen.Additional = core.ClonePricedUsage(rec.Additional)
	frozen.Replacement = core.ClonePricedUsage(rec.Replacement)
	return &frozen
}

// persistOne inserts rec on its own, logging it as lost when that fails.
func (s *Service) persistOne(rec *core.UsageRecord) {
	ctx, cancel := context.WithTimeout(context.Background(), batchTimeout)
	defer cancel()
	if _, err := s.insert(ctx, []*core.UsageRecord{rec}); err != nil {
		logLost(rec, err)
	}
}

func (s *Service) worker(ctx context.Context) {
	batch := make([]*core.UsageRecord, 0, s.opts.BatchSize)
	for {
		batch = batch[:0]
		select {
		case rec := <-s.queue:
			batch = append(batch, rec)
		case <-ctx.Done():
			s.drain()
			return
		}
		timer := time.NewTimer(s.opts.FlushInterval)
	fill:
		for len(batch) < s.opts.BatchSize {
			select {
			case rec := <-s.queue:
				batch = append(batch, rec)
			case <-timer.C:
				break fill
			case <-ctx.Done():
				break fill
			}
		}
		timer.Stop()
		s.processAlone(batch)
	}
}

// batchTimeout bounds the insert of one batch.
const batchTimeout = 30 * time.Second

// processAlone processes batch on its own, unaffected by the worker's
// cancellation.
func (s *Service) processAlone(batch []*core.UsageRecord) { s.process(context.Background(), batch) }

// drain processes whatever is still queued at shutdown, each batch under a
// timeout of its own.
func (s *Service) drain() {
	for {
		batch := make([]*core.UsageRecord, 0, s.opts.BatchSize)
	fill:
		for len(batch) < s.opts.BatchSize {
			select {
			case rec := <-s.queue:
				batch = append(batch, rec)
			default:
				break fill
			}
		}
		if len(batch) == 0 {
			return
		}
		s.processAlone(batch)
	}
}

// process persists a batch, within batchTimeout; when the batch cannot be
// written, each record is tried alone, each within recordTimeout of its
// own, so that the batch's retries cannot use up the time of the records.
// insertAtomic hands the billable rows to the billing pool.
func (s *Service) process(ctx context.Context, batch []*core.UsageRecord) {
	bctx, cancel := context.WithTimeout(ctx, batchTimeout)
	err := s.insertRetrying(bctx, batch)
	cancel()
	switch {
	case err == nil:
	case len(batch) > 1:
		// Isolate bad records so one of them cannot sink the whole batch.
		s.insertEach(ctx, batch)
	default:
		logLost(batch[0], err)
	}
}

// recordTimeout bounds the insert of one record tried alone.
const recordTimeout = 10 * time.Second

// insertRetrying inserts batch, trying three times with a growing pause.
func (s *Service) insertRetrying(ctx context.Context, batch []*core.UsageRecord) (err error) {
	for attempt, backoff := 0, 500*time.Millisecond; attempt < 3; attempt, backoff = attempt+1, backoff*2 {
		if _, err = s.insert(ctx, batch); err == nil {
			break
		}
		slog.Error("usage: insert batch", "records", len(batch), "attempt", attempt+1, "err", err)
		if !sleepCtx(ctx, backoff) {
			break
		}
	}
	return err
}

// sleepCtx waits d, or until ctx ends; false when ctx ended first.
func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-ctx.Done():
		return false
	}
}

// insertEach inserts the records of batch one by one, logging each one lost.
func (s *Service) insertEach(ctx context.Context, batch []*core.UsageRecord) {
	for _, rec := range batch {
		rctx, cancel := detached(ctx, recordTimeout)
		if _, err := s.insert(rctx, []*core.UsageRecord{rec}); err != nil {
			logLost(rec, err)
		}
		cancel()
	}
}

func logLost(rec *core.UsageRecord, err error) {
	b, _ := json.Marshal(rec)
	slog.Error("usage: record lost", "request_id", rec.RequestID, "err", err, "record", string(b))
}

// initialStatus is the status a record's row is inserted with, unless its
// price fails (StatusFailed, rowBillOf): free, or pending until the billing
// pool bills it (a plugin's estimate becomes reserved then).
func initialStatus(rec *core.UsageRecord) string {
	if !rec.Billable {
		return StatusFree
	}
	return StatusPending
}
