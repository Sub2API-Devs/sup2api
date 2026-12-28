package simstate

import (
	"cmp"
	"context"
	"encoding/json"
	"strings"
	"sync"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine/kvstore"
)

// RegisterWSLease promotes a pending WS handshake reservation to a 45s active connection lease
// and prunes any ghost leases belonging to m.nodeID ([P2] F-10).
func (m *Manager) RegisterWSLease(ctx context.Context, accountID int64, wsConnID, explicitPendingKey string, nowMs int64, candidateThreadIDs ...string) {
	wsConnID = strings.TrimSpace(wsConnID)
	if accountID <= 0 || wsConnID == "" {
		return
	}
	pendingKey := m.consumeLocalWSPending(accountID, explicitPendingKey, nowMs, candidateThreadIDs...)
	createdAtMs := m.NoteLocalWSOpenFast(accountID, wsConnID, nowMs)
	activeLocal := m.snapshotActiveLocalWSConns(accountID)

	leaseKey := m.nodeID + ":" + wsConnID
	maxExpMs := createdAtMs + WSMaxLifetimeDuration.Milliseconds()
	expMs := min(nowMs+WSConnLeaseDuration.Milliseconds(), maxExpMs)

	_, _, _ = kvstore.CASUpdateJSON(ctx, m.store, KeyWSLeases(accountID), TTLWSLeases, kvstore.CASOptions[WSLeaseState]{
		BroadcastEvent:  BroadcastEventWSLeaseSync,
		BroadcastAcctID: accountID,
	}, func(ws *WSLeaseState, _ bool) (bool, error) {
		pruneWSLeases(ws, nowMs)
		pruneNodeGhostWSLeases(ws, m.nodeID, activeLocal)
		if pendingKey != "" {
			delete(ws.Leases, pendingKey)
		}
		if ws.Leases == nil {
			ws.Leases = make(map[string]int64)
		}
		ws.Leases[leaseKey] = expMs
		pruneWSLeases(ws, nowMs)
		return true, nil
	})
}

// RemoveWSLease deletes an active WebSocket connection lease from cli:ws:<acct_id>.
func (m *Manager) RemoveWSLease(ctx context.Context, accountID int64, wsConnID string, nowMs int64) {
	wsConnID = strings.TrimSpace(wsConnID)
	if accountID <= 0 || wsConnID == "" {
		return
	}
	m.NoteLocalWSClosedFast(accountID, wsConnID)
	activeLocal := m.snapshotActiveLocalWSConns(accountID)
	leaseKey := m.nodeID + ":" + wsConnID

	_, _, _ = kvstore.CASUpdateJSON(ctx, m.store, KeyWSLeases(accountID), TTLWSLeases, kvstore.CASOptions[WSLeaseState]{
		BroadcastEvent:  BroadcastEventWSLeaseSync,
		BroadcastAcctID: accountID,
	}, func(ws *WSLeaseState, exists bool) (bool, error) {
		if !exists || len(ws.Leases) == 0 {
			return false, nil
		}
		changed := pruneWSLeases(ws, nowMs)
		if pruneNodeGhostWSLeases(ws, m.nodeID, activeLocal) {
			changed = true
		}
		if _, ok := ws.Leases[leaseKey]; ok {
			delete(ws.Leases, leaseKey)
			changed = true
		}
		return changed, nil
	})
}

// RenewLocalWSLeases batch-renews 45s WS leases (up to 65m max total socket lifetime)
// and prunes local ghost entries ([P2] F-10).
func (m *Manager) RenewLocalWSLeases(ctx context.Context) {
	if m.shuttingDown.Load() {
		return
	}
	nowMs := m.store.NowMs()
	snap, activeByAcct := m.collectActiveWSRenewals(nowMs)
	for acctID, conns := range snap {
		if m.shuttingDown.Load() || ctx.Err() != nil {
			return
		}
		m.renewAccountWSLeases(ctx, acctID, conns, activeByAcct[acctID], nowMs)
	}
}

func (m *Manager) renewAccountWSLeases(ctx context.Context, acctID int64, conns map[string]int64, activeSet map[string]bool, nowMs int64) {
	_, _, _ = kvstore.CASUpdateJSON(ctx, m.store, KeyWSLeases(acctID), TTLWSLeases, kvstore.CASOptions[WSLeaseState]{
		BroadcastEvent:  BroadcastEventWSLeaseSync,
		BroadcastAcctID: acctID,
	}, func(ws *WSLeaseState, _ bool) (bool, error) {
		changed := pruneWSLeases(ws, nowMs)
		if pruneNodeGhostWSLeases(ws, m.nodeID, activeSet) {
			changed = true
		}
		if ws.Leases == nil {
			ws.Leases = make(map[string]int64, len(conns))
		}
		for connID, expMs := range conns {
			k := m.nodeID + ":" + connID
			if ws.Leases[k] != expMs {
				ws.Leases[k] = expMs
				changed = true
			}
		}
		return changed, nil
	})
}

func (m *Manager) collectActiveWSRenewals(nowMs int64) (map[int64]map[string]int64, map[int64]map[string]bool) {
	maxLifetimeMs := WSMaxLifetimeDuration.Milliseconds()
	m.wsMu.Lock()
	defer m.wsMu.Unlock()
	if len(m.localWSLeases) == 0 {
		return nil, nil
	}
	snap := make(map[int64]map[string]int64, len(m.localWSLeases))
	active := make(map[int64]map[string]bool, len(m.localWSLeases))
	for acctID, conns := range m.localWSLeases {
		for connID, info := range conns {
			maxExp := info.createdAtMs + maxLifetimeMs
			if nowMs >= maxExp {
				m.evictExpiredLocalWSConnLocked(acctID, connID, conns)
				continue
			}
			if snap[acctID] == nil {
				snap[acctID] = make(map[string]int64, len(conns))
				active[acctID] = make(map[string]bool, len(conns))
			}
			snap[acctID][connID] = min(nowMs+WSConnLeaseDuration.Milliseconds(), maxExp)
			active[acctID][connID] = true
		}
		if len(conns) == 0 {
			delete(m.localWSLeases, acctID)
		}
	}
	return snap, active
}

func (m *Manager) evictExpiredLocalWSConnLocked(acctID int64, connID string, conns map[string]localWSConnInfo) {
	delete(conns, connID)
	rm := m.wsRespToConn[acctID]
	if rm == nil {
		return
	}
	for rid, cid := range rm {
		if cid == connID {
			delete(rm, rid)
		}
	}
	if len(rm) == 0 {
		delete(m.wsRespToConn, acctID)
	}
}

func (m *Manager) wsLeaseHeartbeatLoop() {
	defer m.wg.Done()
	ticker := time.NewTicker(WSHeartbeatInterval)
	defer ticker.Stop()
	for {
		select {
		case <-m.stopCh:
			return
		case <-ticker.C:
			if m.shuttingDown.Load() {
				return
			}
			rctx, cancel := context.WithTimeout(m.bgCtx, 5*time.Second)
			m.RenewLocalWSLeases(rctx)
			cancel()
		}
	}
}

// CleanupNodeWSLeases releases all active and pending WS leases owned by this node in parallel.
func (m *Manager) CleanupNodeWSLeases(ctx context.Context) {
	m.wsMu.Lock()
	acctSet := make(map[int64]bool, len(m.localWSLeases)+len(m.localWSPending))
	for acctID := range m.localWSLeases {
		acctSet[acctID] = true
	}
	for acctID := range m.localWSPending {
		acctSet[acctID] = true
	}
	clear(m.localWSLeases)
	clear(m.localWSPending)
	clear(m.wsRespToConn)
	m.wsMu.Unlock()
	if len(acctSet) == 0 {
		return
	}
	nowMs := m.store.NowMs()
	var wg sync.WaitGroup
	for acctID := range acctSet {
		wg.Add(1)
		go func(aid int64) {
			defer wg.Done()
			m.cleanupAccountWSLeases(ctx, aid, nowMs)
		}(acctID)
	}
	wg.Wait()
}

func (m *Manager) cleanupAccountWSLeases(ctx context.Context, acctID, nowMs int64) {
	_, _, _ = kvstore.CASUpdateJSON(ctx, m.store, KeyWSLeases(acctID), TTLWSLeases, kvstore.CASOptions[WSLeaseState]{
		BroadcastEvent:  BroadcastEventWSLeaseSync,
		BroadcastAcctID: acctID,
	}, func(ws *WSLeaseState, exists bool) (bool, error) {
		if !exists || len(ws.Leases) == 0 {
			return false, nil
		}
		changed := pruneWSLeases(ws, nowMs)
		for k := range ws.Leases {
			if isSelfWSLeaseKey(k, m.nodeID) {
				delete(ws.Leases, k)
				changed = true
			}
		}
		return changed, nil
	})
}

// HasAnyLiveWSLease reports whether any live WebSocket lease exists cluster-wide for accountID.
func (m *Manager) HasAnyLiveWSLease(ctx context.Context, accountID, nowMs int64) bool {
	if accountID <= 0 {
		return false
	}
	raw, ok := m.store.GetFresh(ctx, KeyWSLeases(accountID), TTLWSLeases)
	if !ok || len(raw) == 0 {
		return false
	}
	var ws WSLeaseState
	if json.Unmarshal(raw, &ws) != nil {
		return false
	}
	for _, expMs := range ws.Leases {
		if nowMs < expMs {
			return true
		}
	}
	return false
}

// RemainingWSConnections counts live WebSocket leases on peer nodes and returns max(0, configuredMax - peerCount).
func (m *Manager) RemainingWSConnections(ctx context.Context, accountID int64, configuredMax int) int {
	if configuredMax <= 0 {
		return 0
	}
	if accountID <= 0 {
		return configuredMax
	}
	kWS := KeyWSLeases(accountID)
	raw := m.store.GetManyWithSoftMaxAge(ctx, []string{kWS}, map[string]time.Duration{kWS: TTLWSLeases}, map[string]time.Duration{kWS: SoftRefreshAge})[kWS]
	if len(raw) == 0 {
		return configuredMax
	}
	var ws WSLeaseState
	if json.Unmarshal(raw, &ws) != nil || len(ws.Leases) == 0 {
		return configuredMax
	}
	nowMs := cmp.Or(m.store.NowMs(), int64(1))
	peerCount := 0
	for k, expMs := range ws.Leases {
		if nowMs < expMs && !isSelfWSLeaseKey(k, m.nodeID) {
			peerCount++
		}
	}
	return max(0, configuredMax-peerCount)
}
