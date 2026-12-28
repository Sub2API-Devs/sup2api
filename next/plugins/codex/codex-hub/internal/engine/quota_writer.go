package engine

import (
	"context"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine/account"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
)

const (
	quotaPersistTimeout      = 3 * time.Second
	maxCoalescedQuotaEntries = 16384
)

type quotaSnapshotDigest struct {
	planType     string
	has5h        bool
	q5h          float64
	r5h          int64
	has7d        bool
	q7d          float64
	r7d          int64
	hasCredits   bool
	credits      bool
	hasUnlimited bool
	unlimited    bool
	hasBalance   bool
	balance      string
}

func applySnapshotToDigest(prev quotaSnapshotDigest, snap QuotaSnapshotUpdate) quotaSnapshotDigest {
	next := prev
	if pt := strings.TrimSpace(snap.PlanType); pt != "" {
		next.planType = pt
	}
	if snap.Quota5hPercent != nil {
		next.has5h, next.q5h = true, *snap.Quota5hPercent
	}
	if snap.Quota5hResetAt != nil {
		next.r5h = snap.Quota5hResetAt.Unix()
	}
	if snap.Quota7dPercent != nil {
		next.has7d, next.q7d = true, *snap.Quota7dPercent
	}
	if snap.Quota7dResetAt != nil {
		next.r7d = snap.Quota7dResetAt.Unix()
	}
	if snap.CreditsHasCredits != nil {
		next.hasCredits, next.credits = true, *snap.CreditsHasCredits
	}
	if snap.CreditsUnlimited != nil {
		next.hasUnlimited, next.unlimited = true, *snap.CreditsUnlimited
	}
	if snap.CreditsBalance != nil {
		next.hasBalance, next.balance = true, strings.TrimSpace(*snap.CreditsBalance)
	}
	return next
}

type quotaSnapshotWorker struct {
	accounts AccountBackend
	wakeCh   chan struct{}

	mu       sync.Mutex
	pending  map[int64]QuotaSnapshotUpdate
	digests  map[int64]quotaSnapshotDigest
	inflight bool
	idleCond *sync.Cond
}

func newQuotaSnapshotWorker(accounts AccountBackend) *quotaSnapshotWorker {
	w := &quotaSnapshotWorker{
		accounts: accounts,
		wakeCh:   make(chan struct{}, 1),
		pending:  make(map[int64]QuotaSnapshotUpdate),
		digests:  make(map[int64]quotaSnapshotDigest),
	}
	w.idleCond = sync.NewCond(&w.mu)
	return w
}

func (w *quotaSnapshotWorker) start(bgCtx context.Context, wg *sync.WaitGroup) {
	if w == nil || w.accounts == nil {
		return
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-bgCtx.Done():
				return
			case <-w.wakeCh:
				w.flushBatch(bgCtx)
			}
		}
	}()
}

func (w *quotaSnapshotWorker) enqueue(accountID int64, snap QuotaSnapshotUpdate) {
	if w == nil || w.accounts == nil || accountID <= 0 {
		return
	}
	w.mu.Lock()
	prevDigest, hadDigest := w.digests[accountID]
	nextDigest := applySnapshotToDigest(prevDigest, snap)
	mustWrite := snap.ClearAutoLimitReason || snap.ResetCreditsAvailable != nil || !hadDigest || nextDigest != prevDigest
	if !mustWrite {
		w.mu.Unlock()
		return
	}
	if len(w.digests) >= maxCoalescedQuotaEntries {
		clear(w.digests)
	}
	w.digests[accountID] = nextDigest

	if existing, hasPending := w.pending[accountID]; hasPending {
		w.pending[accountID] = mergeQuotaSnapshot(existing, snap)
	} else if len(w.pending) < maxCoalescedQuotaEntries {
		w.pending[accountID] = snap
	}
	w.mu.Unlock()

	select {
	case w.wakeCh <- struct{}{}:
	default:
	}
}

func (w *quotaSnapshotWorker) recordSyncSnapshot(accountID int64, snap QuotaSnapshotUpdate) {
	if w == nil || accountID <= 0 {
		return
	}
	w.mu.Lock()
	if len(w.digests) >= maxCoalescedQuotaEntries {
		clear(w.digests)
	}
	w.digests[accountID] = applySnapshotToDigest(w.digests[accountID], snap)
	w.mu.Unlock()
}

func (w *quotaSnapshotWorker) forgetAccount(accountID int64) {
	if w == nil || accountID <= 0 {
		return
	}
	w.mu.Lock()
	delete(w.pending, accountID)
	delete(w.digests, accountID)
	w.mu.Unlock()
}

func (w *quotaSnapshotWorker) flushBatch(parentCtx context.Context) {
	for {
		w.mu.Lock()
		if len(w.pending) == 0 {
			w.inflight = false
			w.idleCond.Broadcast()
			w.mu.Unlock()
			return
		}
		batch := w.pending
		w.pending = make(map[int64]QuotaSnapshotUpdate)
		w.inflight = true
		w.mu.Unlock()

		for id, snap := range batch {
			if parentCtx.Err() != nil {
				w.requeueRemaining(id, snap, batch)
				w.mu.Lock()
				w.inflight = false
				w.idleCond.Broadcast()
				w.mu.Unlock()
				return
			}
			wctx, cancel := context.WithTimeout(parentCtx, quotaPersistTimeout)
			_ = w.accounts.UpdateQuotaSnapshot(wctx, id, snap)
			cancel()
			delete(batch, id)
		}
	}
}

func (w *quotaSnapshotWorker) requeueRemaining(curID int64, curSnap QuotaSnapshotUpdate, rest map[int64]QuotaSnapshotUpdate) {
	w.mu.Lock()
	defer w.mu.Unlock()
	rest[curID] = curSnap
	for id, snap := range rest {
		if newer, ok := w.pending[id]; ok {
			w.pending[id] = mergeQuotaSnapshot(snap, newer)
		} else {
			w.pending[id] = snap
		}
	}
}

func (w *quotaSnapshotWorker) drain(ctx context.Context) {
	if w == nil || w.accounts == nil {
		return
	}
	base := context.Background()
	if ctx != nil {
		base = context.WithoutCancel(ctx)
	}
	dctx, cancel := context.WithTimeout(base, quotaPersistTimeout)
	defer cancel()
	w.flushBatch(dctx)
}

func (w *quotaSnapshotWorker) waitIdle(ctx context.Context) {
	if w == nil || w.accounts == nil {
		return
	}
	select {
	case w.wakeCh <- struct{}{}:
	default:
	}
	done := make(chan struct{})
	go func() {
		w.mu.Lock()
		for len(w.pending) > 0 || w.inflight {
			w.idleCond.Wait()
		}
		w.mu.Unlock()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
	}
}

// FlushQuotaSnapshots blocks until all currently queued async quota snapshots have been persisted or ctx expires.
func (e *Engine) FlushQuotaSnapshots(ctx context.Context) {
	if e != nil && e.quotaWriter != nil {
		e.quotaWriter.waitIdle(ctx)
	}
}

func (e *Engine) enqueueQuotaSnapshot(accountID int64, snap QuotaSnapshotUpdate) {
	if e == nil || e.quotaWriter == nil || accountID <= 0 {
		return
	}
	e.quotaWriter.enqueue(accountID, snap)
}

// ObserveWSServerFrame inspects an upstream Responses WebSocket JSON message for
// codex.rate_limits events (or error event headers) and updates quota/credits/auto_reset state asynchronously.
func (e *Engine) ObserveWSServerFrame(accountID int64, frameJSON []byte) {
	if e == nil || accountID <= 0 || len(frameJSON) == 0 || !gjson.ValidBytes(frameJSON) {
		return
	}
	switch strings.TrimSpace(gjson.GetBytes(frameJSON, "type").Str) {
	case "codex.rate_limits":
		if obs, ok := parseWSRateLimitsEvent(frameJSON); ok {
			e.observeRateLimits(accountID, obs)
		}
	case "error", "response.failed":
		if hdrs := parseWSErrorHeaders(frameJSON); len(hdrs) > 0 {
			if obs, ok := parseHTTPRateLimitHeaders(hdrs); ok {
				e.observeRateLimits(accountID, obs)
			}
		}
	}
}

func (e *Engine) observeHTTPResponse(ctx context.Context, acc AccountRuntimeInfo, targetURL string, statusCode int, h http.Header, recordRateLimits bool) {
	if acc.ID <= 0 || len(h) == 0 {
		return
	}
	bridgeActive := e.bridge != nil && e.bridge.BridgeActive()
	if !bridgeActive {
		e.sim.RecordAuxResponseCookies(ctx, acc.ToProtoAccount(), targetURL, flattenHTTPHeaders(h))
	}
	if !recordRateLimits {
		return
	}
	if bridgeActive && statusCode >= 200 && statusCode < 300 {
		return
	}
	if obs, ok := parseHTTPRateLimitHeaders(h); ok {
		e.observeRateLimits(acc.ID, obs)
	}
}

func (e *Engine) observeRateLimits(accountID int64, obs account.ObservedRateLimits) {
	if accountID <= 0 {
		return
	}
	e.acctSvc.ObserveRateLimits(accountID, obs)
	if e.accounts == nil {
		return
	}
	e.enqueueQuotaSnapshot(accountID, rateLimitsToSnapshotUpdate(obs, e.now()))
}

func rateLimitsToSnapshotUpdate(obs account.ObservedRateLimits, now time.Time) QuotaSnapshotUpdate {
	up := QuotaSnapshotUpdate{
		ObservedAt:        now,
		CreditsHasCredits: obs.CreditsHasCredits,
		CreditsUnlimited:  obs.CreditsUnlimited,
		CreditsBalance:    obs.CreditsBalance,
	}
	applyRateLimitWindowSlot(&up, obs.PrimaryWindowMinutes, obs.PrimaryUsedPercent, obs.PrimaryResetAt)
	applyRateLimitWindowSlot(&up, obs.SecondaryWindowMinutes, obs.SecondaryUsedPercent, obs.SecondaryResetAt)
	return up
}

func applyRateLimitWindowSlot(up *QuotaSnapshotUpdate, mins *int64, used *float64, resetAt *int64) {
	if mins == nil || used == nil || math.IsNaN(*used) || math.IsInf(*used, 0) || *used < 0 {
		return
	}
	key := manifest.QuotaWindowKey(strconv.FormatInt(*mins, 10))
	pct := *used
	var resetTime *time.Time
	if resetAt != nil && *resetAt > 0 {
		r := *resetAt
		if r > 1e11 {
			r /= 1000
		}
		t := time.Unix(r, 0).UTC()
		resetTime = &t
	}
	switch key {
	case "5h":
		up.Quota5hPercent = &pct
		if resetTime != nil {
			up.Quota5hResetAt = resetTime
		}
	case "7d":
		up.Quota7dPercent = &pct
		if resetTime != nil {
			up.Quota7dResetAt = resetTime
		}
	}
}
