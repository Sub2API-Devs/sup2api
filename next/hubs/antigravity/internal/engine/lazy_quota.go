package engine

import (
	"context"
	"math/rand/v2"
	"sync"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

const (
	lazyQuotaMaxAge   = 2 * time.Hour
	lazyQuotaRetry    = 10 * time.Minute // after a failed query
	lazyQuotaTimeout  = 90 * time.Second
	lazyQuotaMinDelay = 3 * time.Second
	lazyQuotaMaxDelay = 8 * time.Second
)

// lazyQuota refreshes an account's quota shortly after a real call of it, never on a timer: a query must not wake an
// account nobody uses. The weekly reset it brings is what family groups are recognized by.
type lazyQuota struct {
	delay    time.Duration
	ctx      context.Context
	stop     context.CancelFunc
	running  hubcore.Tracker
	inFlight sync.Map // account ID -> struct{}
	attempts sync.Map // account ID -> time.Time of the last query
}

func (q *lazyQuota) init(delay time.Duration) {
	q.delay = delay
	q.ctx, q.stop = context.WithCancel(context.Background())
}

func (q *lazyQuota) wait() bool {
	delay := q.delay
	if delay <= 0 {
		delay = lazyQuotaMinDelay + rand.N(lazyQuotaMaxDelay-lazyQuotaMinDelay)
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-q.ctx.Done():
		return false
	}
}

// refreshQuotaLazily is called after a completed generation call that was not a probe.
func (e *Engine) refreshQuotaLazily(acc AccountRecord) {
	settings := e.Settings()
	if !settings.BlockBannedFamilyGroup && !settings.QuotaGateEnabled {
		return
	}
	q := &e.lazyQuota
	if acc.ID <= 0 || !quotaIsOld(acc, time.Now()) {
		return
	}
	if last, ok := q.attempts.Load(acc.ID); ok && time.Since(last.(time.Time)) < lazyQuotaRetry {
		return
	}
	if _, busy := q.inFlight.LoadOrStore(acc.ID, struct{}{}); busy {
		return
	}
	if !q.running.Start() {
		q.inFlight.Delete(acc.ID)
		return
	}
	go func() {
		defer q.running.Done()
		defer q.inFlight.Delete(acc.ID)
		if q.wait() {
			e.queryOldQuota(acc.ID)
		}
	}()
}

func (e *Engine) queryOldQuota(accountID int64) {
	ctx, cancel := context.WithTimeout(e.lazyQuota.ctx, lazyQuotaTimeout)
	defer cancel()
	acc, err := e.LoadAccount(ctx, accountID)
	if err != nil || acc.BanCode != "" || acc.VerifyURL != "" || !quotaIsOld(*acc, time.Now()) {
		return
	}
	e.lazyQuota.attempts.Store(accountID, time.Now())
	if _, _, err := e.QueryUsage(ctx, *acc); err != nil && ctx.Err() == nil {
		e.log.Warn("antigravity: quota refresh after a call failed", "account_id", accountID,
			"error", e.Redact(err.Error(), acc.ProxyURL, acc.Tokens.AccessToken, acc.Tokens.RefreshToken))
	}
}

func quotaIsOld(acc AccountRecord, now time.Time) bool {
	quota := ParseStoredQuotaJSON(acc.QuotaJSON)
	if quota == nil {
		return true
	}
	fetched, err := time.Parse(time.RFC3339, quota.FetchedAt)
	return err != nil || now.Sub(fetched) >= lazyQuotaMaxAge
}
