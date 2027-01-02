package bgtelemetry

import (
	"context"
	"slices"
	"sync"
)

const (
	asyncHTTPWorkerCount    = 12
	maxPerAccountAsyncHTTP  = 2
	maxPerAccountAsyncQueue = 32
	maxGlobalBackgroundHTTP = 32

	ctrlWorkerCount          = 4
	ctrlOverflowWorkerCap    = 8
	ctrlQueueCap             = 512
	accountEnabledCacheTTLMs = 3_000
)

type asyncHTTPJob struct {
	fn        func(context.Context)
	onDrop    func()
	analytics bool
}

type acctHTTPQueue struct {
	inFlight  int
	scheduled bool
	queue     []asyncHTTPJob
}

type asyncHTTPPool struct {
	mu          sync.Mutex
	readyCh     chan int64
	accounts    map[int64]*acctHTTPQueue
	totalActive int
	idleWaiters []chan struct{}
}

func newAsyncHTTPPool() *asyncHTTPPool {
	return &asyncHTTPPool{
		readyCh:  make(chan int64, 1024),
		accounts: make(map[int64]*acctHTTPQueue),
	}
}

func (p *asyncHTTPPool) isIdle() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.totalActive <= 0
}

func (p *asyncHTTPPool) enqueue(accountID int64, onDrop func(), fn func(context.Context)) {
	p.enqueueWithTag(accountID, false, onDrop, fn)
}

func (p *asyncHTTPPool) enqueueWithTag(accountID int64, analytics bool, onDrop func(), fn func(context.Context)) {
	if fn == nil {
		if onDrop != nil {
			onDrop()
		}
		return
	}
	p.mu.Lock()
	q := p.accounts[accountID]
	if q == nil {
		q = &acctHTTPQueue{}
		p.accounts[accountID] = q
	}
	if len(q.queue) >= maxPerAccountAsyncQueue {
		p.mu.Unlock()
		if onDrop != nil {
			onDrop()
		}
		return
	}
	q.queue = append(q.queue, asyncHTTPJob{fn: fn, onDrop: onDrop, analytics: analytics})
	p.totalActive++
	p.tryScheduleLocked(accountID, q)
	p.mu.Unlock()
}

func (p *asyncHTTPPool) tryScheduleLocked(accountID int64, q *acctHTTPQueue) {
	if q != nil && len(q.queue) > 0 && q.inFlight < maxPerAccountAsyncHTTP && !q.scheduled {
		select {
		case p.readyCh <- accountID:
			q.scheduled = true
		default:
		}
	}
}

func (p *asyncHTTPPool) popNext(accountID int64) (asyncHTTPJob, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	q := p.accounts[accountID]
	if q == nil {
		return asyncHTTPJob{}, false
	}
	q.scheduled = false
	if len(q.queue) == 0 || q.inFlight >= maxPerAccountAsyncHTTP {
		return asyncHTTPJob{}, false
	}
	job := q.queue[0]
	q.queue[0] = asyncHTTPJob{}
	q.queue = q.queue[1:]
	q.inFlight++
	p.tryScheduleLocked(accountID, q)
	return job, true
}

func (p *asyncHTTPPool) finishJob(accountID int64) {
	p.mu.Lock()
	if q := p.accounts[accountID]; q != nil {
		q.inFlight--
		if len(q.queue) > 0 {
			p.tryScheduleLocked(accountID, q)
		} else if q.inFlight <= 0 {
			delete(p.accounts, accountID)
		}
	}
	for id, q := range p.accounts {
		if len(q.queue) > 0 && q.inFlight < maxPerAccountAsyncHTTP && !q.scheduled {
			p.tryScheduleLocked(id, q)
		}
	}
	p.totalActive--
	var waiters []chan struct{}
	if p.totalActive <= 0 {
		p.totalActive = 0
		waiters, p.idleWaiters = p.idleWaiters, nil
	}
	p.mu.Unlock()
	for _, ch := range waiters {
		close(ch)
	}
}

func drainAcctJobsLocked(q *acctHTTPQueue, drops []func()) ([]func(), int) {
	n := len(q.queue)
	if n == 0 {
		return drops, 0
	}
	for i := range q.queue {
		if q.queue[i].onDrop != nil {
			drops = append(drops, q.queue[i].onDrop)
		}
		q.queue[i] = asyncHTTPJob{}
	}
	q.queue = nil
	return drops, n
}

func (p *asyncHTTPPool) drainAndZero() {
	var drops []func()
	var waiters []chan struct{}
	p.mu.Lock()
	for id, q := range p.accounts {
		var dropped int
		drops, dropped = drainAcctJobsLocked(q, drops)
		p.totalActive -= dropped
		if q.inFlight <= 0 {
			delete(p.accounts, id)
		}
	}
	if p.totalActive <= 0 {
		p.totalActive = 0
		waiters, p.idleWaiters = p.idleWaiters, nil
	}
	p.mu.Unlock()
	for _, fn := range drops {
		safeCallNoArg(fn)
	}
	for _, ch := range waiters {
		close(ch)
	}
}

func drainAcctAnalyticsJobsLocked(q *acctHTTPQueue, drops []func()) ([]func(), int) {
	if len(q.queue) == 0 {
		return drops, 0
	}
	kept := q.queue[:0]
	dropped := 0
	for i := range q.queue {
		job := q.queue[i]
		q.queue[i] = asyncHTTPJob{}
		if job.analytics {
			dropped++
			if job.onDrop != nil {
				drops = append(drops, job.onDrop)
			}
			continue
		}
		kept = append(kept, job)
	}
	if len(kept) == 0 {
		q.queue = nil
	} else {
		q.queue = kept
	}
	return drops, dropped
}

func (p *asyncHTTPPool) drainAnalyticsMatchingAndZero(dropAcct func(int64) bool) {
	if dropAcct == nil {
		return
	}
	var drops []func()
	var waiters []chan struct{}
	p.mu.Lock()
	for id, q := range p.accounts {
		if !dropAcct(id) {
			continue
		}
		var dropped int
		drops, dropped = drainAcctAnalyticsJobsLocked(q, drops)
		p.totalActive -= dropped
		if len(q.queue) == 0 && q.inFlight <= 0 {
			delete(p.accounts, id)
		}
	}
	if p.totalActive <= 0 {
		p.totalActive = 0
		waiters, p.idleWaiters = p.idleWaiters, nil
	}
	p.mu.Unlock()
	for _, fn := range drops {
		safeCallNoArg(fn)
	}
	for _, ch := range waiters {
		close(ch)
	}
}

func (p *asyncHTTPPool) drainAccountAndZero(accountID int64) {
	if accountID <= 0 {
		return
	}
	var drops []func()
	var waiters []chan struct{}
	p.mu.Lock()
	if q := p.accounts[accountID]; q != nil {
		var dropped int
		drops, dropped = drainAcctJobsLocked(q, drops)
		p.totalActive -= dropped
		if q.inFlight <= 0 {
			delete(p.accounts, accountID)
		}
		if p.totalActive <= 0 {
			p.totalActive = 0
			waiters, p.idleWaiters = p.idleWaiters, nil
		}
	}
	p.mu.Unlock()
	for _, fn := range drops {
		safeCallNoArg(fn)
	}
	for _, ch := range waiters {
		close(ch)
	}
}

func (p *asyncHTTPPool) waitIdle(ctx, bgCtx context.Context) error {
	p.mu.Lock()
	if p.totalActive <= 0 {
		p.mu.Unlock()
		return nil
	}
	ch := make(chan struct{})
	p.idleWaiters = append(p.idleWaiters, ch)
	p.mu.Unlock()
	remove := func() {
		p.mu.Lock()
		if idx := slices.Index(p.idleWaiters, ch); idx >= 0 {
			p.idleWaiters = slices.Delete(p.idleWaiters, idx, idx+1)
		}
		p.mu.Unlock()
	}
	select {
	case <-ch:
		return nil
	case <-ctx.Done():
		remove()
		return ctx.Err()
	case <-bgCtx.Done():
		remove()
		return bgCtx.Err()
	}
}
