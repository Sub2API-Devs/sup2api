package subhubclient

import (
	"sync"
	"time"
)

// The cooldowns of an account that keeps failing the same way, when the hub
// does not say how long to wait: a dead proxy is not asked every minute for
// hours, and one that hiccuped is back at once.
var (
	proxyBackoff     = []time.Duration{proxyCooldown, 2 * time.Minute, 5 * time.Minute, 10 * time.Minute, 20 * time.Minute, maxProxyCooldown}
	rateLimitBackoff = []time.Duration{rateLimitCooldown, 30 * time.Second, time.Minute, 2 * time.Minute, 5 * time.Minute}
)

type backoffKind uint8

const (
	backoffProxy backoffKind = iota
	backoffRateLimit
	backoffKinds
)

type backoffKey struct {
	account int64
	kind    backoffKind
}

type backoffStep struct {
	step  int
	until time.Time
}

// backoff counts the cooldowns in a row of each account, in this process.
//
// A failure is only seen once a cooldown is over and the account is used
// again, so a step is remembered for as long again as the next one takes: a
// failure within that time is the next in a row, a later one the first. The
// failures of requests that were under way when a cooldown began belong to it
// and do not count.
type backoff struct {
	mu   sync.Mutex // makes next one step
	memo *memo[backoffKey, backoffStep]
}

func newBackoff() *backoff {
	return &backoff{memo: newMemo[backoffKey, backoffStep](memoMaxEntries)}
}

// next is when the cooldown for one more failure ends, not before atLeast.
func (b *backoff) next(k backoffKey, ladder []time.Duration, atLeast, now time.Time) time.Time {
	if k.account <= 0 {
		return latest(now.Add(ladder[0]), atLeast)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	cur, _, known := b.memo.get(k, now)
	switch {
	case !known:
		cur = backoffStep{until: now.Add(ladder[0])}
	case !now.Before(cur.until):
		cur.step = min(cur.step+1, len(ladder)-1)
		cur.until = now.Add(ladder[cur.step])
	}
	cur.until = latest(cur.until, atLeast)
	b.memo.set(k, cur, cur.until.Add(ladder[min(cur.step+1, len(ladder)-1)]), now)
	return cur.until
}

func (b *backoff) forget(accountID int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for kind := range backoffKinds {
		b.memo.delete(backoffKey{account: accountID, kind: kind})
	}
}

func latest(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}
