package usage

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// Billing a usage row (CONTRACTS §63.7). The insert of a batch commits its
// rows pending, priced, without touching a balance; the rows are then
// billed one by one, each by one autocommitted statement (BillUsage), by a
// bounded pool of workers. A row the pool cannot bill stays pending or
// failed for RetryPending, so nothing is lost when the node stops or
// crashes: the statement's status gate bills a row once whoever runs it.

const (
	// billTimeout bounds one BillUsage.
	billTimeout = 10 * time.Second
	// billTries is how often a worker runs BillUsage before it leaves the
	// row to RetryPending.
	billTries = 3
	// markTimeout bounds the write of a failed attempt.
	markTimeout = 5 * time.Second
)

// billPool is the billing workers and their bounded queue. Until start and
// after stop, enqueue bills on the caller's goroutine.
type billPool struct {
	queue   chan core.BillInput
	running atomic.Bool
	done    chan struct{}
	wg      sync.WaitGroup
	bill    func(core.BillInput)
}

// newBillPool is a pool of size queued rows that bills each with bill.
func newBillPool(size int, bill func(core.BillInput)) *billPool {
	return &billPool{queue: make(chan core.BillInput, size), done: make(chan struct{}), bill: bill}
}

// start runs n workers.
func (p *billPool) start(n int) {
	p.running.Store(true)
	for range n {
		p.wg.Go(p.work)
	}
}

func (p *billPool) work() {
	for {
		select {
		case in := <-p.queue:
			p.bill(in)
		case <-p.done:
			for {
				select {
				case in := <-p.queue:
					p.bill(in)
				default:
					return
				}
			}
		}
	}
}

// enqueue hands in to the workers; when the queue is full, or no worker
// runs, bill runs it here: a busy database slows the insert workers down
// instead of piling up goroutines.
func (p *billPool) enqueue(in core.BillInput) {
	if p.running.Load() {
		select {
		case p.queue <- in:
			return
		default:
		}
	}
	p.bill(in)
}

// stop lets the workers empty the queue and waits for them, bounded by
// ctx. What is left stays pending in PostgreSQL for RetryPending.
func (p *billPool) stop(ctx context.Context) {
	if !p.running.Swap(false) {
		return
	}
	close(p.done)
	if !waitCtx(ctx, &p.wg) {
		slog.Warn("usage: billing stop timed out, rows left pending", "queued", len(p.queue))
	}
}

// enqueueBills hands the inserted rows to the billing pool.
func (s *Service) enqueueBills(ins []core.BillInput) {
	for _, in := range ins {
		s.billing.enqueue(in)
	}
}

// billWithRetry bills in, trying billTries times; a row it cannot bill is
// marked failed for RetryPending (an attempt when the failure is the row's
// own, markFailed).
func (s *Service) billWithRetry(in core.BillInput) {
	ctx := context.Background()
	var err error
	for try, backoff := 1, 200*time.Millisecond; ; try, backoff = try+1, backoff*2 {
		if err = s.bill(ctx, in); err == nil {
			return
		}
		if try == billTries {
			break
		}
		sleepCtx(ctx, backoff)
	}
	s.markFailed(ctx, in.RequestID, 0, err)
}

// bill runs BillUsage for in under billTimeout and refreshes the balance
// cache; a reserved row whose reconcile entry could not be registered (its
// ref_id is registered already) is closed at the estimate.
func (s *Service) bill(ctx context.Context, in core.BillInput) error {
	bctx, cancel := context.WithTimeout(ctx, billTimeout)
	defer cancel()
	res, err := s.ledger.BillUsage(bctx, in)
	if err != nil {
		return err
	}
	if res.LedgerID != 0 {
		s.ledger.CacheBalance(ctx, in.UserID, res.LedgerID, res.Balance)
	}
	if res.Applied && in.CappedKeyID != 0 {
		s.dropIfExhausted(ctx, in.CappedKeyID)
	}
	if res.Applied && in.Reserve != nil && !res.Registered {
		mctx, cancel := detached(ctx, markTimeout)
		defer cancel()
		reason := "duplicate ref_id " + trunc(in.Reserve.RefID, 100) + " for plugin " + in.Reserve.PluginKey
		if err := s.closeUnreconcilable(mctx, s.db.Gorm, in.UsageID, reason); err != nil {
			slog.ErrorContext(ctx, "usage: close unreconcilable reservation", "usage_log_id", in.UsageID, "err", err)
		}
	}
	return nil
}

// SetKeyQuotas sets who drops an API key from the authentication caches
// once billing reaches its spend cap (apikey.Service); the keys are built
// after the settler starts. Until then a capped key that ran out is refused
// when its cached row expires.
func (s *Service) SetKeyQuotas(w core.APIKeyQuotaWatcher) { s.keyQuotas.Store(&w) }

// dropIfExhausted asks the watcher about the capped key a row was billed
// to: one read by primary key.
func (s *Service) dropIfExhausted(ctx context.Context, keyID int64) {
	w := s.keyQuotas.Load()
	if w == nil {
		return
	}
	qctx, cancel := detached(ctx, markTimeout)
	defer cancel()
	(*w).DropIfExhausted(qctx, keyID)
}

// detached is ctx without its cancellation, bounded by d: for a write that
// must happen whatever ended ctx (a failed attempt's count).
func detached(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), d)
}

// retryAtStart runs RetryPending once at start, for what an earlier run of
// a node left unbilled.
func (s *Service) retryAtStart(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	if n, err := s.RetryPending(ctx); err != nil {
		slog.WarnContext(ctx, "usage: retry at start", "err", err)
	} else if n > 0 {
		slog.InfoContext(ctx, "usage: retried pending settlements at start", "rows", n)
	}
}
