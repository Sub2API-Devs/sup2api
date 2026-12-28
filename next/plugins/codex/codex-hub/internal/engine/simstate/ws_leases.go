package simstate

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"slices"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine/kvstore"
)

// WSLeaseState is the JSON document persisted at cli:ws:<acct_id> (TTL 70m).
type WSLeaseState struct {
	Leases map[string]int64 `json:"leases,omitempty"`
}

type localWSConnInfo struct {
	createdAtMs int64
}

type localWSPendingEntry struct {
	key             string
	logicalThreadID string
	createdAtMs     int64
}

func isSelfWSLeaseKey(key, nodeID string) bool {
	return strings.HasPrefix(key, nodeID+":") || strings.HasPrefix(key, "pending:"+nodeID+":")
}

func randomWSLeaseNonce() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func pruneWSLeases(ws *WSLeaseState, nowMs int64) bool {
	if ws == nil || len(ws.Leases) == 0 {
		return false
	}
	changed := false
	for k, exp := range ws.Leases {
		if nowMs >= exp {
			delete(ws.Leases, k)
			changed = true
		}
	}
	for len(ws.Leases) > MaxWSLeasesPerAccount {
		var oldestKey string
		var oldestExp int64
		first := true
		for k, exp := range ws.Leases {
			if first || exp < oldestExp {
				oldestKey, oldestExp, first = k, exp, false
			}
		}
		if first {
			break
		}
		delete(ws.Leases, oldestKey)
		changed = true
	}
	return changed
}

// pruneNodeGhostWSLeases deletes any non-pending `<localNodeID>:<connID>` entry in ws.Leases
// that is NOT currently present in activeLocalConns ([P2] F-10), self-healing immediately
// after same-NodeID process restarts or queued ws_closed events.
func pruneNodeGhostWSLeases(ws *WSLeaseState, localNodeID string, activeLocalConns map[string]bool) bool {
	if ws == nil || len(ws.Leases) == 0 || localNodeID == "" {
		return false
	}
	prefix := localNodeID + ":"
	changed := false
	for k := range ws.Leases {
		connID, ok := strings.CutPrefix(k, prefix)
		if ok && !activeLocalConns[connID] {
			delete(ws.Leases, k)
			changed = true
		}
	}
	return changed
}

func (m *Manager) snapshotActiveLocalWSConns(accountID int64) map[string]bool {
	m.wsMu.Lock()
	defer m.wsMu.Unlock()
	conns := m.localWSLeases[accountID]
	if len(conns) == 0 {
		return nil
	}
	out := make(map[string]bool, len(conns))
	for cid := range conns {
		out[cid] = true
	}
	return out
}

// ReserveWSConnectionBudgetForThread atomically checks cluster-wide active + pending WS leases in
// cli:ws:<acct_id> (self-pruning local ghost leases per [P2] F-10) and reserves a tagged 15s
// handshake pending slot ("pending:<nodeID>:<rand>") bound to logicalThreadID.
func (m *Manager) ReserveWSConnectionBudgetForThread(ctx context.Context, accountID int64, logicalThreadID string, configuredMax int) (int, string) {
	if configuredMax <= 0 {
		return 0, ""
	}
	if accountID <= 0 {
		return configuredMax, ""
	}
	nowMs := m.store.NowMs()
	cleanLogical := strings.TrimSpace(logicalThreadID)
	pendingKey := "pending:" + m.nodeID + ":" + randomWSLeaseNonce()
	pendingExpMs := nowMs + WSPendingLeaseDuration.Milliseconds()
	activeLocal := m.snapshotActiveLocalWSConns(accountID)
	budget, reserved := 0, false

	_, _, err := kvstore.CASUpdateJSON(ctx, m.store, KeyWSLeases(accountID), TTLWSLeases, kvstore.CASOptions[WSLeaseState]{
		BroadcastEvent:  BroadcastEventWSLeaseSync,
		BroadcastAcctID: accountID,
	}, func(ws *WSLeaseState, _ bool) (bool, error) {
		budget, reserved = 0, false
		changed := pruneWSLeases(ws, nowMs)
		if pruneNodeGhostWSLeases(ws, m.nodeID, activeLocal) {
			changed = true
		}
		peerLiveCount := 0
		for k := range ws.Leases {
			if !isSelfWSLeaseKey(k, m.nodeID) {
				peerLiveCount++
			}
		}
		if len(ws.Leases) >= configuredMax {
			return changed, nil
		}
		if ws.Leases == nil {
			ws.Leases = make(map[string]int64)
		}
		ws.Leases[pendingKey] = pendingExpMs
		pruneWSLeases(ws, nowMs)
		reserved = true
		budget = max(1, configuredMax-peerLiveCount)
		return true, nil
	})
	if err != nil {
		return m.RemainingWSConnections(ctx, accountID, configuredMax), ""
	}
	if !reserved {
		return 0, ""
	}
	m.wsMu.Lock()
	m.pruneLocalWSPendingLocked(accountID, nowMs)
	m.localWSPending[accountID] = append(m.localWSPending[accountID], localWSPendingEntry{
		key: pendingKey, logicalThreadID: cleanLogical, createdAtMs: nowMs,
	})
	m.wsMu.Unlock()
	return budget, pendingKey
}

func (m *Manager) pruneLocalWSPendingLocked(accountID, nowMs int64) {
	list := m.localWSPending[accountID]
	if len(list) == 0 {
		return
	}
	ttlMs := WSPendingLeaseDuration.Milliseconds()
	kept := list[:0]
	for _, entry := range list {
		if nowMs-entry.createdAtMs < ttlMs {
			kept = append(kept, entry)
		}
	}
	if len(kept) == 0 {
		delete(m.localWSPending, accountID)
		return
	}
	m.localWSPending[accountID] = kept
}

// consumeLocalWSPending removes and returns ONLY the exact pending key matching
// explicitPendingKey or any non-empty candidate thread ID (ZERO legacy untagged fallback).
func (m *Manager) consumeLocalWSPending(accountID int64, explicitPendingKey string, nowMs int64, candidateThreadIDs ...string) string {
	explicitPendingKey = strings.TrimSpace(explicitPendingKey)
	m.wsMu.Lock()
	defer m.wsMu.Unlock()
	m.pruneLocalWSPendingLocked(accountID, nowMs)

	list := m.localWSPending[accountID]
	removeAt := func(idx int) string {
		k := list[idx].key
		list = slices.Delete(list, idx, idx+1)
		if len(list) == 0 {
			delete(m.localWSPending, accountID)
		} else {
			m.localWSPending[accountID] = list
		}
		return k
	}
	if explicitPendingKey != "" {
		for i := range list {
			if list[i].key == explicitPendingKey {
				_ = removeAt(i)
				break
			}
		}
		return explicitPendingKey
	}
	for _, rawCand := range candidateThreadIDs {
		cand := strings.TrimSpace(rawCand)
		if cand == "" {
			continue
		}
		for i := range list {
			if list[i].logicalThreadID != "" && list[i].logicalThreadID == cand {
				return removeAt(i)
			}
		}
	}
	return ""
}

// ReleasePendingWSBudget removes an exact pending WS reservation from local memory and cli:ws:<acct_id>.
func (m *Manager) ReleasePendingWSBudget(ctx context.Context, accountID int64, pendingKey string) {
	if m == nil || accountID <= 0 || strings.TrimSpace(pendingKey) == "" {
		return
	}
	m.ReleasePendingWSLeaseForObs(ctx, accountID, pendingKey, m.store.NowMs())
}

// ReleasePendingWSLeaseForObs releases a pending WS reservation matching explicitPendingKey or candidateThreadIDs.
func (m *Manager) ReleasePendingWSLeaseForObs(ctx context.Context, accountID int64, explicitPendingKey string, nowMs int64, candidateThreadIDs ...string) {
	if accountID <= 0 {
		return
	}
	if pendingKey := m.consumeLocalWSPending(accountID, explicitPendingKey, nowMs, candidateThreadIDs...); pendingKey != "" {
		m.ReleasePendingWSLeaseByKey(ctx, accountID, pendingKey, nowMs)
	}
}

// ReleasePendingWSLeaseByKey removes an exact pending WS reservation key from cli:ws:<acct_id>.
func (m *Manager) ReleasePendingWSLeaseByKey(ctx context.Context, accountID int64, pendingKey string, nowMs int64) {
	pendingKey = strings.TrimSpace(pendingKey)
	if accountID <= 0 || pendingKey == "" {
		return
	}
	_, _, _ = kvstore.CASUpdateJSON(ctx, m.store, KeyWSLeases(accountID), TTLWSLeases, kvstore.CASOptions[WSLeaseState]{
		BroadcastEvent:  BroadcastEventWSLeaseSync,
		BroadcastAcctID: accountID,
	}, func(ws *WSLeaseState, exists bool) (bool, error) {
		if !exists || len(ws.Leases) == 0 {
			return false, nil
		}
		changed := pruneWSLeases(ws, nowMs)
		if _, ok := ws.Leases[pendingKey]; ok {
			delete(ws.Leases, pendingKey)
			changed = true
		}
		return changed, nil
	})
}

// NoteLocalWSOpenFast records an open WebSocket connection in local node memory immediately.
func (m *Manager) NoteLocalWSOpenFast(accountID int64, wsConnID string, nowMs int64) int64 {
	wsConnID = strings.TrimSpace(wsConnID)
	if accountID <= 0 || wsConnID == "" {
		return 0
	}
	m.wsMu.Lock()
	defer m.wsMu.Unlock()
	if m.localWSLeases[accountID] == nil {
		m.localWSLeases[accountID] = make(map[string]localWSConnInfo)
	}
	info, exists := m.localWSLeases[accountID][wsConnID]
	if !exists || info.createdAtMs <= 0 {
		info = localWSConnInfo{createdAtMs: nowMs}
		m.localWSLeases[accountID][wsConnID] = info
	}
	return info.createdAtMs
}

// NoteLocalWSClosedFast deletes a closed WebSocket connection and its response bindings locally.
func (m *Manager) NoteLocalWSClosedFast(accountID int64, wsConnID string) {
	wsConnID = strings.TrimSpace(wsConnID)
	if accountID <= 0 || wsConnID == "" {
		return
	}
	m.wsMu.Lock()
	defer m.wsMu.Unlock()
	if set := m.localWSLeases[accountID]; set != nil {
		delete(set, wsConnID)
		if len(set) == 0 {
			delete(m.localWSLeases, accountID)
		}
	}
	if rm := m.wsRespToConn[accountID]; rm != nil {
		for rid, cid := range rm {
			if cid == wsConnID {
				delete(rm, rid)
			}
		}
		if len(rm) == 0 {
			delete(m.wsRespToConn, accountID)
		}
	}
}

// RecordWSResponseConn associates responseID with a locally open wsConnID.
func (m *Manager) RecordWSResponseConn(accountID int64, responseID, wsConnID string) {
	responseID, wsConnID = strings.TrimSpace(responseID), strings.TrimSpace(wsConnID)
	if accountID <= 0 || responseID == "" || wsConnID == "" {
		return
	}
	m.wsMu.Lock()
	defer m.wsMu.Unlock()
	if _, open := m.localWSLeases[accountID][wsConnID]; !open {
		return
	}
	if m.wsRespToConn[accountID] == nil {
		m.wsRespToConn[accountID] = make(map[string]string)
	}
	rm := m.wsRespToConn[accountID]
	if _, exists := rm[responseID]; !exists && len(rm) >= maxWSRespBindings {
		for k, cid := range rm {
			if _, live := m.localWSLeases[accountID][cid]; !live {
				delete(rm, k)
			}
		}
		for len(rm) >= maxWSRespBindings {
			for k := range rm {
				delete(rm, k)
				break
			}
		}
	}
	rm[responseID] = wsConnID
}

// IsResponseOnLocalOpenWS reports whether prevResponseID was emitted on an unexpired local WebSocket.
func (m *Manager) IsResponseOnLocalOpenWS(accountID int64, prevResponseID string) bool {
	prev := strings.TrimSpace(prevResponseID)
	if accountID <= 0 || prev == "" {
		return false
	}
	nowMs := cmp.Or(m.store.NowMs(), int64(1))
	maxLifeMs := WSMaxLifetimeDuration.Milliseconds()
	m.wsMu.Lock()
	defer m.wsMu.Unlock()
	connID := m.wsRespToConn[accountID][prev]
	if connID == "" {
		return false
	}
	info, ok := m.localWSLeases[accountID][connID]
	if !ok {
		delete(m.wsRespToConn[accountID], prev)
		return false
	}
	return nowMs < info.createdAtMs+maxLifeMs
}

// ClearAccountLocalWSState drops all in-memory WebSocket leases, pending reservations,
// and response-to-connection bindings for accountID.
func (m *Manager) ClearAccountLocalWSState(accountID int64) {
	if m == nil || accountID <= 0 {
		return
	}
	m.wsMu.Lock()
	delete(m.localWSLeases, accountID)
	delete(m.localWSPending, accountID)
	delete(m.wsRespToConn, accountID)
	m.wsMu.Unlock()
}
