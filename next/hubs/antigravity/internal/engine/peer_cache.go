package engine

import (
	"context"
	"sync"
	"time"
)

const (
	peerCacheTTL    = 5 * time.Second
	peerLoadTimeout = 10 * time.Second
)

// PeerIndexes holds what one account's checks need to know about all the others. It is never modified.
type PeerIndexes struct {
	Weekly *WeeklyQuotaIndex
	Egress *EgressPeerIndex
}

// peerCache keeps the indexes in memory: building them reads every account and parses its quota.
type peerCache struct {
	loading sync.Mutex // held during a load, so that waiting calls share it

	mu       sync.Mutex
	value    *PeerIndexes
	loadedAt time.Time
	version  uint64 // raised by invalidate; a load that began under an older one is not kept as fresh
	stale    bool
}

func (c *peerCache) fresh() (*PeerIndexes, uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.value == nil || c.stale || time.Since(c.loadedAt) >= peerCacheTTL {
		return nil, c.version
	}
	return c.value, c.version
}

func (c *peerCache) store(v *PeerIndexes, version uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.value, c.loadedAt, c.stale = v, time.Now(), version != c.version
}

// last returns the newest indexes ever loaded, or empty ones.
func (c *peerCache) last() *PeerIndexes {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.value != nil {
		return c.value
	}
	return newPeerIndexes(nil, nil)
}

// InvalidatePeerCache makes the next check read the accounts again. Every write to what the indexes hold calls it.
func (e *Engine) InvalidatePeerCache() {
	e.peers.mu.Lock()
	defer e.peers.mu.Unlock()
	e.peers.version++
	e.peers.stale = true
}

// Peers returns the indexes over all accounts, at most peerCacheTTL old. When they cannot be loaded, the last known
// ones serve: the database being away must not stop the calls.
func (e *Engine) Peers(ctx context.Context) *PeerIndexes {
	if v, _ := e.peers.fresh(); v != nil {
		return v
	}
	e.peers.loading.Lock()
	defer e.peers.loading.Unlock()
	v, version := e.peers.fresh()
	if v != nil {
		return v
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), peerLoadTimeout)
	defer cancel()
	loaded, err := e.loadPeers(ctx)
	if err != nil {
		e.log.Warn("antigravity: cannot load accounts for the family-group and egress checks", "error", e.Redact(err.Error(), ""))
		return e.peers.last()
	}
	e.peers.store(loaded, version)
	return loaded
}

func (e *Engine) loadPeers(ctx context.Context) (*PeerIndexes, error) {
	peers, err := e.accounts.ListAccountPeers(ctx)
	if err != nil {
		return nil, err
	}
	tainted, err := e.accounts.ListTaintedEgress(ctx)
	if err != nil {
		return nil, err
	}
	return newPeerIndexes(peers, tainted), nil
}

func newPeerIndexes(peers []AccountPeer, tainted []TaintedEgress) *PeerIndexes {
	return &PeerIndexes{Weekly: BuildWeeklyQuotaIndex(peers), Egress: BuildEgressPeerIndex(peers, tainted...)}
}
