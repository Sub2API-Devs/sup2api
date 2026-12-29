package acp

import (
	"cmp"
	"context"
	"os"
	"slices"
	"sync/atomic"
	"time"
)

// accountSlot is what all workers of one account share, including a replaced worker that is still draining.
type accountSlot struct {
	starting chan struct{} // held while a worker is started, so that concurrent turns share one cold start
	active   atomic.Int32  // turns running on any worker of the account; they all write to the same acp.log
	overlaps atomic.Int64  // counts turns that started while another one was running

	removals int  // counts RemoveAccount calls, guarded by Pool.mu
	wiped    bool // the last removal deleted the directory, guarded by Pool.mu
}

func (p *Pool) slot(accountID int64) *accountSlot {
	p.mu.Lock()
	defer p.mu.Unlock()
	s := p.slots[accountID]
	if s == nil {
		s = &accountSlot{starting: make(chan struct{}, 1)}
		p.slots[accountID] = s
	}
	return s
}

// acquireWorker returns a worker that fits in, leased to the caller until releaseWorker.
func (p *Pool) acquireWorker(ctx context.Context, in TurnInput) (*worker, error) {
	if err := checkRequiredProxy(in.RequireProxy, in.ProxyURL); err != nil {
		return nil, err
	}
	spec := cleanSpec(in)
	if w := p.leaseMatching(in, spec); w != nil {
		return w, nil
	}
	slot := p.slot(in.AccountID)
	select {
	case slot.starting <- struct{}{}:
		defer func() { <-slot.starting }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if w := p.leaseMatching(in, spec); w != nil {
		return w, nil
	}
	overlap := p.replaceWorker(in)
	p.mu.Lock()
	limit, removals := p.maxActive, slot.removals
	p.mu.Unlock()
	if limit > 0 {
		p.evictIdleToLimit(limit-1, in.AccountID)
	}

	w, err := startWorker(ctx, p.stateDir, in.AccountID, spec, slot, in)
	if err != nil {
		return nil, err
	}
	w.creds.overlap = overlap
	p.mu.Lock()
	removed, wiped := slot.removals != removals, slot.wiped
	if !p.closed && !removed {
		p.workers[in.AccountID] = w
		w.lease()
		p.mu.Unlock()
		return w, nil
	}
	p.mu.Unlock()
	w.stop()
	if !removed {
		return nil, &ACPError{Status: 503, Message: "ACP pool is shutting down"}
	}
	if wiped { // the start wrote the removed credentials to disk again
		_ = os.RemoveAll(AccountDir(p.stateDir, in.AccountID))
	}
	return nil, &ACPError{Status: 503, Message: "account changed while its ACP worker was starting"}
}

// leaseMatching leases the account's current worker when it can run in. The lease is taken before the credentials
// are compared, which reads the token file, so the worker cannot be evicted in between.
func (p *Pool) leaseMatching(in TurnInput, spec workerSpec) *worker {
	p.mu.Lock()
	w := p.workers[in.AccountID]
	if w == nil || !w.alive.Load() || w.spec != spec {
		p.mu.Unlock()
		return nil
	}
	w.lease()
	p.mu.Unlock()
	if w.acceptsCredentials(in) {
		w.touch()
		return w
	}
	p.unlease(w)
	return nil
}

func (w *worker) lease() {
	w.inFlight.Add(1)
	if w.slot.active.Add(1) > 1 {
		w.slot.overlaps.Add(1)
	}
}

// releaseWorker ends a turn's lease and recycles a worker that has served its share of turns.
func (p *Pool) releaseWorker(w *worker) {
	served := int(w.turnsServed.Add(1))
	w.touch()
	p.mu.Lock()
	if p.recycleTurns > 0 && served >= p.recycleTurns {
		p.detachLocked(w, nil)
	}
	p.mu.Unlock()
	p.unlease(w)
}

func (p *Pool) unlease(w *worker) {
	p.mu.Lock()
	defer p.mu.Unlock()
	w.slot.active.Add(-1)
	if w.inFlight.Add(-1) == 0 {
		p.stopIfDrainedLocked(w)
	}
}

// retireWorker takes w out of service without touching a newer worker of the same account.
func (p *Pool) retireWorker(w *worker) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.detachLocked(w, nil)
	p.stopIfDrainedLocked(w)
}

// replaceWorker retires the account's current worker. When in brings other credentials, the returned channel stays
// open until the old process can no longer write the token file and the file holds the new token again.
func (p *Pool) replaceWorker(in TurnInput) <-chan struct{} {
	p.mu.Lock()
	old := p.workers[in.AccountID]
	p.mu.Unlock()
	if old == nil {
		return nil
	}
	if old.acceptsCredentials(in) {
		p.retireWorker(old)
		return nil
	}
	old.revokeCredentials()
	settled := make(chan struct{})
	homeDir, token := old.home.HomeDir, in.Tokens.RefreshToken
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.workers[in.AccountID] != old { // evicted or removed meanwhile, so it no longer runs
		return nil
	}
	p.detachLocked(old, func() {
		restoreOAuthToken(homeDir, token)
		close(settled)
	})
	p.stopIfDrainedLocked(old)
	return settled
}

// detachLocked moves w from the live workers to the draining ones. after runs once its process has stopped.
func (p *Pool) detachLocked(w *worker, after func()) {
	if p.workers[w.accountID] != w {
		return
	}
	delete(p.workers, w.accountID)
	p.draining[w] = after
}

// stopIfDrainedLocked stops a draining worker in the background once its last turn has ended.
func (p *Pool) stopIfDrainedLocked(w *worker) {
	after, ok := p.draining[w]
	if !ok || w.inFlight.Load() > 0 || p.closed { // Close stops the remaining ones itself
		return
	}
	delete(p.draining, w)
	p.stopping.Go(func() {
		w.stop()
		if after != nil {
			after()
		}
	})
}

// EvictIdle stops and removes idle workers with zero active turns whose lastActive is older than maxIdle.
func (p *Pool) EvictIdle(maxIdle time.Duration, now time.Time) int {
	if maxIdle <= 0 {
		return 0
	}
	var victims []*worker
	p.mu.Lock()
	for id, w := range p.workers {
		if w.inFlight.Load() > 0 {
			continue
		}
		if !w.alive.Load() { // its read loop has already stopped it
			delete(p.workers, id)
		} else if now.Sub(time.Unix(0, w.lastActive.Load())) >= maxIdle {
			victims = append(victims, w)
			delete(p.workers, id)
		}
	}
	p.mu.Unlock()
	for _, w := range victims {
		w.stop()
	}
	return len(victims)
}

func (p *Pool) evictIdleToLimit(maxAllowed int, keepAccountID int64) int {
	p.mu.Lock()
	var idle []*worker
	alive := 0
	for id, w := range p.workers {
		busy := w.inFlight.Load() > 0
		if !busy && !w.alive.Load() {
			delete(p.workers, id)
			continue
		}
		alive++
		if !busy && id != keepAccountID {
			idle = append(idle, w)
		}
	}
	slices.SortFunc(idle, func(a, b *worker) int { return cmp.Compare(a.lastActive.Load(), b.lastActive.Load()) })
	victims := idle[:min(max(alive-max(maxAllowed, 0), 0), len(idle))]
	for _, w := range victims {
		delete(p.workers, w.accountID)
	}
	p.mu.Unlock()

	for _, w := range victims {
		w.stop()
	}
	return len(victims)
}

// RemoveAccount stops the account's workers at once, running turns included, and optionally deletes its directory.
func (p *Pool) RemoveAccount(accountID int64, deleteDir bool) {
	p.mu.Lock()
	doomed := p.takeWorkersLocked(func(w *worker) bool { return w.accountID == accountID })
	if s := p.slots[accountID]; s != nil {
		s.removals++
		s.wiped = deleteDir
	}
	p.mu.Unlock()
	if deleteDir {
		for w := range doomed {
			w.revokeCredentials()
		}
	}
	stopAll(doomed)
	if deleteDir {
		_ = os.RemoveAll(AccountDir(p.stateDir, accountID))
	}
}

// takeWorkersLocked removes the matching live and draining workers from the pool.
func (p *Pool) takeWorkersLocked(match func(*worker) bool) map[*worker]func() {
	taken := make(map[*worker]func())
	for id, w := range p.workers {
		if match(w) {
			taken[w] = nil
			delete(p.workers, id)
		}
	}
	for w, after := range p.draining {
		if match(w) {
			taken[w] = after
			delete(p.draining, w)
		}
	}
	return taken
}

func stopAll(workers map[*worker]func()) {
	done := make(chan struct{}, len(workers))
	for w, after := range workers {
		go func() {
			w.stop()
			if after != nil {
				after()
			}
			done <- struct{}{}
		}()
	}
	for range workers {
		<-done
	}
}

// Close gracefully terminates all active `agy acp` subprocesses.
func (p *Pool) Close(_ context.Context) error {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil
	}
	p.closed = true
	close(p.stopCh)
	all := p.takeWorkersLocked(func(*worker) bool { return true })
	p.mu.Unlock()
	stopAll(all)
	p.stopping.Wait()
	return nil
}
